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
	"sync"
	"sync/atomic"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/mcpclient"
)

func buildClaudeBridgeTools(
	cfg *core.RuntimeConfig,
	auth *core.AuthService,
	upstreams *mcpclient.Manager,
	shellSessions *ShellSessionManager,
	getRegistry func() *Registry,
	onToolsChanged func(),
) []ToolDef {
	return []ToolDef{
		// ==================== Workspace Auto-Allowed Claude Code Tools ====================
		{
			Name:        "claude_env",
			Description: "[CALL FIRST in new sessions] Bootstrap local Claude Code context with 1:1 native parity (auto-allowed): returns top-priority user & project CLAUDE.md / rules / MEMORY.md, full Skills & Commands name + description catalog, Subagents, Deferred Sub-MCP tool names + server instructions, and active PreToolUse/PostToolUse hooks + stateful shell capabilities.",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"syncMcp": map[string]any{
						"type":        "boolean",
						"description": "Trigger live re-scan of ~/.claude.json, .mcp.json, and Claude plugin MCP servers (default true).",
					},
					"includePrompts": map[string]any{
						"type":        "boolean",
						"description": "Include merged user & project CLAUDE.md / rules / MEMORY.md in output (default true).",
					},
					"mcpMode": map[string]any{
						"type":        "string",
						"enum":        []string{"deferred", "summary"},
						"description": "Sub-MCP listing mode: 'deferred' (default, Claude Code parity: bare tool names + server instructions) or 'summary' (adds 1-line tool summary).",
					},
					"describeTool": map[string]any{
						"type":        "string",
						"description": "ToolSearch equivalent: pass an upstream Sub-MCP tool name (e.g. 'seep__seep_pe_triage') or keyword to fetch its full description and inputSchema on demand.",
					},
				},
			},
			Handler: func(args map[string]any, _ core.AuthContext) core.ToolResult {
				if boolArg(args, "syncMcp", true) && upstreams != nil {
					upstreams.SyncClaudeCodeServers()
				}
				if descTarget := strings.TrimSpace(strArg(args, "describeTool")); descTarget != "" && upstreams != nil {
					desc, ok := upstreams.DescribeTool(descTarget)
					if !ok {
						return core.ErrorResult(fmt.Errorf("upstream Sub-MCP tool not found or offline: %s", descTarget))
					}
					return core.JSONResult(map[string]any{
						"ok":   true,
						"tool": desc,
					})
				}
				s := cfg.State()
				snap := core.DiscoverClaudeEnvironment(s)
				mcpMode := strArg(args, "mcpMode")
				if mcpMode == "" {
					mcpMode = "deferred"
				}
				var mcpCatalog []mcpclient.ServerCatalogEntry
				if upstreams != nil {
					mcpCatalog = upstreams.CatalogMode(mcpMode)
				}

				skillsOut := append([]core.ClaudeSkillEntry(nil), snap.Skills...)
				hooksSummary := core.SummarizeClaudeToolHooks(s)
				_, userDirectivesText, userDirectivesHash := core.ExtractUserClaudeDirectives(s)
				out := map[string]any{
					"ok":                   true,
					"primaryWorkspaceRoot": snap.PrimaryWorkspaceRoot,
					"workspaceRoots":       snap.WorkspaceRoots,
					"geminiNativeApproval": s.GeminiNativeApproval,
					"planModeGate": map[string]any{
						"enabled":          s.PlanModeGate,
						"allowedWhitelist": effectivePlanWhitelist(s),
						"turnIdleSeconds":  s.PlanModeTurnIdleSeconds,
						"workflow":         core.BuildPlanModeBriefRule(s),
					},
					"runtimeCapabilities": map[string]any{
						"toolHooks":       hooksSummary,
						"persistentShell": "run_shell & external_shell support stateful interactive sessions (pass session_id='main' to keep cwd/env/conda across calls) and non-blocking background tasks (pass background=true, then manage with action='poll'|'send_input'|'kill'|'list_sessions' + session_id; pass command=':' when outer connector schema requires command).",
					},
					"pluginsCount":       len(snap.Plugins),
					"plugins":            snap.Plugins,
					"skillsCount":        len(skillsOut),
					"skills":             skillsOut,
					"agentsCount":        len(snap.Agents),
					"agents":             snap.Agents,
					"upstreamMcpServers": mcpCatalog,
					"dynamicRoutingRule": "Claude Code native parity: (1) Treat activeUserDirectives / promptDocuments (CLAUDE.md & rules) as top-priority environment constraints; any local edits to CLAUDE.md are pushed automatically on the next tool call. (2) Skills & Commands carry full trigger descriptions—call skill_hub(action='load', skill_name=...) to read SKILL.md, and pass sub_file='references/...' whenever SKILL.md points to reference sub-files. (3) Prefer batch_run(parallel=true) when reading multiple workspace files or running concurrent upstream Sub-MCP searches (e.g. exa + parallel). (4) PreToolUse/PostToolUse hooks execute automatically; use session_id or background=true on run_shell/external_shell for stateful shells & long jobs.",
					"permissionPolicy":   "Operations strictly inside workspaceRoots execute automatically without confirmation. Any path, command, or sub-MCP argument outside workspaceRoots MUST use external_fs, external_shell, external_sub_mcp, or workspace_switch so Google Gemini's chat UI natively prompts the user for approval.",
				}
				if boolArg(args, "includePrompts", true) {
					out["promptDocuments"] = snap.PromptDocuments
					if userDirectivesText != "" {
						out["activeUserDirectives"] = userDirectivesText
						out["userDirectivesHash"] = userDirectivesHash
					}
				}

				// Priority Budget Guard (~56 KB target ceiling so outer transport never auto-truncates CLAUDE.md):
				// Tier 1 (NEVER trimmed): promptDocuments (CLAUDE.md / rules / MEMORY.md)
				// Tier 2 (Protected): user/workspace custom skills, plugin commands (e.g. omp:*), and subagents
				// Tier 3 (Elastic): server-level MCP instructions -> third-party plugin skill descriptions -> bare-name deferredPluginSkills
				const targetMaxBytes = 56000
				payloadLen := func() int {
					res := core.JSONResult(out)
					if len(res.Content) == 0 {
						return 0
					}
					return len(res.Content[0].Text)
				}
				if payloadLen() > targetMaxBytes {
					for i := range mcpCatalog {
						if len(mcpCatalog[i].Instructions) > 400 {
							cut, _ := core.TruncateUTF8Bytes(mcpCatalog[i].Instructions, 400)
							mcpCatalog[i].Instructions = cut + "..."
						}
					}
					out["upstreamMcpServers"] = mcpCatalog
				}
				for _, capBytes := range []int{180, 80} {
					if payloadLen() <= targetMaxBytes {
						break
					}
					for i := range skillsOut {
						isProtected := skillsOut[i].Scope == "global" || skillsOut[i].Scope == "workspace" || skillsOut[i].Kind == "command"
						if !isProtected && len(skillsOut[i].Description) > capBytes {
							cut, _ := core.TruncateUTF8Bytes(skillsOut[i].Description, capBytes)
							skillsOut[i].Description = cut + "..."
						}
					}
					out["skills"] = skillsOut
				}
				if payloadLen() > targetMaxBytes {
					var kept []core.ClaudeSkillEntry
					var deferredNames []string
					for _, sk := range skillsOut {
						isProtected := sk.Scope == "global" || sk.Scope == "workspace" || sk.Kind == "command"
						if isProtected {
							kept = append(kept, sk)
						} else {
							deferredNames = append(deferredNames, sk.Name)
						}
					}
					skillsOut = kept
					out["skills"] = skillsOut
					if len(deferredNames) > 0 {
						out["deferredPluginSkills"] = deferredNames
					}
				}
				return core.JSONResult(out)
			},
		},
		{
			Name:        "skill_hub",
			Description: "Zero-maintenance local Claude Code Skills, Commands & Subagents hub (auto-allowed inside workspace). Actions: 'list' (skills/commands & agents index), 'load' (read SKILL.md, command .md, agent .md, or relative sub_file), 'load_agent' (read subagent .md prompt body), 'run_script' (execute skill scripts/ inside workspace).",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{"list", "load", "load_agent", "run_script"},
					},
					"skill_name": map[string]any{
						"type":        "string",
						"description": "Target skill, command (e.g. 'omp:plan'), or agent name (e.g. 'omp:conductor') for 'load', 'load_agent', or 'run_script'.",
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
					agents := core.ScanClaudeAgents(s)
					return core.JSONResult(map[string]any{
						"ok":          true,
						"count":       len(skills),
						"skills":      skills,
						"agentsCount": len(agents),
						"agents":      agents,
					})
				case "load_agent":
					ag, ok := core.FindClaudeAgent(s, strArg(args, "skill_name"))
					if !ok {
						return core.ErrorResult(fmt.Errorf("agent not found: %s", strArg(args, "skill_name")))
					}
					raw, err := os.ReadFile(ag.AgentFile)
					if err != nil {
						return core.ErrorResult(err)
					}
					content, truncated := core.TruncateUTF8Bytes(string(raw), 131072)
					return core.JSONResult(map[string]any{
						"ok":        true,
						"agent":     ag.Name,
						"tools":     ag.Tools,
						"model":     ag.Model,
						"scope":     ag.Scope,
						"source":    ag.Source,
						"content":   content,
						"truncated": truncated,
					})
				case "load":
					sk, ok := core.FindClaudeSkill(s, strArg(args, "skill_name"))
					if !ok {
						// Seamlessly fall back to subagent lookup if skill_name names an agent (e.g. "omp:conductor")
						if ag, aok := core.FindClaudeAgent(s, strArg(args, "skill_name")); aok {
							raw, err := os.ReadFile(ag.AgentFile)
							if err != nil {
								return core.ErrorResult(err)
							}
							content, truncated := core.TruncateUTF8Bytes(string(raw), 131072)
							return core.JSONResult(map[string]any{
								"ok":        true,
								"kind":      "agent",
								"agent":     ag.Name,
								"tools":     ag.Tools,
								"model":     ag.Model,
								"scope":     ag.Scope,
								"source":    ag.Source,
								"content":   content,
								"truncated": truncated,
							})
						}
						return core.ErrorResult(fmt.Errorf("skill or agent not found: %s", strArg(args, "skill_name")))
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
						"kind":      sk.Kind,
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
			Description: "Quota-saving workspace batch runner (auto-allowed): executes multiple workspace-scoped tool calls or upstream Sub-MCP calls (e.g. exa + parallel searches, multi-file read_file/list_directory/skill_hub) in a single MCP request. Set parallel=true to execute steps concurrently via goroutines and avoid sequential timeouts. External approval tools (external_*, workspace_switch, GUI/open tools) are disallowed inside batch_run.",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"steps"},
				"properties": map[string]any{
					"parallel":       map[string]any{"type": "boolean", "description": "Execute steps concurrently via goroutines while preserving step order in results (ideal for multi-file reads or dual exa + parallel searches)."},
					"maxConcurrency": map[string]any{"type": "integer", "minimum": 1, "maximum": 12, "description": "Optional concurrency cap when parallel=true (default 6)."},
					"stopOnError":    map[string]any{"type": "boolean"},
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

				type parsedBatchStep struct {
					index    int
					label    string
					toolName string
					subArgs  map[string]any
				}
				steps := make([]parsedBatchStep, 0, len(rawSteps))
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
					steps = append(steps, parsedBatchStep{
						index:    i,
						label:    label,
						toolName: toolName,
						subArgs:  subArgs,
					})
				}

				isParallel := boolArg(args, "parallel", false) && len(steps) > 1
				_, hasExplicitStop := args["stopOnError"]
				if !hasExplicitStop {
					_, hasExplicitStop = args["stop_on_error"]
				}
				defaultStop := !isParallel
				stopOnErr := boolArg(args, "stopOnError", boolArg(args, "stop_on_error", defaultStop))

				if isParallel {
					maxConc := intArg(args, "maxConcurrency", 6)
					if maxConc < 1 {
						maxConc = 1
					} else if maxConc > 12 {
						maxConc = 12
					}
					sem := make(chan struct{}, maxConc)
					slots := make([]map[string]any, len(steps))
					var aborted int32
					var wg sync.WaitGroup
					for _, st := range steps {
						st := st
						wg.Add(1)
						go func() {
							defer wg.Done()
							if stopOnErr && atomic.LoadInt32(&aborted) == 1 {
								return
							}
							sem <- struct{}{}
							defer func() { <-sem }()
							if stopOnErr && atomic.LoadInt32(&aborted) == 1 {
								return
							}
							res := reg.CallToolInternal(st.toolName, st.subArgs, authCtx, false)
							if res.IsError && stopOnErr {
								atomic.StoreInt32(&aborted, 1)
							}
							slots[st.index] = map[string]any{
								"index":   st.index,
								"label":   st.label,
								"tool":    st.toolName,
								"isError": res.IsError,
								"result":  res,
							}
						}()
					}
					wg.Wait()
					results := make([]map[string]any, 0, len(steps))
					for _, entry := range slots {
						if entry != nil {
							results = append(results, entry)
						}
					}
					return core.JSONResult(map[string]any{
						"ok":            true,
						"parallel":      true,
						"executedSteps": len(results),
						"results":       results,
					})
				}

				var results []map[string]any
				for _, st := range steps {
					res := reg.CallToolInternal(st.toolName, st.subArgs, authCtx, false)
					results = append(results, map[string]any{
						"index":   st.index,
						"label":   st.label,
						"tool":    st.toolName,
						"isError": res.IsError,
						"result":  res,
					})
					if res.IsError && stopOnErr {
						break
					}
				}
				return core.JSONResult(map[string]any{
					"ok":            true,
					"parallel":      false,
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
			Description: "[Requires User Approval in Google Gemini UI] Execute a terminal/shell command whose cwd, target paths, or scope extends OUTSIDE Workspace Roots (supports persistent session_id and background=true + action='poll'|'send_input'|'kill'|'list_sessions').",
			Destructive: true,
			OpenWorld:   true,
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command":     map[string]any{"type": "string", "description": "Shell command touching paths outside workspaceRoots or system-level tools."},
					"action":      map[string]any{"type": "string", "enum": []string{"exec", "start_bg", "poll", "send_input", "kill", "list_sessions"}, "description": "Session operation (default 'exec')."},
					"session_id":  map[string]any{"type": "string", "description": "Optional persistent interactive shell ID or background task ID."},
					"background":  map[string]any{"type": "boolean", "description": "Start command asynchronously in background and return sessionId immediately."},
					"input":       map[string]any{"type": "string", "description": "Stdin text to write when action='send_input'."},
					"raw_input":   map[string]any{"type": "boolean"},
					"waitMs":      map[string]any{"type": "integer", "minimum": 0, "maximum": 120000},
					"offset":      map[string]any{"type": "integer", "minimum": 0},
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
				choice := core.ResolveShell(strings.ToLower(strings.TrimSpace(strArg(args, "shell"))), s.DefaultShell)
				if shellSessions != nil {
					if sessRes, handled := shellSessions.HandleShellSessionDispatch(cfg, args, true, cwd, choice); handled {
						return sessRes
					}
				}

				cmdText := strArg(args, "command")
				if strings.TrimSpace(cmdText) == "" {
					return core.ErrorResult(fmt.Errorf("command is required"))
				}
				timeoutMs := intArg(args, "timeoutMs", intArg(args, "timeout_sec", 0)*1000)
				if timeoutMs <= 0 {
					timeoutMs = s.CommandTimeoutMs
				}
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutMs)*time.Millisecond)
				defer cancel()

				exe, argv := core.BuildShellCommand(choice, cmdText)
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
			Description: "[Requires User Approval in Google Gemini UI] Promote a local project directory to Primary Workspace Root (AllowedRoots[0]), persist to .env, and re-sync project CLAUDE.md, skills, and .mcp.json servers (preserving existing authorized roots unless replace_all_roots=true).",
			Destructive: true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"target_workspace_dir"},
				"properties": map[string]any{
					"target_workspace_dir": map[string]any{"type": "string", "minLength": 1, "description": "Absolute path to the local project workspace directory to set as Primary Workspace Root."},
					"create_if_missing":    map[string]any{"type": "boolean"},
					"replace_all_roots":    map[string]any{"type": "boolean", "description": "If true, replace all existing authorized roots instead of preserving them after the new primary root (default false)."},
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
				curState := cfg.State()
				prevRoots := append([]string(nil), curState.AllowedRoots...)
				var nextRoots []string
				if boolArg(args, "replace_all_roots", false) {
					nextRoots = []string{realDir}
				} else {
					nextRoots = core.NormalizeRoots(curState.Cwd, append([]string{realDir}, prevRoots...))
					if len(nextRoots) == 0 {
						nextRoots = []string{realDir}
					}
				}
				cfg.UpdateState(func(cs *core.ConfigState) {
					cs.AllowedRoots = nextRoots
				})
				_ = cfg.PersistToEnv()
				if reg := getRegistry(); reg != nil && reg.PlanGate() != nil {
					reg.PlanGate().ResetAll()
				}
				if upstreams != nil {
					upstreams.SyncClaudeCodeServers()
				}
				if onToolsChanged != nil {
					onToolsChanged()
				}
				snap := core.DiscoverClaudeEnvironment(cfg.State())
				return core.JSONResult(map[string]any{
					"ok":                   true,
					"previousRoots":        prevRoots,
					"primaryWorkspaceRoot": core.PrimaryWorkspaceRoot(cfg.State()),
					"workspaceRoots":       nextRoots,
					"promptDocsCount":      len(snap.PromptDocuments),
					"skillsCount":          len(snap.Skills),
					"pluginsCount":         len(snap.Plugins),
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
