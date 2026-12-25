// Copyright 2026 Tong Li (ssesweb) & cc-bridge-mcp contributors
// Licensed under the Apache License, Version 2.0.
// Modified for cc-bridge-mcp: Claude Code environment/skill/batch tools and Gemini-native out-of-workspace approval tools.

package tools

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/mcpclient"
)

const claudeEnvPageBytes = 56000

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
			Description: "[CALL FIRST in new sessions] Bootstrap local Claude Code context with 1:1 native parity (auto-allowed): returns top-priority user & project CLAUDE.md / rules / MEMORY.md, user/workspace Skills & Commands full descriptions + plugin-grouped deferredPluginSkills (search via skill_hub action='search'), Subagents, Deferred Sub-MCP tool names + server instructions, and active PreToolUse/PostToolUse hooks + stateful shell capabilities.",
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
					"pluginSkillsMode": map[string]any{
						"type":        "string",
						"enum":        []string{"deferred", "summary", "full"},
						"description": "Plugin-bundled skills listing mode (overrides configured PLUGIN_SKILLS_MODE): 'deferred' (default: folds plugin skills into plugin-grouped deferredPluginSkills; discover via skill_hub action='search' and load via action='load'), 'summary' (1-line summary per plugin skill), or 'full' (full descriptions within budget).",
					},
					"cursor": map[string]any{
						"type":        "string",
						"description": "If paginated, repeat with identical options and nextCursor as cursor. Concatenate chunk strings in order to recover the full JSON.",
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
				var pending []string
				if upstreams != nil {
					pending = upstreams.PendingServerNames()
				}
				if descTarget := strings.TrimSpace(strArg(args, "describeTool")); descTarget != "" && upstreams != nil {
					desc, ok := upstreams.DescribeTool(descTarget)
					if !ok {
						if len(pending) > 0 {
							return core.ErrorResult(fmt.Errorf("upstream tool %q not found yet; retry after these servers connect: %s", descTarget, strings.Join(pending, ", ")))
						}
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
				rawPluginMode := strings.ToLower(strings.TrimSpace(strArg(args, "pluginSkillsMode")))
				var pluginSkillsMode string
				switch rawPluginMode {
				case "deferred", "summary", "full":
					pluginSkillsMode = rawPluginMode
				default:
					pluginSkillsMode = core.NormalizePluginSkillsMode(s.PluginSkillsMode)
				}
				var mcpCatalog []mcpclient.ServerCatalogEntry
				if upstreams != nil {
					mcpCatalog = upstreams.CatalogMode(mcpMode)
				}

				isFoldablePluginSkill := func(sk core.ClaudeSkillEntry) bool {
					return isPluginBundledSkill(sk) && !sk.Pinned && sk.CustomMode != "expanded"
				}

				skillsOut := make([]core.ClaudeSkillEntry, 0, len(snap.Skills))
				deferredByPlugin := make(map[string][]string)
				var deferredUserSkills []string
				manualOnlyCount := 0
				addDeferredSkill := func(sk core.ClaudeSkillEntry) {
					if plug := extractSkillPluginName(sk); plug != "" {
						deferredByPlugin[plug] = append(deferredByPlugin[plug], sk.Name)
					} else {
						deferredUserSkills = append(deferredUserSkills, sk.Name)
					}
				}

				for _, sk := range snap.Skills {
					// 单技能显式模式覆盖优先级最高；未覆盖时按 frontmatter / skillOverrides / 置顶与全局插件策略计算。
					var effMode string
					switch {
					case sk.CustomMode != "":
						effMode = sk.CustomMode
					case sk.DisableModelInvocation || sk.OverrideMode == "user-invocable-only":
						effMode = "manual-only"
					case !sk.Pinned && sk.OverrideMode == "name-only":
						effMode = "folded"
					case isPluginBundledSkill(sk) && !sk.Pinned:
						switch pluginSkillsMode {
						case "summary":
							effMode = "summary"
						case "full":
							effMode = "expanded"
						default:
							effMode = "folded"
						}
					default:
						effMode = "expanded"
					}
					switch effMode {
					case "manual-only":
						manualOnlyCount++
					case "folded":
						addDeferredSkill(sk)
					case "summary":
						sk.Description = compactSkillSummary(sk.Description, 180)
						skillsOut = append(skillsOut, sk)
					default:
						skillsOut = append(skillsOut, sk)
					}
				}

				agentsOut := make([]core.ClaudeAgentEntry, 0, len(snap.Agents))
				var deferredAgents []string
				manualOnlyAgentsCount := 0
				for _, ag := range snap.Agents {
					switch ag.ContextMode {
					case "manual-only":
						manualOnlyAgentsCount++
					case "folded":
						deferredAgents = append(deferredAgents, ag.Name)
					default:
						agentsOut = append(agentsOut, ag)
					}
				}

				hooksSummary := core.SummarizeClaudeToolHooks(s)
				_, userDirectivesText, userDirectivesHash := core.ExtractUserClaudeDirectives(s)
				out := map[string]any{
					"ok":                   true,
					"primaryWorkspaceRoot": snap.PrimaryWorkspaceRoot,
					"workspaceRoots":       snap.WorkspaceRoots,
					"geminiNativeApproval": s.GeminiNativeApproval,
					"pluginSkillsMode":     pluginSkillsMode,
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
					"agentsCount":        len(agentsOut),
					"agents":             agentsOut,
					"upstreamMcpServers": mcpCatalog,
					"dynamicRoutingRule": "Claude Code native parity: (1) Treat activeUserDirectives / promptDocuments (CLAUDE.md & rules) as top-priority environment constraints; any local edits to CLAUDE.md are pushed automatically on the next tool call. (2) User/workspace Skills & Commands carry full trigger descriptions while plugin-bundled skills fold into plugin-grouped deferredPluginSkills by default (and any skillOverrides='name-only' entries fold into deferredSkills)—call skill_hub(action='search', query=...) to search folded skills by keyword (SkillSearch parity), or skill_hub(action='load', skill_name='...' or 'plugin:skill') to read any SKILL.md and sub_file='references/...'. (3) Prefer batch_run(parallel=true) when reading multiple workspace files or running concurrent upstream Sub-MCP searches (e.g. exa + parallel). (4) PreToolUse/PostToolUse hooks execute automatically; use session_id or background=true on run_shell/external_shell for stateful shells & long jobs.",
					"permissionPolicy":   "Operations strictly inside workspaceRoots execute automatically without confirmation. Any path, command, or sub-MCP argument outside workspaceRoots MUST use external_fs, external_shell, external_sub_mcp, or workspace_switch so Google Gemini's chat UI natively prompts the user for approval.",
				}
				if len(deferredAgents) > 0 {
					sort.Slice(deferredAgents, func(i, j int) bool {
						return strings.ToLower(deferredAgents[i]) < strings.ToLower(deferredAgents[j])
					})
					out["deferredAgentsCount"] = len(deferredAgents)
					out["deferredAgents"] = deferredAgents
				}
				if manualOnlyAgentsCount > 0 {
					out["manualOnlyAgentsCount"] = manualOnlyAgentsCount
				}
				if len(pending) > 0 {
					out["connectingMcpServers"] = pending
					out["mcpRetryHint"] = "The catalog is still loading. Retry claude_env(syncMcp=false) after these servers connect."
				}
				syncSkillFields := func() {
					out["skillsCount"] = len(skillsOut)
					out["skills"] = skillsOut
					totalDeferredPlug := 0
					for plug, names := range deferredByPlugin {
						sort.Slice(names, func(i, j int) bool {
							return strings.ToLower(names[i]) < strings.ToLower(names[j])
						})
						deferredByPlugin[plug] = names
						totalDeferredPlug += len(names)
					}
					if totalDeferredPlug > 0 {
						out["deferredPluginSkillsCount"] = totalDeferredPlug
						out["deferredPluginSkills"] = deferredByPlugin
					} else {
						delete(out, "deferredPluginSkillsCount")
						delete(out, "deferredPluginSkills")
					}
					if len(deferredUserSkills) > 0 {
						sort.Slice(deferredUserSkills, func(i, j int) bool {
							return strings.ToLower(deferredUserSkills[i]) < strings.ToLower(deferredUserSkills[j])
						})
						out["deferredSkillsCount"] = len(deferredUserSkills)
						out["deferredSkills"] = deferredUserSkills
					} else {
						delete(out, "deferredSkillsCount")
						delete(out, "deferredSkills")
					}
					if manualOnlyCount > 0 {
						out["manualOnlySkillsCount"] = manualOnlyCount
					} else {
						delete(out, "manualOnlySkillsCount")
					}
				}
				syncSkillFields()
				if boolArg(args, "includePrompts", true) {
					out["promptDocuments"] = snap.PromptDocuments
					if userDirectivesText != "" {
						out["activeUserDirectives"] = userDirectivesText
						out["userDirectivesHash"] = userDirectivesHash
					}
				}

				// Priority Budget Guard (~56 KB target ceiling so outer transport never auto-truncates CLAUDE.md):
				// Tier 1 (NEVER trimmed): promptDocuments (CLAUDE.md / rules / MEMORY.md)
				// Tier 2 (Protected): user/workspace custom skills, pinned skills, plugin commands (e.g. omp:*), and subagents
				// Tier 3 (Elastic): expanded plugin skills (when pluginSkillsMode!='deferred') -> server-level MCP instructions -> external catalog skills
				const targetMaxBytes = claudeEnvPageBytes
				payloadLen := func() int {
					res := core.JSONResult(out)
					if len(res.Content) == 0 {
						return 0
					}
					return len(res.Content[0].Text)
				}
				if payloadLen() > targetMaxBytes {
					// Step A: Shrink then fold expanded plugin skills first so MCP instructions stay intact whenever possible.
					if pluginSkillsMode != "deferred" {
						for _, capBytes := range []int{180, 80} {
							if payloadLen() <= targetMaxBytes {
								break
							}
							changed := false
							for i := range skillsOut {
								if isFoldablePluginSkill(skillsOut[i]) && len(skillsOut[i].Description) > capBytes {
									cut, _ := core.TruncateUTF8Bytes(skillsOut[i].Description, capBytes)
									skillsOut[i].Description = cut + "..."
									changed = true
								}
							}
							if changed {
								syncSkillFields()
							}
						}
						if payloadLen() > targetMaxBytes {
							kept := make([]core.ClaudeSkillEntry, 0, len(skillsOut))
							moved := false
							for _, sk := range skillsOut {
								if isFoldablePluginSkill(sk) {
									addDeferredSkill(sk)
									moved = true
								} else {
									kept = append(kept, sk)
								}
							}
							if moved {
								skillsOut = kept
								syncSkillFields()
							}
						}
					}

					// Step B: Trim verbose upstream MCP server instructions if still over budget.
					if payloadLen() > targetMaxBytes {
						changed := false
						for i := range mcpCatalog {
							if len(mcpCatalog[i].Instructions) > 400 {
								cut, _ := core.TruncateUTF8Bytes(mcpCatalog[i].Instructions, 400)
								mcpCatalog[i].Instructions = cut + "..."
								changed = true
							}
						}
						if changed {
							out["upstreamMcpServers"] = mcpCatalog
						}
					}

					// Step C: Last-resort elastic trimming for unpinned non-plugin external catalog skills.
					isElasticCatalog := func(sk core.ClaudeSkillEntry) bool {
						return sk.Scope == "catalog" && sk.Kind != "command" && !sk.Pinned && sk.CustomMode != "expanded"
					}
					for _, capBytes := range []int{180, 80} {
						if payloadLen() <= targetMaxBytes {
							break
						}
						changed := false
						for i := range skillsOut {
							if isElasticCatalog(skillsOut[i]) && len(skillsOut[i].Description) > capBytes {
								cut, _ := core.TruncateUTF8Bytes(skillsOut[i].Description, capBytes)
								skillsOut[i].Description = cut + "..."
								changed = true
							}
						}
						if changed {
							syncSkillFields()
						}
					}
					if payloadLen() > targetMaxBytes {
						kept := make([]core.ClaudeSkillEntry, 0, len(skillsOut))
						moved := false
						for _, sk := range skillsOut {
							if isElasticCatalog(sk) {
								addDeferredSkill(sk)
								moved = true
							} else {
								kept = append(kept, sk)
							}
						}
						if moved {
							skillsOut = kept
							syncSkillFields()
						}
					}
				}
				return paginateClaudeEnvResult(out, strArg(args, "cursor"))
			},
		},
		{
			Name:        "skill_hub",
			Description: "Zero-maintenance local Claude Code Skills, Commands & Subagents hub (auto-allowed inside workspace). Actions: 'search' (keyword/plugin search across folded plugin skills, commands & subagents), 'list' (skills/commands & agents index), 'load' (read SKILL.md, command .md, agent .md, or relative sub_file; supports both 'skill' and 'plugin:skill'), 'load_agent' (read subagent .md prompt body), 'run_script' (execute skill scripts/ inside workspace).",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{"list", "search", "load", "load_agent", "run_script"},
					},
					"query": map[string]any{
						"type":        "string",
						"description": "Keyword(s) to search skill, command, and subagent names, plugin names, and full descriptions (SkillSearch equivalent for deferredPluginSkills).",
					},
					"plugin": map[string]any{
						"type":        "string",
						"description": "Optional plugin name filter (e.g. 'oh-my-claudecode' or 'omp') for 'search' or 'list'.",
					},
					"limit": map[string]any{
						"type":        "integer",
						"minimum":     1,
						"maximum":     50,
						"description": "Max combined skills and agents for search (default 10, or 20 when filtering only by plugin).",
					},
					"include_manual": map[string]any{
						"type":        "boolean",
						"description": "Include disable-model-invocation / user-invocable-only entries in 'list' or 'search' (default false).",
					},
					"skill_name": map[string]any{
						"type":        "string",
						"description": "Target skill ('skill' or 'plugin:skill'), command (e.g. 'omp:plan'), or agent name (e.g. 'omp:conductor') for 'load', 'load_agent', or 'run_script'.",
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
				case "search":
					rawQuery := strings.TrimSpace(strArg(args, "query"))
					pluginFilter := strings.TrimSpace(strArg(args, "plugin"))
					if rawQuery == "" && pluginFilter == "" {
						return core.ErrorResult(fmt.Errorf("query or plugin is required for skill_hub action='search'"))
					}
					includeManual := boolArg(args, "include_manual", false)
					defaultLimit := 10
					if rawQuery == "" && pluginFilter != "" {
						defaultLimit = 20
					}
					limit := intArg(args, "limit", defaultLimit)
					if limit < 1 {
						limit = 1
					} else if limit > 50 {
						limit = 50
					}
					qLower := strings.ToLower(rawQuery)
					tokens := strings.Fields(qLower)
					plugFilterLow := strings.ToLower(pluginFilter)

                    // 共用一个排序和名额池，避免低分技能挤掉同名精确匹配的代理。
                    type match struct {
                        score int
                        name string
                        skill *core.ClaudeSkillEntry
                        agent *core.ClaudeAgentEntry
                    }
                    allSkills, allAgents := core.ScanClaudeSkillsAndAgents(s)
                    var hits []match
                    for i := range allSkills {
                        sk := &allSkills[i]
                        if !includeManual && sk.ContextMode == "manual-only" {
                            continue
                        }
                        plug := extractSkillPluginName(*sk)
                        if plugFilterLow != "" && !strings.EqualFold(plug, plugFilterLow) {
                            continue
                        }
                        if score := scoreSearchMatch(qLower, tokens, sk.Name, plug, sk.Source, sk.Description); score > 0 {
                            hits = append(hits, match{score: score, name: strings.ToLower(sk.Name), skill: sk})
                        }
                    }
                    for i := range allAgents {
                        ag := &allAgents[i]
                        if !includeManual && ag.ContextMode == "manual-only" {
                            continue
                        }
                        plug := agentPluginName(*ag)
                        if plugFilterLow != "" && !strings.EqualFold(plug, plugFilterLow) {
                            continue
                        }
                        if score := scoreSearchMatch(qLower, tokens, ag.Name, plug, ag.Source, ag.Description); score > 0 {
                            hits = append(hits, match{score: score, name: strings.ToLower(ag.Name), agent: ag})
                        }
                    }
                    sort.SliceStable(hits, func(i,j int) bool {
                        if hits[i].score != hits[j].score { return hits[i].score > hits[j].score }
                        return hits[i].name < hits[j].name
                    })
                    matchedSkills := make([]core.ClaudeSkillEntry, 0)
                    matchedAgents := make([]core.ClaudeAgentEntry, 0)
                    for _, h := range hits[:min(limit, len(hits))] {
                        if h.skill != nil {
                            sk := *h.skill
                            if cut, truncated := core.TruncateUTF8Bytes(sk.Description, 600); truncated {
                                sk.Description = cut + "..."
                            }
                            matchedSkills = append(matchedSkills, sk)
                        } else {
                            matchedAgents = append(matchedAgents, *h.agent)
                        }
                    }
                    return core.JSONResult(map[string]any{
                        "ok": true, "query": rawQuery, "plugin": pluginFilter,
                        "totalMatches": len(hits),
                        "count": len(matchedSkills), "skills": matchedSkills,
                        "agentsCount": len(matchedAgents), "agents": matchedAgents,
                    })
				case "list", "":
					includeManual := boolArg(args, "include_manual", false)
					rawQuery := strings.TrimSpace(strArg(args, "query"))
					pluginFilter := strings.TrimSpace(strArg(args, "plugin"))
					qLower := strings.ToLower(rawQuery)
					tokens := strings.Fields(qLower)
					plugFilterLow := strings.ToLower(pluginFilter)

					allSkills, allAgents := core.ScanClaudeSkillsAndAgents(s)
					skills := make([]core.ClaudeSkillEntry, 0, len(allSkills))
					for _, sk := range allSkills {
						if !includeManual && sk.ContextMode == "manual-only" {
							continue
						}
						plug := extractSkillPluginName(sk)
						if plugFilterLow != "" && !strings.EqualFold(plug, plugFilterLow) {
							continue
						}
						if len(tokens) > 0 && scoreSearchMatch(qLower, tokens, sk.Name, plug, sk.Source, sk.Description) <= 0 {
							continue
						}
						skills = append(skills, sk)
					}
					agents := make([]core.ClaudeAgentEntry, 0, len(allAgents))
					for _, ag := range allAgents {
						if !includeManual && ag.ContextMode == "manual-only" {
							continue
						}
						plug := agentPluginName(ag)
                        if plugFilterLow != "" && !strings.EqualFold(plug, plugFilterLow) {
                            continue
						}
						if len(tokens) > 0 && scoreSearchMatch(qLower, tokens, ag.Name, plug, ag.Source, ag.Description) <= 0 {
							continue
						}
						agents = append(agents, ag)
					}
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
						if core.SkillNameReserved(s, strArg(args, "skill_name")) {
 return core.ErrorResult(fmt.Errorf("skill disabled or ambiguous: %s", strArg(args, "skill_name")))
}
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
					return executeClaudeSkillScript(cfg, strArg(args, "skill_name"), strArg(args, "script_name"), strSliceArg(args, "args"), false)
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
					return executeClaudeSkillScript(cfg, strArg(args, "skill_name"), strArg(args, "script_name"), strSliceArg(args, "args"), true)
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

func extractSkillPluginName(sk core.ClaudeSkillEntry) string {
	if p := strings.TrimSpace(sk.Plugin); p != "" {
		return p
	}
	if strings.HasPrefix(sk.Source, "plugin/") {
		return strings.TrimPrefix(sk.Source, "plugin/")
	}
	if strings.HasPrefix(sk.Source, "plugin-") {
		return strings.TrimPrefix(sk.Source, "plugin-")
	}
	return ""
}

func isPluginBundledSkill(sk core.ClaudeSkillEntry) bool {
	if sk.Kind == "command" {
		return false
	}
	return sk.Plugin != "" ||
		strings.HasPrefix(sk.Scope, "plugin:") ||
		strings.HasPrefix(sk.Source, "plugin/") ||
		strings.HasPrefix(sk.Source, "plugin-")
}

func agentPluginName(ag core.ClaudeAgentEntry) string {
    source, ok := strings.CutPrefix(ag.Source, "plugin/")
    if !ok {return ""}
    name, _, _ := strings.Cut(source, "/")
    return name
}

func scoreSearchMatch(qLower string, tokens []string, name, plugin, source, desc string) int {
	if len(tokens) == 0 {
		return 1
	}
	nameLow := strings.ToLower(name)
	plugLow := strings.ToLower(plugin)
	srcLow := strings.ToLower(source)
	descLow := strings.ToLower(desc)
	qualified := nameLow
	if plugLow != "" && !strings.Contains(nameLow, ":") {
		qualified = plugLow + ":" + nameLow
	}
	score := 0
	if nameLow == qLower || qualified == qLower {
		score += 100
	} else if strings.Contains(nameLow, qLower) || strings.Contains(qualified, qLower) {
		score += 50
	}
	matchedTokens := 0
	for _, tok := range tokens {
		hit := false
		if strings.Contains(nameLow, tok) || strings.Contains(qualified, tok) {
			score += 40
			hit = true
		}
		if (plugLow != "" && strings.Contains(plugLow, tok)) || strings.Contains(srcLow, tok) {
			score += 20
			hit = true
		}
		if strings.Contains(descLow, tok) {
			score += 15
			hit = true
		}
		if hit {
			matchedTokens++
		}
	}
	if matchedTokens == 0 {
		return 0
	}
	if matchedTokens == len(tokens) {
		score += 50
	}
	return score
}

func compactSkillSummary(desc string, maxBytes int) string {
	return core.CompactFirstLineSummary(desc, maxBytes)
}

func paginateClaudeEnvResult(out map[string]any, rawCursor string) core.ToolResult {
	fullBytes, err := json.Marshal(out)
	if err != nil {
		return core.ErrorResult(err)
	}
	fullStr := string(fullBytes)
	cursor := strings.TrimSpace(rawCursor)
	if len(fullStr) <= claudeEnvPageBytes && cursor == "" {
		return core.TextResult(fullStr)
	}

	offset := 0
	if cursor != "" {
		n, perr := strconv.Atoi(cursor)
		if perr != nil || n < 0 || n >= len(fullStr) || !utf8.RuneStart(fullStr[n]) {
			return core.ErrorResult(fmt.Errorf("invalid claude_env cursor %q (totalBytes=%d)", cursor, len(fullStr)))
		}
		offset = n
	}

	rem := fullStr[offset:]
	chunkBudget := 42000
	if chunkBudget > len(rem) {
		chunkBudget = len(rem)
	}

	var encoded []byte
	for {
		chunk, _ := core.TruncateUTF8Bytes(rem, chunkBudget)
		if len(chunk) == 0 && len(rem) > 0 {
			_, size := utf8.DecodeRuneInString(rem)
			chunk = rem[:size]
		}
		nextOffset := offset + len(chunk)
		hasMore := nextOffset < len(fullStr)
		nextCursor := ""
		if hasMore {
			nextCursor = strconv.Itoa(nextOffset)
		}
		page := map[string]any{
			"ok":             true,
			"paginated":      true,
			"budgetExceeded": len(fullStr) > claudeEnvPageBytes,
			"budgetMaxBytes": claudeEnvPageBytes,
			"totalBytes":     len(fullStr),
			"offset":         offset,
			"chunkBytes":     len(chunk),
			"hasMore":        hasMore,
			"nextCursor":     nextCursor,
			"hint":           "Protected CLAUDE.md / user skills exceeded the single-response 56 KB budget without silent truncation. Repeat claude_env with identical options and cursor=nextCursor until hasMore=false, then concatenate chunk strings in order to recover the complete JSON.",
			"chunk":          chunk,
		}
		encoded, err = json.Marshal(page)
		if err != nil {
			return core.ErrorResult(err)
		}
		if len(encoded) <= claudeEnvPageBytes || chunkBudget <= 4000 {
			break
		}
		chunkBudget = chunkBudget * 4 / 5
	}
	return core.TextResult(string(encoded))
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

func executeClaudeSkillScript(cfg *core.RuntimeConfig, skillName, scriptName string, scriptArgs []string, external bool) core.ToolResult {
	s := cfg.State()
	if !s.AllowShell {
		return core.ErrorResult(fmt.Errorf("shell execution is disabled (ALLOW_SHELL=0)"))
	}
	sk, ok := core.FindClaudeSkill(s, skillName)
	if !ok {
		return core.ErrorResult(fmt.Errorf("skill not found: %s", skillName))
	}
	cleanScript := strings.TrimSpace(scriptName)
	if !filepath.IsLocal(cleanScript) || filepath.Base(cleanScript) != cleanScript || cleanScript == "." || strings.ContainsAny(cleanScript, `/\:`) {
		return core.ErrorResult(fmt.Errorf("script_name must be a filename under scripts/"))
	}
	// 只校验 argv 或设置工作目录都不能保证脚本本身位于工作区内。
	skillRoot, err := filepath.EvalSymlinks(sk.SkillDir)
	if err != nil {
		return core.ErrorResult(err)
	}
	scripts := filepath.Join(skillRoot, "scripts")
	scriptFull, err := cfg.ResolveExternalApprovedPath(filepath.Join(scripts, cleanScript), true)
	if err != nil {
		return core.ErrorResult(err)
	}
	if !core.IsPathInside(scripts, scriptFull) {
		return core.ErrorResult(fmt.Errorf("script resolves outside skill scripts directory"))
	}
	st, err := os.Stat(scriptFull)
	if err != nil || !st.Mode().IsRegular() {
		return core.ErrorResult(fmt.Errorf("script not found in skill %s: scripts/%s", sk.Name, cleanScript))
	}
	if !external && s.GeminiNativeApproval {
		if !core.IsInsideAnyRoot(s.AllowedRoots, scriptFull) {
			return core.ErrorResult(fmt.Errorf("脚本位于工作区外，请改调 external_sub_mcp 的 action='run_skill_script' 审批执行"))
		}
		if err := cfg.CheckShellInsideWorkspace(strings.Join(scriptArgs, " ")); err != nil {
			return core.ErrorResult(fmt.Errorf("%w（请改调 external_sub_mcp 的 action='run_skill_script'）", err))
		}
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
