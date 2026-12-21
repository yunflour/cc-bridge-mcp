package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBuildFRPCConfigUniqueProxyNameAndDomainNormalization(t *testing.T) {
	tomlA, domainA := BuildFRPCConfig("iyuca.cn", 18765, "tok", "mcp.iyuca.cn", 8787)
	tomlB, domainB := BuildFRPCConfig("iyuca.cn", 0, "tok", " https://ZJX.iyuca.cn/mcp ", 8787)

	if domainA != "mcp.iyuca.cn" {
		t.Fatalf("domainA = %q, want mcp.iyuca.cn", domainA)
	}
	if domainB != "zjx.iyuca.cn" {
		t.Fatalf("domainB = %q, want zjx.iyuca.cn", domainB)
	}
	if !strings.Contains(tomlA, `name = "localmcp-mcp-iyuca-cn-8787"`) {
		t.Fatalf("tomlA missing domain-scoped proxy name:\n%s", tomlA)
	}
	if !strings.Contains(tomlB, `name = "localmcp-zjx-iyuca-cn-8787"`) {
		t.Fatalf("tomlB missing domain-scoped proxy name:\n%s", tomlB)
	}
	if !strings.Contains(tomlB, `serverPort = 7000`) {
		t.Fatalf("tomlB should default serverPort to 7000:\n%s", tomlB)
	}
	if !strings.Contains(tomlB, `customDomains = ["zjx.iyuca.cn"]`) {
		t.Fatalf("tomlB customDomains not normalized:\n%s", tomlB)
	}
	if strings.Contains(tomlA, `locations =`) || strings.Contains(tomlB, `locations =`) {
		t.Fatalf("root-mounted FRP configs should not emit locations:\nA:\n%s\nB:\n%s", tomlA, tomlB)
	}
}

func TestBuildFRPCConfigWithSharedDomainPathPrefix(t *testing.T) {
	tomlA, targetA := BuildFRPCConfig("frp.example.com", 7000, "tok", "mcp.domain.com/a", 8787)
	tomlB, targetB := BuildFRPCConfig("frp.example.com", 7000, "tok", "https://MCP.Domain.com/b/mcp/", 8787)
	tomlC, targetC := BuildFRPCConfig("frp.example.com", 7000, "tok", "mcp.domain.com/team/pc1/", 8787)

	if targetA != "mcp.domain.com/a" {
		t.Fatalf("targetA = %q, want mcp.domain.com/a", targetA)
	}
	if targetB != "mcp.domain.com/b" {
		t.Fatalf("targetB = %q, want mcp.domain.com/b", targetB)
	}
	if targetC != "mcp.domain.com/team/pc1" {
		t.Fatalf("targetC = %q, want mcp.domain.com/team/pc1", targetC)
	}
	if !strings.Contains(tomlA, `name = "localmcp-mcp-domain-com-a-8787"`) {
		t.Fatalf("tomlA proxy name should include path prefix:\n%s", tomlA)
	}
	if !strings.Contains(tomlB, `name = "localmcp-mcp-domain-com-b-8787"`) {
		t.Fatalf("tomlB proxy name should include path prefix:\n%s", tomlB)
	}
	if !strings.Contains(tomlA, `customDomains = ["mcp.domain.com"]`) {
		t.Fatalf("tomlA customDomains should be bare host:\n%s", tomlA)
	}
	wantLocsA := `locations = ["/a", "/.well-known/oauth-protected-resource/a", "/.well-known/oauth-authorization-server/a", "/.well-known/openid-configuration/a"]`
	if !strings.Contains(tomlA, wantLocsA) {
		t.Fatalf("tomlA missing expected locations %s:\n%s", wantLocsA, tomlA)
	}
	wantLocsC := `locations = ["/team/pc1", "/.well-known/oauth-protected-resource/team/pc1", "/.well-known/oauth-authorization-server/team/pc1", "/.well-known/openid-configuration/team/pc1"]`
	if !strings.Contains(tomlC, wantLocsC) {
		t.Fatalf("tomlC missing expected locations %s:\n%s", wantLocsC, tomlC)
	}
}

func TestRedactProxyURL(t *testing.T) {
	got := RedactProxyURL("dial via http://alice:s3cr3t@127.0.0.1:7890 and socks5://bob:pw@proxy.local:1080")
	want := "dial via http://***@127.0.0.1:7890 and socks5://***@proxy.local:1080"
	if got != want {
		t.Fatalf("RedactProxyURL = %q, want %q", got, want)
	}
	plain := "http://127.0.0.1:7890"
	if RedactProxyURL(plain) != plain {
		t.Fatalf("expected plain URL unchanged")
	}
}

func TestParseCloudflaredTunnelList(t *testing.T) {
	// Fresh account returns null
	list, err := ParseCloudflaredTunnelList("null\n")
	if err != nil || len(list) != 0 {
		t.Fatalf("expected empty list for null, got len=%d err=%v", len(list), err)
	}
	// Log lines followed by null
	list, err = ParseCloudflaredTunnelList("2026-12-16T00:00:00Z INF Using proxy\nnull\n")
	if err != nil || len(list) != 0 {
		t.Fatalf("expected empty list for prefixed null, got len=%d err=%v", len(list), err)
	}
	// Normal array
	list, err = ParseCloudflaredTunnelList(`[{"id":"t1","name":"demo"}]`)
	if err != nil || len(list) != 1 || list[0].ID != "t1" {
		t.Fatalf("expected 1 entry, got %+v err=%v", list, err)
	}
	// Empty or garbage must fail
	if _, err := ParseCloudflaredTunnelList("   "); err == nil {
		t.Fatalf("expected error on empty stdout")
	}
	if _, err := ParseCloudflaredTunnelList("not-json"); err == nil {
		t.Fatalf("expected error on invalid stdout")
	}
}

func TestIsFakeIPAddressAndPublicIPv4(t *testing.T) {
	for _, fake := range []string{"198.18.0.1", "198.18.255.254", "198.19.12.34"} {
		if !IsFakeIPAddress(fake) {
			t.Fatalf("expected %s to be detected as FakeIP", fake)
		}
		if isPublicIPv4(fake) {
			t.Fatalf("FakeIP %s must not be treated as public IPv4", fake)
		}
	}
	for _, real := range []string{"1.1.1.1", "104.16.132.229", "198.20.0.1", "198.17.255.255"} {
		if IsFakeIPAddress(real) {
			t.Fatalf("expected %s not to be FakeIP", real)
		}
		if !isPublicIPv4(real) {
			t.Fatalf("expected %s to be public IPv4", real)
		}
	}
	for _, nonPub := range []string{"127.0.0.1", "10.0.0.1", "192.168.1.1", "100.64.0.1", "::1"} {
		if isPublicIPv4(nonPub) {
			t.Fatalf("expected %s not to be public IPv4", nonPub)
		}
	}
}

func TestTsfunnelCertReadyAndRetryDelay(t *testing.T) {
	if !isTsfunnelCertReadyEvent(`{"event":"cert_ready","fqdn":"demo.tail123.ts.net"}`) {
		t.Fatalf("expected cert_ready event to match")
	}
	if isTsfunnelCertReadyEvent(`{"event":"ready","url":"https://demo.tail123.ts.net"}`) {
		t.Fatalf("non cert_ready event should not match")
	}
	if d := tunnelRetryDelay(0); d != 5*time.Second {
		t.Fatalf("attempt 0 delay = %v, want 5s", d)
	}
	if d := tunnelRetryDelay(5); d != 60*time.Second {
		t.Fatalf("attempt 5 delay = %v, want 60s", d)
	}
	if d := tunnelRetryDelay(6); d < 3*time.Minute || d >= 3*time.Minute+16*time.Second {
		t.Fatalf("fallback delay = %v, want [3m, 3m16s)", d)
	}

	// Verify Stop cancels scheduled recovery timer cleanly
	cfg := NewRuntimeConfig(t.TempDir())
	tm := NewTunnelManager(cfg)
	tm.mu.Lock()
	tm.mode = "cloudflare_quick"
	tm.status = "error"
	tm.scheduleRecoveryLocked()
	if !tm.autoRecoverable || tm.retryTimer == nil {
		tm.mu.Unlock()
		t.Fatalf("expected autoRecoverable=true and non-nil retryTimer")
	}
	tm.mu.Unlock()

	tm.Stop()
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if tm.autoRecoverable || tm.retryTimer != nil {
		t.Fatalf("expected Stop() to clear recovery state and timer")
	}
}

func TestCloudflaredLineTrackerRequiresEdgeRegistration(t *testing.T) {
	tr := newCloudflaredLineTracker("")

	// Hostname banner alone must NOT mark the tunnel ready (prevents HTTP 530 false-connected state).
	if u, ok := tr.Feed("2026-12-17T16:52:34Z INF |  https://example-quick.trycloudflare.com  |"); ok || u != "" {
		t.Fatalf("expected not ready before Registered tunnel connection, got (%q, %v)", u, ok)
	}

	// Edge TLS failure is captured for user-facing error reporting and stays unready.
	errLine := `2026-12-17T16:52:34Z ERR Unable to establish connection with Cloudflare edge error="TLS handshake with edge error: EOF" connIndex=0 ip=198.18.1.101`
	if u, ok := tr.Feed(errLine); ok || u != "" {
		t.Fatalf("expected not ready after edge error, got (%q, %v)", u, ok)
	}
	if !strings.Contains(tr.LastError(), "TLS handshake with edge error: EOF") {
		t.Fatalf("LastError() = %q, want TLS handshake error", tr.LastError())
	}

	// Once edge connection actually registers, tracker emits the exact base URL.
	if u, ok := tr.Feed("2026-12-17T16:52:40Z INF Registered tunnel connection connIndex=0 location=hkg01"); !ok || u != "https://example-quick.trycloudflare.com" {
		t.Fatalf("expected ready URL after registration, got (%q, %v)", u, ok)
	}

	// Reversed order: registration before URL banner also works.
	trRev := newCloudflaredLineTracker("")
	if u, ok := trRev.Feed("INF Registered tunnel connection connIndex=0"); ok || u != "" {
		t.Fatalf("expected not ready before URL known, got (%q, %v)", u, ok)
	}
	if u, ok := trRev.Feed("INF |  https://reversed-order.trycloudflare.com/  |"); !ok || u != "https://reversed-order.trycloudflare.com" {
		t.Fatalf("expected ready URL in reversed order, got (%q, %v)", u, ok)
	}

	// Named tunnel (known URL) waits for Registered tunnel connection.
	trNamed := newCloudflaredLineTracker("https://mcp.example.com/")
	if u, ok := trNamed.Feed("INF Starting tunnel tunnelID=abc"); ok || u != "" {
		t.Fatalf("named tunnel should wait for edge registration, got (%q, %v)", u, ok)
	}
	if u, ok := trNamed.Feed("INF Registered tunnel connection connIndex=0"); !ok || u != "https://mcp.example.com" {
		t.Fatalf("named tunnel ready = (%q, %v), want (https://mcp.example.com, true)", u, ok)
	}
}

func TestAutoTunnelProvidersIncludesSSHFallbacks(t *testing.T) {
	providers := autoTunnelProviders(t.TempDir())
	if len(providers) < 3 {
		t.Fatalf("expected at least 3 auto fallback providers, got %v", providers)
	}
	seen := make(map[string]bool, len(providers))
	for _, p := range providers {
		seen[p] = true
	}
	for _, want := range []string{"cloudflare_quick", "tunnl_gg", "localhost_run"} {
		if !seen[want] {
			t.Fatalf("expected %q in autoTunnelProviders=%v", want, providers)
		}
	}
}

func TestWriteCloudflareQuickFiles(t *testing.T) {
	dir := t.TempDir()
	creds := quickTunnelCredentials{
		ID:         "41bff321-17fa-4a09-a073-b169174d2ca2",
		Hostname:   "demo-quick.trycloudflare.com",
		AccountTag: "5ab4e9dfbd435d24068829fda0077963",
		Secret:     "dGVzdC1zZWNyZXQ=",
	}
	cfgPath, err := writeCloudflareQuickFiles(dir, creds, 8787)
	if err != nil {
		t.Fatalf("writeCloudflareQuickFiles error: %v", err)
	}
	credsBytes, err := os.ReadFile(filepath.Join(dir, "cf-quick-creds.json"))
	if err != nil {
		t.Fatalf("read creds json: %v", err)
	}
	var parsed map[string]string
	if err := json.Unmarshal(credsBytes, &parsed); err != nil {
		t.Fatalf("unmarshal creds json: %v", err)
	}
	if parsed["AccountTag"] != creds.AccountTag || parsed["TunnelID"] != creds.ID || parsed["TunnelSecret"] != creds.Secret {
		t.Fatalf("unexpected creds json: %+v", parsed)
	}
	cfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config yml: %v", err)
	}
	cfgText := string(cfgBytes)
	for _, want := range []string{
		"tunnel: " + creds.ID,
		"protocol: http2",
		"hostname: " + creds.Hostname,
		"service: http://127.0.0.1:8787",
		"service: http_status:404",
	} {
		if !strings.Contains(cfgText, want) {
			t.Fatalf("config yml missing %q:\n%s", want, cfgText)
		}
	}
}

func TestNormalizeCloudflareTokenAndHostname(t *testing.T) {
	tok := "eyJhIjoiMTIzNDU2Nzg5MCIsInQiOiJhYmNkZWYiLCJzIjoic2VjcmV0In0="
	tokenCases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{tok, tok},
		{`"` + tok + `"`, tok},
		{"cloudflared.exe service install " + tok, tok},
		{"sudo cloudflared service install " + tok, tok},
		{"cloudflared tunnel run --token " + tok, tok},
		{"cloudflared tunnel run --token=" + tok, tok},
		{"cloudflared tunnel run --token '" + tok + "'", tok},
	}
	for _, tc := range tokenCases {
		if got := NormalizeCloudflareToken(tc.in); got != tc.want {
			t.Fatalf("NormalizeCloudflareToken(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	hostCases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"mcp.example.com", "mcp.example.com"},
		{"  HTTPS://MCP.Example.com/mcp?a=1#frag  ", "mcp.example.com"},
		{"http://Sub.Domain.io./", "sub.domain.io"},
		{"mcp.example.com/", "mcp.example.com"},
	}
	for _, tc := range hostCases {
		if got := NormalizeCloudflareHostname(tc.in); got != tc.want {
			t.Fatalf("NormalizeCloudflareHostname(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCleanTunnelEnvStripsProxyAndDeduplicatesNoProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:7897")
	t.Setenv("https_proxy", "http://127.0.0.1:7897")
	t.Setenv("ALL_PROXY", "socks5://127.0.0.1:7897")
	t.Setenv("NO_PROXY", "example.com")
	t.Setenv("no_proxy", "corp.local")
	t.Setenv("TUNNEL_TOKEN", "leaked-token")

	env := CleanTunnelEnv()
	noProxyCount := 0
	lowerNoProxyCount := 0
	for _, kv := range env {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		k := kv[:idx]
		v := kv[idx+1:]
		switch strings.ToUpper(k) {
		case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "TUNNEL_TOKEN":
			t.Fatalf("expected %s to be stripped from CleanTunnelEnv, found %q", k, kv)
		case "NO_PROXY":
			if v != "127.0.0.1,localhost,::1" {
				t.Fatalf("unexpected %s=%q", k, v)
			}
			if k == "NO_PROXY" {
				noProxyCount++
			} else if k == "no_proxy" {
				lowerNoProxyCount++
			}
		}
	}
	if noProxyCount != 1 || lowerNoProxyCount != 1 {
		t.Fatalf("expected exactly one NO_PROXY and one no_proxy, got upper=%d lower=%d", noProxyCount, lowerNoProxyCount)
	}
}

func TestProbePublicHealth(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantStatus int
		wantOK     bool
	}{
		{"healthy", http.StatusOK, `{"ok":true,"status":"ok"}`, http.StatusOK, true},
		{"missing_route_404", http.StatusNotFound, `404 page not found`, http.StatusNotFound, false},
		{"origin_502", http.StatusBadGateway, `Bad Gateway`, http.StatusBadGateway, false},
		{"wrong_service_200", http.StatusOK, `<html>hello</html>`, http.StatusOK, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/health" {
					t.Errorf("unexpected path %q", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			res, err := ProbePublicHealth(context.Background(), srv.URL)
			if err != nil {
				t.Fatalf("ProbePublicHealth returned err: %v", err)
			}
			if res.StatusCode != tc.wantStatus || res.Healthy != tc.wantOK {
				t.Fatalf("got %+v, want status=%d healthy=%v", res, tc.wantStatus, tc.wantOK)
			}
		})
	}
}

func TestCloudflaredOriginErrorDetectionAndWarningGen(t *testing.T) {
	if !isCloudflaredOriginErrorLine(`2026-12-18T10:00:00Z ERR Unable to reach the origin service. The service may be down or it may not be responding to traffic from cloudflared: dial tcp 127.0.0.1:8787: connectex: connection refused`) {
		t.Fatalf("expected origin reachability error to match")
	}
	if !isCloudflaredOriginErrorLine(`2026-12-18T10:00:00Z ERR Request failed error="no ingress rules"`) {
		t.Fatalf("expected no ingress rules error to match")
	}
	if isCloudflaredOriginErrorLine(`2026-12-18T10:00:00Z INF Registered tunnel connection connIndex=0`) {
		t.Fatalf("info registration line should not match origin error")
	}

	cfg := NewRuntimeConfig(t.TempDir())
	tm := NewTunnelManager(cfg)
	tm.mu.Lock()
	tm.gen = 3
	tm.status = "connected"
	tm.mu.Unlock()

	tm.setWarningForGen(2, "stale warning")
	if got := tm.Snapshot().Warning; got != "" {
		t.Fatalf("stale generation warning should be ignored, got %q", got)
	}
	tm.setWarningForGen(3, "active route warning")
	if got := tm.Snapshot().Warning; got != "active route warning" {
		t.Fatalf("expected active warning, got %q", got)
	}
}

func TestExtractTunnelPublicURLStripsANSIAndRejectsDashboardLinks(t *testing.T) {
	cases := []struct {
		name     string
		line     string
		provider string
		want     string
	}{
		{
			name:     "tunnl_gg_dashboard_banner_with_ansi",
			line:     "\x1b[36mSign up at https://tunnl.gg/dashboard?utm_source=ssh&utm_campaign=signup\x1b[0m",
			provider: "tunnl_gg",
			want:     "",
		},
		{
			name:     "tunnl_gg_real_subdomain_with_ansi",
			line:     "\x1b[32mTunnel ready: https://ab12cd.tunnl.gg\x1b[0m",
			provider: "tunnl_gg",
			want:     "https://ab12cd.tunnl.gg",
		},
		{
			name:     "tunnl_gg_banner_and_real_url_on_same_line",
			line:     "Dashboard: https://tunnl.gg/dashboard?utm_source=ssh | Public: \x1b[1mhttps://my-tunnel.tunnl.gg/\x1b[0m",
			provider: "tunnl_gg",
			want:     "https://my-tunnel.tunnl.gg",
		},
		{
			name:     "tunnl_gg_rejects_proxy_host",
			line:     "Connecting to https://proxy.tunnl.gg",
			provider: "tunnl_gg",
			want:     "",
		},
		{
			name:     "localhost_run_ansi_url",
			line:     "\x1b[32mabc123def.lhr.life tunneled with tls termination, https://abc123def.lhr.life\x1b[0m",
			provider: "localhost_run",
			want:     "https://abc123def.lhr.life",
		},
		{
			name:     "localhost_run_rejects_docs_link",
			line:     "See https://localhost.run/docs/forever-free/ for details",
			provider: "localhost_run",
			want:     "",
		},
		{
			name:     "cloudflare_quick_banner",
			line:     "2026-12-18T00:00:00Z INF |  https://demo-quick.trycloudflare.com  |",
			provider: "cloudflare_quick",
			want:     "https://demo-quick.trycloudflare.com",
		},
		{
			name:     "tailscale_funnel",
			line:     "Available on the internet: https://workstation.tail1234.ts.net/",
			provider: "tailscale_funnel",
			want:     "https://workstation.tail1234.ts.net",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExtractTunnelPublicURL(tc.line, tc.provider); got != tc.want {
				t.Fatalf("ExtractTunnelPublicURL(%q, %q) = %q, want %q", tc.line, tc.provider, got, tc.want)
			}
		})
	}
}