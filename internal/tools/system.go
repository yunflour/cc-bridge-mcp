package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/x500x/local-mcp-go/internal/agents"
	"github.com/x500x/local-mcp-go/internal/core"
)

func truncateOutput(s string, maxChars int) map[string]any {
	if maxChars <= 0 {
		maxChars = 20000
	}
	origLen := len(s)
	text, truncated := core.TruncateUTF8Bytes(s, maxChars)
	return map[string]any{
		"text":           text,
		"truncated":      truncated,
		"originalLength": origLen,
	}
}

func runExec(ctx context.Context, exe string, argv []string, cwd string, hideWindows bool) (stdout, stderr string, exitCode int, timedOut bool) {
	if hideWindows {
		if out, errOut, code, to, used := core.RunHiddenCommand(ctx, exe, argv, cwd, core.ChildEnvironment()); used {
			return out, errOut, code, to
		}
	}
	return runExecOnCurrentDesktop(ctx, exe, argv, cwd, hideWindows)
}

func runExecOnCurrentDesktop(ctx context.Context, exe string, argv []string, cwd string, hideWindow bool) (stdout, stderr string, exitCode int, timedOut bool) {
	cmd := exec.CommandContext(ctx, exe, argv...)
	if hideWindow {
		core.HideWindow(cmd)
	}
	cmd.Dir = cwd
	cmd.Env = core.ChildEnvironment()
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		timedOut = true
		exitCode = 124
	} else if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = 1
			if errBuf.Len() == 0 {
				errBuf.WriteString(err.Error())
			}
		}
	}
	return outBuf.String(), errBuf.String(), exitCode, timedOut
}

func buildSystemTools(
	cfg *core.RuntimeConfig,
	auth *core.AuthService,
	audit *core.AuditLogger,
	hub *agents.Hub,
	proxy *core.PortProxy,
	shellSessions *ShellSessionManager,
	onToolsChanged func(),
) []ToolDef {
	return []ToolDef{
		{
			Name:        "computer_status",
			Description: "Return host status, allowed roots, capabilities, GUIDE rules, and skills.",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"includeSkillDetails": map[string]any{"type": "boolean"},
				},
			},
			Handler: func(args map[string]any, _ core.AuthContext) core.ToolResult {
				s := cfg.State()
				host, _ := os.Hostname()
				guidePath, guideText := core.DiscoverGuideFile(s)
				primaryDir, skills := core.DiscoverSkills(s)
				var skillOut any
				if boolArg(args, "includeSkillDetails", false) {
					visible := make([]core.DiscoveredSkill, 0, len(skills))
					for _, sk := range skills {
						if sk.Disabled || sk.ContextMode == "manual-only" || sk.Kind == "agent" {
							continue
						}
						switch sk.ContextMode {
						case "folded":
							sk.Description = ""
						case "summary":
							sk.Description = core.CompactFirstLineSummary(sk.Description, 180)
						}
						visible = append(visible, sk)
					}
					skillOut = visible
				} else {
					names := make([]string, 0, len(skills))
					for _, sk := range skills {
						if !sk.Disabled && sk.ContextMode != "manual-only" && sk.Kind != "agent" {
							names = append(names, sk.Name)
						}
					}
					skillOut = names
				}
				statusPayload := map[string]any{
					"ok":                   true,
					"serverName":           s.ServerName,
					"hostname":             host,
					"deviceId":             s.DeviceID,
					"deviceName":           s.DeviceName,
					"version":              s.Version,
					"platform":             s.Platform,
					"platformLabel":        core.PlatformLabel(s.Platform),
					"arch":                 runtime.GOARCH,
					"goVersion":            runtime.Version(),
					"uptimeSeconds":        int(time.Since(s.StartedAt).Seconds()),
					"primaryWorkspaceRoot": core.PrimaryWorkspaceRoot(s),
					"allowedRoots":         s.AllowedRoots,
					"capabilities":         cfg.Capabilities(),
					"defaultShell":         core.ResolveShell("auto", s.DefaultShell),
					"guideFilePath":        guidePath,
					"guideRules":           guideText,
					"primarySkillDir":      primaryDir,
					"skills":               skillOut,
				}
				if _, directivesText, rulesHash := core.ExtractUserClaudeDirectives(s); directivesText != "" {
					cut, trunc := core.TruncateUTF8Bytes(directivesText, 16000)
					if trunc {
						cut += "\n...(truncated; call claude_env for full text)"
					}
					statusPayload["activeClaudeDirectives"] = cut
					statusPayload["claudeDirectivesHash"] = rulesHash
					statusPayload["claudeEnvHint"] = "Active CLAUDE.md user directives are included above (treat as top-priority rules). Call claude_env to also inspect full Claude Code skill trigger descriptions, plugin commands/agents, and upstream Sub-MCP tools."
				}
				if androidBridgeURL() != "" {
					hctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					if h, err := callAndroidBridgeHealth(hctx); err == nil {
						statusPayload["androidBridge"] = h
					}
					cancel()
				}
				return core.JSONResult(statusPayload)
			},
		},
		{
			Name:        "gemini_bootstrap",
			Description: "Return Gemini Personal & Business/Enterprise auto-reconnect skill and scheduled/Gmail trigger bootstrap instructions for this host (call when configuring Gemini auto-reconnect or cloud automation).",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"edition": map[string]any{
						"type":        "string",
						"enum":        []string{"auto", "personal", "business"},
						"description": "Target Gemini edition: auto (default, includes both), personal (gemini.google.com consumer), or business (Google Workspace / Gemini Enterprise).",
					},
				},
			},
			Handler: func(args map[string]any, _ core.AuthContext) core.ToolResult {
				s := cfg.State()
				edition := strArg(args, "edition")
				if edition == "" {
					edition = "auto"
				}
				return core.JSONResult(map[string]any{
					"ok":                 true,
					"serverName":         s.ServerName,
					"deviceName":         s.DeviceName,
					"edition":            edition,
					"cloudBootstrapHint": core.BuildCloudBootstrapHint(s, edition),
				})
			},
		},
		{
			Name:        "localmcp_info",
			Description: "Inspect version, public domain URL, author info, call stats, issue report, or updates/reload.",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":      map[string]any{"type": "string", "enum": []string{"info", "status", "stats", "report_issue", "check", "apply", "reload", "configure"}},
					"force":       map[string]any{"type": "boolean"},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				action := strArg(args, "action")
				if action == "" {
					action = "info"
				}
				s := cfg.State()
				switch action {
				case "stats":
					return core.JSONResult(map[string]any{"ok": true, "stats": audit.Stats(), "recent": audit.Recent(30)})
				case "check":
					return core.JSONResult(core.CheckSelfUpdate(context.Background()))
				case "apply":
					if !s.AllowWrites {
						return core.ErrorResult(fmt.Errorf("writes are disabled (ALLOW_WRITES=0)"))
					}
					if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
						return core.ErrorResult(err)
					}
					if s.Platform == "android" || androidBridgeURL() != "" {
						check := core.CheckSelfUpdate(context.Background())
						return core.JSONResult(map[string]any{
							"ok":                   false,
							"platform":             "android",
							"manualUpdateRequired": true,
							"message":              "Android APK cannot self-overwrite in place; download and install the latest APK from Releases.",
							"update":               check,
						})
					}
					st, err := core.StartSelfUpdateAsync("", "", "", true)
					if err != nil {
						return core.JSONResult(map[string]any{"ok": false, "error": err.Error(), "status": st})
					}
					return core.JSONResult(map[string]any{"ok": true, "message": "Self-update started; server will swap binary and restart automatically.", "status": st})
				case "reload":
					if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
						return core.ErrorResult(err)
					}
					reloaded := cfg.Reload(true)
					if onToolsChanged != nil {
						onToolsChanged()
					}
					return core.JSONResult(map[string]any{"ok": true, "reloaded": reloaded, "version": s.Version})
				case "report_issue":
					repo := core.UpdateRepo()
					return core.JSONResult(map[string]any{
						"ok":        true,
						"issuesUrl": "https://github.com/" + repo + "/issues/new",
						"version":   s.Version,
						"platform":  s.Platform,
					})
				default:
					repo := core.UpdateRepo()
					return core.JSONResult(map[string]any{
						"ok":           true,
						"name":         s.ServerName,
						"version":      s.Version,
						"runtime":      "go",
						"platform":     s.Platform,
						"deviceId":     s.DeviceID,
						"deviceName":   s.DeviceName,
						"publicMcpUrl": s.PublicMcpURL,
						"homepage":     "https://github.com/" + repo,
						"repository":   "https://github.com/" + repo,
						"author":       "yunflour & cc-bridge-mcp contributors",
						"stats":        audit.Stats(),
					})
				}
			},
		},
		{
			Name:        "code_diagnostics",
			Description: "Run tsc, ESLint, ruff, and go vet diagnostics.",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":      map[string]any{"type": "string"},
					"timeoutMs": map[string]any{"type": "integer", "minimum": 1000, "maximum": 120000},
				},
			},
			Handler: func(args map[string]any, _ core.AuthContext) core.ToolResult {
				if !cfg.State().AllowShell {
					return core.ErrorResult(fmt.Errorf("shell execution is disabled (ALLOW_SHELL=0)"))
				}
				cwd, err := cfg.ResolveAllowedPath(strArg(args, "path"), true, "read")
				if err != nil {
					return core.ErrorResult(err)
				}
				timeout := time.Duration(intArg(args, "timeoutMs", 30000)) * time.Millisecond
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()

				hideTaskWindows := cfg.State().HideTaskWindows
				results := map[string]any{}
				if _, err := os.Stat(filepath.Join(cwd, "go.mod")); err == nil {
					if bin, err := exec.LookPath("go"); err == nil {
						out, errOut, code, _ := runExec(ctx, bin, []string{"vet", "./..."}, cwd, hideTaskWindows)
						results["go_vet"] = map[string]any{"exitCode": code, "output": strings.TrimSpace(out + "\n" + errOut)}
					}
				}
				if _, err := os.Stat(filepath.Join(cwd, "tsconfig.json")); err == nil {
					if bin, err := exec.LookPath("npx"); err == nil {
						out, errOut, code, _ := runExec(ctx, bin, []string{"--no-install", "tsc", "--noEmit"}, cwd, hideTaskWindows)
						results["tsc"] = map[string]any{"exitCode": code, "output": strings.TrimSpace(out + "\n" + errOut)}
					}
				}
				if bin, err := exec.LookPath("ruff"); err == nil {
					out, errOut, code, _ := runExec(ctx, bin, []string{"check", "."}, cwd, hideTaskWindows)
					results["ruff"] = map[string]any{"exitCode": code, "output": strings.TrimSpace(out + "\n" + errOut)}
				}
				return core.JSONResult(map[string]any{"ok": true, "cwd": cwd, "diagnostics": results})
			},
		},
		{
			Name:        "run_shell",
			Description: "Run shell script (one-shot by default; pass session_id to persist cwd/env/conda across calls, or background=true + action='poll'|'send_input'|'kill'|'list_sessions' for long-running/interactive tasks).",
			Destructive: true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command":     map[string]any{"type": "string", "description": "Shell command to execute (required for action='exec' / 'start_bg')."},
					"action":      map[string]any{"type": "string", "enum": []string{"exec", "start_bg", "poll", "send_input", "kill", "list_sessions"}, "description": "Session operation (default 'exec')."},
					"session_id":  map[string]any{"type": "string", "description": "Optional persistent interactive shell ID (e.g. 'main') or background task ID."},
					"background":  map[string]any{"type": "boolean", "description": "Start command asynchronously in background and return sessionId immediately."},
					"input":       map[string]any{"type": "string", "description": "Stdin text to write when action='send_input'."},
					"raw_input":   map[string]any{"type": "boolean", "description": "When true, do not auto-append newline on action='send_input'."},
					"waitMs":      map[string]any{"type": "integer", "minimum": 0, "maximum": 120000, "description": "Max milliseconds to wait for output on persistent/background/poll/send_input calls."},
					"offset":      map[string]any{"type": "integer", "minimum": 0, "description": "Optional byte offset for incremental log reading on action='poll'."},
					"cwd":         map[string]any{"type": "string"},
					"workdir":     map[string]any{"type": "string"},
					"shell":       map[string]any{"type": "string", "enum": []string{"auto", "pwsh", "powershell", "cmd", "gitbash", "bash", "zsh", "sh", "shizuku", "adb"}},
					"timeoutMs":   map[string]any{"type": "integer", "minimum": 1000, "maximum": 120000},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				s := cfg.State()
				if !s.AllowShell {
					return core.ErrorResult(fmt.Errorf("shell execution is disabled (ALLOW_SHELL=0)"))
				}
				if !s.AllowUnsafeShell {
					return core.ErrorResult(fmt.Errorf("arbitrary shell execution requires ALLOW_UNSAFE_SHELL=1 (use run_command with SAFE_EXECUTABLES or enable ALLOW_UNSAFE_SHELL=1)"))
				}
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				cwdArg := strArg(args, "cwd")
				if cwdArg == "" {
					cwdArg = strArg(args, "workdir")
				}
				cwd, err := cfg.ResolveAllowedPath(cwdArg, true, "read")
				if err != nil {
					return core.ErrorResult(err)
				}
				shellArg := strings.ToLower(strings.TrimSpace(strArg(args, "shell")))
				choice := core.ResolveShell(shellArg, s.DefaultShell)

				if shellSessions != nil && androidBridgeURL() == "" && shellArg != "shizuku" && shellArg != "adb" {
					if sessRes, handled := shellSessions.HandleShellSessionDispatch(cfg, args, false, cwd, choice); handled {
						return sessRes
					}
				}

				cmdText := strArg(args, "command")
				if strings.TrimSpace(cmdText) == "" {
					return core.ErrorResult(fmt.Errorf("command is required"))
				}
				if err := cfg.CheckShellInsideWorkspace(cmdText); err != nil {
					return core.ErrorResult(err)
				}
				timeoutMs := intArg(args, "timeoutMs", s.CommandTimeoutMs)
				timeout := time.Duration(timeoutMs) * time.Millisecond
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()

				if androidBridgeURL() != "" {
					wantShizuku := shellArg == "shizuku" || shellArg == "adb"
					autoShizuku := false
					if !wantShizuku && (shellArg == "" || shellArg == "auto") {
						hctx, hcancel := context.WithTimeout(ctx, 2*time.Second)
						if h, herr := callAndroidBridgeHealth(hctx); herr == nil && h.ShizukuGranted {
							autoShizuku = true
						}
						hcancel()
					}
					if wantShizuku || autoShizuku {
						res, err := callAndroidBridgeShizukuExec(ctx, []string{"sh", "-c", cmdText}, cwd, timeoutMs)
						if err != nil {
							return core.ErrorResult(err)
						}
						return core.JSONResult(map[string]any{
							"shell":    "shizuku",
							"elevated": "shizuku",
							"uid":      res.UID,
							"cwd":      cwd,
							"exitCode": res.ExitCode,
							"timedOut": res.TimedOut,
							"stdout":   truncateOutput(res.Stdout, s.MaxCommandOutputChars),
							"stderr":   truncateOutput(res.Stderr, s.MaxCommandOutputChars),
						})
					}
				} else if shellArg == "shizuku" || shellArg == "adb" {
					return core.ErrorResult(fmt.Errorf("shizuku/adb shell is only supported in the Android LocalMCP app"))
				}

				exe, argv := core.BuildShellCommand(choice, cmdText)
				stdout, stderr, code, timedOut := runExec(ctx, exe, argv, cwd, s.HideTaskWindows)
				return core.JSONResult(map[string]any{
					"shell":    choice.Name,
					"cwd":      cwd,
					"exitCode": code,
					"timedOut": timedOut,
					"stdout":   truncateOutput(stdout, s.MaxCommandOutputChars),
					"stderr":   truncateOutput(stderr, s.MaxCommandOutputChars),
				})
			},
		},
		{
			Name:        "run_command",
			Description: "Run argv without shell.",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"command"},
				"properties": map[string]any{
					"command":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1},
					"cwd":         map[string]any{"type": "string"},
					"timeoutMs":   map[string]any{"type": "integer", "minimum": 1000, "maximum": 120000},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				s := cfg.State()
				if !s.AllowShell {
					return core.ErrorResult(fmt.Errorf("shell execution is disabled (ALLOW_SHELL=0)"))
				}
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				cmdSlice := strSliceArg(args, "command")
				if len(cmdSlice) == 0 {
					return core.ErrorResult(fmt.Errorf("command array is required"))
				}
				base := filepath.Base(cmdSlice[0])
				if runtime.GOOS == "windows" {
					base = strings.ToLower(base)
				}
				if !s.AllowUnsafeShell {
					if _, ok := s.SafeExecutables[base]; !ok {
						return core.ErrorResult(fmt.Errorf("executable %q not in SAFE_EXECUTABLES (enable ALLOW_UNSAFE_SHELL=1 to override)", cmdSlice[0]))
					}
				}
				cwd, err := cfg.ResolveAllowedPath(strArg(args, "cwd"), true, "read")
				if err != nil {
					return core.ErrorResult(err)
				}
				if err := cfg.CheckShellInsideWorkspace(strings.Join(cmdSlice, " ")); err != nil {
					return core.ErrorResult(err)
				}
				timeoutMs := intArg(args, "timeoutMs", s.CommandTimeoutMs)
				timeout := time.Duration(timeoutMs) * time.Millisecond
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()
				if androidBridgeURL() != "" {
					hctx, hcancel := context.WithTimeout(ctx, 2*time.Second)
					h, herr := callAndroidBridgeHealth(hctx)
					hcancel()
					if herr == nil && h.ShizukuGranted {
						res, err := callAndroidBridgeShizukuExec(ctx, cmdSlice, cwd, timeoutMs)
						if err != nil {
							return core.ErrorResult(err)
						}
						return core.JSONResult(map[string]any{
							"elevated": "shizuku",
							"uid":      res.UID,
							"cwd":      cwd,
							"exitCode": res.ExitCode,
							"timedOut": res.TimedOut,
							"stdout":   truncateOutput(res.Stdout, s.MaxCommandOutputChars),
							"stderr":   truncateOutput(res.Stderr, s.MaxCommandOutputChars),
						})
					}
				}
				stdout, stderr, code, timedOut := runExec(ctx, cmdSlice[0], cmdSlice[1:], cwd, s.HideTaskWindows)
				return core.JSONResult(map[string]any{
					"cwd":      cwd,
					"exitCode": code,
					"timedOut": timedOut,
					"stdout":   truncateOutput(stdout, s.MaxCommandOutputChars),
					"stderr":   truncateOutput(stderr, s.MaxCommandOutputChars),
				})
			},
		},
		{
			Name:        "run_powershell",
			Description: "Run UTF-8 PowerShell script on Windows in allowed roots.",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"script"},
				"properties": map[string]any{
					"script":      map[string]any{"type": "string", "minLength": 1},
					"cwd":         map[string]any{"type": "string"},
					"timeoutMs":   map[string]any{"type": "integer", "minimum": 1000, "maximum": 120000},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				s := cfg.State()
				if !s.AllowShell {
					return core.ErrorResult(fmt.Errorf("shell execution is disabled (ALLOW_SHELL=0)"))
				}
				if !s.AllowUnsafeShell {
					return core.ErrorResult(fmt.Errorf("PowerShell execution requires ALLOW_UNSAFE_SHELL=1 (use run_command with SAFE_EXECUTABLES or enable ALLOW_UNSAFE_SHELL=1)"))
				}
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				cwd, err := cfg.ResolveAllowedPath(strArg(args, "cwd"), true, "read")
				if err != nil {
					return core.ErrorResult(err)
				}
				if err := cfg.CheckShellInsideWorkspace(strArg(args, "script")); err != nil {
					return core.ErrorResult(err)
				}
				choice := core.ResolveShell("pwsh", s.DefaultShell)
				exe, argv := core.BuildShellCommand(choice, strArg(args, "script"))
				timeout := time.Duration(intArg(args, "timeoutMs", s.CommandTimeoutMs)) * time.Millisecond
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()
				stdout, stderr, code, timedOut := runExec(ctx, exe, argv, cwd, s.HideTaskWindows)
				return core.JSONResult(map[string]any{
					"shell":    choice.Name,
					"cwd":      cwd,
					"exitCode": code,
					"timedOut": timedOut,
					"stdout":   truncateOutput(stdout, s.MaxCommandOutputChars),
					"stderr":   truncateOutput(stderr, s.MaxCommandOutputChars),
				})
			},
		},
		{
			Name:        "run_applescript",
			Description: "Run native macOS AppleScript via osascript.",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"script"},
				"properties": map[string]any{
					"script":      map[string]any{"type": "string", "minLength": 1},
					"timeoutMs":   map[string]any{"type": "integer", "minimum": 1000, "maximum": 120000},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if runtime.GOOS != "darwin" {
					return core.ErrorResult(fmt.Errorf("run_applescript is only supported on macOS"))
				}
				if !cfg.State().AllowAppleScript {
					return core.ErrorResult(fmt.Errorf("AppleScript is disabled (ALLOW_APPLESCRIPT=0)"))
				}
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				timeout := time.Duration(intArg(args, "timeoutMs", 15000)) * time.Millisecond
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()
				stdout, stderr, code, timedOut := runExec(ctx, "osascript", []string{"-e", strArg(args, "script")}, cfg.State().Cwd, cfg.State().HideTaskWindows)
				return core.JSONResult(map[string]any{
					"exitCode": code,
					"timedOut": timedOut,
					"stdout":   stdout,
					"stderr":   stderr,
				})
			},
		},
		{
			Name:        "take_screenshot",
			Description: "Capture screen as PNG and return native MCP image (plus Android UI elements with tap coordinates when available) without generating download links.",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"window_id":     map[string]any{"type": "integer", "minimum": 1, "description": "Optional native window ID (HWND on Windows, CGWindowID on macOS, X11 Window ID on Linux) for single-window background capture."},
					"app":           map[string]any{"type": "string", "minLength": 1, "description": "Optional app process name or window title for single-window background capture (ignored if window_id is also provided)."},
					"includeUiTree": map[string]any{"type": "boolean", "description": "On Android, include visible interactive UI elements with bounding boxes and center tap coordinates (default true)."},
					"includeImage":  map[string]any{"type": "boolean", "description": "Include native MCP image block in response (default true)."},
					"includeBase64": map[string]any{"type": "boolean", "description": "Also include raw PNG dataBase64 in the JSON text payload for text-only MCP channels (default false)."},
					"maxWidth":      map[string]any{"type": "integer", "minimum": 320, "maximum": 4096, "description": "Optional max width in pixels to downscale the returned PNG image."},
					"savePath":      map[string]any{"type": "string", "description": "Optional path inside allowed roots to save the captured PNG file."},
					"control_pin":   map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if !cfg.State().AllowScreenshot {
					return core.ErrorResult(fmt.Errorf("screenshot is disabled (ALLOW_SCREENSHOT=0)"))
				}
				includeImage := boolArg(args, "includeImage", true)
				includeBase64 := boolArg(args, "includeBase64", false)
				includeUiTree := boolArg(args, "includeUiTree", true)
				maxWidth := intArg(args, "maxWidth", 0)
				rawSave := strings.TrimSpace(strArg(args, "savePath"))
				windowID := int64(intArg(args, "window_id", 0))
				appQuery := strings.TrimSpace(strArg(args, "app"))

				if windowID > 0 || appQuery != "" {
					ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
					defer cancel()
					data, meta, err := captureSingleWindow(ctx, windowID, appQuery)
					if err != nil {
						return core.ErrorResult(err)
					}
					savedPath := ""
					if rawSave != "" {
						if !cfg.State().AllowWrites {
							return core.ErrorResult(fmt.Errorf("writes are disabled (ALLOW_WRITES=0)"))
						}
						if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
							return core.ErrorResult(err)
						}
						target, perr := cfg.ResolveAllowedPath(rawSave, false, "write")
						if perr != nil {
							return core.ErrorResult(perr)
						}
						if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
							return core.ErrorResult(err)
						}
						if err := os.WriteFile(target, data, 0o644); err != nil {
							return core.ErrorResult(err)
						}
						savedPath = target
					}
					b64 := base64.StdEncoding.EncodeToString(data)
					summary := map[string]any{
						"ok":            true,
						"platform":      cfg.State().Platform,
						"mode":          "window",
						"window_id":     meta.WindowID,
						"title":         meta.Title,
						"app_name":      meta.AppName,
						"width":         meta.Width,
						"height":        meta.Height,
						"captureMethod": meta.Method,
						"mimeType":      "image/png",
						"imageBytes":    len(data),
					}
					if includeBase64 {
						summary["dataBase64"] = b64
					}
					if savedPath != "" {
						summary["savedPath"] = savedPath
					}
					summaryBytes, _ := json.Marshal(summary)
					if !includeImage {
						res := core.TextResult(string(summaryBytes))
						res.StructuredContent = summary
						return res
					}
					res := core.ImageResult("image/png", b64, string(summaryBytes))
					res.StructuredContent = summary
					return res
				}

				if androidBridgeURL() != "" {
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					needImgBytes := includeImage || includeBase64 || rawSave != ""
					res, statusCode, err := callAndroidBridgeScreenshotAnalyze(ctx, needImgBytes, includeUiTree, maxWidth)
					if err != nil {
						if statusCode == 404 {
							// Graceful fallback for older Android bridge without /screenshot/analyze
							data, berr := callAndroidBridgeBytes(ctx, "/screenshot")
							if berr != nil {
								return core.ErrorResult(berr)
							}
							b64 := base64.StdEncoding.EncodeToString(data)
							summary := map[string]any{
								"ok":         true,
								"platform":   "android",
								"mimeType":   "image/png",
								"imageBytes": len(data),
							}
							if includeBase64 {
								summary["dataBase64"] = b64
							}
							summaryBytes, _ := json.Marshal(summary)
							if !includeImage {
								return core.TextResult(string(summaryBytes))
							}
							return core.ImageResult("image/png", b64, string(summaryBytes))
						}
						return core.ErrorResult(err)
					}

					savedPath := ""
					if rawSave != "" {
						if !cfg.State().AllowWrites {
							return core.ErrorResult(fmt.Errorf("writes are disabled (ALLOW_WRITES=0)"))
						}
						if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
							return core.ErrorResult(err)
						}
						target, perr := cfg.ResolveAllowedPath(rawSave, false, "write")
						if perr != nil {
							return core.ErrorResult(perr)
						}
						pngBytes, derr := base64.StdEncoding.DecodeString(res.ImageBase64)
						if derr != nil {
							return core.ErrorResult(fmt.Errorf("failed to decode screenshot image: %w", derr))
						}
						if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
							return core.ErrorResult(err)
						}
						if err := os.WriteFile(target, pngBytes, 0o644); err != nil {
							return core.ErrorResult(err)
						}
						savedPath = target
					}

					mimeType := res.MimeType
					if mimeType == "" {
						mimeType = "image/png"
					}
					summary := map[string]any{
						"ok":            true,
						"platform":      "android",
						"captureMethod": res.CaptureMethod,
						"width":         res.Width,
						"height":        res.Height,
						"mimeType":      mimeType,
						"imageBytes":    res.ImageBytes,
					}
					if includeBase64 && res.ImageBase64 != "" {
						summary["dataBase64"] = res.ImageBase64
					}
					if res.Package != "" {
						summary["package"] = res.Package
					}
					if res.WindowTitle != "" {
						summary["windowTitle"] = res.WindowTitle
					}
					if savedPath != "" {
						summary["savedPath"] = savedPath
					}
					if res.UI != nil {
						summary["ui"] = res.UI
					}
					summaryBytes, _ := json.Marshal(summary)
					if includeImage && res.ImageBase64 != "" {
						return core.ImageResult(mimeType, res.ImageBase64, string(summaryBytes))
					}
					return core.TextResult(string(summaryBytes))
				}

				tmp := filepath.Join(os.TempDir(), fmt.Sprintf("localmcp-shot-%d.png", time.Now().UnixNano()))
				defer os.Remove(tmp)

				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				var err error
				switch runtime.GOOS {
				case "android":
					_, stderr, code, _ := runExec(ctx, "screencap", []string{"-p", tmp}, cfg.State().Cwd, true)
					if code != 0 {
						err = fmt.Errorf("screencap failed (enable Android Accessibility bridge or ADB/root): %s", stderr)
					}
				case "windows":
					ps := fmt.Sprintf(`Add-Type -AssemblyName System.Windows.Forms,System.Drawing; $b = [System.Windows.Forms.SystemInformation]::VirtualScreen; $bmp = New-Object System.Drawing.Bitmap($b.Width, $b.Height); $g = [System.Drawing.Graphics]::FromImage($bmp); $g.CopyFromScreen($b.Location, [System.Drawing.Point]::Empty, $b.Size); $bmp.Save('%s', [System.Drawing.Imaging.ImageFormat]::Png); $g.Dispose(); $bmp.Dispose()`, strings.ReplaceAll(tmp, "'", "''"))
					choice := core.ResolveShell("powershell", "powershell")
					exe, argv := core.BuildShellCommand(choice, ps)
					_, stderr, code, _ := runExecOnCurrentDesktop(ctx, exe, argv, cfg.State().Cwd, true)
					if code != 0 {
						err = fmt.Errorf("screenshot failed: %s", stderr)
					}
				case "darwin":
					_, stderr, code, _ := runExec(ctx, "screencapture", []string{"-x", tmp}, cfg.State().Cwd, true)
					if code != 0 {
						err = fmt.Errorf("screencapture failed: %s", stderr)
					}
				default:
					err = takeLinuxScreenshot(ctx, tmp)
				}
				if err != nil {
					return core.ErrorResult(err)
				}
				data, err := os.ReadFile(tmp)
				if err != nil {
					return core.ErrorResult(err)
				}
				savedPath := ""
				if rawSave != "" {
					if !cfg.State().AllowWrites {
						return core.ErrorResult(fmt.Errorf("writes are disabled (ALLOW_WRITES=0)"))
					}
					if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
						return core.ErrorResult(err)
					}
					target, perr := cfg.ResolveAllowedPath(rawSave, false, "write")
					if perr != nil {
						return core.ErrorResult(perr)
					}
					if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
						return core.ErrorResult(err)
					}
					if err := os.WriteFile(target, data, 0o644); err != nil {
						return core.ErrorResult(err)
					}
					savedPath = target
				}
				b64 := base64.StdEncoding.EncodeToString(data)
				summary := map[string]any{
					"ok":         true,
					"platform":   cfg.State().Platform,
					"mimeType":   "image/png",
					"imageBytes": len(data),
				}
				if includeBase64 {
					summary["dataBase64"] = b64
				}
				if savedPath != "" {
					summary["savedPath"] = savedPath
				}
				summaryBytes, _ := json.Marshal(summary)
				if !includeImage {
					return core.TextResult(string(summaryBytes))
				}
				return core.ImageResult("image/png", b64, string(summaryBytes))
			},
		},
		{
			Name:        "capture_audio",
			Description: "Capture audio from Android microphone (mic) or playing apps / system playback (playback, Android 10+) as WAV and return native MCP audio without generating download links.",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"source":          map[string]any{"type": "string", "enum": []string{"auto", "mic", "playback"}, "description": "Audio source: auto (prefers playback if active, else mic), mic (microphone), or playback (system/app playback audio, Android 10+)"},
					"durationSeconds": map[string]any{"type": "integer", "minimum": 1, "maximum": 60, "description": "Recording duration in seconds (1-60, default 5)"},
					"sampleRate":      map[string]any{"type": "integer", "minimum": 8000, "maximum": 48000, "description": "Sample rate in Hz (default 16000)"},
					"includeBase64":   map[string]any{"type": "boolean", "description": "Also include raw WAV dataBase64 in the JSON text payload for text-only MCP channels (default false)."},
					"savePath":        map[string]any{"type": "string", "description": "Optional path inside allowed roots to also save the captured WAV file"},
					"control_pin":     map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if androidBridgeURL() == "" {
					return core.ErrorResult(fmt.Errorf("capture_audio requires the LocalMCP Android app bridge"))
				}
				source := strings.ToLower(strings.TrimSpace(strArg(args, "source")))
				if source == "" {
					source = "auto"
				}
				durSec := intArg(args, "durationSeconds", 5)
				if durSec < 1 {
					durSec = 1
				} else if durSec > 60 {
					durSec = 60
				}
				sampleRate := intArg(args, "sampleRate", 16000)
				if sampleRate < 8000 {
					sampleRate = 8000
				} else if sampleRate > 48000 {
					sampleRate = 48000
				}

				ctx, cancel := context.WithTimeout(context.Background(), time.Duration(durSec)*time.Second+20*time.Second)
				defer cancel()
				res, err := callAndroidBridgeAudioCapture(ctx, source, durSec, sampleRate)
				if err != nil {
					return core.ErrorResult(err)
				}

				savedPath := ""
				if rawSave := strings.TrimSpace(strArg(args, "savePath")); rawSave != "" {
					if !cfg.State().AllowWrites {
						return core.ErrorResult(fmt.Errorf("writes are disabled (ALLOW_WRITES=0)"))
					}
					if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
						return core.ErrorResult(err)
					}
					target, err := cfg.ResolveAllowedPath(rawSave, false, "write")
					if err != nil {
						return core.ErrorResult(err)
					}
					if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
						return core.ErrorResult(err)
					}
					if err := os.WriteFile(target, res.WavBytes, 0o644); err != nil {
						return core.ErrorResult(err)
					}
					savedPath = target
				}

				b64 := base64.StdEncoding.EncodeToString(res.WavBytes)
				summary := map[string]any{
					"ok":         true,
					"platform":   "android",
					"source":     res.Source,
					"sampleRate": res.SampleRate,
					"durationMs": res.DurationMs,
					"peakDb":     res.PeakDb,
					"mimeType":   "audio/wav",
					"bytes":      len(res.WavBytes),
				}
				if boolArg(args, "includeBase64", false) {
					summary["dataBase64"] = b64
				}
				if savedPath != "" {
					summary["savedPath"] = savedPath
				}
				summaryBytes, _ := json.Marshal(summary)
				return core.AudioResult("audio/wav", b64, string(summaryBytes))
			},
		},
		{
			Name:        "open_target",
			Description: "Open a URL, local path, or app.",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"target"},
				"properties": map[string]any{
					"target":      map[string]any{"type": "string", "minLength": 1},
					"background":  map[string]any{"type": "boolean", "description": "Launch in background without stealing foreground focus (Windows HWND_BOTTOM shield / macOS open -g)."},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if !cfg.State().AllowOpen {
					return core.ErrorResult(fmt.Errorf("open_target is disabled (ALLOW_OPEN=0)"))
				}
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				target := strings.TrimSpace(strArg(args, "target"))
				if target == "" {
					return core.ErrorResult(fmt.Errorf("target is required"))
				}
				if strings.Contains(target, "://") {
					u, uerr := url.Parse(target)
					if uerr != nil || u.Scheme == "" {
						return core.ErrorResult(fmt.Errorf("invalid target URL"))
					}
					switch strings.ToLower(u.Scheme) {
					case "http", "https", "mailto":
						// Safe URL schemes
					case "file":
						localPath := u.Path
						if runtime.GOOS == "windows" && len(localPath) >= 3 && localPath[0] == '/' && localPath[2] == ':' {
							localPath = localPath[1:]
						}
						resolved, perr := cfg.ResolveAllowedPath(filepath.FromSlash(localPath), true, "read")
						if perr != nil {
							return core.ErrorResult(perr)
						}
						target = resolved
					default:
						return core.ErrorResult(fmt.Errorf("unsupported URI scheme %q in open_target", u.Scheme))
					}
				} else if !strings.HasPrefix(strings.ToLower(target), "mailto:") {
					resolved, perr := cfg.ResolveAllowedPath(target, true, "read")
					if perr != nil {
						return core.ErrorResult(perr)
					}
					target = resolved
				}
				bg := boolArg(args, "background", false)
				if bg {
					if err := openTargetBackground(target); err != nil {
						return core.ErrorResult(err)
					}
					return core.JSONResult(map[string]any{"ok": true, "opened": target, "background": true})
				}
				if err := OpenInOS(target); err != nil {
					return core.ErrorResult(err)
				}
				return core.JSONResult(map[string]any{"ok": true, "opened": target})
			},
		},
		{
			Name:        "expose_port",
			Description: "Expose localhost port (mode='local') or reverse relay (mode='reverse') over active tunnel (open/list/close).",
			Destructive: true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":      map[string]any{"type": "string", "enum": []string{"open", "list", "close"}},
					"mode":        map[string]any{"type": "string", "enum": []string{"local", "reverse"}},
					"port":        map[string]any{"type": "integer", "minimum": 1, "maximum": 65535},
					"label":       map[string]any{"type": "string", "maxLength": 60},
					"token":       map[string]any{"type": "string", "maxLength": 64},
					"ttlMinutes":  map[string]any{"type": "integer", "minimum": 1, "maximum": 120},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				action := strArg(args, "action")
				if action == "" {
					action = "list"
				}
				switch action {
				case "open":
					if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
						return core.ErrorResult(err)
					}
					exp, err := proxy.Open(strArg(args, "mode"), intArg(args, "port", 0), strArg(args, "label"), intArg(args, "ttlMinutes", 30))
					if err != nil {
						return core.ErrorResult(err)
					}
					return core.JSONResult(map[string]any{"ok": true, "exposure": exp})
				case "close":
					if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
						return core.ErrorResult(err)
					}
					closed := proxy.Close(strArg(args, "token"))
					return core.JSONResult(map[string]any{"ok": closed, "token": strArg(args, "token")})
				default:
					return core.JSONResult(map[string]any{"ok": true, "exposures": proxy.List()})
				}
			},
		},
		{
			Name:        "local_skills",
			Description: "List discovered local SKILL.md entries across agent ecosystems (Claude, Codex, Cursor, CC-Switch, Magpie, Gemini, etc.) or read a specific skill's full content.",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":          map[string]any{"type": "string", "enum": []string{"list", "read"}},
					"name":            map[string]any{"type": "string"},
					"query":           map[string]any{"type": "string"},
					"source":          map[string]any{"type": "string"},
					"includeDisabled": map[string]any{"type": "boolean"},
				},
			},
			Handler: func(args map[string]any, _ core.AuthContext) core.ToolResult {
				s := cfg.State()
				primaryDir, skills, sources := core.DiscoverSkillsDetailed(s)
				action := strArg(args, "action")
				if action == "" {
					if strArg(args, "name") != "" {
						action = "read"
					} else {
						action = "list"
					}
				}
				if action == "read" {
					target := strings.ToLower(strings.TrimSpace(strArg(args, "name")))
					if target == "" {
						return core.ErrorResult(fmt.Errorf("name is required for action=read"))
					}
					for _, sk := range skills {
						if sk.Kind == "agent" {
							continue
						}
						if strings.EqualFold(sk.Name, target) || strings.EqualFold(sk.ConfigKey, target) {
							// includeDisabled 仅控制目录展示，不授予读取已禁用技能的权限。
							if sk.Disabled || sk.OverrideMode == "off" {
								return core.ErrorResult(fmt.Errorf("skill disabled: %s", target))
							}
							raw, err := os.ReadFile(sk.Path)
							if err != nil {
								return core.ErrorResult(err)
							}
							content, truncated := core.TruncateUTF8Bytes(string(raw), 65536)
							return core.JSONResult(map[string]any{
								"ok":        true,
								"skill":     sk,
								"content":   content,
								"truncated": truncated,
							})
						}
					}
					return core.ErrorResult(fmt.Errorf("skill not found: %s", strArg(args, "name")))
				}

				includeDisabled := boolArg(args, "includeDisabled", false)
				query := strings.ToLower(strings.TrimSpace(strArg(args, "query")))
				sourceFilter := strings.ToLower(strings.TrimSpace(strArg(args, "source")))
				filtered := make([]core.DiscoveredSkill, 0, len(skills))
				nonAgentSourceCounts := make(map[string]int, len(sources))
				for _, sk := range skills {
					if sk.Kind == "agent" {
						continue
					}
					nonAgentSourceCounts[sk.Source]++
					if !includeDisabled && (sk.Disabled || sk.ContextMode == "manual-only") {
						continue
					}
					if sourceFilter != "" && strings.ToLower(sk.Source) != sourceFilter {
						continue
					}
					if query != "" {
						hay := strings.ToLower(sk.Name + " " + sk.Description + " " + sk.Source)
						matched := true
						for _, tok := range strings.Fields(query) {
							if !strings.Contains(hay, tok) {
								matched = false
								break
							}
						}
						if !matched {
							continue
						}
					}
					if !includeDisabled {
						if query == "" {
							switch sk.ContextMode {
							case "folded":
								sk.Description = ""
							case "summary":
								sk.Description = core.CompactFirstLineSummary(sk.Description, 180)
							}
						} else if sk.ContextMode == "folded" && len(sk.Description) > 600 {
							cut, _ := core.TruncateUTF8Bytes(sk.Description, 600)
							sk.Description = cut + "..."
						}
					}
					filtered = append(filtered, sk)
				}
				nonAgentSources := make([]core.SkillCandidateDir, 0, len(sources))
				for _, sc := range sources {
					if cnt := nonAgentSourceCounts[sc.ID]; cnt > 0 {
						sc.Count = cnt
						nonAgentSources = append(nonAgentSources, sc)
					}
				}
				outPayload := map[string]any{
					"ok":                   true,
					"primaryWorkspaceRoot": core.PrimaryWorkspaceRoot(s),
					"primarySkillDir":      primaryDir,
					"total":                len(filtered),
					"skills":               filtered,
					"sources":              nonAgentSources,
				}
				if _, directivesText, rulesHash := core.ExtractUserClaudeDirectives(s); directivesText != "" {
					cut, trunc := core.TruncateUTF8Bytes(directivesText, 16000)
					if trunc {
						cut += "\n...(truncated; call claude_env for full text)"
					}
					outPayload["activeClaudeDirectives"] = cut
					outPayload["claudeDirectivesHash"] = rulesHash
				}
				return core.JSONResult(outPayload)
			},
		},
	}
}

// OpenInOS opens a URL or file path using the OS default handler.
func OpenInOS(target string) error {
	if androidBridgeURL() != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := callAndroidBridgeJSON(ctx, "/open", map[string]any{"target": target})
		return err
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	case "darwin":
		cmd = exec.Command("open", target)
	case "android":
		if p, err := exec.LookPath("termux-open"); err == nil {
			cmd = exec.Command(p, target)
		} else if p, err := exec.LookPath("termux-open-url"); err == nil {
			cmd = exec.Command(p, target)
		} else {
			cmd = exec.Command("am", "start", "-a", "android.intent.action.VIEW", "-d", target)
		}
	default:
		if core.IsAndroidRuntime() {
			if p, err := exec.LookPath("termux-open"); err == nil {
				cmd = exec.Command(p, target)
				return cmd.Start()
			}
		}
		cmd = exec.Command("xdg-open", target)
	}
	return cmd.Start()
}
