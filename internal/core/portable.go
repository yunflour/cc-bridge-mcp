// Copyright 2026 Tong Li (ssesweb) & cc-bridge-mcp contributors
// Licensed under the Apache License, Version 2.0.
// Modified for cc-bridge-mcp: portable exe-directory runtime anchoring & zero C-drive pollution.

package core

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// IsTestBinary reports whether the current process is a `go test` test binary.
func IsTestBinary() bool {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return false
	}
	base := strings.ToLower(filepath.Base(exe))
	if strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe") {
		return true
	}
	low := filepath.ToSlash(strings.ToLower(exe))
	return strings.Contains(low, "/go-build") && strings.Contains(base, "test")
}

// ResolvePortableAppDir returns the directory containing the running executable
// so all runtime files (.env, .mcp-artifacts, .mcp-audit, downloaded tunnel binaries)
// stay strictly inside the .exe's own folder without writing to C:\ user profile dirs.
// During `go test`, it falls back to fallbackCwd so isolated temp-dir tests work unchanged.
func ResolvePortableAppDir(fallbackCwd string) string {
	if custom := strings.TrimSpace(os.Getenv("LOCALMCP_RUNTIME_DIR")); custom != "" {
		if abs, err := filepath.Abs(custom); err == nil {
			return abs
		}
		return filepath.Clean(custom)
	}
	if IsTestBinary() {
		if fallbackCwd != "" {
			return fallbackCwd
		}
		cwd, _ := os.Getwd()
		return cwd
	}
	exe, err := os.Executable()
	if err == nil && exe != "" {
		exe = strings.TrimSuffix(exe, ".old")
		if realExe, rerr := filepath.EvalSymlinks(exe); rerr == nil && realExe != "" {
			exe = realExe
		}
		dir := filepath.Dir(exe)
		if dir != "" && dir != "." {
			// Guard against temporary go-run build cache paths
			low := filepath.ToSlash(strings.ToLower(dir))
			if !strings.Contains(low, "/go-build") {
				return dir
			}
		}
	}
	if fallbackCwd != "" {
		return fallbackCwd
	}
	cwd, _ := os.Getwd()
	if runtime.GOOS == "windows" && strings.EqualFold(cwd, `C:\Windows\System32`) {
		if exe != "" {
			return filepath.Dir(exe)
		}
	}
	return cwd
}

// FirstRunPortableDefaults returns initial out-of-the-box settings written to <appDir>/.env
// on the very first launch of the standalone executable when no .env exists yet.
func FirstRunPortableDefaults(appDir string, readOnly, localOnly bool) map[string]string {
	m := map[string]string{
		"LOCALMCP_RUNTIME_DIR":   appDir,
		"LOCAL_CONTROL_ROOTS":    appDir,
		"LOCALMCP_UPDATE_REPO":   DefaultUpdateRepo,
		"GEMINI_NATIVE_APPROVAL": "1",
		"AUTO_SYNC_CLAUDE_MCP":   "1",
		"AUTO_ENABLE_SKILLS":     "1",
		"ENABLE_CLAUDE_HOOKS":    "1",
		"HIDE_WINDOW":            "1",
		"HIDE_TASK_WINDOWS":      "1",
	}
	if readOnly {
		m["ALLOW_WRITES"] = "0"
		m["ALLOW_SHELL"] = "0"
		m["ALLOW_UNSAFE_SHELL"] = "0"
	} else {
		m["ALLOW_WRITES"] = "1"
		m["ALLOW_SHELL"] = "1"
		m["ALLOW_UNSAFE_SHELL"] = "1"
		m["ALLOW_SCREENSHOT"] = "1"
	}
	if localOnly {
		m["CONNECTION_MODE"] = "local"
		m["TUNNEL_MODE"] = "local"
	} else {
		m["CONNECTION_MODE"] = "tunnel"
		m["TUNNEL_MODE"] = "auto"
	}
	return m
}
