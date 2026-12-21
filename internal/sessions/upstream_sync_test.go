package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSessionReadRef(t *testing.T) {
	deepLink := "localmcp://open?url=https%3A%2F%2Fappassets.androidplatform.net%2Fremote%2Fchat%2Fwin_94seu4y2hdpr%2Fcodex%2Fsession%2F01a28d39-6e99-7603-8519-b456d225d502"
	ref := ParseSessionReadRef(deepLink, "")
	if ref.Kind != "deep_link" || ref.DeviceID != "win_94seu4y2hdpr" || ref.Engine != "codex" || ref.SessionID != "01a28d39-6e99-7603-8519-b456d225d502" {
		t.Fatalf("unexpected deepLink parse: %+v", ref)
	}

	webURL := "https://mcp.example.com/remote/chat/win_abc/antigravity/session/81327c65-2690-4403-9251-a2b9288f7c93"
	ref2 := ParseSessionReadRef(webURL, "")
	if ref2.Kind != "deep_link" || ref2.DeviceID != "win_abc" || ref2.Engine != "antigravity" || ref2.SessionKey != "antigravity:81327c65-2690-4403-9251-a2b9288f7c93" {
		t.Fatalf("unexpected webURL parse: %+v", ref2)
	}

	rel := ParseSessionReadRef("/remote/chat/claude/session/sess-001", "")
	if rel.Kind != "deep_link" || rel.DeviceID != "" || rel.SessionKey != "claude:sess-001" {
		t.Fatalf("unexpected rel parse: %+v", rel)
	}

	alias := ParseSessionReadRef("ag:142ef5c5", "")
	if alias.Kind != "qualified" || alias.Engine != "antigravity" || alias.SessionID != "142ef5c5" || alias.SessionKey != "antigravity:142ef5c5" {
		t.Fatalf("unexpected alias parse: %+v", alias)
	}

	bare := ParseSessionReadRef("01a28d39-6e99-7603-8519-b456d225d502", "")
	if bare.Kind != "bare" || bare.Engine != "" || bare.SessionID != "01a28d39-6e99-7603-8519-b456d225d502" {
		t.Fatalf("unexpected bare parse: %+v", bare)
	}
}

func TestExtractCleanSessionMessages(t *testing.T) {
	detail := SessionDetail{
		Session: SessionSummary{
			ID:        "codex:sess-1",
			SessionID: "sess-1",
			Engine:    "codex",
			Title:     "Test Session",
		},
		Messages: []MessageTurn{
			{Role: "system", Text: "system prompt noise"},
			{Role: "user", Text: "First question"},
			{Role: "assistant", Text: "", Steps: []ToolCallStep{{Kind: "tool", Name: "run_shell"}}},
			{Role: "assistant", Text: "First answer"},
			{Role: "user", Text: "Second question"},
			{Role: "assistant", Text: strings.Repeat("A", 3000)},
		},
	}

	res := ExtractCleanSessionMessages(detail, 2, 0)
	if !res.OK || res.TotalMessages != 4 || res.ReturnedCount != 2 || !res.HasOlder || res.NextBefore != 3 || !res.Truncated {
		t.Fatalf("unexpected extract result: %+v", res)
	}
	if res.Messages[0].Role != "user" || res.Messages[0].Text != "Second question" {
		t.Fatalf("unexpected first returned message: %+v", res.Messages[0])
	}
	if len([]rune(res.Messages[1].Text)) > defaultMaxMessageChars+1 {
		t.Fatalf("expected truncated message <= %d runes, got %d", defaultMaxMessageChars+1, len([]rune(res.Messages[1].Text)))
	}

	// Paginate backwards using nextBefore=3
	older := ExtractCleanSessionMessages(detail, 10, res.NextBefore)
	if older.ReturnedCount != 2 || older.HasOlder || older.Messages[0].Text != "First question" || older.Messages[1].Text != "First answer" {
		t.Fatalf("unexpected older page: %+v", older)
	}
}

func TestCodexEmptyDraftFilterAndDshProjCacheTitles(t *testing.T) {
	home := t.TempDir()

	// 1. Codex sessions: one empty draft (only session_meta), one active session.
	codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "20")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	emptyDraft := filepath.Join(codexDir, "rollout-2026-12-20-empty.jsonl")
	if err := os.WriteFile(emptyDraft, []byte(`{"type":"session_meta","payload":{"id":"empty-1","cwd":"E:\\work"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	activeRollout := filepath.Join(codexDir, "rollout-2026-12-20-active.jsonl")
	if err := os.WriteFile(activeRollout, []byte(
		`{"type":"session_meta","payload":{"id":"active-1","cwd":"E:\\work"}}`+"\n"+
			`{"type":"event_msg","payload":{"type":"user_message","message":"Fix auth bug"}}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	pc := newTransientPeekCache("")
	codexSessions := scanCodexSessions(home, pc)
	if len(codexSessions) != 1 || codexSessions[0].SessionID != "rollout-2026-12-20-active" {
		t.Fatalf("expected only active Codex session, got %+v", codexSessions)
	}

	// 2. DSH session_projcache title formats: string val + titleSnapshot.val.title
	dshSessDir := filepath.Join(home, ".dsh", "sessions", "ws1")
	dshCacheDir := filepath.Join(home, ".dsh", "storages", "session_projcache", "sessions")
	_ = os.MkdirAll(dshSessDir, 0o755)
	_ = os.MkdirAll(dshCacheDir, 0o755)
	_ = os.WriteFile(filepath.Join(dshSessDir, "sess-str.jsonl"), []byte(`{"type":"meta"}`+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dshCacheDir, "sess-str.json"), []byte(`{"record":{"identity":{"cwd":"E:\\proj-str"},"rows":{"title":{"val":"New String Title"}}}}`), 0o600)
	_ = os.WriteFile(filepath.Join(dshSessDir, "sess-snap.jsonl"), []byte(`{"type":"meta"}`+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dshCacheDir, "sess-snap.json"), []byte(`{"record":{"identity":{"cwd":"E:\\proj-snap"},"rows":{"titleSnapshot":{"val":{"title":"Snapshot Title"}}}}}`), 0o600)

	dshSessions := scanDshSessions(home, pc)
	if len(dshSessions) != 2 {
		t.Fatalf("expected 2 DSH sessions, got %d", len(dshSessions))
	}
	titles := map[string]string{}
	for _, s := range dshSessions {
		titles[s.SessionID] = s.Title
	}
	if titles["sess-str"] != "New String Title" || titles["sess-snap"] != "Snapshot Title" {
		t.Fatalf("unexpected DSH titles: %+v", titles)
	}
}
