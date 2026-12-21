//go:build windows

package tray

import (
	"context"
	_ "embed"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/i18n"
	"github.com/x500x/local-mcp-go/internal/tools"
)

//go:embed tray_icon_windows.png
var trayIconPNG []byte

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	shell32              = syscall.NewLazyDLL("shell32.dll")
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	procRegisterClassExW = user32.NewProc("RegisterClassExW")
	procCreateWindowExW  = user32.NewProc("CreateWindowExW")
	procDefWindowProcW   = user32.NewProc("DefWindowProcW")
	procGetMessageW      = user32.NewProc("GetMessageW")
	procTranslateMessage = user32.NewProc("TranslateMessage")
	procDispatchMessageW = user32.NewProc("DispatchMessageW")
	procPostQuitMessage  = user32.NewProc("PostQuitMessage")
	procPostMessageW     = user32.NewProc("PostMessageW")
	procLoadIconW                = user32.NewProc("LoadIconW")
	procCreateIconFromResourceEx = user32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon              = user32.NewProc("DestroyIcon")
	procCreatePopupMenu          = user32.NewProc("CreatePopupMenu")
	procAppendMenuW      = user32.NewProc("AppendMenuW")
	procTrackPopupMenu   = user32.NewProc("TrackPopupMenu")
	procDestroyMenu      = user32.NewProc("DestroyMenu")
	procGetCursorPos     = user32.NewProc("GetCursorPos")
	procSetForegroundWnd = user32.NewProc("SetForegroundWindow")
	procShellNotifyIconW = shell32.NewProc("Shell_NotifyIconW")
	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
)

const (
	wmDestroy      = 0x0002
	wmClose        = 0x0010
	wmCommand      = 0x0111
	wmUser        = 0x0400
	wmTrayIcon    = wmUser + 1
	wmLButtonUp   = 0x0202
	wmLButtonDbl  = 0x0203
	wmRButtonUp   = 0x0205
	nimAdd        = 0x00000000
	nimDelete     = 0x00000002
	nifMessage    = 0x00000001
	nifIcon       = 0x00000002
	nifTip        = 0x00000004
	mfString      = 0x00000000
	mfChecked     = 0x00000008
	mfSeparator   = 0x00000800
	tpmBottomAlign = 0x0020
	tpmRightButton = 0x0002
	idiApplication = 32512

	cmdOpenAdmin         = 1001
	cmdCopyMcpURL        = 1002
	cmdQuit              = 1003
	cmdToggleWindow      = 1004
	cmdToggleTaskWindows = 1005
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
}

type point struct{ X, Y int32 }
type msg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

// Run starts a lightweight Win32 system tray icon (zero CGo) and blocks until quit or ctx cancel.
func Run(ctx context.Context, cfg Config) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, _ := syscall.UTF16PtrFromString("LocalMCPGoTrayClass")

	var hwnd uintptr
	wndProc := syscall.NewCallback(func(h uintptr, m uint32, wp, lp uintptr) uintptr {
		switch m {
		case wmTrayIcon:
			switch uint32(lp) {
			case wmLButtonUp, wmLButtonDbl:
				if cfg.AdminURL != nil {
					_ = tools.OpenInOS(cfg.AdminURL())
				}
			case wmRButtonUp:
				showMenu(h, cfg)
			}
			return 0
		case wmCommand:
			switch uint32(wp & 0xffff) {
			case cmdOpenAdmin:
				if cfg.AdminURL != nil {
					_ = tools.OpenInOS(cfg.AdminURL())
				}
			case cmdCopyMcpURL:
				if cfg.ConnectorMcpURL != nil {
					copyToClipboard(cfg.ConnectorMcpURL())
				}
			case cmdToggleWindow:
				if cfg.OnToggleWindow != nil {
					cfg.OnToggleWindow()
				}
			case cmdToggleTaskWindows:
				if cfg.OnToggleTaskWindows != nil {
					cfg.OnToggleTaskWindows()
				}
			case cmdQuit:
				if cfg.OnQuit != nil {
					cfg.OnQuit()
				}
				procPostQuitMessage.Call(0)
			}
			return 0
		case wmDestroy:
			procPostQuitMessage.Call(0)
			return 0
		}
		ret, _, _ := procDefWindowProcW.Call(h, uintptr(m), wp, lp)
		return ret
	})

	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   wndProc,
		hInstance:     hInst,
		lpszClassName: className,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	hwnd, _, _ = procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(className)), 0, 0, 0, 0, 0, 0, 0, hInst, 0)
	if hwnd == 0 {
		return
	}

	hIcon, owned := loadTrayIcon(hInst)
	if owned {
		defer procDestroyIcon.Call(hIcon)
	}
	nid := notifyIconDataW{
		cbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		hWnd:             hwnd,
		uID:              1,
		uFlags:           nifMessage | nifIcon | nifTip,
		uCallbackMessage: wmTrayIcon,
		hIcon:            hIcon,
	}
	tip := cfg.Tooltip
	if tip == "" {
		tip = "LocalMCP Go"
	}
	tipUTF16, _ := syscall.UTF16FromString(tip)
	copy(nid.szTip[:], tipUTF16)
	procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
	defer procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))

	go func() {
		<-ctx.Done()
		procPostMessageW.Call(hwnd, wmClose, 0, 0)
	}()

	var m msg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func showMenu(hwnd uintptr, cfg Config) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	addItem := func(id uintptr, label string) {
		u16, _ := syscall.UTF16PtrFromString(label)
		procAppendMenuW.Call(menu, mfString, id, uintptr(unsafe.Pointer(u16)))
	}
	addItem(cmdOpenAdmin, i18n.T("tray.open_admin"))
	addItem(cmdCopyMcpURL, i18n.T("tray.copy_mcp_url"))
	if cfg.OnToggleWindow != nil {
		label := i18n.T("tray.hide_window")
		if cfg.IsWindowVisible != nil && !cfg.IsWindowVisible() {
			label = i18n.T("tray.show_window")
		}
		addItem(cmdToggleWindow, label)
	}
	if cfg.OnToggleTaskWindows != nil {
		flags := uintptr(mfString)
		if cfg.IsHideTaskWindows != nil && cfg.IsHideTaskWindows() {
			flags |= mfChecked
		}
		u16, _ := syscall.UTF16PtrFromString(i18n.T("tray.hide_task_windows"))
		procAppendMenuW.Call(menu, flags, cmdToggleTaskWindows, uintptr(unsafe.Pointer(u16)))
	}
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	addItem(cmdQuit, i18n.T("tray.quit"))

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWnd.Call(hwnd)
	procTrackPopupMenu.Call(menu, tpmBottomAlign|tpmRightButton, uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)
	procPostMessageW.Call(hwnd, 0, 0, 0)
}

func loadTrayIcon(hInst uintptr) (uintptr, bool) {
	if len(trayIconPNG) > 0 {
		hIcon, _, _ := procCreateIconFromResourceEx.Call(
			uintptr(unsafe.Pointer(&trayIconPNG[0])),
			uintptr(len(trayIconPNG)),
			1,          // fIcon = TRUE
			0x00030000, // dwVer = 0x00030000
			32,
			32,
			0, // LR_DEFAULTCOLOR
		)
		if hIcon != 0 {
			return hIcon, true
		}
	}
	if hInst != 0 {
		if hIcon, _, _ := procLoadIconW.Call(hInst, 1); hIcon != 0 {
			return hIcon, false
		}
	}
	hIcon, _, _ := procLoadIconW.Call(0, idiApplication)
	return hIcon, false
}

func copyToClipboard(text string) {
	escaped := strings.ReplaceAll(text, "'", "''")
	_ = core.HideWindow(exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", "Set-Clipboard -Value '"+escaped+"'")).Run()
}
