package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Config stores all runtime settings strictly next to the executable (config.json).
type Config struct {
	ListenAddr               string `json:"listen_addr"`
	PublicURL                string `json:"public_url"`
	WorkspaceDir             string `json:"workspace_dir"`
	ClaudeConfigDir          string `json:"claude_config_dir"`
	AllowReadonlyClaudeHome  bool   `json:"allow_readonly_claude_home"`
	IsolateTempDir           bool   `json:"isolate_temp_dir"`
	StaticPairingPIN         string `json:"static_pairing_pin"`
	CommandTimeoutSec        int    `json:"command_timeout_sec"`
	WorkspaceReadOnlyHint    *bool  `json:"workspace_readonly_hint,omitempty"`
	AutoOpenGUI              *bool  `json:"auto_open_gui,omitempty"`
	HideConsoleWindow        bool   `json:"hide_console_window"`
	AutoStartTailscaleFunnel bool   `json:"auto_start_tailscale_funnel"`
	TailscaleFunnelPort      int    `json:"tailscale_funnel_port"`
	TailscalePath            string `json:"tailscale_path,omitempty"`
}

func (c Config) UseWorkspaceReadOnlyHint() bool {
	if c.WorkspaceReadOnlyHint == nil {
		return true
	}
	return *c.WorkspaceReadOnlyHint
}

func (c Config) ShouldAutoOpenGUI() bool {
	if c.AutoOpenGUI == nil {
		return true
	}
	return *c.AutoOpenGUI
}

func normalizeFunnelPort(p int) int {
	switch p {
	case 443, 8443, 10000:
		return p
	default:
		return 443
	}
}

// AppPaths anchors every generated file to BaseDir (the directory of the .exe)
// so nothing ever touches C:\Users\...\AppData or %TEMP%.
type AppPaths struct {
	BaseDir    string
	ConfigFile string
	AuthFile   string
	LogDir     string
	TempDir    string
}

func ResolveAppPaths() (*AppPaths, error) {
	exePath, err := os.Executable()
	if err != nil {
		exePath, err = filepath.Abs(os.Args[0])
		if err != nil {
			return nil, fmt.Errorf("resolve executable path: %w", err)
		}
	}
	if realExe, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = realExe
	}
	baseDir := filepath.Dir(exePath)

	paths := &AppPaths{
		BaseDir:    baseDir,
		ConfigFile: filepath.Join(baseDir, "config.json"),
		AuthFile:   filepath.Join(baseDir, "auth.json"),
		LogDir:     filepath.Join(baseDir, "logs"),
		TempDir:    filepath.Join(baseDir, "temp"),
	}
	if err := os.MkdirAll(paths.LogDir, 0700); err != nil {
		return nil, fmt.Errorf("create logs dir: %w", err)
	}
	if err := os.MkdirAll(paths.TempDir, 0700); err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	return paths, nil
}

type ConfigManager struct {
	mu    sync.RWMutex
	paths *AppPaths
	cfg   Config
}

func LoadOrInitConfig(paths *AppPaths) (*ConfigManager, bool, error) {
	defaultWorkspace := filepath.Join(paths.BaseDir, "workspace")
	defaultROHint := true
	defaultAutoGUI := true
	def := Config{
		ListenAddr:               "127.0.0.1:8765",
		PublicURL:                "",
		WorkspaceDir:             defaultWorkspace,
		ClaudeConfigDir:          "",
		AllowReadonlyClaudeHome:  true,
		IsolateTempDir:           true,
		StaticPairingPIN:         "",
		CommandTimeoutSec:        120,
		WorkspaceReadOnlyHint:    &defaultROHint,
		AutoOpenGUI:              &defaultAutoGUI,
		HideConsoleWindow:        false,
		AutoStartTailscaleFunnel: false,
		TailscaleFunnelPort:      443,
	}

	cm := &ConfigManager{
		paths: paths,
		cfg:   def,
	}

	data, err := os.ReadFile(paths.ConfigFile)
	created := false
	if err != nil {
		if os.IsNotExist(err) {
			_ = os.MkdirAll(defaultWorkspace, 0755)
			if saveErr := cm.Save(def); saveErr != nil {
				return nil, false, saveErr
			}
			created = true
		} else {
			return nil, false, fmt.Errorf("read config.json: %w", err)
		}
	} else {
		var loaded Config
		if err := json.Unmarshal(data, &loaded); err != nil {
			return nil, false, fmt.Errorf("parse config.json: %w", err)
		}
		if loaded.ListenAddr == "" {
			loaded.ListenAddr = def.ListenAddr
		}
		if loaded.WorkspaceDir == "" {
			loaded.WorkspaceDir = defaultWorkspace
		}
		if loaded.CommandTimeoutSec <= 0 {
			loaded.CommandTimeoutSec = def.CommandTimeoutSec
		}
		if loaded.WorkspaceReadOnlyHint == nil {
			ro := true
			loaded.WorkspaceReadOnlyHint = &ro
		}
		if loaded.AutoOpenGUI == nil {
			ag := true
			loaded.AutoOpenGUI = &ag
		}
		loaded.TailscaleFunnelPort = normalizeFunnelPort(loaded.TailscaleFunnelPort)
		cm.cfg = loaded
	}

	_ = os.MkdirAll(cm.Get().WorkspaceDir, 0755)
	return cm, created, nil
}

func (cm *ConfigManager) Get() Config {
	cm.mu.RLock()
	defer cm.mu.RUnlock()
	return cm.cfg
}

func (cm *ConfigManager) Save(next Config) error {
	if !filepath.IsAbs(next.WorkspaceDir) {
		next.WorkspaceDir = filepath.Join(cm.paths.BaseDir, next.WorkspaceDir)
	}
	next.WorkspaceDir = filepath.Clean(next.WorkspaceDir)
	if next.WorkspaceReadOnlyHint == nil {
		ro := true
		next.WorkspaceReadOnlyHint = &ro
	}
	if next.AutoOpenGUI == nil {
		ag := true
		next.AutoOpenGUI = &ag
	}
	next.TailscaleFunnelPort = normalizeFunnelPort(next.TailscaleFunnelPort)

	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	tmp := cm.paths.ConfigFile + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, cm.paths.ConfigFile); err != nil {
		return err
	}
	cm.mu.Lock()
	cm.cfg = next
	cm.mu.Unlock()
	return nil
}

// Logger writes human-readable server logs and JSONL audit trails inside BaseDir/logs/.
type Logger struct {
	mu      sync.Mutex
	logDir  string
	console bool
	memLogs []string
}

func NewLogger(logDir string, console bool) *Logger {
	return &Logger{
		logDir:  logDir,
		console: console,
		memLogs: make([]string, 0, 128),
	}
}

func (l *Logger) Info(format string, args ...any) {
	l.writeLine("INFO", fmt.Sprintf(format, args...))
}

func (l *Logger) Warn(format string, args ...any) {
	l.writeLine("WARN", fmt.Sprintf(format, args...))
}

func (l *Logger) Error(format string, args ...any) {
	l.writeLine("ERROR", fmt.Sprintf(format, args...))
}

func (l *Logger) writeLine(level, msg string) {
	now := time.Now()
	trimmed := strings.TrimSpace(msg)
	entry := fmt.Sprintf("[%s] [%s] %s", now.Format("2006-01-02 15:04:05"), level, trimmed)

	l.mu.Lock()
	defer l.mu.Unlock()

	l.memLogs = append(l.memLogs, entry)
	if len(l.memLogs) > 200 {
		l.memLogs = l.memLogs[len(l.memLogs)-200:]
	}

	if l.console {
		_, _ = os.Stdout.WriteString(entry + "\n")
	}
	dailyFile := filepath.Join(l.logDir, fmt.Sprintf("mcp-%s.log", now.Format("2006-01-02")))
	if f, err := os.OpenFile(dailyFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600); err == nil {
		_, _ = f.WriteString(entry + "\n")
		_ = f.Close()
	}
}

func (l *Logger) RecentLogs(limit int) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if limit <= 0 || limit > len(l.memLogs) {
		limit = len(l.memLogs)
	}
	start := len(l.memLogs) - limit
	out := make([]string, limit)
	copy(out, l.memLogs[start:])
	return out
}

type AuditRecord struct {
	Timestamp     string `json:"timestamp"`
	Tool          string `json:"tool"`
	TargetSummary string `json:"target_summary"`
	InsideWorkdir bool   `json:"inside_workdir"`
	ApprovalState string `json:"approval_state"` // "auto_workspace", "gemini_approved", "blocked_redirect_to_external"
	Error         string `json:"error,omitempty"`
}

func (l *Logger) Audit(rec AuditRecord) {
	if rec.Timestamp == "" {
		rec.Timestamp = time.Now().Format("2006-01-02 15:04:05")
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	auditFile := filepath.Join(l.logDir, "audit.jsonl")
	if f, err := os.OpenFile(auditFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600); err == nil {
		_, _ = f.Write(append(b, '\n'))
		_ = f.Close()
	}
}

func (l *Logger) RecentAudits(limit int) []AuditRecord {
	if limit <= 0 {
		limit = 30
	}
	l.mu.Lock()
	auditFile := filepath.Join(l.logDir, "audit.jsonl")
	l.mu.Unlock()

	f, err := os.Open(auditFile)
	if err != nil {
		return nil
	}
	defer f.Close()

	var all []AuditRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 16*1024), 512*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec AuditRecord
		if json.Unmarshal([]byte(line), &rec) == nil {
			all = append(all, rec)
		}
	}
	if len(all) > limit {
		all = all[len(all)-limit:]
	}
	// Reverse so newest appears first in GUI
	for i, j := 0, len(all)-1; i < j; i, j = i+1, j-1 {
		all[i], all[j] = all[j], all[i]
	}
	return all
}
