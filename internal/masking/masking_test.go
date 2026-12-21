package masking

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/redact"
)

func TestMaskAndRestoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	mgr := NewManager(dir)

	// Off by default
	if mgr.Wanted() {
		t.Fatalf("expected masking off by default")
	}

	_, err := mgr.Update(func(st *Settings) error {
		st.Redact = true
		st.RedactPersonal = true
		st.RedactWords = []string{"ProjectNightjar"}
		st.RedactWordsAnyCase = true
		return nil
	})
	if err != nil {
		t.Fatalf("update failed: %v", err)
	}

	// Verify persistence on reload
	mgr2 := NewManager(dir)
	st2 := mgr2.Settings()
	if !st2.Redact || !st2.RedactPersonal || !st2.RedactWordsAnyCase || len(st2.RedactWords) != 1 {
		t.Fatalf("persisted settings mismatch: %+v", st2)
	}

	secret := "sk-proj-AbCdEfGh1234567890IjKlMnOpQrStUvWxYz"
	email := "alice.chen@northwind-labs.io"
	rawText := "API_KEY=" + secret + "\nContact: " + email + "\nCode: projectnightjar"

	res, hits, blocked := mgr2.MaskToolResult("read_file", core.TextResult(rawText))
	if blocked {
		t.Fatalf("unexpected block")
	}
	if len(hits) < 3 {
		t.Fatalf("expected at least 3 hits, got %d: %+v", len(hits), hits)
	}
	masked := res.Content[0].Text
	if strings.Contains(masked, secret) || strings.Contains(masked, email) || strings.Contains(strings.ToLower(masked), "projectnightjar") {
		t.Fatalf("sensitive values leaked in masked output: %s", masked)
	}

	// Restore placeholders in inbound tool arguments
	restoredArgs := mgr2.RestoreArgs(map[string]any{
		"content": masked,
		"nested": map[string]any{
			"items": []any{masked},
		},
	})
	if restoredArgs["content"] != rawText {
		t.Fatalf("restore mismatch:\ngot:  %q\nwant: %q", restoredArgs["content"], rawText)
	}
	nested := restoredArgs["nested"].(map[string]any)["items"].([]any)[0].(string)
	if nested != rawText {
		t.Fatalf("nested restore mismatch")
	}

	// Check records & summary
	sum := mgr2.Summary()
	if sum.TotalRecords != 1 || sum.TotalHits < 3 {
		t.Fatalf("unexpected summary: %+v", sum)
	}
}

func TestBlockAndAllowActions(t *testing.T) {
	mgr := NewManager(t.TempDir())
	_, err := mgr.Update(func(st *Settings) error {
		st.Redact = true
		st.RedactActions = map[string]string{"API_KEY": redact.Block}
		return nil
	})
	if err != nil {
		t.Fatalf("update failed: %v", err)
	}
	secret := "sk-proj-BlockTestKey1234567890AbCdEfGhIjKl"
	res, _, blocked := mgr.MaskToolResult("run_shell", core.TextResult("key="+secret))
	if !blocked || !res.IsError {
		t.Fatalf("expected blocked error result, got blocked=%v isError=%v", blocked, res.IsError)
	}
	if strings.Contains(res.Content[0].Text, secret) {
		t.Fatalf("secret leaked in block error message")
	}

	// Allowlist bypasses masking and blocking
	_, err = mgr.Update(func(st *Settings) error {
		st.RedactAllow = []string{secret}
		return nil
	})
	if err != nil {
		t.Fatalf("allow update failed: %v", err)
	}
	res2, _, blocked2 := mgr.MaskToolResult("run_shell", core.TextResult("key="+secret))
	if blocked2 || res2.IsError || !strings.Contains(res2.Content[0].Text, secret) {
		t.Fatalf("expected allowlisted value to pass through: blocked=%v text=%q", blocked2, res2.Content[0].Text)
	}
}

func TestExportImportMagpieSet(t *testing.T) {
	mgr := NewManager(t.TempDir())
	_, err := mgr.Update(func(st *Settings) error {
		st.Redact = true
		st.RedactShape = true
		st.RedactPersonal = true
		st.RedactKinds = map[string]bool{"ip": true, "ssn": false}
		st.RedactWords = []string{"AcmeCorp"}
		st.RedactWordsWhole = true
		st.RedactRules = []redact.Rule{{Kind: "CORP_KEY", Prefix: "ck_live_"}}
		st.RedactActions = map[string]string{"EMAIL": redact.Warn}
		st.RedactAllow = []string{"public@example.com"}
		st.RedactImagesStrict = true
		return nil
	})
	if err != nil {
		t.Fatalf("update failed: %v", err)
	}

	exported := ExportText(mgr.Settings())
	mgr2 := NewManager(t.TempDir())
	imported, err := mgr2.ImportSet([]byte(exported))
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if !imported.Redact || !imported.RedactShape || !imported.RedactPersonal || !imported.RedactWordsWhole || !imported.RedactImagesStrict {
		t.Fatalf("imported flags mismatch: %+v", imported)
	}
	if !imported.RedactKinds["ip"] || imported.RedactKinds["ssn"] {
		t.Fatalf("imported kinds mismatch: %+v", imported.RedactKinds)
	}
	if len(imported.RedactRules) != 1 || imported.RedactRules[0].Prefix != "ck_live_" {
		t.Fatalf("imported rules mismatch: %+v", imported.RedactRules)
	}
	if imported.RedactActions["EMAIL"] != redact.Warn {
		t.Fatalf("imported actions mismatch: %+v", imported.RedactActions)
	}
	if _, err := os.Stat(filepath.Join(mgr2.path)); err != nil {
		t.Fatalf("expected masking.json to be persisted: %v", err)
	}
}
