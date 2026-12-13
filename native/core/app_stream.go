package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const streamCopyBufferSize = 128 << 10

var streamCopyBufferPool = sync.Pool{
	New: func() any { return new([streamCopyBufferSize]byte) },
}

type streamWriterOnly struct{ io.Writer }
type streamReaderOnly struct{ io.Reader }

func getStreamCopyBuffer() *[streamCopyBufferSize]byte {
	return streamCopyBufferPool.Get().(*[streamCopyBufferSize]byte)
}

func putStreamCopyBuffer(buf *[streamCopyBufferSize]byte) {
	streamCopyBufferPool.Put(buf)
}

type nativeStreamAsset struct {
	kind          string
	address       string
	localFile     string
	data          []byte
	contentType   string
	total         int64
	etag          string
	modified      string
	rewritten     string
	rewrittenAds  bool
	rewrittenDone bool
	keyData       []byte
	ivData        []byte
}

type nativeStreamSession struct {
	origin          string
	credentials     *MediaCredentials
	source          string
	mu              sync.Mutex
	assets          map[string]nativeStreamAsset
	referer         string
	key             []byte
	ctx             context.Context
	cancel          context.CancelFunc
	lastUsed        time.Time
	diagnosticID    string
	cencKey         []byte
	cencAuto        bool
	cencMu          sync.Mutex
	cenc            *cencLayout
	cencPrefix      []byte
	cencPrefixTotal int64
	keyCache        map[string][]byte
}

type nativeStreamServer struct {
	mu         sync.Mutex
	listenerMu sync.Mutex
	downloader *Downloader
	address    string
	sessions   map[string]*nativeStreamSession
	server     *http.Server
	lan        *http.Server
	lanPort    int
	lanListen  string
}

func (stream *nativeStreamServer) lanOrigin(device string) (string, error) {
	if _, _, err := net.SplitHostPort(device); err != nil {
		device = net.JoinHostPort(device, "80")
	}
	probe, err := net.Dial("udp4", device)
	if err != nil {
		return "", fmt.Errorf("无法确定本机在局域网中的地址：%w", err)
	}
	host := probe.LocalAddr().(*net.UDPAddr).IP.String()
	_ = probe.Close()
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.lan == nil {
		listener, err := net.Listen("tcp4", stream.lanListen)
		if err != nil {
			return "", fmt.Errorf("无法开启局域网投屏服务：%w", err)
		}
		stream.lan = &http.Server{Handler: http.HandlerFunc(stream.nativeServe), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
		stream.lanPort = listener.Addr().(*net.TCPAddr).Port
		go func(server *http.Server) { _ = server.Serve(listener) }(stream.lan)
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(stream.lanPort)), nil
}

func (stream *nativeStreamServer) lanClose() {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.lan != nil {
		_ = stream.lan.Close()
		stream.lan = nil
	}
}

func (session *nativeStreamSession) lanPlaylist(request *http.Request, body string) string {
	if origin := "http://" + request.Host; origin != session.origin {
		return strings.ReplaceAll(body, session.origin+"/", origin+"/")
	}
	return body
}

func (stream *nativeStreamServer) nativeRequest(request *http.Request) (*http.Response, error) {
	client := *stream.downloader.client
	client.Timeout = 0
	info, _ := request.Context().Value(nativeStreamDiagnosticKey{}).(nativeStreamDiagnostic)
	response, err := stream.downloader.doMediaRequestWithClient(request, &client)
	if err != nil {
		stream.nativeLogError(info, "upstream_error", request.URL.String(), err, "")
		return response, err
	}
	address := request.URL.String()
	if response.Request != nil && response.Request.URL != nil {
		address = response.Request.URL.String()
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		stream.nativeLog(info, "upstream_status", address, "", response.StatusCode, response.Header.Get("Content-Type"))
	}
	response.Body = &nativeDiagnosticBody{ReadCloser: response.Body, stream: stream, info: info, address: address}
	return response, nil
}

var nativePlaylistURI = regexp.MustCompile(`URI="([^"]+)"`)

func newNativeStreamServer(d *Downloader) (*nativeStreamServer, error) {
	stream := &nativeStreamServer{downloader: d, lanListen: ":0", sessions: map[string]*nativeStreamSession{}}
	if err := stream.startLoopback(); err != nil {
		return nil, err
	}
	return stream, nil
}

// startLoopback requires listenerMu once the stream has been published.
func (stream *nativeStreamServer) startLoopback() error {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		recordStreamListener(stream.downloader, "listen_failed", 0, err)
		return errors.New("无法初始化本机播放器")
	}
	server := &http.Server{Handler: http.HandlerFunc(stream.nativeServe), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
	previous := stream.server
	stream.server = server
	stream.address = "http://" + listener.Addr().String()
	port := listener.Addr().(*net.TCPAddr).Port
	recordStreamListener(stream.downloader, "listen_started", port, nil)
	go func() {
		recordStreamListener(stream.downloader, "listen_exited", port, server.Serve(listener))
	}()
	if previous != nil {
		_ = previous.Close()
	}
	return nil
}

func (stream *nativeStreamServer) ensureLoopback(ctx context.Context) error {
	stream.listenerMu.Lock()
	defer stream.listenerMu.Unlock()
	// iOS can defunct a suspended app's listener without closing its descriptor.
	dialer := net.Dialer{Timeout: 500 * time.Millisecond}
	conn, err := dialer.DialContext(ctx, "tcp4", strings.TrimPrefix(stream.address, "http://"))
	if conn != nil {
		_ = conn.Close()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		return nil
	}
	_, portText, _ := net.SplitHostPort(strings.TrimPrefix(stream.address, "http://"))
	port, _ := strconv.Atoi(portText)
	recordStreamListener(stream.downloader, "listen_probe_failed", port, err)
	return stream.startLoopback()
}

func recordStreamListener(d *Downloader, event string, port int, err error) {
	level := "info"
	message := fmt.Sprintf("port=%d", port)
	switch {
	case errors.Is(err, http.ErrServerClosed):
		message += " reason=server_closed"
	case err != nil:
		level = "warning"
		message += " reason=" + nativeStreamError(err)
		var errno syscall.Errno
		if errors.As(err, &errno) {
			message += fmt.Sprintf(" errno=%d", errno)
		}
	}
	d.recordDiagnostic(diagnosticEvent{
		Event: "stream." + event, Level: level, Host: "127.0.0.1", Message: message,
	})
}

func (stream *nativeStreamServer) nativeOpen(source string, media ProviderMedia) (string, string) {
	tokenBytes := make([]byte, 8)
	if _, err := rand.Read(tokenBytes); err != nil {
		panic(err)
	}
	token := hex.EncodeToString(tokenBytes)
	ctx, cancel := context.WithCancel(providerMediaContext(context.Background(), media.Credentials))
	stream.listenerMu.Lock()
	origin := stream.address
	stream.listenerMu.Unlock()
	session := &nativeStreamSession{origin: origin, assets: map[string]nativeStreamAsset{}, referer: media.Referer, key: media.HLSKey, cencKey: append([]byte(nil), media.CENCKey...), ctx: ctx, cancel: cancel, lastUsed: time.Now(), credentials: media.Credentials, source: source, diagnosticID: nativeStreamID(token)}
	stream.mu.Lock()
	for id, old := range stream.sessions {
		if time.Since(old.lastUsed) > 10*time.Minute {
			stream.nativeCancel(old, "idle_expired")
			delete(stream.sessions, id)
		}
	}
	if len(stream.sessions) >= 8 {
		oldest := ""
		for id, old := range stream.sessions {
			if oldest == "" || old.lastUsed.Before(stream.sessions[oldest].lastUsed) {
				oldest = id
			}
		}
		stream.nativeCancel(stream.sessions[oldest], "capacity_eviction")
		delete(stream.sessions, oldest)
	}
	stream.sessions[token] = session
	stream.mu.Unlock()
	entry := nativeStreamAsset{kind: "media", address: media.URL, contentType: "video/mp4"}
	parsedURL, parseErr := url.Parse(media.URL)
	isHLS := media.Playlist != "" || (parseErr == nil && strings.HasSuffix(strings.ToLower(parsedURL.Path), ".m3u8"))
	if isHLS {
		entry.contentType = "application/vnd.apple.mpegurl"
	}
	if media.Playlist != "" {
		entry.data = []byte(media.Playlist)
		entry.contentType = "application/vnd.apple.mpegurl"
	}
	if isHLS || strings.Contains(entry.contentType, "mpegurl") {
		entry.kind = "entry_playlist"
	}
	return stream.nativeAsset(token, session, entry), token
}

func (stream *nativeStreamServer) nativeCancel(session *nativeStreamSession, reason string) {
	if reason != "release" {
		stream.nativeLog(nativeStreamDiagnostic{session: session.diagnosticID, source: session.source}, "session_cancel", "", "reason="+reason, 0, "")
	}
	session.cancel()
}

func (stream *nativeStreamServer) nativeRelease(token string) {
	stream.mu.Lock()
	if session := stream.sessions[token]; session != nil {
		stream.nativeCancel(session, "release")
		delete(stream.sessions, token)
	}
	stream.mu.Unlock()
}

func nativeAssetID(address, parsedPath, contentType string) string {
	digest := sha256.Sum256([]byte(address + "\x00" + contentType))
	extension := ".ts"
	if parsedPath == "" {
		if parsed, err := url.Parse(address); err == nil {
			parsedPath = parsed.Path
		}
	}
	switch candidate := strings.ToLower(path.Ext(parsedPath)); candidate {
	case ".m3u8", ".ts", ".m4s", ".mp4", ".aac", ".m4a", ".mp3", ".vtt", ".webvtt", ".key":
		extension = candidate
	}
	switch contentType {
	case "application/vnd.apple.mpegurl":
		extension = ".m3u8"
	case "application/octet-stream":
		extension = ".key"
	case "video/mp4":
		extension = ".mp4"
	}
	return hex.EncodeToString(digest[:6]) + extension
}

func (stream *nativeStreamServer) nativeAsset(token string, session *nativeStreamSession, asset nativeStreamAsset) string {
	id := nativeAssetID(asset.address, "", asset.contentType)
	session.mu.Lock()
	if previous, found := session.assets[id]; !found || len(previous.data) == 0 || len(asset.data) > 0 {
		session.assets[id] = asset
	}
	session.mu.Unlock()
	return session.origin + "/" + token + "/" + id
}

func (stream *nativeStreamServer) nativeRewrite(token string, session *nativeStreamSession, body, base string) (string, error) {
	if stream.downloader.filterHLSAdsEnabled() {
		body = FilterHLSAds(body, base)
	}
	parsedBase, baseErr := url.Parse(base)
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	output := make([]string, 0, len(lines))
	type stagedAsset struct {
		id    string
		asset nativeStreamAsset
	}
	staged := make([]stagedAsset, 0, len(lines)/2)
	var activeKey, activeIV []byte
	sequence := 0
	prefix := session.origin + "/" + token + "/"
	nextPlaylist := false
	for _, line := range lines {
		text := strings.TrimSpace(line)
		rewrite := func(reference string, key bool, contentType string) string {
			if strings.HasPrefix(reference, "data:") {
				return reference
			}
			if baseErr != nil {
				return ""
			}
			relative, err := url.Parse(reference)
			if err != nil {
				return ""
			}
			resolved := parsedBase.ResolveReference(relative)
			address := resolved.String()
			if !IsProviderHTTPMediaURL(address) {
				return ""
			}
			kind := "segment"
			switch contentType {
			case "application/vnd.apple.mpegurl":
				kind = "child_playlist"
			case "application/octet-stream":
				kind = "key"
			case "video/mp4":
				kind = "map"
			}
			asset := nativeStreamAsset{kind: kind, address: address, contentType: contentType}
			if kind == "segment" && len(activeKey) == 16 {
				asset.keyData = activeKey
				iv := make([]byte, 16)
				if len(activeIV) == 16 {
					copy(iv, activeIV)
				} else {
					binary.BigEndian.PutUint32(iv[12:], uint32(sequence))
				}
				asset.ivData = iv
			}
			if kind == "segment" {
				sequence++
			}
			if key && len(session.key) == 16 {
				asset.data = append([]byte{}, session.key...)
				asset.contentType = "application/octet-stream"
			}
			id := nativeAssetID(asset.address, resolved.Path, asset.contentType)
			staged = append(staged, stagedAsset{id: id, asset: asset})
			return prefix + id
		}
		if strings.HasPrefix(text, "#EXT-X-KEY:") {
			if data, iv := stream.nativeKeyMaterial(session, base, line); len(data) == 16 {
				activeKey = data
				activeIV = iv
				continue
			}
			// 密钥取不到就保留原行，交回播放器自行处理
		}
		if text != "" && !strings.HasPrefix(text, "#") {
			contentType := ""
			if nextPlaylist {
				contentType = "application/vnd.apple.mpegurl"
			}
			rewritten := rewrite(text, false, contentType)
			nextPlaylist = false
			if rewritten == "" {
				stream.nativeLog(nativeStreamDiagnostic{session: session.diagnosticID, asset: "entry_playlist", source: session.source}, "line_skipped", base, "line="+nativeShorten(text, 120), 0, "")
				continue
			}
			line = rewritten
		} else if strings.Contains(text, "URI=") {
			invalid := false
			line = nativePlaylistURI.ReplaceAllStringFunc(line, func(match string) string {
				reference := nativePlaylistURI.FindStringSubmatch(match)[1]
				key := strings.HasPrefix(text, "#EXT-X-KEY:") || strings.HasPrefix(text, "#EXT-X-SESSION-KEY:")
				contentType := ""
				switch {
				case key:
					contentType = "application/octet-stream"
				case strings.HasPrefix(text, "#EXT-X-MAP:"):
					contentType = "video/mp4"
				case strings.HasPrefix(text, "#EXT-X-MEDIA:"), strings.HasPrefix(text, "#EXT-X-I-FRAME-STREAM-INF:"), strings.HasPrefix(text, "#EXT-X-RENDITION-REPORT:"):
					contentType = "application/vnd.apple.mpegurl"
				}
				updated := rewrite(reference, key, contentType)
				if updated == "" {
					invalid = true
				}
				return "URI=\"" + updated + "\""
			})
			if invalid {
				stream.nativeLog(nativeStreamDiagnostic{session: session.diagnosticID, asset: "entry_playlist", source: session.source}, "line_skipped", base, "line="+nativeShorten(text, 120), 0, "")
				continue
			}
		}
		if strings.HasPrefix(text, "#EXT-X-STREAM-INF:") {
			nextPlaylist = true
		}
		output = append(output, line)
	}
	if len(staged) > 0 {
		session.mu.Lock()
		for _, item := range staged {
			if previous, found := session.assets[item.id]; !found || len(previous.data) == 0 || len(item.asset.data) > 0 {
				session.assets[item.id] = item.asset
			}
		}
		session.mu.Unlock()
	}
	return nativeNormalizeVOD(strings.Join(output, "\n")), nil
}

func (stream *nativeStreamServer) nativeServe(writer http.ResponseWriter, request *http.Request) {
	// 代理 handler 里任何 panic 都不能带崩整个 App 进程：
	// 在线源播放数秒闪退且无崩溃栈，Go panic 是嫌疑之一。
	defer func() {
		if recovered := recover(); recovered != nil {
			http.Error(writer, "播放代理异常，请重试", http.StatusBadGateway)
		}
	}()
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	parts := strings.Split(strings.Trim(request.URL.Path, "/"), "/")
	if len(parts) != 2 {
		http.NotFound(writer, request)
		return
	}
	stream.mu.Lock()
	session := stream.sessions[parts[0]]
	if session != nil {
		session.lastUsed = time.Now()
	}
	stream.mu.Unlock()
	if session == nil {
		http.Error(writer, "播放已结束", http.StatusGone)
		return
	}
	session.mu.Lock()
	asset, found := session.assets[parts[1]]
	session.mu.Unlock()
	info := nativeStreamDiagnostic{session: session.diagnosticID, asset: asset.kind, source: session.source}
	if !found {
		stream.nativeLog(info, "asset_missing", "", "", 0, "")
		http.NotFound(writer, request)
		return
	}
	ctx, cancel := context.WithCancel(providerMediaContext(withProxySource(request.Context(), session.source), session.credentials))
	defer cancel()
	ctx = context.WithValue(ctx, nativeStreamDiagnosticKey{}, info)
	stop := context.AfterFunc(session.ctx, cancel)
	defer stop()
	writer.Header().Set("Cache-Control", "no-store")
	if len(session.cencKey) > 0 && asset.kind == "media" && (session.cencAuto || request.URL.Query().Get("decrypt") == "1") {
		stream.nativeServeDecrypted(ctx, writer, request, session, asset)
		return
	}
	if len(asset.data) > 0 && asset.total > int64(len(asset.data)) {
		if stream.nativeServePrefix(ctx, writer, request, session, asset) {
			return
		}
		asset.data = nil
	}
	if len(asset.data) > 0 {
		if strings.Contains(asset.contentType, "mpegurl") {
			filterAds := stream.downloader.filterHLSAdsEnabled()
			var body string
			var err error
			if asset.rewrittenDone && asset.rewrittenAds == filterAds {
				body = asset.rewritten
			} else {
				body, err = stream.nativeRewrite(parts[0], session, string(asset.data), asset.address)
				if err != nil {
					stream.nativeLog(info, "playlist_rewrite", asset.address, "kind="+nativePlaylistKind(string(asset.data))+" error="+nativeStreamError(err), 0, "")
					http.Error(writer, err.Error(), http.StatusBadGateway)
					return
				}
				session.mu.Lock()
				if cur, ok := session.assets[parts[1]]; ok && len(cur.data) == len(asset.data) {
					cur.rewritten = body
					cur.rewrittenAds = filterAds
					cur.rewrittenDone = true
					session.assets[parts[1]] = cur
				}
				session.mu.Unlock()
			}
			writer.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			if request.Method == http.MethodGet {
				_, _ = io.WriteString(writer, session.lanPlaylist(request, body))
			}
		} else {
			writer.Header().Set("Content-Type", asset.contentType)
			if asset.etag != "" {
				writer.Header().Set("ETag", asset.etag)
			}
			http.ServeContent(writer, request, parts[1], time.Time{}, bytes.NewReader(asset.data))
		}
		return
	}
	if asset.kind == "segment" && len(asset.keyData) == 16 {
		stream.nativeServeEncrypted(ctx, writer, request, session, asset)
		return
	}
	upstream, err := http.NewRequestWithContext(ctx, request.Method, asset.address, nil)
	if err != nil {
		http.Error(writer, "媒体地址无效", http.StatusBadGateway)
		return
	}
	upstream.Header.Set("User-Agent", UserAgent)
	upstream.Header.Set("Referer", session.referer)
	for _, name := range []string{"Range", "If-Range"} {
		if value := request.Header.Get(name); value != "" {
			upstream.Header.Set(name, value)
		}
	}
	response, err := stream.nativeRequest(upstream)
	if err != nil {
		http.Error(writer, "读取媒体失败，请重试", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		err := stream.downloader.catalogResponseError(upstream, response, body)
		http.Error(writer, err.Error(), response.StatusCode)
		return
	}
	contentType := strings.ToLower(response.Header.Get("Content-Type"))
	finalURL := upstream.URL
	if response.Request != nil && response.Request.URL != nil {
		finalURL = response.Request.URL
	}
	contentIsMP4 := strings.Contains(contentType, "video/mp4")
	if contentIsMP4 && request.Header.Get("Range") != "" {
		for _, name := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified"} {
			if value := response.Header.Get(name); value != "" {
				writer.Header().Set(name, value)
			}
		}
		writer.WriteHeader(response.StatusCode)
		if request.Method == http.MethodGet {
			buf := getStreamCopyBuffer()
			defer putStreamCopyBuffer(buf)
			_, _ = io.CopyBuffer(streamWriterOnly{writer}, streamReaderOnly{response.Body}, buf[:])
		}
		return
	}
	playlist := strings.Contains(contentType, "mpegurl") ||
		(strings.HasSuffix(strings.ToLower(finalURL.Path), ".m3u8") && !contentIsMP4)
	reader := bufio.NewReader(response.Body)
	if request.Method == http.MethodGet {
		peek, _ := reader.Peek(512)
		bodyIsPlaylist := strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(string(peek), "\ufeff")), "#EXTM3U")
		if bodyIsPlaylist {
			playlist = true
		} else if contentIsMP4 {
			playlist = false
		}
	}
	if playlist && request.Method == http.MethodHead {
		writer.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		writer.WriteHeader(http.StatusOK)
		return
	}
	if playlist && request.Method == http.MethodGet {
		body, err := io.ReadAll(io.LimitReader(reader, 4<<20+1))
		if err != nil || len(body) > 4<<20 {
			stream.nativeLogError(info, "playlist_read_failed", finalURL.String(), err, contentType)
			http.Error(writer, "播放列表过大或读取失败", http.StatusBadGateway)
			return
		}
		text := strings.TrimSpace(strings.TrimPrefix(string(body), "\ufeff"))
		if !strings.HasPrefix(text, "#EXTM3U") {
			stream.nativeLog(info, "playlist_invalid", finalURL.String(), "", 0, contentType)
			http.Error(writer, "播放列表无效", http.StatusBadGateway)
			return
		}
		rewritten, err := stream.nativeRewrite(parts[0], session, text, finalURL.String())
		if err != nil {
			stream.nativeLog(info, "playlist_rewrite", finalURL.String(), "kind="+nativePlaylistKind(text)+" error="+nativeStreamError(err), 0, contentType)
			http.Error(writer, err.Error(), http.StatusBadGateway)
			return
		}
		writer.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = io.WriteString(writer, session.lanPlaylist(request, rewritten))
		return
	}
	for _, name := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified"} {
		if value := response.Header.Get(name); value != "" {
			writer.Header().Set(name, value)
		}
	}
	writer.WriteHeader(response.StatusCode)
	if request.Method == http.MethodGet {
		buf := getStreamCopyBuffer()
		defer putStreamCopyBuffer(buf)
		_, _ = io.CopyBuffer(streamWriterOnly{writer}, streamReaderOnly{reader}, buf[:])
	}
}

var nativeKeyIVPattern = regexp.MustCompile(`(?i)IV=0x([0-9a-f]{32})`)

func nativeKeyIV(line string) []byte {
	match := nativeKeyIVPattern.FindStringSubmatch(line)
	if len(match) < 2 {
		return nil
	}
	data, err := hex.DecodeString(match[1])
	if err != nil || len(data) != 16 {
		return nil
	}
	return data
}

func (stream *nativeStreamServer) nativeKeyMaterial(session *nativeStreamSession, base, line string) ([]byte, []byte) {
	match := nativePlaylistURI.FindStringSubmatch(line)
	if len(match) < 2 {
		return nil, nil
	}
	address := strings.TrimSpace(match[1])
	if !IsProviderHTTPMediaURL(address) {
		reference, refErr := url.Parse(address)
		parsedBase, baseErr := url.Parse(base)
		if refErr != nil || baseErr != nil {
			return nil, nil
		}
		address = parsedBase.ResolveReference(reference).String()
	}
	if !IsProviderHTTPMediaURL(address) {
		return nil, nil
	}
	iv := nativeKeyIV(line)
	if stream.downloader == nil || stream.downloader.client == nil {
		return nil, nil
	}
	session.mu.Lock()
	cached := session.keyCache[address]
	session.mu.Unlock()
	if len(cached) == 16 {
		return cached, iv
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, nil
	}
	request.Header.Set("User-Agent", UserAgent)
	if session.referer != "" {
		request.Header.Set("Referer", session.referer)
	}
	response, err := stream.nativeRequest(request)
	if err != nil {
		return nil, nil
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	if err != nil || len(data) != 16 {
		return nil, nil
	}
	session.mu.Lock()
	if session.keyCache == nil {
		session.keyCache = map[string][]byte{}
	}
	session.keyCache[address] = data
	session.mu.Unlock()
	return data, iv
}

func nativeDecryptHLS(data, key, iv []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(data))
	vector := make([]byte, aes.BlockSize)
	if len(iv) == aes.BlockSize {
		copy(vector, iv)
	}
	cipher.NewCBCDecrypter(block, vector).CryptBlocks(plain, data)
	if size := int(plain[len(plain)-1]); size > 0 && size <= aes.BlockSize && size <= len(plain) {
		plain = plain[:len(plain)-size]
	}
	return plain, nil
}

func (stream *nativeStreamServer) nativeServeEncrypted(ctx context.Context, writer http.ResponseWriter, request *http.Request, session *nativeStreamSession, asset nativeStreamAsset) {
	upstream, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.address, nil)
	if err != nil {
		http.Error(writer, "媒体地址无效", http.StatusBadGateway)
		return
	}
	upstream.Header.Set("User-Agent", UserAgent)
	upstream.Header.Set("Referer", session.referer)
	response, err := stream.nativeRequest(upstream)
	if err != nil {
		http.Error(writer, "读取媒体失败，请重试", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		http.Error(writer, "读取媒体失败，请重试", http.StatusBadGateway)
		return
	}
	ciphertext, err := io.ReadAll(io.LimitReader(response.Body, 64<<20))
	if err != nil || len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		http.Error(writer, "分片数据不完整", http.StatusBadGateway)
		return
	}
	plain, err := nativeDecryptHLS(ciphertext, asset.keyData, asset.ivData)
	if err != nil {
		http.Error(writer, "分片解密失败", http.StatusBadGateway)
		return
	}
	writer.Header().Set("Content-Type", "video/mp2t")
	http.ServeContent(writer, request, "segment.ts", time.Time{}, bytes.NewReader(plain))
}

// nativeNormalizeVOD 给“看起来是点播但缺声明”的清单补上点播标记与结束标记，
// 否则播放器会当成直播流，时长和进度条都不受控（拖不动、点了没反应）。
func nativeNormalizeVOD(body string) string {
	trimmed := strings.TrimSpace(strings.TrimPrefix(body, "\ufeff"))
	if !strings.HasPrefix(trimmed, "#EXTM3U") {
		return body
	}
	if strings.Contains(trimmed, "#EXT-X-STREAM-INF") {
		return body
	}
	segs := strings.Count(trimmed, "#EXTINF")
	if segs < 20 {
		return body
	}
	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines)+2)
	declared := strings.Contains(trimmed, "#EXT-X-PLAYLIST-TYPE")
	for _, line := range lines {
		value := strings.TrimSpace(line)
		if value == "" || value == "#EXT-X-ENDLIST" {
			continue
		}
		out = append(out, line)
		if value == "#EXTM3U" && !declared {
			out = append(out, "#EXT-X-PLAYLIST-TYPE:VOD")
			declared = true
		}
	}
	out = append(out, "#EXT-X-ENDLIST")
	return strings.Join(out, "\n")
}

func nativeShorten(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "..."
}
