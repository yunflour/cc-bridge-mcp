package ui

import (
	"os/exec"
	"strings"
	"testing"
)

func TestAdminConsoleScriptSyntax(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required to check rendered JavaScript syntax")
	}

	page := RenderAdminConsoleHTML("LocalMCP", "test", "auto", "zh")
	scripts := strings.Split(page, "<script>")[1:]
	if len(scripts) == 0 {
		t.Fatal("no inline scripts found in admin console")
	}
	for i, block := range scripts {
		script, _, ok := strings.Cut(block, "</script>")
		if !ok {
			t.Fatalf("missing closing tag for script %d", i+1)
		}
		cmd := exec.Command(node, "--check")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("admin script %d: %v\n%s", i+1, err, out)
		}
	}
}
