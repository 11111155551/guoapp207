package core

// App 内代理的分流规则：对应小火箭首页那排模式的「配置 / 代理 / 直连」。
//
//   global  = 全部走节点（小火箭的「代理」）
//   direct  = 全部直连（小火箭的「直连」）
//   rule    = 按规则分流（小火箭的「配置」）：局域网与常见国内站点直连，
//             其余走节点；用户还能自己加「直连」「强制代理」两类后缀规则。
//
// 规则只做域名后缀与私有地址判断，不做完整 GeoSite：手上没有可靠的
// 离线域名库，硬塞一份反而容易把该代理的站直连掉。用户自定义规则优先。

import (
	"net"
	"strings"
)

// proxyDirectSuffixes 内置直连后缀（常见国内站点与国内 CDN）。
var proxyDirectSuffixes = []string{
	".cn", ".com.cn", ".net.cn", ".org.cn", ".gov.cn", ".edu.cn",
	"qq.com", "tencent.com", "weixin.qq.com", "gtimg.cn", "qpic.cn",
	"baidu.com", "bdstatic.com", "bdimg.com",
	"bilibili.com", "hdslb.com", "bilivideo.com",
	"alipay.com", "alibaba.com", "aliyun.com", "alicdn.com", "taobao.com", "tmall.com",
	"jd.com", "360buyimg.com", "360.cn", "so.com",
	"sohu.com", "sina.com.cn", "weibo.com", "weibo.cn", "163.com", "126.net", "netease.com",
	"zhihu.com", "douban.com", "douyin.com", "byteimg.com", "snssdk.com", "pstatp.com",
	"iqiyi.com", "youku.com", "mgtv.com", "qqmail.com", "wechat.com",
	"xiaomi.com", "mi.com", "huawei.com", "honor.com", "oppo.com", "vivo.com",
	"meituan.com", "dianping.com", "ctrip.com", "12306.cn", "amap.com", "autonavi.com",
	"kuaishou.com", "xiaohongshu.com", "xhscdn.com", "zhimg.com",
}

// proxyPrivateHost 判断是否局域网/本机地址，这类永远直连。
func proxyPrivateHost(host string) bool {
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	if ip == nil {
		return host == "localhost" || strings.HasSuffix(host, ".local")
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}

func proxySuffixMatch(host string, suffixes []string) bool {
	for _, suffix := range suffixes {
		suffix = strings.ToLower(strings.TrimSpace(suffix))
		if suffix == "" {
			continue
		}
		suffix = strings.TrimPrefix(suffix, ".")
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

// routeDestination 返回 true 表示这条连接要走节点。
func (agent *proxyAgent) routeDestination(target string) bool {
	host, _, err := net.SplitHostPort(target)
	if err != nil {
		host = target
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	if host == "" || proxyPrivateHost(host) {
		return false
	}
	agent.mu.Lock()
	mode := agent.settings.Mode
	direct := append([]string(nil), agent.settings.DirectRules...)
	proxy := append([]string(nil), agent.settings.ProxyRules...)
	agent.mu.Unlock()
	switch mode {
	case "direct":
		return false
	case "global":
		return true
	}
	if proxySuffixMatch(host, proxy) {
		return true
	}
	if proxySuffixMatch(host, direct) {
		return false
	}
	if net.ParseIP(host) != nil {
		// 已知是公网 IP，又没有规则命中：默认走节点，避免回源暴露本机。
		return true
	}
	return !proxySuffixMatch(host, proxyDirectSuffixes)
}
