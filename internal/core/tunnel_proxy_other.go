//go:build !windows

package core

import (
	"os/exec"
	"runtime"
	"strings"
)

func detectOSSystemProxy() SystemProxyInfo {
	if runtime.GOOS != "darwin" {
		return SystemProxyInfo{}
	}
	out, err := exec.Command("scutil", "--proxy").Output()
	if err != nil {
		return SystemProxyInfo{}
	}
	vals := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		vals[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	var info SystemProxyInfo
	if vals["HTTPEnable"] == "1" && vals["HTTPProxy"] != "" && vals["HTTPPort"] != "" {
		info.HTTPProxy = normalizeProxyURL(vals["HTTPProxy"]+":"+vals["HTTPPort"], "http")
	}
	if vals["HTTPSEnable"] == "1" && vals["HTTPSProxy"] != "" && vals["HTTPSPort"] != "" {
		info.HTTPSProxy = normalizeProxyURL(vals["HTTPSProxy"]+":"+vals["HTTPSPort"], "http")
	}
	if vals["SOCKSEnable"] == "1" && vals["SOCKSProxy"] != "" && vals["SOCKSPort"] != "" {
		info.AllProxy = normalizeProxyURL(vals["SOCKSProxy"]+":"+vals["SOCKSPort"], "socks5")
	}
	return info
}
