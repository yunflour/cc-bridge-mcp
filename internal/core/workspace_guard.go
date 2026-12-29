// Copyright 2026 Tong Li (ssesweb) & cc-bridge-mcp contributors
// Licensed under the Apache License, Version 2.0.
// Modified for cc-bridge-mcp: hard workspace boundary enforcement + Google Gemini native approval routing.

package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

var (
	guardWinDrivePathRe = regexp.MustCompile(`(?i)\b([a-z]:[\\/][^\s"'|&;<>()]+)`)
	guardUNCPathRe      = regexp.MustCompile(`(\\\\[a-zA-Z0-9_.\-$]+\\[a-zA-Z0-9_.\-$\\]+)`)
	guardPosixAbsPathRe = regexp.MustCompile(`(?:^|[\s"'=])(/(?:etc|usr|var|tmp|home|root|opt|mnt|proc|sys|dev)(?:/[^\s"'|&;<>()]*)?)`)
	guardParentDotDotRe = regexp.MustCompile(`(?:^|[\s"'\\/=+])\.\.(?:[\s"'\\/]|$)`)
	guardEnvEscapeRe    = regexp.MustCompile(`(?i)(%USERPROFILE%|%APPDATA%|%LOCALAPPDATA%|%WINDIR%|%SYSTEMROOT%|%PROGRAMDATA%|%PROGRAMFILES(?:\(X86\))?%|\$env:(?:USERPROFILE|APPDATA|LOCALAPPDATA|WINDIR|SYSTEMROOT|HOME|TEMP|TMP)|\$HOME\b|(?:^|[\s"'])~[\\/])`)
	guardGlobalSysCmdRe = regexp.MustCompile(`(?i)(?:^|[;&|]\s*|\b)(reg(?:\.exe)?\s+(?:add|delete|import|export|save|restore)|schtasks(?:\.exe)?\b|netsh(?:\.exe)?\b|sc(?:\.exe)?\s+(?:create|config|stop|delete)|shutdown(?:\.exe)?\b|restart-computer\b|stop-computer\b|diskpart(?:\.exe)?\b|format(?:\.exe)?\s+[a-z]:)`)

	guardPathLikeKeys = map[string]bool{
		"path": true, "file": true, "filepath": true, "filename": true,
		"file_path": true, "target_file": true, "source": true, "src": true,
		"dest": true, "destination": true, "dir": true, "directory": true,
		"folder": true, "cwd": true, "workdir": true, "working_directory": true,
		"root": true, "project_path": true, "repo_path": true,
	}
)

// ResolveRealPathAny resolves symlinks/junctions even when leaf path segments do not exist yet.
func ResolveRealPathAny(target string) (string, error) {
	expanded := ExpandHome(strings.TrimSpace(target))
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", err
	}
	return resolveNonExistentPath(filepath.Clean(abs))
}

// IsInsideAnyRoot checks whether realCandidate (after resolving symlinks, junctions, and Windows 8.3 short names)
// is strictly inside at least one of AllowedRoots.
func IsInsideAnyRoot(roots []string, realCandidate string) bool {
	trimmed := strings.TrimSpace(realCandidate)
	if trimmed == "" {
		return false
	}
	cand, err := ResolveRealPathAny(trimmed)
	if err != nil {
		return false
	}
	cand = filepath.Clean(StripWindowsVerbatimPrefix(cand))
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		realRoot, err := ResolveRealPathAny(r)
		if err != nil {
			continue
		}
		realRoot = filepath.Clean(StripWindowsVerbatimPrefix(realRoot))
		if IsPathInside(realRoot, cand) {
			return true
		}
	}
	return false
}

// ResolveExternalApprovedPath validates a path for Gemini-approved out-of-workspace tools (external_fs / external_shell).
// It permits paths outside AllowedRoots while STILL strictly protecting LocalMCP's own private .env/.mcp-artifacts/.mcp-audit secrets!
func (rc *RuntimeConfig) ResolveExternalApprovedPath(inputPath string, mustExist bool) (string, error) {
	s := rc.State()
	raw := strings.TrimSpace(inputPath)
	if raw == "" {
		if len(s.AllowedRoots) > 0 {
			raw = s.AllowedRoots[0]
		} else {
			raw = s.Cwd
		}
	}
	expanded := ExpandHome(raw)
	if !filepath.IsAbs(expanded) {
		base := s.Cwd
		if len(s.AllowedRoots) > 0 && s.AllowedRoots[0] != "" {
			base = s.AllowedRoots[0]
		}
		expanded = filepath.Join(base, expanded)
	}
	candidate, err := filepath.Abs(expanded)
	if err != nil {
		return "", err
	}
	if err := rc.assertPublicPath(candidate); err != nil {
		return "", err
	}
	if mustExist {
		if _, err := os.Stat(candidate); err != nil {
			return "", err
		}
	}
	resolved, err := resolveNonExistentPath(candidate)
	if err != nil {
		return "", err
	}
	if err := rc.assertPublicPath(resolved); err != nil {
		return "", err
	}
	if rc.IsSensitivePathGuarded(candidate) || rc.IsSensitivePathGuarded(resolved) {
		return "", errors.New("access denied: sensitive credential/browser path protected by SENSITIVE_PATH_GUARD")
	}
	return resolved, nil
}

// CheckShellInsideWorkspace inspects a shell command string (or argv) when GeminiNativeApproval is enabled.
// If any path/env/system token escapes AllowedRoots, it returns a descriptive error directing Gemini to call external_shell.
func (rc *RuntimeConfig) CheckShellInsideWorkspace(cmdStr string) error {
	s := rc.State()
	if !s.GeminiNativeApproval {
		return nil
	}
	roots := s.AllowedRoots
	if len(roots) == 0 {
		return fmt.Errorf("当前未配置安全工作目录；请改用 external_shell 或 workspace_switch 在 Google Gemini 界面审批执行")
	}

	var reasons []string

	for _, m := range guardWinDrivePathRe.FindAllStringSubmatch(cmdStr, -1) {
		p := strings.TrimRight(m[1], `.,;)"'`)
		if pReal, err := ResolveRealPathAny(p); err == nil {
			if !IsInsideAnyRoot(roots, pReal) {
				reasons = append(reasons, fmt.Sprintf("命令引用了工作区外路径: %s", pReal))
			}
		}
	}

	if unc := guardUNCPathRe.FindString(cmdStr); unc != "" {
		reasons = append(reasons, fmt.Sprintf("命令引用了网络共享路径: %s", unc))
	}

	if runtime.GOOS != "windows" {
		for _, m := range guardPosixAbsPathRe.FindAllStringSubmatch(cmdStr, -1) {
			p := strings.TrimSpace(m[1])
			if pReal, err := ResolveRealPathAny(p); err == nil && !IsInsideAnyRoot(roots, pReal) {
				reasons = append(reasons, fmt.Sprintf("命令引用了工作区外系统路径: %s", p))
			}
		}
	}

	if guardParentDotDotRe.MatchString(cmdStr) {
		reasons = append(reasons, "命令包含上级目录跳转 (..)，可能越出工作目录边界")
	}

	if envM := guardEnvEscapeRe.FindString(cmdStr); envM != "" {
		reasons = append(reasons, fmt.Sprintf("命令引用了工作目录外的用户/系统环境变量 (%s)", strings.TrimSpace(envM)))
	}

	if sysM := guardGlobalSysCmdRe.FindString(cmdStr); sysM != "" {
		reasons = append(reasons, fmt.Sprintf("命令涉及系统全局操作 (%s)", strings.TrimSpace(sysM)))
	}

	if len(reasons) > 0 {
		return fmt.Errorf(
			"工作区边界拦截：%s。免确认终端工具仅限在工作目录 (%s) 内执行；请改调 external_shell 工具，以便在 Google Gemini 聊天界面弹出原生审批框由用户确认。",
			strings.Join(reasons, "；"),
			strings.Join(roots, ", "),
		)
	}
	return nil
}

// CheckArbitraryArgsInsideWorkspace recursively inspects MCP tool arguments (e.g. for upstream sub-MCP calls)
// when GeminiNativeApproval is enabled, blocking any path escaping AllowedRoots and redirecting to external_sub_mcp.
func (rc *RuntimeConfig) CheckArbitraryArgsInsideWorkspace(args map[string]any) error {
	s := rc.State()
	if !s.GeminiNativeApproval || len(args) == 0 {
		return nil
	}
	roots := s.AllowedRoots
	defaultBase := s.Cwd
	if len(roots) > 0 && roots[0] != "" {
		defaultBase = roots[0]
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
			if guardPathLikeKeys[lowerKey] {
				if strings.Contains(str, "://") {
					return
				}
				cand := ExpandHome(str)
				if !filepath.IsAbs(cand) {
					cand = filepath.Join(defaultBase, cand)
				}
				if cReal, err := ResolveRealPathAny(cand); err != nil || !IsInsideAnyRoot(roots, cReal) {
					violations = append(violations, fmt.Sprintf("参数 %s=%s 超出工作目录", key, str))
				}
				return
			}
			for _, m := range guardWinDrivePathRe.FindAllStringSubmatch(str, -1) {
				if cReal, err := ResolveRealPathAny(m[1]); err != nil || !IsInsideAnyRoot(roots, cReal) {
					violations = append(violations, fmt.Sprintf("参数 %s 包含外部路径 %s", key, m[1]))
				}
			}
			if guardUNCPathRe.MatchString(str) {
				violations = append(violations, fmt.Sprintf("参数 %s 包含 UNC 路径", key))
			}
			if guardParentDotDotRe.MatchString(str) {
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
		return fmt.Errorf(
			"工作区边界拦截：%s。免确认子 MCP 工具仅允许在工作目录内操作；请改调 external_sub_mcp 工具，以便在 Google Gemini 聊天界面弹出原生审批框由用户确认。",
			strings.Join(violations, "；"),
		)
	}
	return nil
}

// WrapWorkspacePathError enriches outside-AllowedRoots errors with clear instructions to call external_fs or workspace_switch
// when GeminiNativeApproval is enabled.
func (rc *RuntimeConfig) WrapWorkspacePathError(err error) error {
	if err == nil {
		return nil
	}
	if rc != nil && rc.State().GeminiNativeApproval && strings.Contains(err.Error(), "outside LOCAL_CONTROL_ROOTS") {
		return fmt.Errorf("%w — 免确认工具仅限在当前安全工作目录内执行；如需访问工作目录之外的路径，请改调 external_fs（或调用 workspace_switch 切换工作目录），以便在 Google Gemini 聊天界面弹出原生确认框审批", err)
	}
	return err
}
