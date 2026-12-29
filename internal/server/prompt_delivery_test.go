package server_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/server"
)

func promptFixture(t *testing.T, text string) (*server.Server, string, string) {
	t.Helper()
	base := t.TempDir()
	home, work := filepath.Join(base, ".claude"), filepath.Join(base, "workspace")
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	t.Setenv("HOME", base)
	t.Setenv("USERPROFILE", base)
	t.Setenv("DOTENV_CONFIG_PATH", "")
	file := filepath.Join(home, "CLAUDE.md")
	for path, body := range map[string]string{
		file: text,
		filepath.Join(home, "skills", "demo", "SKILL.md"): "---\nname: demo\ndescription: demo\n---\nDEMO_BODY",
		filepath.Join(work, "example.txt"):                "FILE_BODY",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := core.NewRuntimeConfigWithOverrides(work, map[string]string{
		"LOCAL_CONTROL_ROOTS": work, "AUTO_SYNC_CLAUDE_MCP": "0", "AUTO_ENABLE_SKILLS": "1", "GEMINI_NATIVE_APPROVAL": "1", "PLAN_MODE_GATE": "0",
	})
	srv := server.New(cfg)
	t.Cleanup(srv.Close)
	return srv, file, filepath.Join(work, "example.txt")
}

func TestPromptSingleCopyAndLegacy(t *testing.T) {
	const marker = "自定义检索：exa + parallel + keenable"
	srv, _, sample := promptFixture(t, "<!-- OMC:START -->\nCLI_ONLY_SENTINEL\n<!-- OMC:END -->\n"+marker)
	auth := core.AuthContext{Kind: "secret-key", CallerID: "test"}
	for _, name := range []string{"initialize", "computer_status", "claude_env", "local_skills"} {
		var text string
		if name == "initialize" {
			text = srv.Registry.GetInstructions()
		} else {
			res := srv.Registry.CallTool(name, map[string]any{"syncMcp": false}, auth)
			if res.IsError {
				t.Fatal(res)
			}
			text = res.Content[0].Text
		}
		if strings.Contains(text, "CLI_ONLY_SENTINEL") || strings.Count(text, marker) != 1 || strings.Count(text, "exa + parallel") != 1 {
			t.Errorf("%s: rules duplicated, removed or unclean: %s", name, text)
		}
		if name == "initialize" && !strings.Contains(text, core.BridgeToolRouting) {
			t.Error("missing tool routing")
		}
		if name == "claude_env" && !strings.Contains(text, `"promptDocuments":[{`) {
			t.Error("missing source index")
		}
	}
	res := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "promptFormat": "legacy"}, auth)
	var legacy struct {
		PromptDocuments      []core.ClaudePromptDoc
		ActiveUserDirectives string
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &legacy); err != nil || len(legacy.PromptDocuments) != 1 || legacy.PromptDocuments[0].Content != marker || !strings.Contains(legacy.ActiveUserDirectives, marker) {
		t.Fatalf("legacy format: %v %+v", err, legacy)
	}
	if r := srv.Registry.CallTool("read_file", map[string]any{"path": sample}, auth); r.IsError || len(r.Content) != 1 {
		t.Fatalf("already delivered: %+v", r)
	}
}

func TestPromptDeliveryAndRemoval(t *testing.T) {
	srv, file, sample := promptFixture(t, "RULE_TO_REMOVE")
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"claude_env", map[string]any{"includePrompts": false, "syncMcp": false}},
		{"local_skills", map[string]any{"action": "read", "name": "demo"}},
	} {
		auth := core.AuthContext{Kind: "secret-key", CallerID: "test", SessionID: tc.name}
		r := srv.Registry.CallTool(tc.name, tc.args, auth)
		if r.IsError || strings.Contains(r.Content[0].Text, "RULE_TO_REMOVE") {
			t.Fatalf("unexpected prompt: %+v", r)
		}
		r = srv.Registry.CallTool("read_file", map[string]any{"path": sample}, auth)
		if r.IsError || len(r.Content) != 2 || !strings.Contains(r.Content[1].Text, "RULE_TO_REMOVE") {
			t.Fatalf("%s marked as delivered: %+v", tc.name, r)
		}
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	a := core.AuthContext{Kind: "secret-key", CallerID: "test", SessionID: "local_skills"}
	args := map[string]any{"path": sample}
	r := srv.Registry.CallTool("read_file", args, a)
	if len(r.Content) != 2 || r.Content[0].Text != "FILE_BODY" || !strings.Contains(r.Content[1].Text, `status="cleared"`) {
		t.Fatalf("missing clear notice: %+v", r)
	}
	if r = srv.Registry.CallTool("read_file", args, a); len(r.Content) != 1 {
		t.Fatal("repeated cleared notice")
	}
	a.SessionID = "claude_env"
	r = srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false}, a)
	if !strings.Contains(r.Content[0].Text, `"status":"cleared"`) {
		t.Fatalf("missing JSON clear notice: %+v", r)
	}
}

func TestPromptSnapshotPaging(t *testing.T) {
	text := "ORIGINAL_START" + strings.Repeat("多页测试\\\"", 7500) + "ORIGINAL_END"
	srv, file, sample := promptFixture(t, text)
	a := core.AuthContext{Kind: "secret-key", CallerID: "paging", SessionID: "first"}
	type page struct {
		NextCursor, Chunk, SnapshotID string
		HasMore                       bool
		Offset, TotalBytes            int
	}
	fetch := func(cursor string) page {
		t.Helper()
		res := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "cursor": cursor}, a)
		var pg page
		if res.IsError || len(res.Content[0].Text) > 56000 || json.Unmarshal([]byte(res.Content[0].Text), &pg) != nil || pg.SnapshotID == "" || pg.Chunk == "" {
			t.Fatal("missing or oversized page")
		}
		return pg
	}
	pg := fetch("")
	if !pg.HasMore || pg.NextCursor == "" {
		t.Fatal("missing cursor")
	}
	if r := srv.Registry.CallTool("read_file", map[string]any{"path": sample}, a); len(r.Content) != 2 {
		t.Fatal("page one incorrectly marked complete")
	}
	other := a
	other.SessionID = "second"
	if res := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "cursor": pg.NextCursor}, other); !res.IsError {
		t.Fatal("cursor shared across sessions")
	}
	if res := srv.Registry.CallTool("claude_env", map[string]any{"syncMcp": false, "cursor": pg.NextCursor, "includePrompts": false}, a); !res.IsError {
		t.Fatal("options changed mid-snapshot")
	}
	if err := os.WriteFile(file, []byte("NEW_RULE"), 0600); err != nil {
		t.Fatal(err)
	}
	var built strings.Builder
	id := pg.SnapshotID
	for i := 0; ; i++ {
		if i > 15 || pg.SnapshotID != id || pg.Offset != built.Len() {
			t.Fatal("inconsistent pages")
		}
		built.WriteString(pg.Chunk)
		if !pg.HasMore {
			break
		}
		pg = fetch(pg.NextCursor)
	}
	var full struct{ ActiveUserDirectives string }
	if built.Len() != pg.TotalBytes || json.Unmarshal([]byte(built.String()), &full) != nil || !strings.Contains(full.ActiveUserDirectives, text) {
		t.Fatal("snapshot drift or truncation")
	}
	res := srv.Registry.CallTool("read_file", map[string]any{"path": sample}, a)
	if len(res.Content) != 2 || !strings.Contains(res.Content[1].Text, "NEW_RULE") || !strings.Contains(res.Content[1].Text, "updated_on_disk") {
		t.Fatal("last page acknowledged a different version")
	}
}
