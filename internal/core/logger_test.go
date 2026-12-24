package core

import (
	"bytes"
	"strings"
	"testing"
)

func TestRedactSensitiveLog(t *testing.T) {
	raw := "url=https://demo.trycloudflare.com/mcp?secret-key=supersecret123 --token eyJhIjoiMTIzNDU2Nzg5MCIsInQiOiJhYmNkZWYiLCJzIjoic2VjcmV0In0= proxy=http://user:pass@127.0.0.1:7897 Authorization: Bearer abcdef1234567890"
	got := RedactSensitiveLog(raw)
	for _, leaked := range []string{"supersecret123", "MTIzNDU2Nzg5MC", "user:pass", "abcdef1234567890"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("RedactSensitiveLog leaked %q in %q", leaked, got)
		}
	}
	for _, want := range []string{"secret-key=***", "--token ***", "http://***@127.0.0.1:7897", "Bearer ***"} {
		if !strings.Contains(got, want) {
			t.Fatalf("RedactSensitiveLog missing %q in %q", want, got)
		}
	}
}

func TestRuntimeLoggerDebugToggleAndRingBuffer(t *testing.T) {
	ClearRuntimeLogs()
	defer ClearRuntimeLogs()

	var outBuf, errBuf bytes.Buffer
	runtimeLogMu.Lock()
	origOut, origErr := runtimeLogStdout, runtimeLogStderr
	runtimeLogStdout, runtimeLogStderr = &outBuf, &errBuf
	runtimeLogMu.Unlock()
	defer func() {
		runtimeLogMu.Lock()
		runtimeLogStdout, runtimeLogStderr = origOut, origErr
		runtimeLogMu.Unlock()
		SetDebugMode(false)
	}()

	SetDebugMode(false)
	LogDebug("tunnel", "hidden debug line")
	LogInfo("tunnel", "connected url=https://a.trycloudflare.com/mcp?secret-key=abc123")
	if strings.Contains(errBuf.String(), "hidden debug line") {
		t.Fatalf("debug line should not emit when debug mode is off")
	}
	if !strings.Contains(outBuf.String(), "[INFO] [tunnel]") || strings.Contains(outBuf.String(), "abc123") {
		t.Fatalf("unexpected stdout log: %q", outBuf.String())
	}

	SetDebugMode(true)
	LogDebug("tunnel", "visible debug line")
	if !strings.Contains(errBuf.String(), "[DEBUG] [tunnel] visible debug line") {
		t.Fatalf("expected debug line on stderr, got %q", errBuf.String())
	}

	entries := RecentRuntimeLogs(10)
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d (%+v)", len(entries), entries)
	}
	if entries[0].Level != "INFO" || entries[1].Level != "DEBUG" {
		t.Fatalf("unexpected levels: %+v", entries)
	}
}
func TestTunnelStateChangeHookAndConfigDebugPersistence(t *testing.T) {
	ClearRuntimeLogs()
	defer ClearRuntimeLogs()
	defer SetDebugMode(false)

	dir := t.TempDir()
	cfg := NewRuntimeConfig(dir)
	cfg.UpdateState(func(s *ConfigState) {
		s.DebugMode = true
	})
	if !IsDebugMode() {
		t.Fatalf("expected UpdateState(DebugMode=true) to enable IsDebugMode()")
	}
	if err := cfg.PersistToEnv(); err != nil {
		t.Fatalf("PersistToEnv failed: %v", err)
	}
	// Reload from disk into a fresh RuntimeConfig to verify persistence
	SetDebugMode(false)
	cfg2 := NewRuntimeConfig(dir)
	if !cfg2.State().DebugMode || !IsDebugMode() {
		t.Fatalf("expected DebugMode=true after reload from .env")
	}

	tm := NewTunnelManager(cfg2)
	var changes []TunnelSnapshot
	tm.SetOnStateChange(func(s TunnelSnapshot) {
		changes = append(changes, s)
	})

	tm.applyConnectedURL(0, "cloudflare_auth", "cloudflare_auth", "https://custom.example.com")
	tm.applyConnectedURL(0, "cloudflare_quick", "cloudflare_quick", "https://quick-demo.trycloudflare.com")
	tm.Stop()

	if len(changes) != 3 {
		t.Fatalf("expected 3 state change callbacks (auth, quick, stop), got %d", len(changes))
	}
	if changes[0].PublicURL != "https://custom.example.com" || changes[1].PublicURL != "https://quick-demo.trycloudflare.com" || changes[2].Status != "local" {
		t.Fatalf("unexpected state changes: %+v", changes)
	}

	logs := RecentRuntimeLogs(50)
	var joined strings.Builder
	for _, l := range logs {
		joined.WriteString(l.Message)
		joined.WriteByte('\n')
	}
	logText := joined.String()
	for _, want := range []string{"https://custom.example.com", "https://quick-demo.trycloudflare.com", "switched to local mode"} {
		if !strings.Contains(logText, want) {
			t.Fatalf("expected runtime logs to contain %q, got:\n%s", want, logText)
		}
	}
}