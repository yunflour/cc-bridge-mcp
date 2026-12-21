package sessions

import "testing"

func TestCursorDeepLinkAndAlias(t *testing.T) {
	id, ok := ParseCursorDeepLink("cursor://anysphere.cursor-deeplink/background-agent?bcId=bc-abc123")
	if !ok || id != "bc-abc123" {
		t.Fatalf("ParseCursorDeepLink failed: id=%q ok=%v", id, ok)
	}
	id, ok = ParseCursorDeepLink("bc-direct-42")
	if !ok || id != "bc-direct-42" {
		t.Fatalf("bare bc-* failed: id=%q ok=%v", id, ok)
	}
	if _, ok := ParseCursorDeepLink("https://example.com/?bcId=bc-1"); ok {
		t.Fatalf("http URL must not match cursor deeplink")
	}
	if got := BuildCursorDeepLink("bc-abc123"); got != "cursor://anysphere.cursor-deeplink/background-agent?bcId=bc-abc123" {
		t.Fatalf("BuildCursorDeepLink = %q", got)
	}
	if NormalizeCursorEngineAlias("grokbuild") != "cursor" || NormalizeCursorEngineAlias("grok-build") != "cursor" {
		t.Fatalf("expected grokbuild/grok-build alias to normalize to cursor")
	}
}

func TestParseCursorCloudAgentAndComposerJSON(t *testing.T) {
	s, ok := parseCursorCloudAgentJSON(
		"cloudAgentRepository.agents.bc-999",
		`{"id":"bc-999","name":"Fix build","status":"running","updatedAt":1765800000000}`,
		"state.vscdb",
		1000,
	)
	if !ok || s.ID != "cursor:bc-999" || s.Status != "running" || s.Title != "Fix build" {
		t.Fatalf("unexpected cloud agent session: %+v ok=%v", s, ok)
	}

	composers := parseCursorComposerListJSON(
		`{"allComposers":[{"composerId":"cmp-1","name":"Refactor auth","lastUpdatedAt":1765800001000}]}`,
		"state.vscdb",
		1000,
	)
	if len(composers) != 1 || composers[0].SessionID != "cmp-1" || composers[0].Title != "Refactor auth" {
		t.Fatalf("unexpected composer sessions: %+v", composers)
	}
}
