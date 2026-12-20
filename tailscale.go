package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

var tailscaleURLRe = regexp.MustCompile(`https://login\.tailscale\.com/[^\s"'<>]+`)

// TailscaleStatus summarizes the live state of Tailscale & Tailscale Funnel for the GUI wizard.
type TailscaleStatus struct {
	Installed        bool   `json:"installed"`
	BinaryPath       string `json:"binary_path,omitempty"`
	BackendState     string `json:"backend_state"` // "Running", "NeedsLogin", "Stopped", "NotInstalled", "Error"
	LoggedIn         bool   `json:"logged_in"`
	HostName         string `json:"hostname,omitempty"`
	DNSName          string `json:"dns_name,omitempty"`
	FunnelActive     bool   `json:"funnel_active"`
	FunnelPort       int    `json:"funnel_port,omitempty"`
	ProxyTarget      string `json:"proxy_target,omitempty"`
	PublicBaseURL    string `json:"public_base_url,omitempty"`
	MCPURL           string `json:"mcp_url,omitempty"`
	AuthURL          string `json:"auth_url,omitempty"`
	NeedsEnableURL   string `json:"needs_enable_url,omitempty"`
	StatusMessage    string `json:"status_message"`
}

type TailscaleManager struct {
	cfgMgr *ConfigManager
	logger *Logger

	mu               sync.Mutex
	cachedPublicBase string
	pendingEnableURL string
	lastMsg          string
}

func NewTailscaleManager(cfgMgr *ConfigManager, logger *Logger) *TailscaleManager {
	return &TailscaleManager{
		cfgMgr: cfgMgr,
		logger: logger,
	}
}

// CachedPublicBaseURL returns the active Tailscale Funnel base URL (e.g. https://pc.tailxxx.ts.net) if running.
func (m *TailscaleManager) CachedPublicBaseURL() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cachedPublicBase
}

func (m *TailscaleManager) FindBinary() string {
	if custom := strings.TrimSpace(m.cfgMgr.Get().TailscalePath); custom != "" {
		if st, err := os.Stat(custom); err == nil && !st.IsDir() {
			return custom
		}
	}
	if p, err := exec.LookPath("tailscale"); err == nil {
		return p
	}
	if runtime.GOOS == "windows" {
		if p, err := exec.LookPath("tailscale.exe"); err == nil {
			return p
		}
		candidates := []string{
			filepath.Join(os.Getenv("ProgramFiles"), "Tailscale", "tailscale.exe"),
			filepath.Join(os.Getenv("ProgramFiles(x86)"), "Tailscale", "tailscale.exe"),
			`C:\Program Files\Tailscale\tailscale.exe`,
		}
		for _, c := range candidates {
			if c != "" {
				if st, err := os.Stat(c); err == nil && !st.IsDir() {
					return c
				}
			}
		}
	}
	return ""
}

func localPortString(listenAddr string) string {
	_, port, err := net.SplitHostPort(listenAddr)
	if err != nil || port == "" {
		return "8765"
	}
	return port
}

// GetStatus inspects live Tailscale & Funnel JSON state without modifying anything.
func (m *TailscaleManager) GetStatus(ctx context.Context) TailscaleStatus {
	cfg := m.cfgMgr.Get()
	bin := m.FindBinary()
	if bin == "" {
		return TailscaleStatus{
			Installed:     false,
			BackendState:  "NotInstalled",
			StatusMessage: "未在本机检测到 Tailscale 客户端（安装登录 Tailscale 后即可免费获得固定 HTTPS 域名并一键穿透）。",
		}
	}

	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cctx, bin, "status", "--json")
	configureHiddenProcess(cmd)
	raw, err := cmd.Output()
	if err != nil && len(raw) == 0 {
		return TailscaleStatus{
			Installed:     true,
			BinaryPath:    bin,
			BackendState:  "Stopped",
			StatusMessage: "Tailscale 服务未启动或尚未连接，请先打开本机 Tailscale 客户端并登录。",
		}
	}

	var parsed struct {
		BackendState string   `json:"BackendState"`
		AuthURL      string   `json:"AuthURL"`
		CertDomains  []string `json:"CertDomains"`
		Self         *struct {
			HostName string `json:"HostName"`
			DNSName  string `json:"DNSName"`
			Online   bool   `json:"Online"`
		} `json:"Self"`
	}
	if uErr := json.Unmarshal(raw, &parsed); uErr != nil {
		return TailscaleStatus{
			Installed:     true,
			BinaryPath:    bin,
			BackendState:  "Error",
			StatusMessage: "解析 Tailscale 状态失败: " + uErr.Error(),
		}
	}

	dnsName := ""
	hostName := ""
	if parsed.Self != nil {
		dnsName = strings.TrimSuffix(strings.TrimSpace(parsed.Self.DNSName), ".")
		hostName = parsed.Self.HostName
	}
	if dnsName == "" && len(parsed.CertDomains) > 0 {
		dnsName = strings.TrimSuffix(strings.TrimSpace(parsed.CertDomains[0]), ".")
	}

	m.mu.Lock()
	enableURL := m.pendingEnableURL
	m.mu.Unlock()

	st := TailscaleStatus{
		Installed:      true,
		BinaryPath:     bin,
		BackendState:   parsed.BackendState,
		LoggedIn:       parsed.BackendState == "Running",
		HostName:       hostName,
		DNSName:        dnsName,
		AuthURL:        parsed.AuthURL,
		NeedsEnableURL: enableURL,
		FunnelPort:     normalizeFunnelPort(cfg.TailscaleFunnelPort),
	}

	if !st.LoggedIn {
		switch parsed.BackendState {
		case "NeedsLogin":
			st.StatusMessage = "Tailscale 尚未登录账号，请点击「登录 Tailscale」完成授权。"
		case "Stopped":
			st.StatusMessage = "Tailscale 当前处于已停止 (Stopped) 状态，请先启动或点击连接。"
		default:
			st.StatusMessage = fmt.Sprintf("Tailscale 当前状态: %s", parsed.BackendState)
		}
		m.mu.Lock()
		m.cachedPublicBase = ""
		m.mu.Unlock()
		return st
	}

	if dnsName == "" {
		st.StatusMessage = "Tailscale 已运行，但未分配 MagicDNS 域名（请在 Tailscale 网页后台 DNS 页面开启 MagicDNS 与 HTTPS Certificates）。"
		return st
	}

	// Query live Funnel status
	fctx, fcancel := context.WithTimeout(ctx, 5*time.Second)
	defer fcancel()
	fcmd := exec.CommandContext(fctx, bin, "funnel", "status", "--json")
	configureHiddenProcess(fcmd)
	fraw, ferr := fcmd.Output()
	if ferr == nil && len(bytes.TrimSpace(fraw)) > 0 {
		var fparsed struct {
			Web map[string]struct {
				Handlers map[string]struct {
					Proxy string `json:"Proxy"`
				} `json:"Handlers"`
			} `json:"Web"`
			AllowFunnel map[string]bool `json:"AllowFunnel"`
		}
		if json.Unmarshal(fraw, &fparsed) == nil {
			wantPort := localPortString(cfg.ListenAddr)
			for hostPort, allowed := range fparsed.AllowFunnel {
				if !allowed {
					continue
				}
				webEntry, ok := fparsed.Web[hostPort]
				if !ok {
					continue
				}
				for _, h := range webEntry.Handlers {
					if strings.Contains(h.Proxy, ":"+wantPort) {
						pubPort := 443
						hostOnly := hostPort
						if hPart, pPart, sErr := net.SplitHostPort(hostPort); sErr == nil {
							hostOnly = strings.TrimSuffix(hPart, ".")
							if pNum, pErr := strconv.Atoi(pPart); pErr == nil {
								pubPort = pNum
							}
						}
						base := "https://" + hostOnly
						if pubPort != 443 {
							base = fmt.Sprintf("https://%s:%d", hostOnly, pubPort)
						}
						st.FunnelActive = true
						st.FunnelPort = pubPort
						st.ProxyTarget = h.Proxy
						st.PublicBaseURL = base
						st.MCPURL = base + "/mcp"
						st.NeedsEnableURL = ""
						break
					}
				}
				if st.FunnelActive {
					break
				}
			}
		}
	}

	m.mu.Lock()
	if st.FunnelActive {
		m.pendingEnableURL = ""
		m.cachedPublicBase = st.PublicBaseURL
		st.StatusMessage = fmt.Sprintf("Tailscale Funnel 公网 HTTPS 隧道运行中（%s -> %s）", st.PublicBaseURL, st.ProxyTarget)
	} else {
		m.cachedPublicBase = ""
		if st.NeedsEnableURL != "" {
			st.StatusMessage = "首次使用需要在 Tailscale 后台开启 Funnel 权限：请点击下方黄色授权按钮完成开启，随后再点一次「一键开启 Funnel」。"
		} else {
			st.StatusMessage = fmt.Sprintf("Tailscale 已就绪（节点域名: %s），点击「一键开启 Tailscale Funnel」即可自动暴露 HTTPS /mcp 地址。", dnsName)
		}
	}
	m.mu.Unlock()

	return st
}

// EnableFunnel starts `tailscale funnel --bg --https=<port> http://127.0.0.1:<localPort>`.
// If the user's tailnet has not enabled Funnel ACLs/HTTPS yet, it captures the exact login.tailscale.com/f/funnel URL immediately without hanging.
func (m *TailscaleManager) EnableFunnel(ctx context.Context) (TailscaleStatus, error) {
	current := m.GetStatus(ctx)
	if !current.Installed {
		return current, fmt.Errorf("未检测到 Tailscale，请先安装 Tailscale Windows 客户端")
	}
	if !current.LoggedIn {
		return current, fmt.Errorf("Tailscale 尚未登录或未运行（当前状态: %s）", current.BackendState)
	}

	cfg := m.cfgMgr.Get()
	funnelPort := normalizeFunnelPort(cfg.TailscaleFunnelPort)
	localPort := localPortString(cfg.ListenAddr)
	targetURL := "http://127.0.0.1:" + localPort

	// Avoid redundant restarts if Funnel is already forwarding the desired port
	if current.FunnelActive && current.FunnelPort == funnelPort {
		m.logger.Info("Tailscale Funnel 已处于开启状态: %s -> %s", current.PublicBaseURL, targetURL)
		return current, nil
	}

	runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	args := []string{
		"funnel",
		"--bg",
		fmt.Sprintf("--https=%d", funnelPort),
		targetURL,
	}
	m.logger.Info("正在启动 Tailscale Funnel: %s %s", current.BinaryPath, strings.Join(args, " "))

	cmd := exec.CommandContext(runCtx, current.BinaryPath, args...)
	configureHiddenProcess(cmd)

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return current, fmt.Errorf("执行 tailscale funnel 失败: %w", err)
	}

	var outputLines []string
	var detectedURL string
	doneScan := make(chan struct{})

	go func() {
		defer close(doneScan)
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			outputLines = append(outputLines, line)
			if u := tailscaleURLRe.FindString(line); u != "" {
				detectedURL = u
				// Tailscale CLI waits interactively until user visits the URL; cancel immediately and surface URL in GUI!
				cancel()
				return
			}
		}
	}()

	waitErr := cmd.Wait()
	_ = pw.Close()
	<-doneScan
	_ = pr.Close()

	if detectedURL != "" {
		m.mu.Lock()
		m.pendingEnableURL = detectedURL
		m.mu.Unlock()
		m.logger.Warn("Tailscale 提示需首次开启 Funnel 权限，已提取授权链接: %s", detectedURL)
		updated := m.GetStatus(context.Background())
		updated.NeedsEnableURL = detectedURL
		return updated, nil
	}

	updated := m.GetStatus(context.Background())
	if updated.FunnelActive {
		m.logger.Info("Tailscale Funnel 启动成功！固定公网 MCP 地址: %s", updated.MCPURL)
		return updated, nil
	}

	joined := strings.Join(outputLines, " | ")
	if waitErr != nil {
		return updated, fmt.Errorf("开启 Funnel 未成功: %v (%s)", waitErr, truncateStr(joined, 300))
	}
	return updated, fmt.Errorf("Funnel 未激活，CLI 输出: %s", truncateStr(joined, 300))
}

// DisableFunnel turns off Tailscale Funnel on the configured HTTPS port.
func (m *TailscaleManager) DisableFunnel(ctx context.Context) (TailscaleStatus, error) {
	bin := m.FindBinary()
	if bin == "" {
		return m.GetStatus(ctx), fmt.Errorf("未检测到 Tailscale")
	}
	cfg := m.cfgMgr.Get()
	funnelPort := normalizeFunnelPort(cfg.TailscaleFunnelPort)

	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	args := []string{"funnel", fmt.Sprintf("--https=%d", funnelPort), "off"}
	cmd := exec.CommandContext(cctx, bin, args...)
	configureHiddenProcess(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		m.logger.Warn("关闭 Tailscale Funnel 返回提示: %v (%s)", err, strings.TrimSpace(string(out)))
	} else {
		m.logger.Info("已关闭 Tailscale Funnel (port %d)", funnelPort)
	}

	m.mu.Lock()
	m.cachedPublicBase = ""
	m.mu.Unlock()

	return m.GetStatus(context.Background()), nil
}

// StartLogin triggers `tailscale up` briefly to obtain or open the Tailscale login URL when logged out.
func (m *TailscaleManager) StartLogin(ctx context.Context) (string, error) {
	st := m.GetStatus(ctx)
	if !st.Installed {
		return "", fmt.Errorf("未检测到 Tailscale 客户端")
	}
	if st.AuthURL != "" {
		openExternalBrowser(st.AuthURL)
		return st.AuthURL, nil
	}

	cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	cmd := exec.CommandContext(cctx, st.BinaryPath, "up")
	configureHiddenProcess(cmd)
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return "", err
	}

	var authURL string
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			line := sc.Text()
			if u := tailscaleURLRe.FindString(line); u != "" {
				authURL = u
				cancel()
				return
			}
		}
	}()

	_ = cmd.Wait()
	_ = pw.Close()
	<-done
	_ = pr.Close()

	if authURL == "" {
		refreshed := m.GetStatus(context.Background())
		authURL = refreshed.AuthURL
	}
	if authURL != "" {
		openExternalBrowser(authURL)
	}
	return authURL, nil
}
