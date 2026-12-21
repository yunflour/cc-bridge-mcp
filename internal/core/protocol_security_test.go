package core

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type stubMCPHandler struct{}

func (stubMCPHandler) ServerInfo() (string, string) { return "test-mcp", "0.0.1" }
func (stubMCPHandler) GetInstructions() string      { return "test" }
func (stubMCPHandler) DescriptorsFor(AuthContext) []map[string]any {
	return []map[string]any{{"name": "ping_tool", "description": "ping"}}
}
func (stubMCPHandler) CallTool(name string, args map[string]any, authCtx AuthContext) ToolResult {
	return TextResult("ok:" + name)
}

func TestMCP20260728ProtocolFields(t *testing.T) {
	dir := t.TempDir()
	cfg := NewRuntimeConfigWithOverrides(dir, map[string]string{
		"LOCALMCP_RUNTIME_DIR": dir,
		"LOCAL_CONTROL_ROOTS":  dir,
	})
	auth := NewAuthService(cfg)
	ctx := AuthContext{Kind: "secret-key"}

	post := func(body string, protoHeader string) map[string]any {
		req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewBufferString(body))
		if protoHeader != "" {
			req.Header.Set("MCP-Protocol-Version", protoHeader)
		}
		rec := httptest.NewRecorder()
		HandleMCPRPC(rec, req, stubMCPHandler{}, auth, ctx)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return out
	}

	// tools/list always includes ttlMs:0 and cacheScope:"private"
	resLegacy := post(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "2025-03-26")
	resultLegacy := resLegacy["result"].(map[string]any)
	if resultLegacy["ttlMs"] != float64(0) || resultLegacy["cacheScope"] != "private" {
		t.Fatalf("expected ttlMs=0 cacheScope=private, got %#v", resultLegacy)
	}
	if _, hasRT := resultLegacy["resultType"]; hasRT {
		t.Fatalf("legacy protocol should not emit resultType, got %#v", resultLegacy)
	}

	// Modern 2026-07-28 protocol adds resultType:"complete"
	resModern := post(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, "2026-07-28")
	resultModern := resModern["result"].(map[string]any)
	if resultModern["resultType"] != "complete" {
		t.Fatalf("expected resultType=complete on 2026-07-28 tools/list, got %#v", resultModern)
	}

	resCall := post(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"ping_tool"}}`, "2026-07-28")
	resultCall := resCall["result"].(map[string]any)
	if resultCall["resultType"] != "complete" {
		t.Fatalf("expected resultType=complete on 2026-07-28 tools/call, got %#v", resultCall)
	}

	resInit := post(`{"jsonrpc":"2.0","id":4,"method":"initialize","params":{"protocolVersion":"2026-07-28"}}`, "")
	resultInit := resInit["result"].(map[string]any)
	if resultInit["resultType"] != "complete" {
		t.Fatalf("expected resultType=complete on 2026-07-28 initialize, got %#v", resultInit)
	}
}

func TestStripWindowsVerbatimPrefix(t *testing.T) {
	cases := [][2]string{
		{`\\?\C:\Users\alice\repo`, `C:\Users\alice\repo`},
		{`\\?\UNC\server\share\dir`, `\\server\share\dir`},
		{`//?/D:/work/app`, `D:/work/app`},
		{`//?/UNC/nas/data`, `//nas/data`},
		{`E:\work\local-mcp-go`, `E:\work\local-mcp-go`},
	}
	for _, tc := range cases {
		if got := StripWindowsVerbatimPrefix(tc[0]); got != tc[1] {
			t.Errorf("StripWindowsVerbatimPrefix(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}
}

func TestSensitivePathGuard(t *testing.T) {
	dir := t.TempDir()
	sshDir := filepath.Join(dir, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(sshDir, "id_ed25519")
	if err := os.WriteFile(keyFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	normalFile := filepath.Join(dir, "README.md")
	if err := os.WriteFile(normalFile, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Read-only mode: always enforced even if SENSITIVE_PATH_GUARD=0
	roCfg := NewRuntimeConfigWithOverrides(dir, map[string]string{
		"LOCALMCP_RUNTIME_DIR": dir,
		"LOCAL_CONTROL_ROOTS":  dir,
		"ALLOW_WRITES":         "0",
		"ALLOW_SHELL":          "0",
		"SENSITIVE_PATH_GUARD": "0",
	})
	if _, err := roCfg.ResolveAllowedPath(keyFile, true, "read"); err == nil {
		t.Fatalf("expected sensitive path blocked in read-only mode")
	}
	if _, err := roCfg.ResolveAllowedPath(normalFile, true, "read"); err != nil {
		t.Fatalf("normal file should be allowed: %v", err)
	}

	// Full-control mode: enabled by default, can be opted out via SENSITIVE_PATH_GUARD=0
	fcDefault := NewRuntimeConfigWithOverrides(dir, map[string]string{
		"LOCALMCP_RUNTIME_DIR": dir,
		"LOCAL_CONTROL_ROOTS":  dir,
		"ALLOW_WRITES":         "1",
		"ALLOW_SHELL":          "1",
	})
	if _, err := fcDefault.ResolveAllowedPath(keyFile, true, "read"); err == nil {
		t.Fatalf("expected sensitive path blocked by default in full-control mode")
	}

	fcOptOut := NewRuntimeConfigWithOverrides(dir, map[string]string{
		"LOCALMCP_RUNTIME_DIR": dir,
		"LOCAL_CONTROL_ROOTS":  dir,
		"ALLOW_WRITES":         "1",
		"ALLOW_SHELL":          "1",
		"SENSITIVE_PATH_GUARD": "0",
	})
	if _, err := fcOptOut.ResolveAllowedPath(keyFile, true, "read"); err != nil {
		t.Fatalf("expected sensitive path allowed when SENSITIVE_PATH_GUARD=0 in full-control mode: %v", err)
	}
}

func TestCFCancelStormTracker(t *testing.T) {
	tr := newCFCancelStormTracker()
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	cancelLine := "2026-12-19T10:00:00Z ERR Failed to proxy HTTP: context canceled"

	if isCloudflaredErrorLine(cancelLine) || isCloudflaredOriginErrorLine(cancelLine) {
		t.Fatalf("isolated context canceled line should be downgraded from error/origin-error")
	}

	// 6 events within window should not trigger
	for i := 0; i < 6; i++ {
		if tr.ObserveLine(cancelLine, base.Add(time.Duration(i)*time.Second)) {
			t.Fatalf("unexpected rebuild trigger at event %d", i+1)
		}
	}
	// 7th event triggers rebuild #1
	if !tr.ObserveLine(cancelLine, base.Add(6*time.Second)) {
		t.Fatalf("expected rebuild trigger at 7th cancel event")
	}
	// Immediately firing 7 more within 120s cooldown must be blocked
	for i := 0; i < 8; i++ {
		if tr.ObserveLine(cancelLine, base.Add(30*time.Second+time.Duration(i)*time.Second)) {
			t.Fatalf("expected cooldown to block rebuild")
		}
	}
	// ResetStorm clears accumulated cancels
	tr.ResetStorm()
	if tr.ObserveLine(cancelLine, base.Add(130*time.Second)) {
		t.Fatalf("single event after reset should not trigger")
	}
}
