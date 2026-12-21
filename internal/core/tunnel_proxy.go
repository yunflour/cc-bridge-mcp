package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// SystemProxyInfo describes a detected HTTP/HTTPS/SOCKS system proxy.
type SystemProxyInfo struct {
	HTTPProxy  string
	HTTPSProxy string
	AllProxy   string
}

func (p SystemProxyInfo) EffectiveURL() string {
	if p.HTTPSProxy != "" {
		return p.HTTPSProxy
	}
	if p.HTTPProxy != "" {
		return p.HTTPProxy
	}
	return p.AllProxy
}

func (p SystemProxyInfo) HasProxy() bool {
	return p.EffectiveURL() != ""
}

// DetectSystemProxy checks process environment variables first, then OS-level
// proxy settings (Windows Internet Settings registry / macOS scutil).
func DetectSystemProxy() SystemProxyInfo {
	info := SystemProxyInfo{
		HTTPProxy:  firstNonEmptyEnv("HTTP_PROXY", "http_proxy"),
		HTTPSProxy: firstNonEmptyEnv("HTTPS_PROXY", "https_proxy"),
		AllProxy:   firstNonEmptyEnv("ALL_PROXY", "all_proxy"),
	}
	if info.HasProxy() {
		return info
	}
	return detectOSSystemProxy()
}

func firstNonEmptyEnv(keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return normalizeProxyURL(v, "http")
		}
	}
	return ""
}

func normalizeProxyURL(raw, defaultScheme string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		if defaultScheme == "" {
			defaultScheme = "http"
		}
		s = defaultScheme + "://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.String()
}

var proxyURLCredRe = regexp.MustCompile(`(?i)\b((?:https?|socks5h?|socks4a?)://)([^/\s@:]+(?::[^/\s@]*)?)@`)

// RedactProxyURL masks any username/password embedded in a proxy URL or log line.
func RedactProxyURL(raw string) string {
	if raw == "" {
		return ""
	}
	return proxyURLCredRe.ReplaceAllString(raw, "${1}***@")
}

// tunnelHTTPClient returns an http.Client that uses env proxy or falls back to
// OS system proxy when no env proxy is set.
func tunnelHTTPClient(timeout time.Duration) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = func(req *http.Request) (*url.URL, error) {
		if u, err := http.ProxyFromEnvironment(req); err == nil && u != nil {
			return u, nil
		}
		p := DetectSystemProxy()
		if !p.HasProxy() {
			return nil, nil
		}
		raw := p.HTTPSProxy
		if req.URL != nil && req.URL.Scheme == "http" && p.HTTPProxy != "" {
			raw = p.HTTPProxy
		}
		if raw == "" {
			raw = p.EffectiveURL()
		}
		return url.Parse(raw)
	}
	return &http.Client{Timeout: timeout, Transport: tr}
}

// buildTunnelEnv constructs the environment for a tunnel child process.
// When allowSystemProxy is true and a system proxy is detected (and not disabled
// via LOCAL_MCP_TUNNEL_SYSTEM_PROXY=0), proxy variables are injected alongside
// NO_PROXY for loopback addresses.
func buildTunnelEnv(allowSystemProxy bool) (env []string, usingProxy bool) {
	base := cleanTunnelEnv()
	if !allowSystemProxy {
		return base, false
	}
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("LOCAL_MCP_TUNNEL_SYSTEM_PROXY")))
	if mode == "0" || mode == "false" || mode == "off" || mode == "no" {
		return base, false
	}
	p := DetectSystemProxy()
	if !p.HasProxy() {
		return base, false
	}
	if p.HTTPProxy != "" {
		base = append(base, "HTTP_PROXY="+p.HTTPProxy, "http_proxy="+p.HTTPProxy)
	}
	if p.HTTPSProxy != "" {
		base = append(base, "HTTPS_PROXY="+p.HTTPSProxy, "https_proxy="+p.HTTPSProxy)
	} else if p.HTTPProxy != "" {
		base = append(base, "HTTPS_PROXY="+p.HTTPProxy, "https_proxy="+p.HTTPProxy)
	}
	if p.AllProxy != "" {
		base = append(base, "ALL_PROXY="+p.AllProxy, "all_proxy="+p.AllProxy)
	}
	return base, true
}

// CloudflaredTunnelEntry represents one item from `cloudflared tunnel list --output json`.
type CloudflaredTunnelEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ParseCloudflaredTunnelList parses stdout from `cloudflared tunnel list --output json`.
// Fresh Cloudflare accounts with zero named tunnels emit `null` (optionally after log lines);
// this maps valid `null` to an empty slice while strictly rejecting empty or non-JSON output.
func ParseCloudflaredTunnelList(stdout string) ([]CloudflaredTunnelEntry, error) {
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return nil, fmt.Errorf("cloudflared tunnel list returned empty output")
	}
	if trimmed == "null" {
		return []CloudflaredTunnelEntry{}, nil
	}
	if idx := strings.IndexByte(trimmed, '['); idx >= 0 {
		var list []CloudflaredTunnelEntry
		if err := json.Unmarshal([]byte(trimmed[idx:]), &list); err == nil {
			if list == nil {
				return []CloudflaredTunnelEntry{}, nil
			}
			return list, nil
		}
	}
	lines := strings.Split(trimmed, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if line == "null" {
			return []CloudflaredTunnelEntry{}, nil
		}
		break
	}
	return nil, fmt.Errorf("invalid cloudflared tunnel list JSON output")
}
