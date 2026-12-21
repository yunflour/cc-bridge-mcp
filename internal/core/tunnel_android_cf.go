package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type quickTunnelCredentials struct {
	ID         string
	Hostname   string
	AccountTag string
	Secret     string
}

// provisionCloudflareQuickTunnel registers an ephemeral Quick Tunnel directly
// via api.trycloudflare.com using localmcp's own Android-aware DNS & HTTP client,
// bypassing cloudflared's broken /etc/resolv.conf lookup on Android.
func provisionCloudflareQuickTunnel(ctx context.Context) (quickTunnelCredentials, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.trycloudflare.com/tunnel", bytes.NewReader([]byte("{}")))
	if err != nil {
		return quickTunnelCredentials{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "cloudflared/2025.1.0")

	resp, err := tunnelHTTPClient(20 * time.Second).Do(req)
	if err != nil {
		return quickTunnelCredentials{}, fmt.Errorf("request trycloudflare quick tunnel API failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return quickTunnelCredentials{}, fmt.Errorf("read trycloudflare API response failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return quickTunnelCredentials{}, fmt.Errorf("trycloudflare API returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var payload struct {
		Success bool `json:"success"`
		Result  struct {
			ID         string `json:"id"`
			Hostname   string `json:"hostname"`
			AccountTag string `json:"account_tag"`
			Secret     string `json:"secret"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return quickTunnelCredentials{}, fmt.Errorf("parse trycloudflare API JSON failed: %w", err)
	}
	if !payload.Success || payload.Result.ID == "" || payload.Result.Hostname == "" || payload.Result.AccountTag == "" || payload.Result.Secret == "" {
		return quickTunnelCredentials{}, fmt.Errorf("trycloudflare API returned incomplete tunnel credentials")
	}
	return quickTunnelCredentials{
		ID:         strings.TrimSpace(payload.Result.ID),
		Hostname:   strings.TrimSpace(payload.Result.Hostname),
		AccountTag: strings.TrimSpace(payload.Result.AccountTag),
		Secret:     strings.TrimSpace(payload.Result.Secret),
	}, nil
}

// resolveCloudflareEdgeAddrs resolves Cloudflare Tunnel edge IPv4 addresses
// (port 7844) using localmcp's DNS resolver with DoH fallback, so cloudflared
// can connect directly via --edge without performing SRV/A lookups itself.
func resolveCloudflareEdgeAddrs(ctx context.Context) ([]string, error) {
	hosts := []string{"region1.v2.argotunnel.com", "region2.v2.argotunnel.com"}
	seen := make(map[string]struct{}, 8)
	out := make([]string, 0, 4)

	for _, host := range hosts {
		var regionIPs []string
		if addrs, err := net.DefaultResolver.LookupHost(ctx, host); err == nil {
			for _, a := range addrs {
				if isPublicIPv4(a) {
					regionIPs = append(regionIPs, strings.TrimSpace(a))
				}
			}
		}
		if len(regionIPs) == 0 {
			if dohIPs, err := ResolvePublicIPv4ViaDoH(ctx, host); err == nil {
				regionIPs = append(regionIPs, dohIPs...)
			}
		}
		added := 0
		for _, ip := range regionIPs {
			addr := net.JoinHostPort(ip, "7844")
			if _, ok := seen[addr]; ok {
				continue
			}
			seen[addr] = struct{}{}
			out = append(out, addr)
			added++
			if added >= 2 {
				break
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("failed to resolve Cloudflare edge IPv4 addresses for argotunnel.com")
	}
	return out, nil
}

// writeCloudflareQuickFiles persists the credentials JSON and config YAML used
// by `cloudflared tunnel --config <cfg> run <id>` on Android.
func writeCloudflareQuickFiles(artifactDir string, creds quickTunnelCredentials, localPort int) (string, error) {
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		return "", err
	}
	credsPath := filepath.Join(artifactDir, "cf-quick-creds.json")
	cfgPath := filepath.Join(artifactDir, "cf-quick-config.yml")

	credsJSON, err := json.Marshal(map[string]string{
		"AccountTag":   creds.AccountTag,
		"TunnelID":     creds.ID,
		"TunnelSecret": creds.Secret,
	})
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(credsPath, credsJSON, 0o600); err != nil {
		return "", err
	}

	cfgYAML := fmt.Sprintf(
		"tunnel: %s\ncredentials-file: %s\nprotocol: http2\noriginRequest:\n  connectTimeout: 10s\n  tcpKeepAlive: 30s\n  keepAliveTimeout: 90s\n  keepAliveConnections: 100\ningress:\n  - hostname: %s\n    service: http://127.0.0.1:%d\n  - service: http_status:404\n",
		creds.ID,
		credsPath,
		creds.Hostname,
		localPort,
	)
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		return "", err
	}
	return cfgPath, nil
}
