//go:build darwin && cgo

package tray

import (
	"context"
	"testing"
	"time"
)

func TestDarwinEmbeddedTrayIconValid(t *testing.T) {
	if !validateEmbeddedIconPNG() {
		t.Fatal("expected embedded tray_icon_windows.png to decode as a valid NSImage on macOS")
	}
}

func TestDarwinRunReturnsOnCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	done := make(chan struct{})
	go func() {
		Run(ctx, Config{Tooltip: "LocalMCP Test", ShowDockIcon: false})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("tray.Run did not return promptly for already-canceled context")
	}
}

func TestDarwinRunHeadlessFallback(t *testing.T) {
	t.Setenv("LOCALMCP_NO_GUI", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	done := make(chan struct{})
	go func() {
		Run(ctx, Config{Tooltip: "LocalMCP Headless Test", ShowDockIcon: true})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("tray.Run did not return on context cancel when LOCALMCP_NO_GUI=1")
	}
}

func TestDarwinShouldReopenAdmin(t *testing.T) {
	lastAdminOpenUnixNano.Store(0)
	defer lastAdminOpenUnixNano.Store(0)

	active := true
	cfg := Config{
		AdminURL:       func() string { return "http://127.0.0.1:8787/admin?secret-key=k" },
		HasActiveAdmin: func() bool { return active },
	}
	if _, ok := shouldReopenAdmin(cfg); ok {
		t.Fatal("expected shouldReopenAdmin=false when an /admin tab is active")
	}

	active = false
	if u, ok := shouldReopenAdmin(cfg); !ok || u == "" {
		t.Fatalf("expected shouldReopenAdmin=true when no /admin tab is active, got (%q, %v)", u, ok)
	}

	MarkAdminOpened()
	if _, ok := shouldReopenAdmin(cfg); ok {
		t.Fatal("expected shouldReopenAdmin=false within debounce window after MarkAdminOpened")
	}
}
