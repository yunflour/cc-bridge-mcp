package tray

import (
	"sync/atomic"
	"time"
)

// Config configures the native system tray / macOS menu bar & Dock integration.
type Config struct {
	Tooltip             string
	AdminURL            func() string
	ConnectorMcpURL     func() string
	HasActiveAdmin      func() bool
	IsWindowVisible     func() bool
	OnToggleWindow      func()
	IsHideTaskWindows   func() bool
	OnToggleTaskWindows func()
	OnQuit              func()
	// OnBeforeTerminate runs synchronous cleanup before macOS AppKit terminates
	// the process directly (e.g. Dock -> Quit, AppleEvent quit, or OS logout).
	OnBeforeTerminate func()
	// ShowDockIcon controls whether macOS displays a regular Dock icon and
	// top application menu bar in addition to the status bar icon.
	ShowDockIcon bool
}

var lastAdminOpenUnixNano atomic.Int64

// MarkAdminOpened records that /admin was just opened in the OS browser so rapid
// Dock clicks during page load do not spawn duplicate browser tabs.
func MarkAdminOpened() {
	lastAdminOpenUnixNano.Store(time.Now().UnixNano())
}

func recentlyOpenedAdmin(within time.Duration) bool {
	ts := lastAdminOpenUnixNano.Load()
	if ts <= 0 {
		return false
	}
	return time.Since(time.Unix(0, ts)) < within
}
