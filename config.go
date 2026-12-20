package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Config stores all runtime settings strictly next to the executable (config.json).
type Config struct {
	ListenAddr              string `json:"listen_addr"`
	PublicURL               string `json:"public_url"`
	WorkspaceDir            string `json:"workspace_dir"`
	ClaudeConfigDir         string `json:"claude_config_dir"`
	AllowReadonlyClaudeHome bool   `json:"allow_readonly_claude_home"`
	IsolateTempDir          bool   `json:"isolate_temp_dir"`
	StaticPairingPIN        string `json:"static_pairing_pin"`
	CommandTimeoutSec       int    `json:"command_timeout_sec"`
	WorkspaceReadOnlyHint   *bool  `json:"workspace_readonly_hint,omitempty"`
}

func (c Config) UseWorkspaceReadOnlyHint() bool {
	if c.WorkspaceReadOnlyHint == nil {
		return true
	}
	return *c.WorkspaceReadOnlyHint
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
	def := Config{
		ListenAddr:              "127.0.0.1:8765",
		PublicURL:               "",
		WorkspaceDir:            defaultWorkspace,
		ClaudeConfigDir:         "", // empty = auto-detect CLAUDE_CONFIG_DIR or ~/.claude read-only
		AllowReadonlyClaudeHome: true,
		IsolateTempDir:          true,
		StaticPairingPIN:        "",
		CommandTimeoutSec:       120,
		WorkspaceReadOnlyHint:   &defaultROHint,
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
		cm.cfg = loaded
	}

	// Ensure workspace directory exists if inside BaseDir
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
}

func NewLogger(logDir string, console bool) *Logger {
	return &Logger{logDir: logDir, console: console}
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
	line := fmt.Sprintf("[%s] [%s] %s\n", now.Format("2006-01-02 15:04:05"), level, msg)

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.console {
		_, _ = os.Stdout.WriteString(line)
	}
	dailyFile := filepath.Join(l.logDir, fmt.Sprintf("mcp-%s.log", now.Format("2006-01-02")))
	if f, err := os.OpenFile(dailyFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600); err == nil {
		_, _ = f.WriteString(line)
		_ = f.Close()
	}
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
		rec.Timestamp = time.Now().Format(time.RFC3339)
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
