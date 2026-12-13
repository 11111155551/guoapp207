package core

// App 内代理管理器：订阅导入、节点选择、一键测速、开关。
//
// 开启后在本机 127.0.0.1:<port> 起 SOCKS5 + HTTP 混合端口，
// 并把「连接方式」切成手动指向该端口，App 内的站源请求、模块 JS、
// 播放与下载都由 Go 核心的 proxyRouter 从这里出网。
// 与 mihomo 子进程方案的区别：内核能力编译进 App，不需要执行外部二进制，
// 因此 iOS 沙盒下可用；代价是只支持 vless / trojan / ss 三类出站。
// 关闭时把「连接方式」还原成开启前的值。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	proxyAgentDefaultPort = 31600
	proxyAgentMaxNodes    = 2000
	proxyAgentMaxBody     = 8 << 20
	proxyAgentSpeedLimit  = 6
)

type proxyAgentSettings struct {
	SubscriptionURL  string         `json:"subscriptionUrl,omitempty"`
	SubscriptionName string         `json:"subscriptionName,omitempty"`
	UpdatedAt        int64          `json:"updatedAt,omitempty"`
	Nodes            []proxyNode    `json:"nodes,omitempty"`
	SelectedID       string         `json:"selectedId,omitempty"`
	Enabled          bool           `json:"enabled,omitempty"`
	Port             int            `json:"port,omitempty"`
	Delays           map[string]int `json:"delays,omitempty"`
	PreviousMode     string         `json:"previousMode,omitempty"`
	PreviousURL      string         `json:"previousUrl,omitempty"`

	Mode        string       `json:"mode,omitempty"`
	DirectRules []string     `json:"directRules,omitempty"`
	ProxyRules  []string     `json:"proxyRules,omitempty"`
	Scenes      []proxyScene `json:"scenes,omitempty"`
}

// proxyScene 一套可一键切换的组合：模式 + 节点（小火箭的「场景」）。
type proxyScene struct {
	Name   string `json:"name"`
	Mode   string `json:"mode"`
	NodeID string `json:"nodeId,omitempty"`
}

func proxyNormalizeMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "global", "proxy":
		return "global"
	case "direct":
		return "direct"
	}
	return "rule"
}

type proxyAgentNode struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Server      string `json:"server"`
	Port        int    `json:"port"`
	Delay       int    `json:"delay"`
	OK          bool   `json:"ok"`
	Unsupported string `json:"unsupported,omitempty"`
	Selected    bool   `json:"selected,omitempty"`
}

type proxyAgentStatus struct {
	Running          bool             `json:"running"`
	Enabled          bool             `json:"enabled"`
	Port             int              `json:"port"`
	SubscriptionURL  string           `json:"subscriptionUrl"`
	SubscriptionName string           `json:"subscriptionName"`
	UpdatedAt        int64            `json:"updatedAt"`
	SelectedID       string           `json:"selectedId"`
	SelectedName     string           `json:"selectedName"`
	Summary          string           `json:"summary"`
	Mode             string           `json:"mode"`
	DirectRules      []string         `json:"directRules"`
	ProxyRules       []string         `json:"proxyRules"`
	Scenes           []proxyScene     `json:"scenes"`
	Nodes            []proxyAgentNode `json:"nodes"`
	Error            string           `json:"error,omitempty"`
	Logs             []string         `json:"logs,omitempty"`
}

type proxyAgent struct {
	mu        sync.Mutex
	engine    *nativeEngine
	settings  proxyAgentSettings
	loaded    bool
	listener  net.Listener
	running   bool
	startedAt time.Time
	lastError string
	logs      []string
	importing bool
}

func (engine *nativeEngine) proxyAgent() *proxyAgent {
	engine.proxyAgentOnce.Do(func() {
		agent := &proxyAgent{engine: engine}
		agent.load()
		engine.proxyAgentManager = agent
	})
	return engine.proxyAgentManager
}

func (agent *proxyAgent) file() string {
	return filepath.Join(agent.engine.directory, "proxy-agent.json")
}

func (agent *proxyAgent) load() {
	agent.mu.Lock()
	defer agent.mu.Unlock()
	agent.loaded = true
	data, err := os.ReadFile(agent.file())
	if err != nil {
		return
	}
	if len(data) > proxyAgentMaxBody {
		return
	}
	var settings proxyAgentSettings
	if json.Unmarshal(data, &settings) != nil {
		return
	}
	if len(settings.Nodes) > proxyAgentMaxNodes {
		settings.Nodes = settings.Nodes[:proxyAgentMaxNodes]
	}
	if settings.Delays == nil {
		settings.Delays = map[string]int{}
	}
	if settings.Port < 1024 || settings.Port > 65535 {
		settings.Port = proxyAgentDefaultPort
	}
	settings.Mode = proxyNormalizeMode(settings.Mode)
	agent.settings = settings
}

func (agent *proxyAgent) saveLocked() {
	data, err := json.Marshal(agent.settings)
	if err != nil {
		return
	}
	_ = nativeDownloadWrite(agent.file(), data)
}

func (agent *proxyAgent) note(message string) {
	agent.logs = append(agent.logs, time.Now().Format("15:04:05")+" "+message)
	if len(agent.logs) > 40 {
		agent.logs = agent.logs[len(agent.logs)-40:]
	}
}

// resume 在 App 启动时恢复上次开启状态；失败则退回直连，避免全部请求打空端口。
func (engine *nativeEngine) resumeProxyAgent() {
	agent := engine.proxyAgent()
	agent.mu.Lock()
	enabled := agent.settings.Enabled
	agent.mu.Unlock()
	if !enabled {
		return
	}
	if err := agent.start(); err != nil {
		agent.mu.Lock()
		agent.settings.Enabled = false
		agent.lastError = err.Error()
		agent.note("恢复代理失败：" + err.Error())
		agent.saveLocked()
		agent.mu.Unlock()
	}
}

func (agent *proxyAgent) selectedNodeLocked() (proxyNode, error) {
	if len(agent.settings.Nodes) == 0 {
		return proxyNode{}, errors.New("还没有导入节点，请先添加订阅")
	}
	for _, node := range agent.settings.Nodes {
		if node.ID == agent.settings.SelectedID {
			if !node.supported() {
				return proxyNode{}, errors.New(node.Unsupported)
			}
			return node, nil
		}
	}
	for _, node := range agent.settings.Nodes {
		if node.supported() {
			return node, nil
		}
	}
	return proxyNode{}, errors.New("没有可用节点")
}

func (agent *proxyAgent) dial(target string) (net.Conn, error) {
	agent.mu.Lock()
	node, err := agent.selectedNodeLocked()
	agent.mu.Unlock()
	if !agent.routeDestination(target) {
		dialer := &net.Dialer{Timeout: proxyDialTimeout, KeepAlive: 30 * time.Second}
		return dialer.Dial("tcp", target)
	}
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), proxyDialTimeout)
	defer cancel()
	return dialProxyNode(ctx, node, target)
}

func (agent *proxyAgent) status() proxyAgentStatus {
	agent.mu.Lock()
	defer agent.mu.Unlock()
	return agent.statusLocked()
}

func (agent *proxyAgent) statusLocked() proxyAgentStatus {
	status := proxyAgentStatus{
		Running:          agent.running,
		Enabled:          agent.settings.Enabled,
		Port:             agent.settings.Port,
		SubscriptionURL:  agent.settings.SubscriptionURL,
		SubscriptionName: agent.settings.SubscriptionName,
		UpdatedAt:        agent.settings.UpdatedAt,
		SelectedID:       agent.settings.SelectedID,
		Summary:          proxyNodeSummary(agent.settings.Nodes),
		Mode:             proxyNormalizeMode(agent.settings.Mode),
		DirectRules:      append([]string(nil), agent.settings.DirectRules...),
		ProxyRules:       append([]string(nil), agent.settings.ProxyRules...),
		Scenes:           append([]proxyScene(nil), agent.settings.Scenes...),
		Error:            agent.lastError,
		Logs:             append([]string(nil), agent.logs...),
	}
	for _, node := range agent.settings.Nodes {
		view := proxyAgentNode{
			ID: node.ID, Name: node.displayName(), Type: node.Type,
			Server: node.Server, Port: node.Port,
			Delay: agent.settings.Delays[node.ID], Unsupported: node.Unsupported,
			Selected: node.ID == agent.settings.SelectedID,
		}
		view.OK = node.supported() && view.Delay > 0
		if view.Selected {
			status.SelectedName = node.Name
			if status.SelectedName == "" {
				status.SelectedName = node.Server
			}
		}
		status.Nodes = append(status.Nodes, view)
	}
	if status.Nodes == nil {
		status.Nodes = []proxyAgentNode{}
	}
	return status
}

func (agent *proxyAgent) start() error {
	agent.mu.Lock()
	defer agent.mu.Unlock()
	return agent.startLocked()
}

func (agent *proxyAgent) startLocked() error {
	if agent.running {
		return nil
	}
	if _, err := agent.selectedNodeLocked(); err != nil {
		return err
	}
	agent.settingsMuPrepareLocked()
	port := agent.settings.Port
	if port < 1024 || port > 65535 {
		port = proxyAgentDefaultPort
	}
	var listener net.Listener
	var err error
	for attempt := 0; attempt < 12; attempt++ {
		listener, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			break
		}
		if port == 0 {
			break
		}
		port++
		if port > 65530 {
			port = 0
		}
	}
	if err != nil || listener == nil {
		agent.lastError = "本地端口不可用"
		return errors.New(agent.lastError)
	}
	if address, ok := listener.Addr().(*net.TCPAddr); ok {
		port = address.Port
	}
	agent.listener = listener
	agent.running = true
	agent.startedAt = time.Now()
	agent.lastError = ""
	agent.settings.Port = port
	agent.settings.Enabled = true
	if agent.settings.Delays == nil {
		agent.settings.Delays = map[string]int{}
	}
	node, _ := agent.selectedNodeLocked()
	agent.note(fmt.Sprintf("代理已开启，端口 %d，节点 %s", port, node.displayName()))
	agent.saveLocked()
	go (&proxyLocalServer{agent: agent, listener: listener}).serve()
	if err := agent.engine.setProxyRoute("manual", fmt.Sprintf("socks5://127.0.0.1:%d", port)); err != nil {
		agent.running = false
		listener.Close()
		agent.settings.Enabled = false
		agent.lastError = err.Error()
		agent.saveLocked()
		return err
	}
	return nil
}

func (agent *proxyAgent) stop() {
	agent.mu.Lock()
	defer agent.mu.Unlock()
	agent.stopLocked()
}

func (agent *proxyAgent) stopLocked() {
	if agent.listener != nil {
		_ = agent.listener.Close()
		agent.listener = nil
	}
	agent.running = false
	agent.settings.Enabled = false
	agent.saveLocked()
	mode := agent.settings.PreviousMode
	address := agent.settings.PreviousURL
	if mode == "" || mode == "manual" && strings.Contains(address, "127.0.0.1") {
		mode, address = "auto", ""
	}
	_ = agent.engine.setProxyRoute(mode, address)
	agent.note("代理已关闭，连接方式还原")
}

func (agent *proxyAgent) toggle(enabled bool) (proxyAgentStatus, error) {
	if enabled {
		err := agent.start()
		return agent.status(), err
	}
	agent.stop()
	return agent.status(), nil
}

// settingsMuPrepareLocked 在开启代理前记住当前连接方式，关闭时原样还原。
func (agent *proxyAgent) settingsMuPrepareLocked() {
	if agent.running {
		return
	}
	engine := agent.engine
	engine.settingsMu.Lock()
	mode, address := engine.settings.ProxyMode, engine.settings.ProxyURL
	engine.settingsMu.Unlock()
	if mode == "" {
		mode = "auto"
	}
	if mode == "manual" && strings.Contains(address, "127.0.0.1") {
		return
	}
	agent.settings.PreviousMode = mode
	agent.settings.PreviousURL = address
}

func (agent *proxyAgent) importSubscription(address string) (proxyAgentStatus, error) {
	address = strings.TrimSpace(address)
	if address == "" {
		return agent.status(), errors.New("请填写订阅地址或节点链接")
	}
	// 不是 http(s) 就当作手贴的分享链接（vless:// / trojan:// / ss:// / 整段 base64），
	// 本地解析成节点，不需要联网拉订阅。
	if !strings.HasPrefix(strings.ToLower(address), "http://") &&
		!strings.HasPrefix(strings.ToLower(address), "https://") {
		return agent.importManual(address)
	}
	parsed, err := url.Parse(address)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return agent.status(), errors.New("订阅地址需要以 http:// 或 https:// 开头")
	}
	agent.mu.Lock()
	if agent.importing {
		agent.mu.Unlock()
		return agent.status(), errors.New("正在导入，请稍后")
	}
	agent.importing = true
	agent.mu.Unlock()
	defer func() {
		agent.mu.Lock()
		agent.importing = false
		agent.mu.Unlock()
	}()

	client := &http.Client{Timeout: 30 * time.Second}
	request, err := http.NewRequest(http.MethodGet, address, nil)
	if err != nil {
		return agent.status(), errors.New("订阅地址无效")
	}
	request.Header.Set("User-Agent", "Shadowrocket/2.2.30")
	response, err := client.Do(request)
	if err != nil {
		agent.mu.Lock()
		agent.lastError = "订阅拉取失败：" + err.Error()
		agent.mu.Unlock()
		return agent.status(), errors.New(agent.status().Error)
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		agent.mu.Lock()
		agent.lastError = fmt.Sprintf("订阅返回 HTTP %d", response.StatusCode)
		agent.mu.Unlock()
		return agent.status(), errors.New(agent.status().Error)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, proxyAgentMaxBody))
	if err != nil {
		return agent.status(), errors.New("订阅读取失败")
	}
	header := response.Header.Get("Subscription-Name")
	if header == "" {
		header = response.Header.Get("Profile-Title")
	}
	nodes, err := parseProxySubscription(string(body))
	if err != nil {
		agent.mu.Lock()
		agent.lastError = err.Error()
		agent.mu.Unlock()
		return agent.status(), err
	}
	agent.mu.Lock()
	agent.settings.SubscriptionURL = address
	agent.settings.SubscriptionName = decodeURIComponent(strings.TrimSpace(header))
	agent.settings.Nodes = nodes
	if len(nodes) > proxyAgentMaxNodes {
		agent.settings.Nodes = nodes[:proxyAgentMaxNodes]
	}
	agent.settings.UpdatedAt = time.Now().Unix()
	agent.settings.Delays = map[string]int{}
	keep := ""
	for _, node := range agent.settings.Nodes {
		if node.supported() {
			keep = node.ID
			break
		}
	}
	agent.settings.SelectedID = keep
	agent.lastError = ""
	agent.note(fmt.Sprintf("订阅导入成功：%d 个节点（%s）", len(agent.settings.Nodes), proxyNodeSummary(agent.settings.Nodes)))
	agent.saveLocked()
	if agent.running && keep == "" {
		agent.stopLocked()
	}
	status := agent.statusLocked()
	agent.mu.Unlock()
	return status, nil
}

// importManual 把手贴的分享链接解析成节点列表（覆盖当前列表）。
func (agent *proxyAgent) importManual(raw string) (proxyAgentStatus, error) {
	agent.mu.Lock()
	if agent.importing {
		agent.mu.Unlock()
		return agent.status(), errors.New("正在导入，请稍后")
	}
	agent.importing = true
	agent.mu.Unlock()
	defer func() {
		agent.mu.Lock()
		agent.importing = false
		agent.mu.Unlock()
	}()
	nodes, err := parseProxySubscription(raw)
	if err != nil {
		agent.mu.Lock()
		agent.lastError = err.Error()
		agent.mu.Unlock()
		return agent.status(), err
	}
	agent.mu.Lock()
	if len(nodes) > proxyAgentMaxNodes {
		nodes = nodes[:proxyAgentMaxNodes]
	}
	agent.settings.Nodes = nodes
	agent.settings.SubscriptionURL = ""
	agent.settings.SubscriptionName = "手动导入"
	agent.settings.UpdatedAt = time.Now().Unix()
	agent.settings.Delays = map[string]int{}
	keep := ""
	for _, node := range nodes {
		if node.supported() {
			keep = node.ID
			break
		}
	}
	agent.settings.SelectedID = keep
	agent.lastError = ""
	agent.note(fmt.Sprintf("手动导入节点：%d 个（%s）", len(nodes), proxyNodeSummary(nodes)))
	agent.saveLocked()
	if agent.running && keep == "" {
		agent.stopLocked()
	}
	status := agent.statusLocked()
	agent.mu.Unlock()
	return status, nil
}

func (agent *proxyAgent) selectNode(id string) (proxyAgentStatus, error) {
	agent.mu.Lock()
	found := false
	for _, node := range agent.settings.Nodes {
		if node.ID != id {
			continue
		}
		if !node.supported() {
			agent.mu.Unlock()
			return agent.status(), errors.New(node.Unsupported)
		}
		found = true
		break
	}
	if !found {
		agent.mu.Unlock()
		return agent.status(), errors.New("节点不存在")
	}
	agent.settings.SelectedID = id
	agent.saveLocked()
	agent.note("已切换节点")
	status := agent.statusLocked()
	agent.mu.Unlock()
	return status, nil
}

func (agent *proxyAgent) speedTest(ids []string) proxyAgentStatus {
	agent.mu.Lock()
	nodes := make([]proxyNode, 0, len(agent.settings.Nodes))
	for _, node := range agent.settings.Nodes {
		if len(ids) > 0 && !proxyContains(ids, node.ID) {
			continue
		}
		if !node.supported() {
			continue
		}
		nodes = append(nodes, node)
	}
	if agent.settings.Delays == nil {
		agent.settings.Delays = map[string]int{}
	}
	for _, node := range nodes {
		delete(agent.settings.Delays, node.ID)
	}
	agent.mu.Unlock()
	if len(nodes) == 0 {
		return agent.status()
	}
	semaphore := make(chan struct{}, proxyAgentSpeedLimit)
	var wait sync.WaitGroup
	var results sync.Map
	for _, node := range nodes {
		wait.Add(1)
		go func(node proxyNode) {
			defer wait.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			results.Store(node.ID, proxyMeasureDelay(node))
		}(node)
	}
	wait.Wait()
	agent.mu.Lock()
	reachable := 0
	results.Range(func(key, value any) bool {
		delay := value.(int)
		agent.settings.Delays[key.(string)] = delay
		if delay > 0 {
			reachable++
		}
		return true
	})
	agent.note(fmt.Sprintf("测速完成：%d/%d 可用", reachable, len(nodes)))
	agent.saveLocked()
	status := agent.statusLocked()
	agent.mu.Unlock()
	return status
}

func proxyModeLabel(mode string) string {
	switch proxyNormalizeMode(mode) {
	case "global":
		return "代理"
	case "direct":
		return "直连"
	}
	return "配置"
}

func proxyCleanRules(values []string) []string {
	cleaned := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		value = strings.TrimPrefix(value, ".")
		if value == "" || len(value) > 128 || seen[value] {
			continue
		}
		seen[value] = true
		cleaned = append(cleaned, value)
		if len(cleaned) >= 200 {
			break
		}
	}
	return cleaned
}

func (agent *proxyAgent) setMode(mode string) (proxyAgentStatus, error) {
	agent.mu.Lock()
	agent.settings.Mode = proxyNormalizeMode(mode)
	agent.saveLocked()
	agent.note("模式切换为「" + proxyModeLabel(agent.settings.Mode) + "」")
	status := agent.statusLocked()
	agent.mu.Unlock()
	return status, nil
}

func (agent *proxyAgent) setRules(direct, proxy []string) (proxyAgentStatus, error) {
	agent.mu.Lock()
	agent.settings.DirectRules = proxyCleanRules(direct)
	agent.settings.ProxyRules = proxyCleanRules(proxy)
	agent.saveLocked()
	agent.note(fmt.Sprintf("规则已更新：直连 %d 条，强制代理 %d 条",
		len(agent.settings.DirectRules), len(agent.settings.ProxyRules)))
	status := agent.statusLocked()
	agent.mu.Unlock()
	return status, nil
}

func (agent *proxyAgent) saveScene(name string) (proxyAgentStatus, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return agent.status(), errors.New("给场景起个名字")
	}
	if len([]rune(name)) > 24 {
		return agent.status(), errors.New("场景名太长")
	}
	agent.mu.Lock()
	scene := proxyScene{
		Name:   name,
		Mode:   proxyNormalizeMode(agent.settings.Mode),
		NodeID: agent.settings.SelectedID,
	}
	replaced := false
	for index := range agent.settings.Scenes {
		if agent.settings.Scenes[index].Name == name {
			agent.settings.Scenes[index] = scene
			replaced = true
			break
		}
	}
	if !replaced {
		if len(agent.settings.Scenes) >= 20 {
			agent.mu.Unlock()
			return agent.status(), errors.New("场景最多 20 套")
		}
		agent.settings.Scenes = append(agent.settings.Scenes, scene)
	}
	agent.saveLocked()
	agent.note("已保存场景「" + name + "」")
	status := agent.statusLocked()
	agent.mu.Unlock()
	return status, nil
}

func (agent *proxyAgent) applyScene(name string) (proxyAgentStatus, error) {
	agent.mu.Lock()
	var scene *proxyScene
	for index := range agent.settings.Scenes {
		if agent.settings.Scenes[index].Name == name {
			scene = &agent.settings.Scenes[index]
			break
		}
	}
	if scene == nil {
		agent.mu.Unlock()
		return agent.status(), errors.New("场景不存在")
	}
	agent.settings.Mode = proxyNormalizeMode(scene.Mode)
	if scene.NodeID != "" {
		agent.settings.SelectedID = scene.NodeID
	}
	agent.saveLocked()
	agent.note("已切到场景「" + name + "」")
	status := agent.statusLocked()
	agent.mu.Unlock()
	return status, nil
}

func (agent *proxyAgent) deleteScene(name string) (proxyAgentStatus, error) {
	agent.mu.Lock()
	kept := make([]proxyScene, 0, len(agent.settings.Scenes))
	for _, scene := range agent.settings.Scenes {
		if scene.Name != name {
			kept = append(kept, scene)
		}
	}
	agent.settings.Scenes = kept
	agent.saveLocked()
	status := agent.statusLocked()
	agent.mu.Unlock()
	return status, nil
}

func (agent *proxyAgent) clear() proxyAgentStatus {
	agent.mu.Lock()
	if agent.running {
		agent.stopLocked()
	}
	agent.settings.Nodes = nil
	agent.settings.SubscriptionURL = ""
	agent.settings.SubscriptionName = ""
	agent.settings.SelectedID = ""
	agent.settings.Delays = map[string]int{}
	agent.settings.UpdatedAt = 0
	agent.lastError = ""
	agent.note("已清空节点")
	agent.saveLocked()
	status := agent.statusLocked()
	agent.mu.Unlock()
	return status
}

func proxyContains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// proxyMeasureDelay 真连一次节点，走完整隧道取 204，返回毫秒；0 表示不通。
func proxyMeasureDelay(node proxyNode) int {
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
	defer cancel()
	conn, err := dialProxyNode(ctx, node, "cp.cloudflare.com:80")
	if err != nil {
		return 0
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(6 * time.Second))
	if _, err := io.WriteString(conn, "GET /generate_204 HTTP/1.1\r\nHost: cp.cloudflare.com\r\n"+
		"User-Agent: Mozilla/5.0 (iPhone)\r\nAccept: */*\r\nConnection: close\r\n\r\n"); err != nil {
		return 0
	}
	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil {
		return 0
	}
	if !strings.Contains(line, " 204") && !strings.Contains(line, " 200") {
		return 0
	}
	delay := int(time.Since(start).Milliseconds())
	if delay <= 0 {
		delay = 1
	}
	return delay
}

// setProxyRoute 改「连接方式」并落盘；调用方不要持有 settingsMu。
func (engine *nativeEngine) setProxyRoute(mode, address string) error {
	engine.settingsMu.Lock()
	settings := engine.settings
	if settings.ProxyMode == "" {
		settings = defaultResourceSettings()
	}
	settings.ProxyMode, settings.ProxyURL = mode, address
	data, err := json.Marshal(settings)
	if err == nil {
		err = nativeDownloadWrite(filepath.Join(engine.directory, "resource-settings.json"), data)
	}
	if err == nil {
		engine.settings = settings
		engine.applyResourceSettings(settings)
	}
	engine.settingsMu.Unlock()
	if err != nil {
		return errors.New("未能保存代理开关")
	}
	engine.resetNetwork()
	return nil
}

// ---- 本地混合端口（SOCKS5 + HTTP）----

type proxyLocalServer struct {
	agent    *proxyAgent
	listener net.Listener
}

func (server *proxyLocalServer) serve() {
	for {
		conn, err := server.listener.Accept()
		if err != nil {
			return
		}
		go server.handle(conn)
	}
}

func (server *proxyLocalServer) handle(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(90 * time.Second))
	reader := bufio.NewReader(conn)
	first, err := reader.Peek(1)
	if err != nil {
		return
	}
	if first[0] == 0x05 {
		server.handleSOCKS5(conn, reader)
		return
	}
	server.handleHTTP(conn, reader)
}

func (server *proxyLocalServer) handleSOCKS5(conn net.Conn, reader *bufio.Reader) {
	header := make([]byte, 2)
	if _, err := io.ReadFull(reader, header); err != nil {
		return
	}
	methods := make([]byte, int(header[1]))
	if _, err := io.ReadFull(reader, methods); err != nil {
		return
	}
	if _, err := conn.Write([]byte{0x05, 0x00}); err != nil {
		return
	}
	request := make([]byte, 4)
	if _, err := io.ReadFull(reader, request); err != nil {
		return
	}
	if request[1] != 0x01 {
		_, _ = conn.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	host, port, err := proxyReadSocksAddr(reader, request[3])
	if err != nil {
		_, _ = conn.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	upstream, err := server.agent.dial(net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		server.agent.mu.Lock()
		server.agent.lastError = err.Error()
		server.agent.mu.Unlock()
		_, _ = conn.Write([]byte{0x05, 0x01, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()
	if _, err := conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	proxyPipe(conn, reader, upstream)
}

func proxyReadSocksAddr(reader *bufio.Reader, atyp byte) (string, int, error) {
	var host string
	switch atyp {
	case 0x01:
		buffer := make([]byte, 4)
		if _, err := io.ReadFull(reader, buffer); err != nil {
			return "", 0, err
		}
		host = net.IP(buffer).String()
	case 0x03:
		length, err := reader.ReadByte()
		if err != nil {
			return "", 0, err
		}
		buffer := make([]byte, int(length))
		if _, err := io.ReadFull(reader, buffer); err != nil {
			return "", 0, err
		}
		host = string(buffer)
	case 0x04:
		buffer := make([]byte, 16)
		if _, err := io.ReadFull(reader, buffer); err != nil {
			return "", 0, err
		}
		host = net.IP(buffer).String()
	default:
		return "", 0, errors.New("地址类型不支持")
	}
	portBytes := make([]byte, 2)
	if _, err := io.ReadFull(reader, portBytes); err != nil {
		return "", 0, err
	}
	port := int(portBytes[0])<<8 | int(portBytes[1])
	return host, port, nil
}

func (server *proxyLocalServer) handleHTTP(conn net.Conn, reader *bufio.Reader) {
	line, err := reader.ReadString('\n')
	if err != nil {
		return
	}
	fields := strings.Fields(line)
	if len(fields) < 3 {
		return
	}
	method, target := fields[0], fields[1]
	headers := make([]string, 0, 16)
	for {
		header, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		trimmed := strings.TrimRight(header, "\r\n")
		if trimmed == "" {
			break
		}
		if strings.HasPrefix(strings.ToLower(trimmed), "proxy-connection:") {
			continue
		}
		headers = append(headers, trimmed)
	}
	if strings.EqualFold(method, "CONNECT") {
		upstream, err := server.agent.dial(target)
		if err != nil {
			_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
			return
		}
		defer upstream.Close()
		if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		_ = conn.SetDeadline(time.Time{})
		proxyPipe(conn, reader, upstream)
		return
	}
	parsed, err := url.Parse(target)
	if err != nil || parsed.Host == "" {
		_, _ = io.WriteString(conn, "HTTP/1.1 400 Bad Request\r\n\r\n")
		return
	}
	address := parsed.Host
	if parsed.Port() == "" {
		if parsed.Scheme == "https" {
			address += ":443"
		} else {
			address += ":80"
		}
	}
	upstream, err := server.agent.dial(address)
	if err != nil {
		_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
		return
	}
	defer upstream.Close()
	request := method + " " + parsed.RequestURI() + " HTTP/1.1\r\n"
	if !proxyHasHeader(headers, "host") {
		request += "Host: " + parsed.Host + "\r\n"
	}
	request += strings.Join(headers, "\r\n") + "\r\n\r\n"
	if _, err := io.WriteString(upstream, request); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	proxyPipe(conn, reader, upstream)
}

func proxyHasHeader(headers []string, name string) bool {
	for _, header := range headers {
		if strings.HasPrefix(strings.ToLower(header), name+":") {
			return true
		}
	}
	return false
}

// proxyPipe 双向转发，任一方向结束就收工。
func proxyPipe(client net.Conn, clientReader io.Reader, upstream net.Conn) {
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(upstream, clientReader)
		if closer, ok := upstream.(interface{ CloseWrite() error }); ok {
			_ = closer.CloseWrite()
		}
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(client, upstream)
		if closer, ok := client.(interface{ CloseWrite() error }); ok {
			_ = closer.CloseWrite()
		}
		done <- struct{}{}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Minute):
	}
}

// ---- 运行时入口 ----

func (engine *nativeEngine) proxyAgentAction(input nativeInput) (any, error) {
	agent := engine.proxyAgent()
	switch strings.ToLower(strings.TrimSpace(input.Command)) {
	case "", "status":
		return agent.status(), nil
	case "import":
		return agent.importSubscription(input.URL)
	case "refresh":
		agent.mu.Lock()
		address := agent.settings.SubscriptionURL
		agent.mu.Unlock()
		if address == "" {
			return agent.status(), errors.New("还没有订阅地址")
		}
		return agent.importSubscription(address)
	case "select":
		return agent.selectNode(input.Source)
	case "enable":
		return agent.toggle(true)
	case "disable":
		return agent.toggle(false)
	case "speedtest":
		return agent.speedTest(input.JobIDs), nil
	case "clear":
		return agent.clear(), nil
	case "mode":
		return agent.setMode(input.Source)
	case "rules":
		return agent.setRules(input.ProxyDirect, input.ProxyProxy)
	case "sceneSave":
		return agent.saveScene(input.ProxyScene)
	case "sceneApply":
		return agent.applyScene(input.ProxyScene)
	case "sceneDelete":
		return agent.deleteScene(input.ProxyScene)
	}
	return agent.status(), errors.New("未知的代理操作")
}
