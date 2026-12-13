package core

// App 内代理：节点模型与订阅解析。
//
// 定位与 mihomo 子进程方案不同：iOS 沙盒不允许执行下载的内核二进制，
// 因此这里把必要的出站协议直接编译进核心，进程内起一个本地混合端口
// （SOCKS5 + HTTP），再由 proxyRouter 把 App 内请求指过去。
// 支持 vless（tcp/ws，tls/none）、trojan（tcp/ws）、ss（AEAD）。
// vmess、hysteria2、reality、vision、plugin 等暂不支持，解析时保留条目
// 并标注原因，界面上灰显，不静默直连。

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

type proxyNode struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Server      string `json:"server"`
	Port        int    `json:"port"`
	UUID        string `json:"uuid,omitempty"`
	Password    string `json:"password,omitempty"`
	Cipher      string `json:"cipher,omitempty"`
	Security    string `json:"security,omitempty"`
	Network     string `json:"network,omitempty"`
	Host        string `json:"host,omitempty"`
	Path        string `json:"path,omitempty"`
	SNI         string `json:"sni,omitempty"`
	Flow        string `json:"flow,omitempty"`
	Unsupported string `json:"unsupported,omitempty"`
}

func (node proxyNode) supported() bool { return node.Unsupported == "" }

func (node proxyNode) address() string {
	return net.JoinHostPort(node.Server, strconv.Itoa(node.Port))
}

func (node proxyNode) displayName() string {
	name := strings.TrimSpace(node.Name)
	if name == "" {
		name = node.Server + ":" + strconv.Itoa(node.Port)
	}
	if node.Unsupported != "" {
		return name + "（" + node.Unsupported + "）"
	}
	return name
}

func proxyNodeID(node proxyNode) string {
	seed := node.Type + "|" + node.Server + "|" + strconv.Itoa(node.Port) + "|" +
		node.UUID + node.Password + "|" + node.Network + "|" + node.Path + "|" + node.Security
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:5])
}

// parseProxySubscription 解析分享链接订阅：Base64 整块或逐行 URI。
// 同时容忍 Clash 配置里的 flow 风格 proxies 行（- {name: a, type: ss, ...}）。
func parseProxySubscription(raw string) ([]proxyNode, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return nil, errors.New("订阅内容为空")
	}
	if strings.Contains(text, "://") {
		return parseProxyLines(text)
	}
	decoded, err := decodeSubscriptionBase64(text)
	if err != nil {
		return nil, errors.New("订阅内容不是可识别的代理列表")
	}
	if strings.Contains(decoded, "://") {
		return parseProxyLines(decoded)
	}
	return parseClashLite(decoded)
}

func decodeSubscriptionBase64(text string) (string, error) {
	compact := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, text)
	candidates := []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding,
		base64.URLEncoding, base64.RawURLEncoding,
	}
	for _, encoding := range candidates {
		if data, err := encoding.DecodeString(compact); err == nil && len(data) > 0 {
			return string(data), nil
		}
	}
	return "", errors.New("不是 base64")
}

func parseProxyLines(text string) ([]proxyNode, error) {
	nodes := make([]proxyNode, 0, 64)
	seen := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "://") {
			continue
		}
		node, err := parseProxyURI(line)
		if err != nil {
			continue
		}
		if node.ID == "" {
			continue
		}
		if seen[node.ID] {
			continue
		}
		seen[node.ID] = true
		nodes = append(nodes, node)
	}
	if len(nodes) == 0 {
		return nil, errors.New("订阅里没有可识别的节点")
	}
	return nodes, nil
}

func parseProxyURI(uri string) (proxyNode, error) {
	scheme := strings.ToLower(uri[:strings.Index(uri, "://")])
	switch scheme {
	case "vless":
		return parseVLESS(uri)
	case "trojan":
		return parseTrojan(uri)
	case "ss":
		return parseShadowsocks(uri)
	case "vmess", "hysteria2", "hy2", "hysteria", "tuic", "ssr", "socks", "trojan-go", "anytls":
		return parseRestrained(uri, scheme)
	default:
		return proxyNode{}, errors.New("不支持的协议")
	}
}

func parseRestrained(uri, scheme string) (proxyNode, error) {
	reason := map[string]string{
		"vmess":     "VMess 暂不支持",
		"hysteria2": "Hysteria2 暂不支持",
		"hy2":       "Hysteria2 暂不支持",
		"hysteria":  "Hysteria 暂不支持",
		"tuic":      "TUIC 暂不支持",
		"ssr":       "SSR 暂不支持",
		"socks":     "SOCKS 节点暂不支持",
		"trojan-go": "Trojan-Go 暂不支持",
		"anytls":    "AnyTLS 暂不支持",
	}[scheme]
	node := proxyNode{Type: scheme, Unsupported: reason, Security: "tls"}
	rest := uri[strings.Index(uri, "://")+3:]
	rest, fragment := splitFragment(rest)
	node.Name = decodeURIComponent(fragment)
	if scheme == "vmess" {
		// vmess 分享链接是 base64 JSON，尽量取出服务端信息，便于列表展示。
		if data, err := decodeSubscriptionBase64(rest); err == nil {
			var payload struct {
				PS   string `json:"ps"`
				Add  string `json:"add"`
				Port any    `json:"port"`
			}
			if json.Unmarshal([]byte(data), &payload) == nil {
				if payload.PS != "" {
					node.Name = payload.PS
				}
				node.Server = strings.TrimSpace(payload.Add)
				node.Port = proxyIntValue(payload.Port)
			}
		}
	} else if at := strings.LastIndex(rest, "@"); at >= 0 {
		node.Password = rest[:at]
		if host, port, err := splitHostPortLoose(rest[at+1:]); err == nil {
			node.Server, node.Port = host, port
		}
	}
	if node.Server == "" {
		return proxyNode{}, errors.New("节点地址无效")
	}
	node.ID = proxyNodeID(node)
	return node, nil
}

func parseVLESS(uri string) (proxyNode, error) {
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Hostname() == "" {
		return proxyNode{}, errors.New("vless 链接无效")
	}
	query := parsed.Query()
	node := proxyNode{
		Type:     "vless",
		Name:     decodeURIComponent(parsed.Fragment),
		Server:   parsed.Hostname(),
		Port:     proxyPortOf(parsed),
		UUID:     parsed.User.Username(),
		Security: strings.ToLower(query.Get("security")),
		Network:  strings.ToLower(query.Get("type")),
		Host:     query.Get("host"),
		Path:     query.Get("path"),
		SNI:      query.Get("sni"),
		Flow:     query.Get("flow"),
	}
	if node.Security == "" {
		node.Security = "none"
	}
	if node.Network == "" {
		node.Network = "tcp"
	}
	if node.Path == "" && node.Network == "ws" {
		node.Path = "/"
	}
	if node.SNI == "" {
		node.SNI = node.Host
	}
	if node.SNI == "" {
		node.SNI = node.Server
	}
	switch {
	case node.UUID == "":
		return proxyNode{}, errors.New("vless 缺少 uuid")
	case node.Security == "reality":
		node.Unsupported = "REALITY 暂不支持"
	case node.Security != "none" && node.Security != "tls":
		node.Unsupported = "加密方式 " + node.Security + " 暂不支持"
	case node.Network != "tcp" && node.Network != "ws":
		node.Unsupported = strings.ToUpper(node.Network) + " 传输暂不支持"
	case node.Flow != "" && node.Network == "tcp":
		node.Unsupported = "Vision 流控暂不支持"
	}
	node.ID = proxyNodeID(node)
	return node, nil
}

func parseTrojan(uri string) (proxyNode, error) {
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Hostname() == "" {
		return proxyNode{}, errors.New("trojan 链接无效")
	}
	query := parsed.Query()
	node := proxyNode{
		Type:     "trojan",
		Name:     decodeURIComponent(parsed.Fragment),
		Server:   parsed.Hostname(),
		Port:     proxyPortOf(parsed),
		Password: parsed.User.Username(),
		Security: "tls",
		Network:  strings.ToLower(query.Get("type")),
		Host:     query.Get("host"),
		Path:     query.Get("path"),
		SNI:      query.Get("sni"),
	}
	if node.Network == "" {
		node.Network = "tcp"
	}
	if node.Path == "" && node.Network == "ws" {
		node.Path = "/"
	}
	if node.SNI == "" {
		node.SNI = node.Host
	}
	if node.SNI == "" {
		node.SNI = node.Server
	}
	if node.Password == "" {
		return proxyNode{}, errors.New("trojan 缺少密码")
	}
	if node.Network != "tcp" && node.Network != "ws" {
		node.Unsupported = strings.ToUpper(node.Network) + " 传输暂不支持"
	}
	node.ID = proxyNodeID(node)
	return node, nil
}

func parseShadowsocks(uri string) (proxyNode, error) {
	rest := uri[strings.Index(uri, "://")+3:]
	rest, fragment := splitFragment(rest)
	rest = strings.SplitN(rest, "?", 2)[0]
	if strings.Contains(rest, "/") {
		rest = strings.SplitN(rest, "/", 2)[0]
	}
	node := proxyNode{Type: "ss", Name: decodeURIComponent(fragment), Security: "none"}
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		node.Server, node.Port = hostPortOrZero(rest[at+1:])
		credential := rest[:at]
		if decoded, err := decodeSubscriptionBase64(credential); err == nil &&
			strings.Contains(decoded, ":") {
			cipher, password, _ := strings.Cut(decoded, ":")
			node.Cipher, node.Password = cipher, password
		} else if cipher, password, ok := strings.Cut(credential, ":"); ok {
			node.Cipher, node.Password = cipher, password
		}
	} else if decoded, err := decodeSubscriptionBase64(rest); err == nil {
		if at := strings.LastIndex(decoded, "@"); at >= 0 {
			node.Server, node.Port = hostPortOrZero(decoded[at+1:])
			cipher, password, _ := strings.Cut(decoded[:at], ":")
			node.Cipher, node.Password = cipher, password
		}
	}
	if node.Server == "" || node.Port == 0 || node.Cipher == "" {
		return proxyNode{}, errors.New("ss 链接无效")
	}
	if strings.HasPrefix(strings.ToLower(uri), "ss://") && strings.Contains(uri, "plugin=") {
		node.Unsupported = "插件传输暂不支持"
	}
	switch strings.ToLower(node.Cipher) {
	case "aes-128-gcm", "aes-192-gcm", "aes-256-gcm", "chacha20-ietf-poly1305":
	default:
		node.Unsupported = "加密方式 " + node.Cipher + " 暂不支持"
	}
	node.ID = proxyNodeID(node)
	return node, nil
}

// parseClashLite 处理 - {name: a, type: ss, server: b, port: 1, ...} 这类单行写法。
func parseClashLite(text string) ([]proxyNode, error) {
	nodes := make([]proxyNode, 0, 32)
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "-") || !strings.Contains(line, "{") {
			continue
		}
		fields := map[string]string{}
		body := line[strings.Index(line, "{")+1:]
		body = strings.TrimSuffix(strings.TrimSpace(body), "}")
		for _, part := range strings.Split(body, ",") {
			key, value, ok := strings.Cut(part, ":")
			if !ok {
				continue
			}
			key = strings.Trim(strings.TrimSpace(key), `"'`)
			value = strings.Trim(strings.TrimSpace(value), `"'`)
			fields[strings.ToLower(key)] = value
		}
		node := proxyNode{
			Type:     strings.ToLower(fields["type"]),
			Name:     fields["name"],
			Server:   fields["server"],
			Port:     proxyIntString(fields["port"]),
			UUID:     fields["uuid"],
			Password: fields["password"],
			Cipher:   fields["cipher"],
			SNI:      fields["servername"],
			Host:     fields["ws-opts"] + fields["ws-path"],
			Path:     fields["ws-path"],
		}
		switch node.Type {
		case "vless":
			node.Security = "none"
			if strings.Contains(line, "tls: true") {
				node.Security = "tls"
			}
		case "trojan":
			node.Security = "tls"
		case "ss", "vmess", "hysteria2":
		default:
			continue
		}
		if node.Type == "vmess" || node.Type == "hysteria2" {
			node.Unsupported = map[string]string{"vmess": "VMess 暂不支持", "hysteria2": "Hysteria2 暂不支持"}[node.Type]
		}
		if node.Server == "" || node.Port == 0 {
			continue
		}
		node.ID = proxyNodeID(node)
		nodes = append(nodes, node)
	}
	if len(nodes) == 0 {
		return nil, errors.New("订阅是 Clash 配置格式，请在小火箭里导出为分享链接后再导入")
	}
	return nodes, nil
}

func splitFragment(value string) (string, string) {
	if index := strings.Index(value, "#"); index >= 0 {
		return value[:index], value[index+1:]
	}
	return value, ""
}

func decodeURIComponent(value string) string {
	decoded, err := url.PathUnescape(value)
	if err != nil {
		return value
	}
	return decoded
}

func proxyPortOf(parsed *url.URL) int {
	port, err := strconv.Atoi(parsed.Port())
	if err != nil || port <= 0 || port > 65535 {
		return 0
	}
	return port
}

func hostPortOrZero(value string) (string, int) {
	host, port, err := splitHostPortLoose(value)
	if err != nil {
		return "", 0
	}
	return host, port
}

func splitHostPortLoose(value string) (string, int, error) {
	value = strings.TrimSpace(value)
	value = strings.SplitN(value, "/", 2)[0]
	host, portText, err := net.SplitHostPort(value)
	if err != nil {
		index := strings.LastIndex(value, ":")
		if index < 0 {
			return "", 0, err
		}
		host, portText = value[:index], value[index+1:]
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 || port > 65535 {
		return "", 0, errors.New("端口无效")
	}
	return strings.Trim(host, "[]"), port, nil
}

func proxyIntValue(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case string:
		number, _ := strconv.Atoi(typed)
		return number
	}
	return 0
}

func proxyIntString(value string) int {
	number, _ := strconv.Atoi(strings.TrimSpace(value))
	return number
}

func proxyNodeSummary(nodes []proxyNode) string {
	counts := map[string]int{}
	unsupported := 0
	for _, node := range nodes {
		if node.Unsupported != "" {
			unsupported++
			continue
		}
		counts[node.Type]++
	}
	parts := make([]string, 0, 4)
	for _, name := range []string{"vless", "trojan", "ss"} {
		if counts[name] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", strings.ToUpper(name), counts[name]))
		}
	}
	summary := strings.Join(parts, " · ")
	if unsupported > 0 {
		if summary != "" {
			summary += " · "
		}
		summary += fmt.Sprintf("不支持 %d", unsupported)
	}
	return summary
}
