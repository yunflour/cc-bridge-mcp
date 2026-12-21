//go:build windows

package core

import (
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

const (
	swShowNormal             = 1
	swShow                   = 5
	swRestore                = 9
	gaRootOwner              = 3
	consoleWindowClassName   = "ConsoleWindowClass"
	createNewConsole         = 0x00000010
	createUnicodeEnvironment = 0x00000400
	stdInputHandle           = ^uintptr(10 - 1)
	stdOutputHandle          = ^uintptr(11 - 1)
	stdErrorHandle           = ^uintptr(12 - 1)
)

var (
	consoleKernel32          = syscall.NewLazyDLL("kernel32.dll")
	consoleUser32            = syscall.NewLazyDLL("user32.dll")
	procGetConsoleWindow     = consoleKernel32.NewProc("GetConsoleWindow")
	procAllocConsole         = consoleKernel32.NewProc("AllocConsole")
	procFreeConsole          = consoleKernel32.NewProc("FreeConsole")
	procSetStdHandle         = consoleKernel32.NewProc("SetStdHandle")
	procShowWindow           = consoleUser32.NewProc("ShowWindow")
	procIsWindowVisible      = consoleUser32.NewProc("IsWindowVisible")
	procIsIconic             = consoleUser32.NewProc("IsIconic")
	procSetForegroundConsole = consoleUser32.NewProc("SetForegroundWindow")
	procGetAncestor          = consoleUser32.NewProc("GetAncestor")
	procGetClassNameW        = consoleUser32.NewProc("GetClassNameW")

	windowHookMu    sync.RWMutex
	windowHookFn    func(hidden bool)
	consoleWindowMu sync.Mutex
	managedStdFiles []*os.File
)

// SetWindowVisibilityHook registers the process-level callback invoked when HideWindow changes from /admin.
func SetWindowVisibilityHook(fn func(hidden bool)) {
	windowHookMu.Lock()
	windowHookFn = fn
	windowHookMu.Unlock()
}

// ApplyConsoleWindowHidden invokes the registered console window visibility hook if configured.
func ApplyConsoleWindowHidden(hidden bool) {
	windowHookMu.RLock()
	fn := windowHookFn
	windowHookMu.RUnlock()
	if fn != nil {
		fn(hidden)
	}
}

func consoleWindowClass(hwnd uintptr) string {
	if hwnd == 0 {
		return ""
	}
	var buf [64]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

// resolveConsoleDisplayWindow resolves the real visible window for a console HWND.
// For classic conhost.exe (ConsoleWindowClass), it returns (hwnd, true).
// For Windows Terminal / ConPTY (PseudoConsoleWindow), it returns (GA_ROOTOWNER, false)
// when an owner window exists, or (0, false) otherwise.
func resolveConsoleDisplayWindow(hwnd uintptr) (uintptr, bool) {
	if hwnd == 0 {
		return 0, false
	}
	if consoleWindowClass(hwnd) == consoleWindowClassName {
		return hwnd, true
	}
	owner, _, _ := procGetAncestor.Call(hwnd, gaRootOwner)
	if owner != 0 && owner != hwnd {
		return owner, false
	}
	return 0, false
}

func isConsoleHandle(h syscall.Handle) bool {
	if h == 0 || h == syscall.InvalidHandle {
		return false
	}
	var mode uint32
	return syscall.GetConsoleMode(h, &mode) == nil
}

// IsConsoleWindowVisible reports whether the current process has a visible Windows console window.
func IsConsoleWindowVisible() bool {
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return false
	}
	target, classic := resolveConsoleDisplayWindow(hwnd)
	if target == 0 {
		// Attached to a ConPTY console without a separate owner HWND.
		return !classic
	}
	vis, _, _ := procIsWindowVisible.Call(target)
	return vis != 0
}

// SetConsoleWindowVisible shows or hides the current process's Windows console window.
// For classic conhost.exe windows, it uses ShowWindow(SW_HIDE/SW_SHOW).
// For Windows Terminal / ConPTY (PseudoConsoleWindow), ShowWindow on the pseudo-console
// is a no-op and hiding the owner WindowsTerminal window would hide unrelated tabs, so
// hiding detaches via FreeConsole (closing only this process's tab/window) and showing
// allocates a fresh console on demand and rebinds standard handles.
// Returns (visible, allocated).
func SetConsoleWindowVisible(visible bool) (bool, bool) {
	consoleWindowMu.Lock()
	defer consoleWindowMu.Unlock()

	hwnd, _, _ := procGetConsoleWindow.Call()
	allocated := false
	if !visible {
		if hwnd == 0 {
			return false, false
		}
		if consoleWindowClass(hwnd) == consoleWindowClassName {
			procShowWindow.Call(hwnd, swHide)
			return false, false
		}
		// Detach from ConPTY / Windows Terminal cleanly: rebind any console stdio handles
		// to NUL and close the old console handles before FreeConsole so OpenConsole closes
		// only this process's tab without affecting other open Windows Terminal tabs.
		prevManaged := managedStdFiles
		managedStdFiles = nil
		var toClose []*os.File
		if devNullOut, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0); err == nil {
			usedOut := false
			if os.Stdout != nil && isConsoleHandle(syscall.Handle(os.Stdout.Fd())) {
				toClose = append(toClose, os.Stdout)
				os.Stdout = devNullOut
				procSetStdHandle.Call(stdOutputHandle, devNullOut.Fd())
				usedOut = true
			}
			if os.Stderr != nil && isConsoleHandle(syscall.Handle(os.Stderr.Fd())) {
				if len(toClose) == 0 || toClose[len(toClose)-1] != os.Stderr {
					toClose = append(toClose, os.Stderr)
				}
				os.Stderr = devNullOut
				procSetStdHandle.Call(stdErrorHandle, devNullOut.Fd())
				usedOut = true
			}
			if usedOut {
				managedStdFiles = append(managedStdFiles, devNullOut)
			} else {
				_ = devNullOut.Close()
			}
		}
		if devNullIn, err := os.OpenFile(os.DevNull, os.O_RDONLY, 0); err == nil {
			if os.Stdin != nil && isConsoleHandle(syscall.Handle(os.Stdin.Fd())) {
				toClose = append(toClose, os.Stdin)
				os.Stdin = devNullIn
				procSetStdHandle.Call(stdInputHandle, devNullIn.Fd())
				managedStdFiles = append(managedStdFiles, devNullIn)
			} else {
				_ = devNullIn.Close()
			}
		}
		for _, f := range toClose {
			_ = f.Close()
		}
		for _, f := range prevManaged {
			if f != os.Stdin && f != os.Stdout && f != os.Stderr {
				_ = f.Close()
			}
		}
		procFreeConsole.Call()
		return false, false
	}
	if hwnd == 0 {
		ret, _, _ := procAllocConsole.Call()
		if ret == 0 {
			// A process launched with CREATE_NO_WINDOW is attached to a windowless console,
			// so AllocConsole fails with ERROR_ACCESS_DENIED until FreeConsole detaches it.
			procFreeConsole.Call()
			ret, _, _ = procAllocConsole.Call()
		}
		if ret != 0 {
			allocated = true
			prevManaged := managedStdFiles
			managedStdFiles = nil
			if out, err := os.OpenFile("CONOUT$", os.O_RDWR, 0); err == nil {
				os.Stdout = out
				os.Stderr = out
				procSetStdHandle.Call(stdOutputHandle, out.Fd())
				procSetStdHandle.Call(stdErrorHandle, out.Fd())
				managedStdFiles = append(managedStdFiles, out)
			}
			if in, err := os.OpenFile("CONIN$", os.O_RDWR, 0); err == nil {
				os.Stdin = in
				procSetStdHandle.Call(stdInputHandle, in.Fd())
				managedStdFiles = append(managedStdFiles, in)
			}
			for _, f := range prevManaged {
				if f != os.Stdin && f != os.Stdout && f != os.Stderr {
					_ = f.Close()
				}
			}
			hwnd, _, _ = procGetConsoleWindow.Call()
		}
	}
	if hwnd == 0 {
		return false, allocated
	}
	target, _ := resolveConsoleDisplayWindow(hwnd)
	if target == 0 {
		return true, allocated
	}
	iconic, _, _ := procIsIconic.Call(target)
	if iconic != 0 {
		procShowWindow.Call(target, swRestore)
	} else {
		procShowWindow.Call(target, swShow)
		if vis, _, _ := procIsWindowVisible.Call(target); vis == 0 {
			// When launched with STARTF_USESHOWWINDOW=SW_HIDE, the first ShowWindow call
			// honors the startup flag; a second SW_SHOW actually makes the window visible.
			procShowWindow.Call(target, swShow)
		}
	}
	procSetForegroundConsole.Call(target)
	return true, allocated
}

// StartRestartProcess launches the replacement LocalMCP process on restart / self-update.
// When hideWindow is false, it creates a fresh visible console window with default console stdio
// so the restarted process always displays its window normally instead of disappearing.
func StartRestartProcess(exe string, args []string, workDir string, env []string, hideWindow bool) (int, error) {
	if hideWindow {
		c := HideWindow(exec.Command(exe, args...))
		c.Dir = workDir
		c.Env = env
		if err := c.Start(); err != nil {
			return 0, err
		}
		return c.Process.Pid, nil
	}

	appName, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return 0, err
	}
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, syscall.EscapeArg(exe))
	for _, a := range args {
		parts = append(parts, syscall.EscapeArg(a))
	}
	cmdUTF16, err := syscall.UTF16FromString(strings.Join(parts, " "))
	if err != nil {
		return 0, err
	}

	var dirPtr *uint16
	if workDir != "" {
		dirPtr, err = syscall.UTF16PtrFromString(workDir)
		if err != nil {
			return 0, err
		}
	}

	flags := uint32(createNewConsole)
	var envPtr *uint16
	if len(env) > 0 {
		var block []uint16
		for _, kv := range env {
			if kv == "" {
				continue
			}
			block = append(block, utf16.Encode([]rune(kv))...)
			block = append(block, 0)
		}
		if len(block) > 0 {
			block = append(block, 0)
			envPtr = &block[0]
			flags |= createUnicodeEnvironment
		}
	}

	si := &syscall.StartupInfo{
		Cb:         uint32(unsafe.Sizeof(syscall.StartupInfo{})),
		Flags:      startfUseShowWindow,
		ShowWindow: swShowNormal,
	}
	var pi syscall.ProcessInformation
	if err := syscall.CreateProcess(appName, &cmdUTF16[0], nil, nil, false, flags, envPtr, dirPtr, si, &pi); err != nil {
		return 0, err
	}
	_ = syscall.CloseHandle(pi.Thread)
	_ = syscall.CloseHandle(pi.Process)
	return int(pi.ProcessId), nil
}
