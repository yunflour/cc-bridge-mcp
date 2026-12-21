//go:build darwin && cgo

package tray

/*
#cgo darwin CFLAGS: -fobjc-arc
#cgo darwin LDFLAGS: -framework Cocoa
#include <stdlib.h>

extern int localmcp_has_gui_session(void);
extern int localmcp_tray_run(const char *tooltip, const void *iconBytes, int iconLen, int showDockIcon);
extern void localmcp_tray_stop(void);
extern int localmcp_test_png_valid(const void *iconBytes, int iconLen);
*/
import "C"

import (
	"context"
	_ "embed"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/x500x/local-mcp-go/internal/i18n"
	"github.com/x500x/local-mcp-go/internal/tools"
)

//go:embed tray_icon_windows.png
var trayIconPNG []byte

var (
	darwinCfgMu sync.RWMutex
	darwinCfg   Config
)

func setDarwinConfig(cfg Config) {
	darwinCfgMu.Lock()
	darwinCfg = cfg
	darwinCfgMu.Unlock()
}

func getDarwinConfig() Config {
	darwinCfgMu.RLock()
	cfg := darwinCfg
	darwinCfgMu.RUnlock()
	return cfg
}

//export localmcpTrayOpenAdmin
func localmcpTrayOpenAdmin() {
	cfg := getDarwinConfig()
	if cfg.AdminURL == nil {
		return
	}
	u := cfg.AdminURL()
	if u == "" {
		return
	}
	MarkAdminOpened()
	go func() {
		_ = tools.OpenInOS(u)
	}()
}

func shouldReopenAdmin(cfg Config) (string, bool) {
	if cfg.HasActiveAdmin != nil && cfg.HasActiveAdmin() {
		return "", false
	}
	if recentlyOpenedAdmin(2 * time.Second) {
		return "", false
	}
	if cfg.AdminURL == nil {
		return "", false
	}
	u := cfg.AdminURL()
	if u == "" {
		return "", false
	}
	return u, true
}

//export localmcpTrayReopen
func localmcpTrayReopen() C.int {
	u, ok := shouldReopenAdmin(getDarwinConfig())
	if !ok {
		return 0
	}
	MarkAdminOpened()
	go func() {
		_ = tools.OpenInOS(u)
	}()
	return 1
}

//export localmcpTrayCopyMcpURL
func localmcpTrayCopyMcpURL() *C.char {
	cfg := getDarwinConfig()
	if cfg.ConnectorMcpURL == nil {
		return nil
	}
	u := cfg.ConnectorMcpURL()
	if u == "" {
		return nil
	}
	return C.CString(u)
}

//export localmcpTrayQuit
func localmcpTrayQuit() {
	cfg := getDarwinConfig()
	if cfg.OnQuit != nil {
		cfg.OnQuit()
	}
}

//export localmcpTrayBeforeTerminate
func localmcpTrayBeforeTerminate() {
	cfg := getDarwinConfig()
	if cfg.OnQuit != nil {
		cfg.OnQuit()
	}
	if cfg.OnBeforeTerminate != nil {
		cfg.OnBeforeTerminate()
	}
}

//export localmcpTrayGetMenuTitle
func localmcpTrayGetMenuTitle(tag C.int) *C.char {
	switch tag {
	case 1:
		return C.CString(i18n.T("tray.open_admin"))
	case 2:
		return C.CString(i18n.T("tray.copy_mcp_url"))
	case 3:
		return C.CString(i18n.T("tray.quit"))
	default:
		return nil
	}
}

// Run starts the native macOS AppKit menu bar status item (and Dock icon / application
// menu bar when cfg.ShowDockIcon is true) and blocks until quit or ctx cancellation.
func Run(ctx context.Context, cfg Config) {
	if ctx.Err() != nil {
		return
	}
	if C.localmcp_has_gui_session() == 0 {
		<-ctx.Done()
		return
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	setDarwinConfig(cfg)
	defer setDarwinConfig(Config{})

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			C.localmcp_tray_stop()
		case <-done:
		}
	}()

	tip := cfg.Tooltip
	if tip == "" {
		tip = "LocalMCP Go"
	}
	cTip := C.CString(tip)
	defer C.free(unsafe.Pointer(cTip))

	var iconPtr unsafe.Pointer
	if len(trayIconPNG) > 0 {
		iconPtr = unsafe.Pointer(&trayIconPNG[0])
	}
	showDock := C.int(0)
	if cfg.ShowDockIcon {
		showDock = 1
	}

	if C.localmcp_tray_run(cTip, iconPtr, C.int(len(trayIconPNG)), showDock) == 0 {
		<-ctx.Done()
	}
}

func validateEmbeddedIconPNG() bool {
	if len(trayIconPNG) == 0 {
		return false
	}
	return C.localmcp_test_png_valid(unsafe.Pointer(&trayIconPNG[0]), C.int(len(trayIconPNG))) != 0
}
