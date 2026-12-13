package core

// App 内代理的出站实现：把 vless / trojan / ss 三种协议直接落成 net.Conn。
// 只做「本机 -> 节点 -> 目标」的最小隧道，不含分流规则、不含 TUN。

import (
	"bufio"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

const proxyDialTimeout = 12 * time.Second

func dialProxyNode(ctx context.Context, node proxyNode, target string) (net.Conn, error) {
	if !node.supported() {
		return nil, errors.New(node.Unsupported)
	}
	switch node.Type {
	case "vless":
		return dialVLESS(ctx, node, target)
	case "trojan":
		return dialTrojan(ctx, node, target)
	case "ss":
		return dialShadowsocks(ctx, node, target)
	}
	return nil, errors.New("不支持的节点类型")
}

// proxyTargetAddr 生成 SOCKS5 形式的目标地址（被各协议复用）。
func proxyTargetAddr(target string) ([]byte, error) {
	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port > 65535 {
		return nil, errors.New("目标端口无效")
	}
	buffer := make([]byte, 0, 1+1+len(host)+2)
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			buffer = append(buffer, 0x01)
			buffer = append(buffer, v4...)
		} else {
			buffer = append(buffer, 0x03)
			buffer = append(buffer, ip.To16()...)
		}
	} else {
		if len(host) > 255 {
			return nil, errors.New("目标域名过长")
		}
		buffer = append(buffer, 0x02, byte(len(host)))
		buffer = append(buffer, host...)
	}
	buffer = binary.BigEndian.AppendUint16(buffer, uint16(port))
	return buffer, nil
}

func proxyDialTCP(ctx context.Context, address string) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: proxyDialTimeout, KeepAlive: 30 * time.Second}
	if deadline, ok := ctx.Deadline(); ok {
		dialer.Deadline = deadline
	}
	return dialer.DialContext(ctx, "tcp", address)
}

func proxyDialTLS(ctx context.Context, node proxyNode) (net.Conn, error) {
	raw, err := proxyDialTCP(ctx, node.address())
	if err != nil {
		return nil, err
	}
	serverName := node.SNI
	if serverName == "" {
		serverName = node.Server
	}
	// 机场节点普遍使用自签或与域名不匹配的证书，这里不做校验，
	// 与主流分享链接客户端（小火箭/Clash）的默认行为一致。
	config := &tls.Config{
		ServerName:         serverName,
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS12,
		NextProtos:         []string{"http/1.1"},
	}
	conn := tls.Client(raw, config)
	if err := conn.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, err
	}
	return conn, nil
}

// proxyDialTransport 按节点的 network/security 建链：tcp、tcp+tls、ws、ws+tls。
func proxyDialTransport(ctx context.Context, node proxyNode) (net.Conn, error) {
	var base net.Conn
	var err error
	if node.Security == "tls" {
		base, err = proxyDialTLS(ctx, node)
	} else {
		base, err = proxyDialTCP(ctx, node.address())
	}
	if err != nil {
		return nil, err
	}
	if node.Network != "ws" {
		return base, nil
	}
	host := node.Host
	if host == "" {
		host = node.SNI
	}
	if host == "" {
		host = node.Server
	}
	path := node.Path
	if path == "" {
		path = "/"
	}
	conn, err := proxyWebSocketHandshake(base, host, path)
	if err != nil {
		base.Close()
		return nil, err
	}
	return conn, nil
}

// ---- WebSocket（客户端，binary frame，RFC6455）----

type proxyWSConn struct {
	net.Conn
	mu     sync.Mutex
	buffer []byte
	closed bool
}

func proxyWebSocketHandshake(conn net.Conn, host, path string) (*proxyWSConn, error) {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	request := "GET " + path + " HTTP/1.1\r\n" +
		"Host: " + host + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + base64.StdEncoding.EncodeToString(key) + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	conn.SetDeadline(time.Now().Add(proxyDialTimeout))
	if _, err := io.WriteString(conn, request); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(conn)
	status, err := reader.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if !strings.Contains(status, " 101") {
		return nil, fmt.Errorf("节点 WebSocket 握手失败：%s", strings.TrimSpace(status))
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	conn.SetDeadline(time.Time{})
	ws := &proxyWSConn{Conn: conn}
	if buffered := reader.Buffered(); buffered > 0 {
		peek, _ := reader.Peek(buffered)
		ws.buffer = append(ws.buffer, peek...)
		_, _ = reader.Discard(buffered)
	}
	return ws, nil
}

func (conn *proxyWSConn) Write(payload []byte) (int, error) {
	if len(payload) == 0 {
		return 0, nil
	}
	conn.mu.Lock()
	defer conn.mu.Unlock()
	frame := make([]byte, 0, len(payload)+14)
	frame = append(frame, 0x82)
	switch {
	case len(payload) < 126:
		frame = append(frame, byte(0x80|len(payload)))
	case len(payload) <= 0xFFFF:
		frame = append(frame, 0x80|126, byte(len(payload)>>8), byte(len(payload)))
	default:
		frame = append(frame, 0x80|127)
		frame = binary.BigEndian.AppendUint64(frame, uint64(len(payload)))
	}
	mask := make([]byte, 4)
	if _, err := rand.Read(mask); err != nil {
		return 0, err
	}
	frame = append(frame, mask...)
	offset := len(frame)
	frame = append(frame, payload...)
	for index := range payload {
		frame[offset+index] ^= mask[index%4]
	}
	if _, err := conn.Conn.Write(frame); err != nil {
		return 0, err
	}
	return len(payload), nil
}

func (conn *proxyWSConn) Read(payload []byte) (int, error) {
	for {
		if len(conn.buffer) > 0 {
			copied := copy(payload, conn.buffer)
			conn.buffer = conn.buffer[copied:]
			return copied, nil
		}
		opcode, data, err := conn.readFrame()
		if err != nil {
			return 0, err
		}
		switch opcode {
		case 0x8:
			return 0, io.EOF
		case 0x9:
			conn.writeControl(0xA, data)
			continue
		case 0xA:
			continue
		}
		if len(data) == 0 {
			continue
		}
		conn.buffer = data
	}
}

func (conn *proxyWSConn) readFrame() (byte, []byte, error) {
	header := make([]byte, 2)
	if _, err := io.ReadFull(conn.Conn, header); err != nil {
		return 0, nil, err
	}
	opcode := header[0] & 0x0F
	masked := header[1]&0x80 != 0
	length := int64(header[1] & 0x7F)
	switch length {
	case 126:
		extended := make([]byte, 2)
		if _, err := io.ReadFull(conn.Conn, extended); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint16(extended))
	case 127:
		extended := make([]byte, 8)
		if _, err := io.ReadFull(conn.Conn, extended); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint64(extended))
	}
	if length < 0 || length > 1<<20 {
		return 0, nil, errors.New("节点数据帧异常")
	}
	var mask []byte
	if masked {
		mask = make([]byte, 4)
		if _, err := io.ReadFull(conn.Conn, mask); err != nil {
			return 0, nil, err
		}
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(conn.Conn, data); err != nil {
		return 0, nil, err
	}
	if masked {
		for index := range data {
			data[index] ^= mask[index%4]
		}
	}
	return opcode, data, nil
}

func (conn *proxyWSConn) writeControl(opcode byte, payload []byte) {
	frame := make([]byte, 0, len(payload)+6)
	frame = append(frame, 0x80|opcode, byte(0x80|len(payload)))
	mask := make([]byte, 4)
	_, _ = rand.Read(mask)
	frame = append(frame, mask...)
	for index, value := range payload {
		frame = append(frame, value^mask[index%4])
	}
	conn.mu.Lock()
	conn.Conn.Write(frame)
	conn.mu.Unlock()
}

// ---- 响应头剥离 ----

// proxyHeaderReader 先吞掉协议自身的响应头，再把裸流交给上层。
type proxyHeaderReader struct {
	net.Conn
	peek    func() error
	started bool
}

func (conn *proxyHeaderReader) Read(payload []byte) (int, error) {
	if !conn.started {
		conn.started = true
		if err := conn.peek(); err != nil {
			return 0, err
		}
	}
	return conn.Conn.Read(payload)
}

// ---- VLESS ----

func dialVLESS(ctx context.Context, node proxyNode, target string) (net.Conn, error) {
	uuid, err := proxyParseUUID(node.UUID)
	if err != nil {
		return nil, errors.New("节点 uuid 无效")
	}
	address, err := proxyTargetAddr(target)
	if err != nil {
		return nil, err
	}
	_, portText, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port > 65535 {
		return nil, errors.New("目标端口无效")
	}
	conn, err := proxyDialTransport(ctx, node)
	if err != nil {
		return nil, err
	}
	// VLESS 头的顺序是「命令、端口、地址类型、地址」，端口在地址之前。
	body := address[:len(address)-2]
	header := make([]byte, 0, 1+16+1+1+2+len(body))
	header = append(header, 0)       // 版本
	header = append(header, uuid...) // 用户 id
	header = append(header, 0)       // 附加数据长度
	header = append(header, 0x01)    // 命令：TCP
	header = binary.BigEndian.AppendUint16(header, uint16(port))
	header = append(header, body...)
	conn.SetWriteDeadline(time.Now().Add(proxyDialTimeout))
	if _, err := conn.Write(header); err != nil {
		conn.Close()
		return nil, err
	}
	conn.SetWriteDeadline(time.Time{})
	return &proxyHeaderReader{Conn: conn, peek: func() error {
		buffer := make([]byte, 2)
		if _, err := io.ReadFull(conn, buffer); err != nil {
			return err
		}
		if buffer[1] > 0 {
			_, err := io.CopyN(io.Discard, conn, int64(buffer[1]))
			return err
		}
		return nil
	}}, nil
}

func proxyParseUUID(value string) ([]byte, error) {
	clean := strings.ReplaceAll(strings.TrimSpace(value), "-", "")
	if len(clean) != 32 {
		return nil, errors.New("长度不符")
	}
	return hex.DecodeString(clean)
}

// ---- Trojan ----

func dialTrojan(ctx context.Context, node proxyNode, target string) (net.Conn, error) {
	address, err := proxyTargetAddr(target)
	if err != nil {
		return nil, err
	}
	conn, err := proxyDialTransport(ctx, node)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum224([]byte(node.Password))
	header := make([]byte, 0, 56+1+len(address)+2)
	header = append(header, []byte(hex.EncodeToString(sum[:]))...)
	header = append(header, '\r', '\n')
	header = append(header, 0x01) // 命令：连接
	header = append(header, address...)
	header = append(header, '\r', '\n')
	conn.SetWriteDeadline(time.Now().Add(proxyDialTimeout))
	if _, err := conn.Write(header); err != nil {
		conn.Close()
		return nil, err
	}
	conn.SetWriteDeadline(time.Time{})
	return &proxyHeaderReader{Conn: conn, peek: func() error {
		buffer := make([]byte, 2)
		_, err := io.ReadFull(conn, buffer)
		return err
	}}, nil
}

// ---- Shadowsocks（AEAD）----

func dialShadowsocks(ctx context.Context, node proxyNode, target string) (net.Conn, error) {
	address, err := proxyTargetAddr(target)
	if err != nil {
		return nil, err
	}
	keyLength := 0
	switch strings.ToLower(node.Cipher) {
	case "aes-128-gcm":
		keyLength = 16
	case "aes-192-gcm":
		keyLength = 24
	default:
		keyLength = 32
	}
	masterKey := proxyEVPBytesToKey(node.Password, keyLength)
	raw, err := proxyDialTCP(ctx, node.address())
	if err != nil {
		return nil, err
	}
	conn, err := newProxySSConn(raw, node.Cipher, masterKey)
	if err != nil {
		raw.Close()
		return nil, err
	}
	if _, err := conn.Write(address); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

type proxySSConn struct {
	net.Conn
	cipher     string
	masterKey  []byte
	writeAEAD  cipher.AEAD
	readAEAD   cipher.AEAD
	writeSalt  []byte
	writeNonce []byte
	readNonce  []byte
	writeLock  sync.Mutex
	readLock   sync.Mutex
	saltSent   bool
	readReady  bool
}

func newProxySSConn(conn net.Conn, cipherName string, masterKey []byte) (*proxySSConn, error) {
	ss := &proxySSConn{Conn: conn, cipher: strings.ToLower(cipherName), masterKey: masterKey}
	ss.writeNonce = make([]byte, 12)
	ss.readNonce = make([]byte, 12)
	return ss, nil
}

func (conn *proxySSConn) newAEAD(salt []byte) (cipher.AEAD, error) {
	keyLength := len(conn.masterKey)
	stream := hkdf.New(sha1.New, conn.masterKey, salt, []byte("ss-subkey"))
	subkey := make([]byte, keyLength)
	if _, err := io.ReadFull(stream, subkey); err != nil {
		return nil, err
	}
	switch conn.cipher {
	case "chacha20-ietf-poly1305":
		return chacha20poly1305.New(subkey)
	default:
		block, err := aes.NewCipher(subkey)
		if err != nil {
			return nil, err
		}
		return cipher.NewGCM(block)
	}
}

func proxyNextNonce(nonce []byte) {
	for index := 0; index < len(nonce); index++ {
		nonce[index]++
		if nonce[index] != 0 {
			break
		}
	}
}

func (conn *proxySSConn) Write(payload []byte) (int, error) {
	conn.writeLock.Lock()
	defer conn.writeLock.Unlock()
	if !conn.saltSent {
		salt := make([]byte, len(conn.masterKey))
		if _, err := rand.Read(salt); err != nil {
			return 0, err
		}
		aead, err := conn.newAEAD(salt)
		if err != nil {
			return 0, err
		}
		conn.writeAEAD, conn.writeSalt, conn.saltSent = aead, salt, true
		if _, err := conn.Conn.Write(salt); err != nil {
			return 0, err
		}
	}
	written := 0
	for len(payload) > 0 {
		size := len(payload)
		if size > 0x3FFF {
			size = 0x3FFF
		}
		chunk := payload[:size]
		length := make([]byte, 2)
		binary.BigEndian.PutUint16(length, uint16(size))
		sealedLength := conn.writeAEAD.Seal(nil, conn.writeNonce, length, nil)
		proxyNextNonce(conn.writeNonce)
		sealedChunk := conn.writeAEAD.Seal(nil, conn.writeNonce, chunk, nil)
		proxyNextNonce(conn.writeNonce)
		if _, err := conn.Conn.Write(append(sealedLength, sealedChunk...)); err != nil {
			return written, err
		}
		written += size
		payload = payload[size:]
	}
	return written, nil
}

func (conn *proxySSConn) Read(payload []byte) (int, error) {
	conn.readLock.Lock()
	defer conn.readLock.Unlock()
	if !conn.readReady {
		salt := make([]byte, len(conn.masterKey))
		if _, err := io.ReadFull(conn.Conn, salt); err != nil {
			return 0, err
		}
		aead, err := conn.newAEAD(salt)
		if err != nil {
			return 0, err
		}
		conn.readAEAD, conn.readReady = aead, true
	}
	for {
		header := make([]byte, 2+conn.readAEAD.Overhead())
		if _, err := io.ReadFull(conn.Conn, header); err != nil {
			return 0, err
		}
		plain, err := conn.readAEAD.Open(nil, conn.readNonce, header, nil)
		if err != nil {
			return 0, errors.New("节点数据解密失败")
		}
		proxyNextNonce(conn.readNonce)
		size := int(binary.BigEndian.Uint16(plain))
		if size == 0 {
			continue
		}
		body := make([]byte, size+conn.readAEAD.Overhead())
		if _, err := io.ReadFull(conn.Conn, body); err != nil {
			return 0, err
		}
		data, err := conn.readAEAD.Open(nil, conn.readNonce, body, nil)
		if err != nil {
			return 0, errors.New("节点数据解密失败")
		}
		proxyNextNonce(conn.readNonce)
		copied := copy(payload, data)
		if copied < len(data) {
			return copied, errors.New("节点数据块超出缓冲")
		}
		return copied, nil
	}
}

// proxyEVPBytesToKey 对应 OpenSSL EVP_BytesToKey(MD5)，Shadowsocks 用它派生主密钥。
func proxyEVPBytesToKey(password string, keyLength int) []byte {
	key := make([]byte, 0, keyLength+16)
	var previous []byte
	for len(key) < keyLength {
		hash := md5.New()
		hash.Write(previous)
		hash.Write([]byte(password))
		previous = hash.Sum(nil)
		key = append(key, previous...)
	}
	return key[:keyLength]
}
