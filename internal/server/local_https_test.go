package server_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/server"
)

func pickFreeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pickFreeLoopbackPort: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestLocalModeDualProtocolHTTPSAndHotToggle(t *testing.T) {
	tmp := t.TempDir()
	port := pickFreeLoopbackPort(t)
	cfg := core.NewRuntimeConfigWithOverrides(tmp, map[string]string{
		"LOCAL_CONTROL_ROOTS": tmp,
		"CONNECTION_MODE":     "local",
		"TUNNEL_MODE":         "local",
		"HOST":                "127.0.0.1",
		"PORT":                strings.TrimSpace(http.StatusText(0)), // replaced below
		"SECRET_KEY":          "local-https-test-secret",
	})
	cfg.UpdateState(func(s *core.ConfigState) {
		s.Port = port
		s.LocalHTTPS = false
	})

	srv := server.New(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	readyCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.StartWithReady(ctx, func(addr string) {
			readyCh <- addr
		})
	}()

	var listenAddr string
	select {
	case listenAddr = <-readyCh:
	case err := <-errCh:
		t.Fatalf("server exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for server ready")
	}

	httpClient := &http.Client{Timeout: 5 * time.Second}

	// 1. Plain HTTP works while LOCAL_HTTPS is disabled.
	resp, err := httpClient.Get("http://" + listenAddr + "/health")
	if err != nil {
		t.Fatalf("HTTP /health failed: %v", err)
	}
	var health map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&health)
	_ = resp.Body.Close()
	if health["ok"] != true || health["localHttps"] != false {
		t.Fatalf("unexpected initial /health: %+v", health)
	}

	// 2. Hot-enable LOCAL_HTTPS via /api/ui/admin/config without restarting server.
	toggleBody := bytes.NewBufferString(`{"localHttps":true}`)
	req, _ := http.NewRequest(http.MethodPost, "http://"+listenAddr+"/api/ui/admin/config", toggleBody)
	req.Header.Set("Content-Type", "application/json")
	resp, err = httpClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/ui/admin/config failed: %v", err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 toggling localHttps, got %d: %s", resp.StatusCode, string(bodyBytes))
	}

	// 3. Download local CA cert via /api/ui/admin/tls/ca.crt and build a strict verifying HTTPS client.
	caResp, err := httpClient.Get("http://" + listenAddr + "/api/ui/admin/tls/ca.crt")
	if err != nil {
		t.Fatalf("GET /api/ui/admin/tls/ca.crt failed: %v", err)
	}
	caPEM, _ := io.ReadAll(caResp.Body)
	_ = caResp.Body.Close()
	if caResp.StatusCode != http.StatusOK || len(caPEM) == 0 {
		t.Fatalf("unexpected CA download response: status=%d len=%d", caResp.StatusCode, len(caPEM))
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		t.Fatalf("downloaded CA PEM is invalid")
	}
	httpsClient := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: roots},
		},
	}

	// 4. Verify HTTPS /health on the EXACT SAME port passes strict CA verification.
	hResp, err := httpsClient.Get("https://" + listenAddr + "/health")
	if err != nil {
		t.Fatalf("HTTPS /health failed: %v", err)
	}
	var httpsHealth map[string]any
	_ = json.NewDecoder(hResp.Body).Decode(&httpsHealth)
	_ = hResp.Body.Close()
	if httpsHealth["ok"] != true || httpsHealth["localHttps"] != true {
		t.Fatalf("unexpected HTTPS /health: %+v", httpsHealth)
	}

	// 5. Verify HTTPS MCP JSON-RPC initialize works in local mode.
	mcpReq, _ := http.NewRequest(http.MethodPost, "https://"+listenAddr+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`))
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpResp, err := httpsClient.Do(mcpReq)
	if err != nil {
		t.Fatalf("HTTPS POST /mcp failed: %v", err)
	}
	mcpBody, _ := io.ReadAll(mcpResp.Body)
	_ = mcpResp.Body.Close()
	if mcpResp.StatusCode != http.StatusOK || !strings.Contains(string(mcpBody), `"protocolVersion"`) {
		t.Fatalf("unexpected HTTPS /mcp response: status=%d body=%s", mcpResp.StatusCode, string(mcpBody))
	}

	// 6. Verify /api/ui/admin/state reports https:// mcpUrl while plain HTTP /health still works.
	stResp, err := httpsClient.Get("https://" + listenAddr + "/api/ui/admin/state")
	if err != nil {
		t.Fatalf("HTTPS /api/ui/admin/state failed: %v", err)
	}
	var adminState map[string]any
	_ = json.NewDecoder(stResp.Body).Decode(&adminState)
	_ = stResp.Body.Close()
	mcpURL, _ := adminState["mcpUrl"].(string)
	if !strings.HasPrefix(mcpURL, "https://127.0.0.1:") {
		t.Fatalf("expected https:// mcpUrl in admin state, got %q", mcpURL)
	}

	plainResp, err := httpClient.Get("http://" + listenAddr + "/health")
	if err != nil {
		t.Fatalf("plain HTTP /health should continue working alongside HTTPS: %v", err)
	}
	_ = plainResp.Body.Close()
	if plainResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on plain HTTP /health, got %d", plainResp.StatusCode)
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("server shutdown returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for server shutdown")
	}
}
