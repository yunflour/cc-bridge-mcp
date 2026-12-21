//go:build windows

package core

import (
	"strings"

	"golang.org/x/sys/windows/registry"
)

func detectOSSystemProxy() SystemProxyInfo {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return SystemProxyInfo{}
	}
	defer k.Close()

	enabled, _, err := k.GetIntegerValue("ProxyEnable")
	if err != nil || enabled == 0 {
		return SystemProxyInfo{}
	}
	raw, _, err := k.GetStringValue("ProxyServer")
	if err != nil || strings.TrimSpace(raw) == "" {
		return SystemProxyInfo{}
	}
	return parseWindowsProxyServer(raw)
}

func parseWindowsProxyServer(raw string) SystemProxyInfo {
	s := strings.TrimSpace(raw)
	if !strings.Contains(s, "=") {
		u := normalizeProxyURL(s, "http")
		return SystemProxyInfo{HTTPProxy: u, HTTPSProxy: u}
	}
	var info SystemProxyInfo
	for _, part := range strings.Split(s, ";") {
		part = strings.TrimSpace(part)
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "http":
			info.HTTPProxy = normalizeProxyURL(v, "http")
		case "https":
			info.HTTPSProxy = normalizeProxyURL(v, "http")
		case "socks":
			info.AllProxy = normalizeProxyURL(v, "socks5")
		}
	}
	if info.HTTPSProxy == "" && info.HTTPProxy != "" {
		info.HTTPSProxy = info.HTTPProxy
	}
	return info
}
