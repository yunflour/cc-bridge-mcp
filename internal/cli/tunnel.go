package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
)

// TunnelProviders lists all supported tunnel modes matching upstream local-mcp.
var TunnelProviders = []string{
	"auto", "local", "tunnl_gg", "localhost_run",
	"cloudflare_quick", "cloudflare_auth", "frp_custom", "tailscale_funnel",
}

// TunnelConfig holds configuration for launching an external tunnel.
type TunnelConfig struct {
	Mode       string
	LocalPort  int
	WorkDir    string
	CFToken    string
	CFHostname string
	FRPServer  string
	FRPPort    int
	FRPToken   string
	FRPDomain  string
	TSAuthKey  string
	TSHostname string
}

// TunnelHandle manages a running tunnel child process.
type TunnelHandle struct {
	Mode      string
	PublicURL string
	cmd       *exec.Cmd
	cancel    context.CancelFunc
}

// Stop terminates the tunnel process.
func (h *TunnelHandle) Stop() {
	if h == nil {
		return
	}
	if h.cancel != nil {
		h.cancel()
	}
	if h.cmd != nil && h.cmd.Process != nil {
		_ = h.cmd.Process.Kill()
	}
}

// StartTunnel starts the requested tunnel provider and waits up to 20s for a public URL.
func StartTunnel(parent context.Context, cfg TunnelConfig) (*TunnelHandle, error) {
	mode := strings.ToLower(strings.TrimSpace(cfg.Mode))
	if mode == "" || mode == "local" {
		return &TunnelHandle{Mode: "local"}, nil
	}
	if mode == "auto" {
		if _, err := exec.LookPath("cloudflared"); err == nil {
			mode = "cloudflare_quick"
		} else if _, err := exec.LookPath("ssh"); err == nil {
			mode = "localhost_run"
		} else {
			return &TunnelHandle{Mode: "local"}, nil
		}
	}

	ctx, cancel := context.WithCancel(parent)
	var cmd *exec.Cmd
	var fixedURL string

	switch mode {
	case "cloudflare_quick":
		bin, err := exec.LookPath("cloudflared")
		if err != nil {
			cancel()
			return nil, fmt.Errorf("cloudflared not found in PATH")
		}
		cmd = exec.CommandContext(ctx, bin, "tunnel", "--url", fmt.Sprintf("http://127.0.0.1:%d", cfg.LocalPort), "--no-autoupdate")

	case "cloudflare_auth":
		bin := core.ResolveTunnelBinary(filepath.Join(cfg.WorkDir, ".mcp-artifacts"), "cloudflared")
		if bin == "" {
			cancel()
			return nil, fmt.Errorf("cloudflared not found in PATH")
		}
		token := core.NormalizeCloudflareToken(cfg.CFToken)
		host := core.NormalizeCloudflareHostname(cfg.CFHostname)
		if token == "" || host == "" {
			cancel()
			return nil, fmt.Errorf("cloudflare_auth requires --cf-token and --cf-hostname")
		}
		cmd = exec.CommandContext(ctx, bin, "tunnel", "--no-autoupdate", "--protocol", "http2", "run")
		cmd.Env = append(core.CleanTunnelEnv(), "TUNNEL_TOKEN="+token)
		fixedURL = "https://" + host

	case "frp_custom":
		bin, err := exec.LookPath("frpc")
		if err != nil {
			cancel()
			return nil, fmt.Errorf("frpc not found in PATH")
		}
		if cfg.FRPServer == "" || cfg.FRPDomain == "" {
			cancel()
			return nil, fmt.Errorf("frp_custom requires --frp-server and --frp-domain")
		}
		ini, domain := core.BuildFRPCConfig(cfg.FRPServer, cfg.FRPPort, cfg.FRPToken, cfg.FRPDomain, cfg.LocalPort)
		iniPath := filepath.Join(cfg.WorkDir, ".mcp-artifacts", "frpc.toml")
		_ = os.MkdirAll(filepath.Dir(iniPath), 0o700)
		if err := os.WriteFile(iniPath, []byte(ini), 0o600); err != nil {
			cancel()
			return nil, err
		}
		cmd = exec.CommandContext(ctx, bin, "-c", iniPath)
		fixedURL = "https://" + domain

	case "tunnl_gg":
		bin, err := exec.LookPath("ssh")
		if err != nil {
			cancel()
			return nil, fmt.Errorf("ssh not found in PATH")
		}
		cmd = exec.CommandContext(ctx, bin, "-o", "StrictHostKeyChecking=no", "-o", "ServerAliveInterval=30", "-R", fmt.Sprintf("80:127.0.0.1:%d", cfg.LocalPort), "proxy.tunnl.gg")

	case "localhost_run":
		bin, err := exec.LookPath("ssh")
		if err != nil {
			cancel()
			return nil, fmt.Errorf("ssh not found in PATH")
		}
		cmd = exec.CommandContext(ctx, bin, "-o", "StrictHostKeyChecking=no", "-o", "ServerAliveInterval=30", "-R", fmt.Sprintf("80:127.0.0.1:%d", cfg.LocalPort), "nokey@localhost.run")

	case "tailscale_funnel":
		bin, err := exec.LookPath("tailscale")
		if err != nil {
			cancel()
			return nil, fmt.Errorf("tailscale not found in PATH")
		}
		cmd = exec.CommandContext(ctx, bin, "funnel", fmt.Sprintf("%d", cfg.LocalPort))

	default:
		cancel()
		return nil, fmt.Errorf("unsupported tunnel mode: %s", mode)
	}

	core.HideWindow(cmd)
	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}

	handle := &TunnelHandle{
		Mode:      mode,
		PublicURL: fixedURL,
		cmd:       cmd,
		cancel:    cancel,
	}

	urlCh := make(chan string, 1)
	scan := func(r io.Reader) {
		if r == nil {
			return
		}
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			line := sc.Text()
			if u := core.ExtractTunnelPublicURL(line, mode); u != "" {
				select {
				case urlCh <- u:
				default:
				}
			}
		}
	}
	go scan(stdout)
	go scan(stderr)

	if fixedURL == "" {
		select {
		case u := <-urlCh:
			handle.PublicURL = u
		case <-time.After(15 * time.Second):
		case <-parent.Done():
			handle.Stop()
			return nil, parent.Err()
		}
	}
	return handle, nil
}
