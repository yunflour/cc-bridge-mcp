package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
)

func TestEnvSnapshotBoundaries(t *testing.T) {
	var cache envPageCache
	var owner [32]byte
	hash := "test-hash"
	res := core.TextResult(strings.Repeat("abc", 30000))
	res.DeliveredRulesHash = &hash
	first := cache.start(owner, res)
	var page struct{ SnapshotID, NextCursor string }
	if json.Unmarshal([]byte(first.Content[0].Text), &page) != nil || page.NextCursor == "" || first.DeliveredRulesHash != nil {
		t.Fatal("expected partial delivery")
	}
	if !cache.resume(owner, page.SnapshotID+":89999").IsError {
		t.Fatal("skip to the last page was accepted")
	}
	second := cache.resume(owner, page.NextCursor)
	if second.IsError || second.DeliveredRulesHash != nil || cache.resume(owner, page.NextCursor).Content[0].Text != second.Content[0].Text {
		t.Fatal("retry was not stable")
	}
	if err := json.Unmarshal([]byte(second.Content[0].Text), &page); err != nil {
		t.Fatal(err)
	}
	last := cache.resume(owner, page.NextCursor)
	if last.DeliveredRulesHash == nil || *last.DeliveredRulesHash != hash {
		t.Fatal("missing final version")
	}
	cache.entries[0].created = time.Now().Add(-envPageTTL)
	if !cache.resume(owner, page.NextCursor).IsError {
		t.Fatal("expired cursor accepted")
	}
}

func TestPromptDescribeAndTruncatedStatusDoNotAcknowledge(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, "CLAUDE.md"), []byte("RULE_MARKER"), 0600); err != nil {
		t.Fatal(err)
	}
	r := &Registry{config: core.NewRuntimeConfig(t.TempDir()), seenByCaller: make(map[directiveScope]claudeCallerSyncState)}
	a := core.AuthContext{Kind: "secret-key", CallerID: "viewer"}
	desc := core.JSONResult(map[string]any{"tool": map[string]any{"name": "example__lookup"}})
	r.finishToolResult("claude_env", map[string]any{"describeTool": "example__lookup"}, a, desc, true)
	truncated := statusWithDirectives(map[string]any{}, strings.Repeat("x", core.DirectivePreviewBytes+1), "hash")
	r.finishToolResult("computer_status", nil, a, truncated, true)
	if len(r.seenByCaller) != 0 {
		t.Fatal("description or preview was acknowledged")
	}
	file := r.finishToolResult("read_file", nil, a, core.TextResult("sample"), true)
	if len(file.Content) != 2 || !strings.Contains(file.Content[1].Text, "RULE_MARKER") {
		t.Fatal("rules missing after metadata-only responses")
	}
}
