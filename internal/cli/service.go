package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
)

// RuntimeState is persisted to .mcp-artifacts/runtime-state.json for status/url/stop commands.
type RuntimeState struct {
	PID          int    `json:"pid"`
	Port         int    `json:"port"`
	Host         string `json:"host"`
	McpPath      string `json:"mcpPath"`
	LocalHTTPS   bool   `json:"localHttps,omitempty"`
	DeviceID     string `json:"deviceId"`
	SecretKey    string `json:"secretKey"`
	PublicMcpURL string `json:"publicMcpUrl"`
	AdminURL     string `json:"adminUrl"`
	TunnelMode   string `json:"tunnelMode"`
	StartedAt    string `json:"startedAt"`
}

func stateFile(workDir string) string {
	return filepath.Join(workDir, ".mcp-artifacts", "runtime-state.json")
}

// WriteRuntimeState saves running instance metadata.
func WriteRuntimeState(workDir string, st RuntimeState) error {
	p := stateFile(workDir)
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o600)
}

// ReadRuntimeState loads the last saved instance metadata.
func ReadRuntimeState(workDir string) (RuntimeState, error) {
	b, err := os.ReadFile(stateFile(workDir))
	if err != nil {
		return RuntimeState{}, err
	}
	var st RuntimeState
	return st, json.Unmarshal(b, &st)
}

// ClearRuntimeState removes the runtime-state.json file.
func ClearRuntimeState(workDir string) {
	_ = os.Remove(stateFile(workDir))
}

// StopRunningInstance stops a previously started daemon/background process.
func StopRunningInstance(workDir string) error {
	st, err := ReadRuntimeState(workDir)
	if err != nil {
		return fmt.Errorf("no running LocalMCP instance found in %s", workDir)
	}
	if st.PID > 0 {
		if runtime.GOOS == "windows" {
			_ = core.HideWindow(exec.Command("taskkill", "/PID", strconv.Itoa(st.PID), "/T", "/F")).Run()
		} else {
			if p, err := os.FindProcess(st.PID); err == nil {
				_ = p.Kill()
			}
		}
	}
	ClearRuntimeState(workDir)
	return nil
}

// InstallService registers LocalMCP to start at user login using the same autostart mechanism as /admin.
func InstallService(workDir string) (string, error) {
	return core.InstallAutostart(workDir)
}

// UninstallService removes the OS autostart registration.
func UninstallService() (string, error) {
	return core.UninstallAutostart()
}

// FormatUptime formats elapsed duration since ISO timestamp.
func FormatUptime(startedAt string) string {
	t, err := time.Parse(time.RFC3339, startedAt)
	if err != nil {
		return "-"
	}
	return time.Since(t).Round(time.Second).String()
}
