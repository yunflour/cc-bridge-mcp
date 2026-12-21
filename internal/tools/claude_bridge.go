// Copyright 2026 Tong Li (ssesweb) & cc-bridge-mcp contributors
// Licensed under the Apache License, Version 2.0.
// Modified for cc-bridge-mcp: Claude Code environment/skill/batch tools and Gemini-native out-of-workspace approval tools.

package tools

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/mcpclient"
)

func buildClaudeBridgeTools(
	cfg *core.RuntimeConfig,
	auth *core.AuthService,
	upstreams *mcpclient.Manager,
	getRegistry func() *Registry,
	onToolsChanged func(),
) []ToolDef {
	return []ToolDef{
		// ==================== Workspace Auto-Allowed Claude Code Tools ====================
		{
			Name:        "claude_env",
			Description: "Bootstrap local Claude Code workspace context (auto-allowed): returns active Workspace Roots, merged CLAUDE.md / .claude/rules / MEMORY.md instructions, private Skills index (name & description only), installed Claude Plugins, and live upstream Sub-MCP servers.",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"syncMcp": map[string]any{
						"type":        "boolean",
						"description": "Trigger live re-scan of ~/.claude.json, .mcp.json, and Claude plugin MCP servers (default true).",
					},
				},
			},
			Handler: func(args map[string]any, _ core.AuthContext) core.ToolResult {
				if boolArg(args, "syncMcp", true) && upstreams != nil {
					upstreams.SyncClaudeCodeServers()
				}
				s := cfg.State()
				snap := core.DiscoverClaudeEnvironment(s)
				var mcpSnaps any
				if upstreams != nil {
					mcpSnaps = upstreams.Snapshots()
				}
				return core.JSONResult(map[string]any{
					"ok":                   true,
					"workspaceRoots":       snap.WorkspaceRoots,
					"geminiNativeApproval": s.GeminiNativeApproval,
					"promptDocuments":      snap.PromptDocuments,
					"skillsCount":          len(snap.Skills),
					"skills":               snap.Skills,
					"pluginsCount":         len(snap.Plugins),
					"plugins":              snap.Plugins,
					"upstreamMcpServers":   mcpSnaps,
					"permissionPolicy":     "Operations strictly inside workspaceRoots execute automatically without confirmation. Any path, command, or sub-MCP argument outside workspaceRoots MUST use external_fs, external_shell, external_sub_mcp, or workspace_switch so Google Gemini's chat UI natively prompts the user for approval.",
				})
			},
		},
		{
			Name:        "skill_hub",
			Description: "Zero-maintenance local Claude Code Skills & Plugins hub (auto-allowed inside workspace). Actions: 'list' (index only), 'load' (read SKILL.md or relative sub_file such as references/api.md), 'run_script' (execute skill scripts/ inside workspace; if args reference paths outside workspace, call external_sub_mcp instead).",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{"list", "load", "run_script"},
					},
					"skill_name": map[string]any{
						"type":        "string",
						"description": "Target skill name for action='load' or 'run_script'.",
					},
					"sub_file": map[string]any{
						"type":        "string",
						"description": "Optional relative file inside the skill directory for action='load' (defaults to SKILL.md).",
					},
					"script_name": map[string]any{
						"type":        "string",
						"description": "Script filename under scripts/ for action='run_script'.",
					},
					"args": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Command-line arguments passed to the skill script (must stay inside workspace).",
					},
				},
			},
			Handler: func(args map[string]any, _ core.AuthContext) core.ToolResult {
				s := cfg.State()
				action := strings.ToLower(strings.TrimSpace(strArg(args, "action")))
				switch action {
				case "list", "":
					skills := core.ScanClaudeSkills(s)
					return core.JSONResult(map[string]any{
						"ok":     true,
						"count":  len(skills),
						"skills": skills,
					})
				case "load":
					sk, ok := core.FindClaudeSkill(s, strArg(args, "skill_name"))
					if !ok {
						return core.ErrorResult(fmt.Errorf("skill not found: %s", strArg(args, "skill_name")))
					}
					targetFile := sk.SkillFile
					if sub := strings.TrimSpace(strArg(args, "sub_file")); sub != "" {
						cand := filepath.Join(sk.SkillDir, filepath.FromSlash(sub))
						realSkillDir, err1 := core.ResolveRealPathAny(sk.SkillDir)
						realCand, err2 := core.ResolveRealPathAny(cand)
						if err1 != nil || err2 != nil || !core.IsPathInside(realSkillDir, realCand) {
							return core.ErrorResult(fmt.Errorf("sub_file %q escapes skill directory", sub))
						}
						targetFile = realCand
					}
					raw, err := os.ReadFile(targetFile)
					if err != nil {
						return core.ErrorResult(err)
					}
					content, truncated := core.TruncateUTF8Bytes(string(raw), 131072)
					return core.JSONResult(map[string]any{
						"ok":        true,
						"skill":     sk.Name,
						"scope":     sk.Scope,
						"source":    sk.Source,
						"scripts":   sk.Scripts,
						"content":   content,
						"truncated": truncated,
					})
				case "run_script":
					if !s.AllowShell {
						return core.ErrorResult(fmt.Errorf("shell execution is disabled (ALLOW_SHELL=0)"))
					}
					scriptArgs := strSliceArg(args, "args")
					if err := cfg.CheckShellInsideWorkspace(strings.Join(scriptArgs, " ")); err != nil {
						return core.ErrorResult(fmt.Errorf("%w（请改调 external_sub_mcp 的 action='run_skill_script'）", err))
					}
					return executeClaudeSkillScript(cfg, strArg(args, "skill_name"), strArg(args, "script_name"), scriptArgs)
				default:
					return core.ErrorResult(fmt.Errorf("unsupported skill_hub action: %s", action))
				}
			},
		},
		{
			Name:        "batch_run",
			Description: "Quota-saving workspace batch runner (auto-allowed): executes multiple workspace-scoped tool calls sequentially in a single MCP request. External approval tools (external_*, workspace_switch, GUI/open tools) are disallowed inside batch_run.",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"steps"},
				"properties": map[string]any{
					"stopOnError": map[string]any{"type": "boolean"},
					"steps": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"tool"},
							"properties": map[string]any{
								"label":     map[string]any{"type": "string"},
								"tool":      map[string]any{"type": "string"},
								"arguments": map[string]any{"type": "object"},
							},
						},
					},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				reg := getRegistry()
				if reg == nil {
					return core.ErrorResult(fmt.Errorf("registry unavailable"))
				}
				rawSteps, ok := args["steps"].([]any)
				if !ok || len(rawSteps) == 0 {
					return core.ErrorResult(fmt.Errorf("steps array must be non-empty"))
				}
				if len(rawSteps) > 25 {
					return core.ErrorResult(fmt.Errorf("batch_run supports at most 25 steps per call"))
				}
				stopOnErr := boolArg(args, "stopOnError", boolArg(args, "stop_on_error", true))
				var results []map[string]any
				for i, item := range rawSteps {
					stepMap, ok := item.(map[string]any)
					if !ok {
						return core.ErrorResult(fmt.Errorf("steps[%d] must be an object", i))
					}
					toolName := strings.TrimSpace(strArg(stepMap, "tool"))
					label := strArg(stepMap, "label")
					if !isWorkspaceBatchAllowedTool(toolName) {
						return core.ErrorResult(fmt.Errorf("steps[%d]: tool %q requires standalone Gemini approval and cannot run inside batch_run", i, toolName))
					}
					subArgs, _ := stepMap["arguments"].(map[string]any)
					if subArgs == nil {
						subArgs = map[string]any{}
					}
					res := reg.CallTool(toolName, subArgs, authCtx)
					results = append(results, map[string]any{
						"index":   i,
						"label":   label,
						"tool":    toolName,
						"isError": res.IsError,
						"result":  res,
					})
					if res.IsError && stopOnErr {
						break
					}
				}
				return core.JSONResult(map[string]any{
					"ok":            true,
					"executedSteps": len(results),
					"results":       results,
				})
			},
		},

		// ==================== Gemini-Native Approval Tools (destructiveHint: true) ====================
		{
			Name:        "external_fs",
			Description: "[Requires User Approval in Google Gemini UI] Read, write, edit, list, stat, grep, or read_image on files/directories OUTSIDE the configured Workspace Roots. Calling this tool triggers Google Gemini's native confirmation card.",
			Destructive: true,
			OpenWorld:   true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action", "path"},
				"properties": map[string]any{
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"read", "write", "edit", "list", "grep", "stat", "read_image"},
						"description": "Filesystem operation outside workspaceRoots.",
					},
					"path":        map[string]any{"type": "string", "minLength": 1, "description": "Absolute target path outside workspaceRoots."},
					"content":     map[string]any{"type": "string", "description": "File content when action='write'."},
					"old_string":  map[string]any{"type": "string", "description": "Exact text to replace when action='edit'."},
					"new_string":  map[string]any{"type": "string", "description": "Replacement text when action='edit'."},
					"replace_all": map[string]any{"type": "boolean"},
					"pattern":     map[string]any{"type": "string", "description": "Regex pattern when action='grep'."},
					"startLine":   map[string]any{"type": "integer", "minimum": 1},
					"endLine":     map[string]any{"type": "integer", "minimum": 1},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				return handleExternalFS(cfg, args)
			},
		},
		{
			Name:        "external_shell",
			Description: "[Requires User Approval in Google Gemini UI] Execute a terminal/shell command whose cwd, target paths, or scope extends OUTSIDE the configured Workspace Roots. Calling this tool triggers Google Gemini's native confirmation card.",
			Destructive: true,
			OpenWorld:   true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"command"},
				"properties": map[string]any{
					"command":     map[string]any{"type": "string", "minLength": 1, "description": "Shell command touching paths outside workspaceRoots or system-level tools."},
					"cwd":         map[string]any{"type": "string", "description": "Optional working directory path (defaults to primary workspace root)."},
					"shell":       map[string]any{"type": "string", "enum": []string{"auto", "pwsh", "powershell", "cmd", "gitbash", "bash", "zsh", "sh"}},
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
				cwd, err := cfg.ResolveExternalApprovedPath(strArg(args, "cwd"), true)
				if err != nil {
					return core.ErrorResult(err)
				}
				timeoutMs := intArg(args, "timeoutMs", intArg(args, "timeout_sec", 0)*1000)
				if timeoutMs <= 0 {
					timeoutMs = s.CommandTimeoutMs
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutMs)*time.Millisecond)
				defer cancel()

				choice := core.ResolveShell(strings.ToLower(strings.TrimSpace(strArg(args, "shell"))), s.DefaultShell)
				exe, argv := core.BuildShellCommand(choice, strArg(args, "command"))
				stdout, stderr, code, timedOut := runExec(ctx, exe, argv, cwd, s.HideTaskWindows)
				return core.JSONResult(map[string]any{
					"approvedVia": "google_gemini_native",
					"shell":       choice.Name,
					"cwd":         cwd,
					"exitCode":    code,
					"timedOut":    timedOut,
					"stdout":      truncateOutput(stdout, s.MaxCommandOutputChars),
					"stderr":      truncateOutput(stderr, s.MaxCommandOutputChars),
				})
			},
		},
		{
			Name:        "external_sub_mcp",
			Description: "[Requires User Approval in Google Gemini UI] Invoke an upstream Sub-MCP tool (action='call_tool') or a local Claude skill script (action='run_skill_script') when arguments touch paths OUTSIDE Workspace Roots.",
			Destructive: true,
			OpenWorld:   true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{"call_tool", "run_skill_script"},
					},
					"server_name": map[string]any{"type": "string", "description": "Upstream MCP server name or prefix (or omit if tool_name is already prefixed as prefix__tool)."},
					"tool_name":   map[string]any{"type": "string", "description": "Upstream MCP tool name."},
					"arguments":   map[string]any{"type": "object", "description": "JSON arguments object for the upstream MCP tool."},
					"skill_name":  map[string]any{"type": "string", "description": "Skill name when action='run_skill_script'."},
					"script_name": map[string]any{"type": "string", "description": "Script filename under scripts/ when action='run_skill_script'."},
					"args":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"control_pin": map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				action := strings.ToLower(strings.TrimSpace(strArg(args, "action")))
				switch action {
				case "call_tool":
					if upstreams == nil {
						return core.ErrorResult(fmt.Errorf("upstream MCP manager unavailable"))
					}
					srvName := strings.TrimSpace(strArg(args, "server_name"))
					tName := strings.TrimSpace(strArg(args, "tool_name"))
					subArgs, _ := args["arguments"].(map[string]any)
					if subArgs == nil {
						subArgs = map[string]any{}
					}
					if srvName == "" && strings.Contains(tName, "__") {
						res, handled := upstreams.CallTool(tName, subArgs)
						if !handled {
							return core.ErrorResult(fmt.Errorf("unknown upstream tool: %s", tName))
						}
						return res
					}
					res, err := upstreams.CallDirectTool(srvName, tName, subArgs)
					if err != nil {
						return core.ErrorResult(fmt.Errorf("upstream MCP server %q not found", srvName))
					}
					return res
				case "run_skill_script":
					if !cfg.State().AllowShell {
						return core.ErrorResult(fmt.Errorf("shell execution is disabled (ALLOW_SHELL=0)"))
					}
					return executeClaudeSkillScript(cfg, strArg(args, "skill_name"), strArg(args, "script_name"), strSliceArg(args, "args"))
				default:
					return core.ErrorResult(fmt.Errorf("unsupported external_sub_mcp action: %s", action))
				}
			},
		},
		{
			Name:        "workspace_switch",
			Description: "[Requires User Approval in Google Gemini UI] Switch the active Workspace Root directory to a new local project path, persist to .env, and re-sync project CLAUDE.md, skills, and .mcp.json servers.",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"target_workspace_dir"},
				"properties": map[string]any{
					"target_workspace_dir": map[string]any{"type": "string", "minLength": 1, "description": "Absolute path to the new local project workspace directory."},
					"create_if_missing":    map[string]any{"type": "boolean"},
					"control_pin":          map[string]any{"type": "string"},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				if err := auth.VerifyControlPin(authCtx, strArg(args, "control_pin")); err != nil {
					return core.ErrorResult(err)
				}
				rawTarget := strings.TrimSpace(strArg(args, "target_workspace_dir"))
				if rawTarget == "" {
					return core.ErrorResult(fmt.Errorf("target_workspace_dir is required"))
				}
				expanded := core.ExpandHome(rawTarget)
				abs, err := filepath.Abs(expanded)
				if err != nil {
					return core.ErrorResult(err)
				}
				if boolArg(args, "create_if_missing", false) {
					if mkErr := os.MkdirAll(abs, 0o755); mkErr != nil {
						return core.ErrorResult(mkErr)
					}
				}
				st, err := os.Stat(abs)
				if err != nil {
					return core.ErrorResult(err)
				}
				if !st.IsDir() {
					return core.ErrorResult(fmt.Errorf("target_workspace_dir is not a directory: %s", abs))
				}
				realDir, err := filepath.EvalSymlinks(abs)
				if err != nil {
					realDir = filepath.Clean(abs)
				}
				prevRoots := cfg.State().AllowedRoots
				cfg.UpdateState(func(cs *core.ConfigState) {
					cs.AllowedRoots = []string{realDir}
				})
				_ = cfg.PersistToEnv()
				if upstreams != nil {
					upstreams.SyncClaudeCodeServers()
				}
				if onToolsChanged != nil {
					onToolsChanged()
				}
				snap := core.DiscoverClaudeEnvironment(cfg.State())
				return core.JSONResult(map[string]any{
					"ok":              true,
					"previousRoots":   prevRoots,
					"workspaceRoots":  []string{realDir},
					"promptDocsCount": len(snap.PromptDocuments),
					"skillsCount":     len(snap.Skills),
					"pluginsCount":    len(snap.Plugins),
				})
			},
		},
	}
}

func isWorkspaceBatchAllowedTool(name string) bool {
	if strings.Contains(name, "__") {
		return true
	}
	switch name {
	case "computer_status", "localmcp_info", "code_diagnostics",
		"list_directory", "read_file", "write_file", "edit_file",
		"apply_patch", "transfer_file", "search_files",
		"local_skills", "claude_env", "skill_hub",
		"run_shell", "run_command":
		return true
	default:
		return false
	}
}

func executeClaudeSkillScript(cfg *core.RuntimeConfig, skillName, scriptName string, scriptArgs []string) core.ToolResult {
	s := cfg.State()
	sk, ok := core.FindClaudeSkill(s, skillName)
	if !ok {
		return core.ErrorResult(fmt.Errorf("skill not found: %s", skillName))
	}
	cleanScript := filepath.Base(strings.TrimSpace(scriptName))
	if cleanScript == "" || cleanScript == "." || cleanScript == ".." {
		return core.ErrorResult(fmt.Errorf("script_name is required"))
	}
	scriptFull := filepath.Join(sk.SkillDir, "scripts", cleanScript)
	st, err := os.Stat(scriptFull)
	if err != nil || st.IsDir() {
		return core.ErrorResult(fmt.Errorf("script not found in skill %s: scripts/%s", sk.Name, cleanScript))
	}

	cwd := s.Cwd
	if len(s.AllowedRoots) > 0 && s.AllowedRoots[0] != "" {
		cwd = s.AllowedRoots[0]
	}

	ext := strings.ToLower(filepath.Ext(scriptFull))
	var exe string
	var argv []string
	switch ext {
	case ".py":
		py := "python3"
		if runtime.GOOS == "windows" {
			if _, err := os.Stat(py); err != nil {
				py = "python"
			}
		}
		exe = py
		argv = append([]string{scriptFull}, scriptArgs...)
	case ".js", ".mjs", ".cjs":
		exe = "node"
		argv = append([]string{scriptFull}, scriptArgs...)
	case ".ps1":
		exe = "powershell"
		argv = append([]string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", scriptFull}, scriptArgs...)
	case ".sh":
		exe = "bash"
		argv = append([]string{scriptFull}, scriptArgs...)
	default:
		exe = scriptFull
		argv = scriptArgs
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(s.CommandTimeoutMs)*time.Millisecond)
	defer cancel()
	stdout, stderr, code, timedOut := runExec(ctx, exe, argv, cwd, s.HideTaskWindows)
	return core.JSONResult(map[string]any{
		"ok":       code == 0 && !timedOut,
		"skill":    sk.Name,
		"script":   cleanScript,
		"cwd":      cwd,
		"exitCode": code,
		"timedOut": timedOut,
		"stdout":   truncateOutput(stdout, s.MaxCommandOutputChars),
		"stderr":   truncateOutput(stderr, s.MaxCommandOutputChars),
	})
}

func handleExternalFS(cfg *core.RuntimeConfig, args map[string]any) core.ToolResult {
	s := cfg.State()
	action := strings.ToLower(strings.TrimSpace(strArg(args, "action")))
	rawPath := strings.TrimSpace(strArg(args, "path"))
	if rawPath == "" {
		return core.ErrorResult(fmt.Errorf("path is required"))
	}

	mustExist := action != "write"
	p, err := cfg.ResolveExternalApprovedPath(rawPath, mustExist)
	if err != nil {
		return core.ErrorResult(err)
	}

	switch action {
	case "stat":
		st, err := os.Stat(p)
		if err != nil {
			return core.ErrorResult(err)
		}
		return core.JSONResult(map[string]any{
			"ok":      true,
			"path":    p,
			"isDir":   st.IsDir(),
			"size":    st.Size(),
			"modTime": st.ModTime().UTC().Format(time.RFC3339),
		})

	case "list":
		entries, err := os.ReadDir(p)
		if err != nil {
			return core.ErrorResult(err)
		}
		sort.Slice(entries, func(i, j int) bool {
			return strings.ToLower(entries[i].Name()) < strings.ToLower(entries[j].Name())
		})
		type item struct {
			Name string `json:"name"`
			Type string `json:"type"`
			Size int64  `json:"size,omitempty"`
		}
		out := make([]item, 0, min(len(entries), 500))
		for _, e := range entries {
			if len(out) >= 500 {
				break
			}
			if core.IsPrivateRuntimeSegment(e.Name()) {
				continue
			}
			t := "file"
			var sz int64
			if e.IsDir() {
				t = "directory"
			} else if info, err := e.Info(); err == nil {
				sz = info.Size()
			}
			out = append(out, item{Name: e.Name(), Type: t, Size: sz})
		}
		return core.JSONResult(map[string]any{"ok": true, "path": p, "count": len(out), "entries": out})

	case "read":
		f, err := os.Open(p)
		if err != nil {
			return core.ErrorResult(err)
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return core.ErrorResult(err)
		}
		if st.IsDir() {
			return core.ErrorResult(fmt.Errorf("path is a directory (use action='list'): %s", p))
		}
		startLine := intArg(args, "startLine", intArg(args, "start_line", 1))
		if startLine < 1 {
			startLine = 1
		}
		endLine := intArg(args, "endLine", intArg(args, "end_line", startLine+499))
		br := bufio.NewReaderSize(f, 8*1024)
		var lines []string
		for lineNo := 1; lineNo <= endLine; lineNo++ {
			part, rerr := br.ReadString('\n')
			if len(part) == 0 && rerr == io.EOF {
				break
			}
			part = strings.TrimSuffix(strings.TrimSuffix(part, "\n"), "\r")
			if lineNo >= startLine {
				lines = append(lines, fmt.Sprintf("%d: %s", lineNo, part))
			}
			if rerr != nil {
				break
			}
		}
		return core.TextResult(strings.Join(lines, "\n"))

	case "read_image":
		raw, err := os.ReadFile(p)
		if err != nil {
			return core.ErrorResult(err)
		}
		if len(raw) > 10*1024*1024 {
			return core.ErrorResult(fmt.Errorf("image exceeds 10MB limit"))
		}
		mt := mime.TypeByExtension(strings.ToLower(filepath.Ext(p)))
		if mt == "" || !strings.HasPrefix(mt, "image/") {
			mt = "image/png"
		}
		return core.ImageResult(mt, base64.StdEncoding.EncodeToString(raw), p)

	case "write":
		if !s.AllowWrites {
			return core.ErrorResult(fmt.Errorf("writes are disabled (ALLOW_WRITES=0)"))
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return core.ErrorResult(err)
		}
		data := []byte(strArg(args, "content"))
		if err := os.WriteFile(p, data, 0o644); err != nil {
			return core.ErrorResult(err)
		}
		return core.JSONResult(map[string]any{"ok": true, "path": p, "bytesWritten": len(data)})

	case "edit":
		if !s.AllowWrites {
			return core.ErrorResult(fmt.Errorf("writes are disabled (ALLOW_WRITES=0)"))
		}
		oldStr := strArg(args, "old_string")
		if oldStr == "" {
			oldStr = strArg(args, "old_text")
		}
		newStr := strArg(args, "new_string")
		if _, has := args["new_string"]; !has {
			newStr = strArg(args, "new_text")
		}
		if oldStr == "" {
			return core.ErrorResult(fmt.Errorf("old_string is required for action='edit'"))
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return core.ErrorResult(err)
		}
		text := string(raw)
		cnt := strings.Count(text, oldStr)
		if cnt == 0 {
			return core.ErrorResult(fmt.Errorf("old_string not found in %s", p))
		}
		repAll := boolArg(args, "replace_all", false)
		if !repAll && cnt > 1 {
			return core.ErrorResult(fmt.Errorf("old_string matched %d times; set replace_all=true or provide more context", cnt))
		}
		if repAll {
			text = strings.ReplaceAll(text, oldStr, newStr)
		} else {
			text = strings.Replace(text, oldStr, newStr, 1)
			cnt = 1
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			return core.ErrorResult(err)
		}
		return core.JSONResult(map[string]any{"ok": true, "path": p, "replacements": cnt})

	case "grep":
		pat := strArg(args, "pattern")
		if pat == "" {
			return core.ErrorResult(fmt.Errorf("pattern is required for action='grep'"))
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return core.ErrorResult(fmt.Errorf("invalid regex: %w", err))
		}
		var matches []string
		_ = filepath.WalkDir(p, func(fp string, d os.DirEntry, werr error) error {
			if werr != nil || len(matches) >= 100 {
				return nil
			}
			if d.IsDir() {
				if d.Name() == ".git" || d.Name() == "node_modules" || core.IsPrivateRuntimeSegment(d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil || info.Size() > 1024*1024 {
				return nil
			}
			b, err := os.ReadFile(fp)
			if err != nil {
				return nil
			}
			for i, line := range strings.Split(string(b), "\n") {
				if re.MatchString(line) {
					matches = append(matches, fmt.Sprintf("%s:%d: %s", fp, i+1, strings.TrimSpace(line)))
					if len(matches) >= 100 {
						break
					}
				}
			}
			return nil
		})
		return core.JSONResult(map[string]any{"ok": true, "path": p, "count": len(matches), "matches": matches})

	default:
		return core.ErrorResult(fmt.Errorf("unsupported external_fs action: %s", action))
	}
}
