//go:build windows

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var (
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	user32               = syscall.NewLazyDLL("user32.dll")
	procGetConsoleWindow = kernel32.NewProc("GetConsoleWindow")
	procShowWindow       = user32.NewProc("ShowWindow")
	procIsWindowVisible  = user32.NewProc("IsWindowVisible")
)

const (
	swHide    = 0
	swRestore = 9
)

// configureHiddenProcess prevents background CLI calls (like tailscale.exe) from flashing black cmd windows.
func configureHiddenProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}

// isConsoleVisible checks whether the attached Windows console window is currently shown.
func isConsoleVisible() bool {
	if err := procGetConsoleWindow.Find(); err != nil {
		return false
	}
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return false
	}
	if err := procIsWindowVisible.Find(); err != nil {
		return true
	}
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	return vis != 0
}

// setConsoleVisible shows or hides the black terminal window on Windows.
func setConsoleVisible(visible bool) bool {
	if err := procGetConsoleWindow.Find(); err != nil {
		return false
	}
	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		return false
	}
	if err := procShowWindow.Find(); err != nil {
		return false
	}
	if visible {
		procShowWindow.Call(hwnd, swRestore)
		return true
	}
	procShowWindow.Call(hwnd, swHide)
	return false
}

// openGUIWindow launches the local control center in a standalone native-feel Edge/Chrome --app window
// (using the existing default profile so zero new files are created on C:\), falling back to default browser.
func openGUIWindow(targetURL string) {
	candidates := []string{
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(os.Getenv("ProgramFiles"), "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(os.Getenv("ProgramFiles(x86)"), "Google", "Chrome", "Application", "chrome.exe"),
	}
	for _, bin := range candidates {
		if bin == "" {
			continue
		}
		if st, err := os.Stat(bin); err == nil && !st.IsDir() {
			cmd := exec.Command(bin, "--app="+targetURL, "--window-size=1020,820")
			configureHiddenProcess(cmd)
			if cmd.Start() == nil {
				return
			}
		}
	}

	fallback := exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	configureHiddenProcess(fallback)
	_ = fallback.Start()
}

// openExternalBrowser opens an external URL (such as Tailscale login/Funnel activation page) in the default browser.
func openExternalBrowser(targetURL string) {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	configureHiddenProcess(cmd)
	_ = cmd.Start()
}

// pickFolderNative opens the native Windows Explorer folder picker dialog without writing any temp files.
func pickFolderNative(description, initialDir string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	psScript := `[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
Add-Type -AssemblyName System.Windows.Forms
$top = New-Object System.Windows.Forms.Form
$top.TopMost = $true
$top.ShowInTaskbar = $false
$top.WindowState = 'Minimized'
$dlg = New-Object System.Windows.Forms.FolderBrowserDialog
$dlg.Description = $env:CCB_DLG_DESC
$dlg.ShowNewFolderButton = $true
if ($env:CCB_INIT_DIR -and (Test-Path -LiteralPath $env:CCB_INIT_DIR)) {
    $dlg.SelectedPath = $env:CCB_INIT_DIR
}
$res = $dlg.ShowDialog($top)
$top.Dispose()
if ($res -eq [System.Windows.Forms.DialogResult]::OK) {
    [Console]::Out.Write($dlg.SelectedPath)
}`

	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-Command", psScript)
	configureHiddenProcess(cmd)
	cmd.Env = append(os.Environ(),
		"CCB_DLG_DESC="+description,
		"CCB_INIT_DIR="+initialDir,
	)

	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return strings.TrimSpace(stdout.String()), nil
}
