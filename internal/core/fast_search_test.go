package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSearchFilesMultiWordORAndContentGuard(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("docs/tsinghua_thesis_template.docx", "binary-ish")
	mustWrite("docs/report_final.md", "hello alpha beta world")
	mustWrite("docs/notes.bin", "hello alpha beta world")
	mustWrite(".github/workflows/ci.yml", "name: CI")
	mustWrite(".ssh/id_ed25519", "private-key-material")

	// Multi-word AND + OR spec
	spec := parseFilePatternSpec("tsinghua template|report final", nil, false, false)
	evq := spec.toEverythingQuery()
	if !strings.Contains(evq, `path:"tsinghua"`) || !strings.Contains(evq, "|") {
		t.Fatalf("unexpected Everything query pushdown: %q", evq)
	}

	// Search with Go walk (MaxDepth=3 forces walk cleanly in temp dir)
	res := SearchFiles(context.Background(), SearchOptions{
		RootDir:        dir,
		Pattern:        "tsinghua template|report final",
		MaxDepth:       3,
		FilterDirs:     true,
		SensitiveGuard: true,
	})
	if res.Count != 2 {
		t.Fatalf("expected 2 multi-word OR matches, got %d (%+v)", res.Count, res.Entries)
	}

	// SensitiveGuard must never return .ssh files
	secRes := SearchFiles(context.Background(), SearchOptions{
		RootDir:        dir,
		Pattern:        "id_ed25519",
		MaxDepth:       3,
		IncludeHidden:  true,
		FilterDirs:     true,
		SensitiveGuard: true,
	})
	if secRes.Count != 0 {
		t.Fatalf("expected .ssh/id_ed25519 skipped under SensitiveGuard, got %+v", secRes.Entries)
	}

	// Safe hidden fallback: .github/workflows/ci.yml found when non-hidden returns 0
	hidRes := SearchFiles(context.Background(), SearchOptions{
		RootDir:        dir,
		Pattern:        "ci.yml",
		MaxDepth:       4,
		FilterDirs:     true,
		SensitiveGuard: true,
	})
	if hidRes.Count != 1 || hidRes.Entries[0].Name != "ci.yml" {
		t.Fatalf("expected safe hidden fallback to find ci.yml, got %+v", hidRes.Entries)
	}

	// Content search defaults to text extensions (skips .bin, finds .md)
	cRes := SearchFiles(context.Background(), SearchOptions{
		RootDir:        dir,
		Content:        "alpha beta",
		MaxDepth:       3,
		FilterDirs:     true,
		SensitiveGuard: true,
	})
	if cRes.Count != 1 || cRes.Entries[0].Name != "report_final.md" {
		t.Fatalf("expected content search to match only report_final.md, got %+v", cRes.Entries)
	}

	// Passing extensions:["*"] allows scanning .bin too
	cAll := SearchFiles(context.Background(), SearchOptions{
		RootDir:        dir,
		Content:        "alpha beta",
		Extensions:     []string{"*"},
		MaxDepth:       3,
		FilterDirs:     true,
		SensitiveGuard: true,
	})
	if cAll.Count != 2 {
		t.Fatalf("expected wildcard extension content search to match 2 files, got %d (%+v)", cAll.Count, cAll.Entries)
	}
}

func TestMeshCallerAndReplyToPrefix(t *testing.T) {
	eng, sid := DetectCallerSessionID(func(k string) string {
		if k == "ANTIGRAVITY_CONVERSATION_ID" {
			return "conv-123"
		}
		return ""
	})
	if eng != "antigravity" || sid != "conv-123" {
		t.Fatalf("got (%q, %q), want (antigravity, conv-123)", eng, sid)
	}
	if got := PrefixReplyToDevice("codex/abc", "dev-01"); got != "@dev-01/codex/abc" {
		t.Fatalf("PrefixReplyToDevice = %q", got)
	}
	if got := PrefixReplyToDevice("@other/codex/abc", "dev-01"); got != "@other/codex/abc" {
		t.Fatalf("already-prefixed reply_to should stay unchanged, got %q", got)
	}
}
