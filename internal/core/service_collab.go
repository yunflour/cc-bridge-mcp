package core

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/x500x/local-mcp-go/internal/i18n"
)

// CollabNode represents a peer LocalMCP node in a multi-machine mesh.
type CollabNode struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Icon     string `json:"icon,omitempty"`
	Platform string `json:"platform,omitempty"`
	AddedAt  string `json:"addedAt,omitempty"`
}

// ListCollabNodes reads saved peer nodes from artifactDir/collab-nodes.json.
func ListCollabNodes(artifactDir string) []CollabNode {
	p := filepath.Join(artifactDir, "collab-nodes.json")
	b, err := os.ReadFile(p)
	if err != nil {
		return []CollabNode{}
	}
	var nodes []CollabNode
	if json.Unmarshal(b, &nodes) != nil || nodes == nil {
		return []CollabNode{}
	}
	return nodes
}

// SaveCollabNodes persists peer nodes to artifactDir/collab-nodes.json.
func SaveCollabNodes(artifactDir string, nodes []CollabNode) error {
	p := filepath.Join(artifactDir, "collab-nodes.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(nodes, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o600)
}

func autostartUnitPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "windows":
		appData := os.Getenv("APPDATA")
		if appData == "" {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
		return filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", "LocalMCP-Go.vbs"), nil
	case "darwin":
		return filepath.Join(home, "Library", "LaunchAgents", "com.x500x.localmcp.plist"), nil
	default:
		return filepath.Join(home, ".config", "systemd", "user", "localmcp-go.service"), nil
	}
}

// AutostartStatus reports whether the OS login autostart entry is installed.
func AutostartStatus() map[string]any {
	p, err := autostartUnitPath()
	if err != nil {
		return map[string]any{"installed": false, "platform": runtime.GOOS}
	}
	_, statErr := os.Stat(p)
	return map[string]any{
		"installed": statErr == nil,
		"path":      p,
		"platform":  runtime.GOOS,
	}
}

// InstallAutostart registers LocalMCP Go to launch automatically at OS login.
func InstallAutostart(workDir string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	p, err := autostartUnitPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "windows":
		vbsWorkDir := strings.ReplaceAll(workDir, `"`, `""`)
		vbsExe := strings.ReplaceAll(exe, `"`, `""`)
		vbs := fmt.Sprintf("Set WshShell = CreateObject(\"WScript.Shell\")\r\nWshShell.CurrentDirectory = \"%s\"\r\nWshShell.Run \"\"\"%s\"\" tray --hide-window\", 0, False\r\n", vbsWorkDir, vbsExe)
		if err := os.WriteFile(p, []byte(vbs), 0o644); err != nil {
			return "", err
		}
		return i18n.T("autostart.installed.windows", p), nil
	case "darwin":
		plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>com.x500x.localmcp</string>
<key>ProgramArguments</key><array><string>%s</string><string>start</string><string>--no-open</string></array>
<key>WorkingDirectory</key><string>%s</string>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
</dict></plist>
`, html.EscapeString(exe), html.EscapeString(workDir))
		if err := os.WriteFile(p, []byte(plist), 0o644); err != nil {
			return "", err
		}
		_ = exec.Command("launchctl", "load", p).Run()
		return i18n.T("autostart.installed.macos", p), nil
	default:
		unit := fmt.Sprintf("[Unit]\nDescription=LocalMCP Go Server\nAfter=network.target\n\n[Service]\nType=simple\nWorkingDirectory=%q\nExecStart=%q start --no-open\nRestart=on-failure\n\n[Install]\nWantedBy=default.target\n", workDir, exe)
		if err := os.WriteFile(p, []byte(unit), 0o644); err != nil {
			return "", err
		}
		_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
		_ = exec.Command("systemctl", "--user", "enable", "--now", "localmcp-go.service").Run()
		return i18n.T("autostart.installed.linux", p), nil
	}
}

// UninstallAutostart removes the OS login autostart entry.
func UninstallAutostart() (string, error) {
	p, err := autostartUnitPath()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "windows":
		_ = HideWindow(exec.Command("schtasks", "/Delete", "/TN", "LocalMCP-Go", "/F")).Run()
	case "darwin":
		_ = exec.Command("launchctl", "unload", p).Run()
	case "linux":
		_ = exec.Command("systemctl", "--user", "disable", "--now", "localmcp-go.service").Run()
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	return i18n.T("autostart.uninstalled"), nil
}

// CheckUpstreamRelease queries GitHub Releases via the unified self-updater.
func CheckUpstreamRelease(ctx context.Context) SelfUpdateStatus {
	return CheckSelfUpdate(ctx)
}
