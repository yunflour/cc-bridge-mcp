package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPublicOriginRejectsSpoofedHostAndForwardedHeaders(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOCAL_MCP_DATA_DIR", dir)
	t.Setenv("SECRET_KEY", "test-secret-origin")
	t.Setenv("PORT", "8787")
	t.Setenv("PUBLIC_MCP_URL", "")

	cfg := NewRuntimeConfig(dir)
	auth := NewAuthService(cfg)

	// 1. Direct trusted loopback host + matching port is accepted.
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/.well-known/oauth-authorization-server", nil)
	req.Host = "127.0.0.1:8787"
	if got := auth.PublicOrigin(req); got != "http://127.0.0.1:8787" {
		t.Fatalf("expected http://127.0.0.1:8787, got %q", got)
	}

	reqLocalhost := httptest.NewRequest(http.MethodGet, "http://localhost:8787/.well-known/oauth-authorization-server", nil)
	reqLocalhost.Host = "localhost:8787"
	if got := auth.PublicOrigin(reqLocalhost); got != "http://localhost:8787" {
		t.Fatalf("expected http://localhost:8787, got %q", got)
	}

	// 2. Direct request with spoofed Host or mismatched port falls back to 127.0.0.1:8787.
	reqSpoofHost := httptest.NewRequest(http.MethodGet, "http://evil.example.com:8787/", nil)
	reqSpoofHost.Host = "evil.example.com:8787"
	if got := auth.PublicOrigin(reqSpoofHost); got != "http://127.0.0.1:8787" {
		t.Fatalf("spoofed Host should fallback to loopback, got %q", got)
	}

	reqWrongPort := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:9999/", nil)
	reqWrongPort.Host = "127.0.0.1:9999"
	if got := auth.PublicOrigin(reqWrongPort); got != "http://127.0.0.1:8787" {
		t.Fatalf("mismatched port should fallback to loopback, got %q", got)
	}

	// 3. Forwarded headers without configured PUBLIC_MCP_URL must not spoof scheme or host.
	reqFwd := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/", nil)
	reqFwd.Host = "evil.example.com"
	reqFwd.Header.Set("X-Forwarded-Proto", "https")
	reqFwd.Header.Set("X-Forwarded-Host", "evil.example.com")
	if got := auth.PublicOrigin(reqFwd); got != "http://127.0.0.1:8787" {
		t.Fatalf("forwarded headers without PublicMcpURL should fallback to http://127.0.0.1:8787, got %q", got)
	}

	// 4. Configured PUBLIC_MCP_URL always takes precedence over spoofed headers.
	t.Setenv("PUBLIC_MCP_URL", "https://mcp.example.com/a")
	cfg2 := NewRuntimeConfig(t.TempDir())
	auth2 := NewAuthService(cfg2)
	if got := auth2.PublicOrigin(reqFwd); got != "https://mcp.example.com" {
		t.Fatalf("configured PublicMcpURL origin expected https://mcp.example.com, got %q", got)
	}
}

func TestOAuthRegisterRateLimitCapAndPendingExpiry(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOCAL_MCP_DATA_DIR", dir)
	t.Setenv("SECRET_KEY", "test-secret-reg")

	cfg := NewRuntimeConfig(dir)
	auth := NewAuthService(cfg)

	registerOnce := func(name string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"client_name":   name,
			"redirect_uris": []string{"https://client.example.com/cb"},
		})
		req := httptest.NewRequest(http.MethodPost, "/oauth/register", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		auth.HandleRegister(rec, req)
		return rec
	}

	// 1. First 20 registrations succeed; 21st hits 429 with Retry-After.
	var firstCID string
	for i := 0; i < maxOAuthRegistrationsPerWindow; i++ {
		rec := registerOnce(fmt.Sprintf("client-%d", i))
		if rec.Code != http.StatusCreated {
			t.Fatalf("registration #%d expected 201, got %d (%s)", i+1, rec.Code, rec.Body.String())
		}
		if i == 0 {
			var resp map[string]any
			_ = json.Unmarshal(rec.Body.Bytes(), &resp)
			firstCID, _ = resp["client_id"].(string)
		}
	}
	rec429 := registerOnce("client-overflow")
	if rec429.Code != http.StatusTooManyRequests {
		t.Fatalf("21st registration expected 429, got %d", rec429.Code)
	}
	if rec429.Header().Get("Retry-After") == "" {
		t.Fatalf("expected Retry-After header on 429 response")
	}

	// 2. Pending expiry prunes unauthorized clients while preserving authorized ones.
	auth.mu.Lock()
	// Mark firstCID as authorized (zero PendingExpiresAt), expire all others.
	past := time.Now().UTC().Add(-time.Minute)
	for id, c := range auth.clients {
		if id == firstCID {
			c.PendingExpiresAt = time.Time{}
		} else {
			c.PendingExpiresAt = past
		}
		auth.clients[id] = c
	}
	auth.pruneExpiredPendingClientsLocked(time.Now().UTC())
	remaining := len(auth.clients)
	_, firstStillPresent := auth.clients[firstCID]
	auth.mu.Unlock()

	if remaining != 1 || !firstStillPresent {
		t.Fatalf("expected only authorized client %q to remain after prune, got remaining=%d present=%v", firstCID, remaining, firstStillPresent)
	}

	// 3. Capacity cap returns 503 when maxOAuthClients authorized clients are present.
	auth.mu.Lock()
	auth.regTimestamps = nil
	for i := len(auth.clients); i < maxOAuthClients; i++ {
		id := fmt.Sprintf("lmcp_cli_cap_%d", i)
		auth.clients[id] = oauthClient{
			ClientID:     id,
			RedirectURIs: []string{"https://client.example.com/cb"},
			CreatedAt:    time.Now().UTC(),
		}
	}
	auth.mu.Unlock()

	rec503 := registerOnce("client-at-cap")
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("registration at capacity expected 503, got %d (%s)", rec503.Code, rec503.Body.String())
	}
}
