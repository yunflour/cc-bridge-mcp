package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectMemoryPathWindows(t *testing.T) {
	home := t.TempDir()
	const primary = `C:\work\a_b\论文`
	put := func(key string) string {
		t.Helper()
		file := filepath.Join(home, "projects", key, "memory", "MEMORY.md")
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(key), 0600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	legacy := put("C-work-a_b-")
	if got := projectMemoryPath(home, primary); got != legacy {
		t.Fatalf("legacy path: %s", got)
	}
	alt := put("C--work-a_b---")
	if got := projectMemoryPath(home, primary); got != alt {
		t.Fatalf("alternate path: %s", got)
	}
	native := put("C--work-a-b---")
	if got := projectMemoryPath(home, primary); got != native {
		t.Fatalf("native path: %s", got)
	}
	if err := os.Remove(native); err != nil {
		t.Fatal(err)
	}
	if got := projectMemoryPath(home, primary); got == legacy {
		t.Fatal("deleted memory revived from legacy path")
	}
}

func TestCleanPromptImportsAndGuide(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	write := func(name, body string) string {
		t.Helper()
		path := filepath.Join(home, name)
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("ignored.md", "FILTERED_IMPORT")
	write("valid.md", "IMPORT_VISIBLE\n@CLAUDE.md")
	main := write("CLAUDE.md", "<!-- OMC:START -->\n@ignored.md\nFILTERED_BODY\n<!-- OMC:END -->\n未来用户规则\n@valid.md\n@./valid.md")
	s := ConfigState{AllowedRoots: []string{t.TempDir()}}
	docs, text, hash := ExtractUserClaudeDirectives(s)
	if len(docs) != 2 || strings.Contains(text, "FILTERED") || !strings.Contains(text, "未来用户规则") || strings.Count(text, "IMPORT_VISIBLE") != 1 || hash == "" {
		t.Fatalf("unexpected rules: %s", text)
	}
	if path, body := DiscoverGuideFile(s, docs...); path != main || body != "" {
		t.Errorf("guide fallback duplicates rule: %s %s", path, body)
	}
	s.GuideSourceFile = write("guide.md", "<!-- OMC:START -->FILTERED<!-- OMC:END -->\nOWN_GUIDE")
	if _, body := DiscoverGuideFile(s, docs...); body != "OWN_GUIDE" {
		t.Errorf("independent guide: %s", body)
	}
	s.GuideSourceMode = "off"
	if _, body := DiscoverGuideFile(s, docs...); body != "" {
		t.Error("guide was not disabled")
	}
}
