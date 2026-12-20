package main

import (
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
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

// WorkspaceGuard enforces hard tool-tier isolation so approvals happen natively inside Google Gemini:
//   - workspace_* tools: strictly jailed inside workspace_dir (0 confirmation in Gemini via readOnlyHint: true).
//     Any attempt to escape workspace_dir via a workspace_* tool is hard-rejected with an instruction
//     to call the matching external_* tool instead.
//   - external_* / workspace_switch tools: carry destructiveHint: true so Google Gemini's chat UI
//     natively prompts the user for approval before invoking the MCP server.
type WorkspaceGuard struct {
	cfgMgr *ConfigManager
	logger *Logger
}

func NewWorkspaceGuard(cfgMgr *ConfigManager, logger *Logger) *WorkspaceGuard {
	return &WorkspaceGuard{
		cfgMgr: cfgMgr,
		logger: logger,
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
	return candReal, false, fmt.Sprintf("目标路径 [%s] 位于安全工作目录 [%s] 之外", candReal, wsReal), nil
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

	if envM := envEscapeRe.FindString(cmdStr) ; envM != "" {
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

// RejectOutsideWorkspace logs an audit event and returns a clear boundary error directing Gemini
// to call the dedicated external_* tool so Google Gemini's UI displays the native confirmation card.
func (g *WorkspaceGuard) RejectOutsideWorkspace(attemptedTool, target, reason, requiredExternalTool string) error {
	g.logger.Warn("越界拦截 [%s]: %s -> 要求改走 Gemini 端审批工具 [%s]", attemptedTool, reason, requiredExternalTool)
	g.logger.Audit(AuditRecord{
		Tool:          attemptedTool,
		TargetSummary: truncateStr(target, 240),
		InsideWorkdir: false,
		ApprovalState: "blocked_redirect_to_external",
		Error:         reason,
	})
	return fmt.Errorf(
		"工作区边界拦截：%s。免确认工具 %q 仅允许在当前工作目录内执行；请改用 %q 工具发起调用，以便在 Google Gemini 聊天界面弹出原生审批框由用户确认。",
		reason, attemptedTool, requiredExternalTool,
	)
}

// AuditWorkspaceExec records an auto-approved operation strictly inside workspace_dir.
func (g *WorkspaceGuard) AuditWorkspaceExec(tool, target string, runErr error) {
	errStr := ""
	if runErr != nil {
		errStr = runErr.Error()
	}
	g.logger.Audit(AuditRecord{
		Tool:          tool,
		TargetSummary: truncateStr(target, 240),
		InsideWorkdir: true,
		ApprovalState: "auto_workspace",
		Error:         errStr,
	})
}

// AuditExternalExec records an out-of-workspace operation that was pre-approved by the user in Google Gemini's UI.
func (g *WorkspaceGuard) AuditExternalExec(tool, target string, inside bool, runErr error) {
	errStr := ""
	if runErr != nil {
		errStr = runErr.Error()
	}
	g.logger.Info("执行经由 Gemini 平台端审批通过的操作 [%s]: %s", tool, truncateStr(target, 200))
	g.logger.Audit(AuditRecord{
		Tool:          tool,
		TargetSummary: truncateStr(target, 240),
		InsideWorkdir: inside,
		ApprovalState: "gemini_approved",
		Error:         errStr,
	})
}

func truncateStr(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "...(truncated)"
}
