//go:build windows

package core

import (
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestConsoleWindowHelpers(t *testing.T) {
	if got := consoleWindowClass(0); got != "" {
		t.Fatalf("consoleWindowClass(0) = %q, want empty", got)
	}
	if target, classic := resolveConsoleDisplayWindow(0); target != 0 || classic {
		t.Fatalf("resolveConsoleDisplayWindow(0) = (%v, %v), want (0, false)", target, classic)
	}
	if isConsoleHandle(0) || isConsoleHandle(syscall.InvalidHandle) {
		t.Fatal("expected invalid handles not to be console handles")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer r.Close()
	defer w.Close()
	if isConsoleHandle(syscall.Handle(r.Fd())) || isConsoleHandle(syscall.Handle(w.Fd())) {
		t.Fatal("expected pipe handles not to be console handles")
	}
}

func TestConsoleWindowToggleInHiddenDesktop(t *testing.T) {
	if os.Getenv("LOCALMCP_TEST_CONSOLE_HELPER") == "1" {
		if IsConsoleWindowVisible() {
			t.Fatal("expected no visible console under CREATE_NO_WINDOW")
		}
		vis, alloc := SetConsoleWindowVisible(true)
		if !vis || !alloc {
			t.Fatalf("SetConsoleWindowVisible(true) = (%v, %v), want (true, true)", vis, alloc)
		}
		if !IsConsoleWindowVisible() {
			t.Fatal("expected console window to be visible after AllocConsole")
		}
		vis, alloc = SetConsoleWindowVisible(false)
		if vis || alloc {
			t.Fatalf("SetConsoleWindowVisible(false) = (%v, %v), want (false, false)", vis, alloc)
		}
		if IsConsoleWindowVisible() {
			t.Fatal("expected console window to be hidden after SetConsoleWindowVisible(false)")
		}
		// Ensure hiding again when already hidden is a safe no-op.
		vis, alloc = SetConsoleWindowVisible(false)
		if vis || alloc {
			t.Fatalf("second SetConsoleWindowVisible(false) = (%v, %v), want (false, false)", vis, alloc)
		}
		return
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	env := append(os.Environ(), "LOCALMCP_TEST_CONSOLE_HELPER=1")
	stdout, stderr, exitCode, timedOut, used := RunHiddenCommand(
		ctx,
		exe,
		[]string{"-test.run=^TestConsoleWindowToggleInHiddenDesktop$", "-test.v"},
		"",
		env,
	)
	if !used {
		t.Skip("hidden desktop unavailable in this environment")
	}
	if timedOut {
		t.Fatalf("helper timed out; stdout=%s stderr=%s", stdout, stderr)
	}
	if exitCode != 0 {
		t.Fatalf("helper failed (exit %d):\nstdout:\n%s\nstderr:\n%s", exitCode, stdout, stderr)
	}
	if !strings.Contains(stdout, "PASS") {
		t.Fatalf("expected PASS in helper output, got:\n%s", stdout)
	}
}
