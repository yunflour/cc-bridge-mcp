package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// ResolveRealPath resolves symlinks/junctions even when leaf segments do not exist yet,
// preventing symlink-parent jailbreak attacks outside workspace_dir.
func ResolveRealPath(target string) (string, error) {
	abs, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)

	cur := abs
	var missingParts []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(missingParts) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missingParts[i])
			}
			return filepath.Clean(resolved), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			// Reached filesystem root without resolving
			return abs, nil
		}
		missingParts = append(missingParts, filepath.Base(cur))
		cur = parent
	}
}

// IsSubpath checks whether candidateReal is strictly equal to or nested inside rootReal.
func IsSubpath(rootReal, candidateReal string) bool {
	r := filepath.Clean(rootReal)
	c := filepath.Clean(candidateReal)
	if runtime.GOOS == "windows" {
		r = strings.ToLower(r)
		c = strings.ToLower(c)
	}
	if filepath.VolumeName(r) != filepath.VolumeName(c) {
		return false
	}
	rel, err := filepath.Rel(r, c)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

var (
	winDrivePathRe = regexp.MustCompile(`(?i)\b([a-z]:[\\/][^\s"'|&;<>()]+)`)
	uncPathRe      = regexp.MustCompile(`(\\\\[a-zA-Z0-9_.\-$]+\\[a-zA-Z0-9_.\-$\\]+)`)
	posixAbsPathRe = regexp.MustCompile(`(?:^|[\s"'=])(/(?:etc|usr|var|tmp|home|root|opt|mnt|proc|sys|dev)(?:/[^\s"'|&;<>()]*)?)`)
	parentDotDotRe = regexp.MustCompile(`(?:^|[\s"'\\/=+])\.\.(?:[\s"'\\/]|$)`)
	envEscapeRe    = regexp.MustCompile(`(?i)(%USERPROFILE%|%APPDATA%|%LOCALAPPDATA%|%WINDIR%|%SYSTEMROOT%|%PROGRAMDATA%|%PROGRAMFILES(?:\(X86\))?%|\$env:(?:USERPROFILE|APPDATA|LOCALAPPDATA|WINDIR|SYSTEMROOT|HOME|TEMP|TMP)|\$HOME\b|(?:^|[\s"'])~[\\/])`)
	globalSysCmdRe = regexp.MustCompile(`(?i)(?:^|[;&|]\s*|\b)(reg(?:\.exe)?\s+(?:add|delete|import|export|save|restore)|schtasks(?:\.exe)?\b|netsh(?:\.exe)?\b|sc(?:\.exe)?\s+(?:create|config|stop|delete)|shutdown(?:\.exe)?\b|restart-computer\b|stop-computer\b|diskpart(?:\.exe)?\b|format(?:\.exe)?\s+[a-z]:)`)
)

// WorkspaceGuard enforces:
//   - Inside workspace_dir => immediate auto-execution (0 confirmation)
//   - Outside workspace_dir => blocks until explicit user approval
type WorkspaceGuard struct {
	cfgMgr *ConfigManager
	logger *Logger

	mu        sync.Mutex
	approvals map[string]*ApprovalTicket
}

type ApprovalDecision int

const (
	DecisionPending ApprovalDecision = iota
	DecisionApproved
	DecisionDenied
	DecisionExpired
)

type ApprovalTicket struct {
	ID          string           `json:"id"`
	Operation   string           `json:"operation"`
	Target      string           `json:"target"`
	Reason      string           `json:"reason"`
	Workspace   string           `json:"workspace"`
	CreatedAt   time.Time        `json:"created_at"`
	ExpiresAt   time.Time        `json:"expires_at"`
	Decision    ApprovalDecision `json:"decision"`
	ResultJSON  string           `json:"result_json,omitempty"`
	ExecErr     string           `json:"exec_err,omitempty"`
	Completed   bool             `json:"completed"`
	decideCh    chan bool
	decideOnce  sync.Once
	onApproved  func() (string, error)
}

func NewWorkspaceGuard(cfgMgr *ConfigManager, logger *Logger) *WorkspaceGuard {
	return &WorkspaceGuard{
		cfgMgr:    cfgMgr,
		logger:    logger,
		approvals: make(map[string]*ApprovalTicket),
	}
}

func (g *WorkspaceGuard) WorkspaceRootReal() (string, error) {
	ws := g.cfgMgr.Get().WorkspaceDir
	if ws == "" {
		return "", fmt.Errorf("workspace_dir is not configured")
	}
	return ResolveRealPath(ws)
}

// CheckPath resolves userPath (relative paths resolve against workspace_dir)
// and determines if it stays strictly inside workspace_dir.
func (g *WorkspaceGuard) CheckPath(userPath string) (resolved string, inside bool, reason string, err error) {
	wsReal, err := g.WorkspaceRootReal()
	if err != nil {
		return "", false, "", err
	}
	candidate := strings.TrimSpace(userPath)
	if candidate == "" {
		return wsReal, true, "", nil
	}
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(wsReal, candidate)
	}
	candReal, err := ResolveRealPath(candidate)
	if err != nil {
		return "", false, "", err
	}
	if IsSubpath(wsReal, candReal) {
		return candReal, true, "", nil
	}
	return candReal, false, fmt.Sprintf("目标路径 [%s] 位于工作目录 [%s] 之外", candReal, wsReal), nil
}

// CheckShellCommand inspects both cwd and command tokens to detect any access outside workspace_dir.
func (g *WorkspaceGuard) CheckShellCommand(cmdStr, cwd string) (resolvedCwd string, inside bool, reason string, err error) {
	wsReal, err := g.WorkspaceRootReal()
	if err != nil {
		return "", false, "", err
	}
	if strings.TrimSpace(cwd) == "" {
		resolvedCwd = wsReal
	} else {
		cReal, ok, r, err := g.CheckPath(cwd)
		if err != nil {
			return "", false, "", err
		}
		resolvedCwd = cReal
		if !ok {
			return resolvedCwd, false, "命令执行目录超出工作区: " + r, nil
		}
	}

	var reasons []string

	for _, m := range winDrivePathRe.FindAllStringSubmatch(cmdStr, -1) {
		p := strings.TrimRight(m[1], `.,;)"'`)
		if pReal, err := ResolveRealPath(p); err == nil {
			if !IsSubpath(wsReal, pReal) {
				reasons = append(reasons, fmt.Sprintf("命令引用了外部磁盘路径: %s", pReal))
			}
		} else {
			reasons = append(reasons, fmt.Sprintf("命令引用了未解析磁盘路径: %s", p))
		}
	}

	if unc := uncPathRe.FindString(cmdStr); unc != "" {
		reasons = append(reasons, fmt.Sprintf("命令引用了网络共享路径: %s", unc))
	}

	for _, m := range posixAbsPathRe.FindAllStringSubmatch(cmdStr, -1) {
		p := strings.TrimSpace(m[1])
		if pReal, err := ResolveRealPath(p); err == nil && !IsSubpath(wsReal, pReal) {
			reasons = append(reasons, fmt.Sprintf("命令引用了系统绝对路径: %s", p))
		}
	}

	if parentDotDotRe.MatchString(cmdStr) {
		reasons = append(reasons, "命令包含上级目录跳转 (..)，可能越出工作目录边界")
	}

	if envM := envEscapeRe.FindString(cmdStr); envM != "" {
		reasons = append(reasons, fmt.Sprintf("命令引用了工作目录外的系统/用户环境变量 (%s)", strings.TrimSpace(envM)))
	}

	if sysM := globalSysCmdRe.FindString(cmdStr); sysM != "" {
		reasons = append(reasons, fmt.Sprintf("命令涉及系统级全局操作 (%s)", strings.TrimSpace(sysM)))
	}

	if len(reasons) > 0 {
		return resolvedCwd, false, strings.Join(reasons, "；"), nil
	}
	return resolvedCwd, true, "", nil
}

var pathLikeKeyNames = map[string]bool{
	"path": true, "file": true, "filepath": true, "filename": true,
	"file_path": true, "target_file": true, "source": true, "src": true,
	"dest": true, "destination": true, "dir": true, "directory": true,
	"folder": true, "cwd": true, "workdir": true, "working_directory": true,
	"root": true, "project_path": true, "repo_path": true,
}

// CheckArbitraryArgs recursively scans nested MCP tool arguments for paths escaping workspace_dir.
func (g *WorkspaceGuard) CheckArbitraryArgs(args map[string]any) (inside bool, reason string) {
	wsReal, err := g.WorkspaceRootReal()
	if err != nil {
		return false, "工作目录未就绪: " + err.Error()
	}
	var violations []string
	var walk func(key string, val any)
	walk = func(key string, val any) {
		switch v := val.(type) {
		case string:
			str := strings.TrimSpace(v)
			if str == "" {
				return
			}
			lowerKey := strings.ToLower(key)
			if pathLikeKeyNames[lowerKey] {
				// Skip HTTP(S) URLs
				if strings.HasPrefix(str, "http://") || strings.HasPrefix(str, "https://") {
					return
				}
				cand := str
				if !filepath.IsAbs(cand) {
					cand = filepath.Join(wsReal, cand)
				}
				if cReal, err := ResolveRealPath(cand); err != nil || !IsSubpath(wsReal, cReal) {
					violations = append(violations, fmt.Sprintf("参数 %s=%s 超出工作目录", key, str))
				}
				return
			}
			// Even on non-path keys, catch explicit external paths
			for _, m := range winDrivePathRe.FindAllStringSubmatch(str, -1) {
				if cReal, err := ResolveRealPath(m[1]); err != nil || !IsSubpath(wsReal, cReal) {
					violations = append(violations, fmt.Sprintf("参数 %s 包含外部路径 %s", key, m[1]))
				}
			}
			if uncPathRe.MatchString(str) {
				violations = append(violations, fmt.Sprintf("参数 %s 包含 UNC 路径", key))
			}
			if parentDotDotRe.MatchString(str) {
				violations = append(violations, fmt.Sprintf("参数 %s 包含 .. 上级路径引用", key))
			}
		case map[string]any:
			for k2, v2 := range v {
				walk(k2, v2)
			}
		case []any:
			for _, item := range v {
				walk(key, item)
			}
		}
	}
	for k, v := range args {
		walk(k, v)
	}
	if len(violations) > 0 {
		return false, strings.Join(violations, "；")
	}
	return true, ""
}

// RunWithApproval executes fn immediately if insideWorkspace is true.
// Otherwise it pops up a native Windows confirmation dialog (plus loopback web approval),
// waiting up to ApprovalSyncWaitSec inline before returning a pending approval receipt.
func (g *WorkspaceGuard) RunWithApproval(
	insideWorkspace bool,
	operation string,
	target string,
	reason string,
	fn func() (string, error),
) (output string, pendingTicket *ApprovalTicket, err error) {
	if insideWorkspace {
		out, runErr := fn()
		errStr := ""
		if runErr != nil {
			errStr = runErr.Error()
		}
		g.logger.Audit(AuditRecord{
			Tool:          operation,
			TargetSummary: truncateStr(target, 240),
			InsideWorkdir: true,
			ApprovalState: "auto_workspace",
			Error:         errStr,
		})
		return out, nil, runErr
	}

	cfg := g.cfgMgr.Get()
	wsReal, _ := g.WorkspaceRootReal()
	idBytes := make([]byte, 6)
	_, _ = rand.Read(idBytes)
	ticketID := "apr_" + hex.EncodeToString(idBytes)

	now := time.Now()
	ttl := time.Duration(cfg.ApprovalTTLSec) * time.Second
	ticket := &ApprovalTicket{
		ID:         ticketID,
		Operation:  operation,
		Target:     target,
		Reason:     reason,
		Workspace:  wsReal,
		CreatedAt:  now,
		ExpiresAt:  now.Add(ttl),
		Decision:   DecisionPending,
		decideCh:   make(chan bool, 1),
		onApproved: fn,
	}

	g.mu.Lock()
	g.approvals[ticketID] = ticket
	g.mu.Unlock()

	g.logger.Warn("拦截到工作目录外操作 [%s] (%s): %s -> 等待本机用户审批", ticketID, operation, reason)

	// Launch native OS popup dialog asynchronously so both native popup and local web admin UI can resolve it
	go func() {
		dialogTitle := "Claude-Bridge MCP 越界操作审批"
		dialogMsg := fmt.Sprintf(
			"检测到超出工作目录的操作请求，是否允许执行？\n\n"+
				"【操作类型】: %s\n"+
				"【目标详情】: %s\n"+
				"【拦截原因】: %s\n"+
				"【当前安全工作区】: %s\n\n"+
				"点击 [是(Y)] 允许本次执行；点击 [否(N)] 立即拒绝。",
			operation, truncateStr(target, 400), reason, wsReal,
		)
		approved, ok := showNativeApprovalDialog(dialogTitle, dialogMsg, ttl)
		if ok {
			g.ResolveTicket(ticketID, approved)
		}
	}()

	// Wait synchronously up to ApprovalSyncWaitSec so quick clicks complete in the exact same Gemini turn
	syncWait := time.Duration(cfg.ApprovalSyncWaitSec) * time.Second
	select {
	case approved := <-ticket.decideCh:
		// Re-buffer so GetTicket readers know it finished
		if !approved {
			g.logger.Audit(AuditRecord{
				Tool:          operation,
				TargetSummary: truncateStr(target, 240),
				InsideWorkdir: false,
				ApprovalState: "denied",
			})
			return "", nil, fmt.Errorf("用户拒绝了工作目录外的操作请求 (%s: %s)", operation, reason)
		}
		g.mu.Lock()
		resJSON := ticket.ResultJSON
		execErr := ticket.ExecErr
		g.mu.Unlock()
		if execErr != "" {
			return "", nil, fmt.Errorf("%s", execErr)
		}
		return resJSON, nil, nil

	case <-time.After(syncWait):
		g.logger.Audit(AuditRecord{
			Tool:          operation,
			TargetSummary: truncateStr(target, 240),
			InsideWorkdir: false,
			ApprovalState: "pending",
		})
		return "", ticket, nil
	}
}

func (g *WorkspaceGuard) ResolveTicket(ticketID string, approve bool) bool {
	g.mu.Lock()
	ticket, exists := g.approvals[ticketID]
	if !exists {
		g.mu.Unlock()
		return false
	}
	if time.Now().After(ticket.ExpiresAt) && ticket.Decision == DecisionPending {
		ticket.Decision = DecisionExpired
		ticket.Completed = true
		g.mu.Unlock()
		return false
	}
	g.mu.Unlock()

	resolvedNow := false
	ticket.decideOnce.Do(func() {
		resolvedNow = true
		if approve {
			out, err := ticket.onApproved()
			g.mu.Lock()
			ticket.Decision = DecisionApproved
			ticket.ResultJSON = out
			if err != nil {
				ticket.ExecErr = err.Error()
			}
			ticket.Completed = true
			g.mu.Unlock()

			errStr := ""
			if err != nil {
				errStr = err.Error()
			}
			g.logger.Audit(AuditRecord{
				Tool:          ticket.Operation,
				TargetSummary: truncateStr(ticket.Target, 240),
				InsideWorkdir: false,
				ApprovalState: "approved",
				Error:         errStr,
			})
		} else {
			g.mu.Lock()
			ticket.Decision = DecisionDenied
			ticket.Completed = true
			g.mu.Unlock()
		}
		ticket.decideCh <- approve
	})
	return resolvedNow
}

func (g *WorkspaceGuard) GetTicket(ticketID string) (*ApprovalTicket, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	t, ok := g.approvals[ticketID]
	if !ok {
		return nil, false
	}
	if t.Decision == DecisionPending && time.Now().After(t.ExpiresAt) {
		t.Decision = DecisionExpired
		t.Completed = true
	}
	cp := *t
	return &cp, true
}

func (g *WorkspaceGuard) ListPendingTickets() []ApprovalTicket {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	var out []ApprovalTicket
	for _, t := range g.approvals {
		if t.Decision == DecisionPending {
			if now.After(t.ExpiresAt) {
				t.Decision = DecisionExpired
				t.Completed = true
				continue
			}
			out = append(out, *t)
		}
	}
	return out
}

func truncateStr(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "...(truncated)"
}

// Unused import guard for os when needed
var _ = os.PathSeparator
