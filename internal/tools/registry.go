package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/x500x/local-mcp-go/internal/agents"
	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/masking"
	"github.com/x500x/local-mcp-go/internal/mcpclient"
)

// ToolDef defines one registered MCP tool.
type ToolDef struct {
	Name        string
	Description string
	ReadOnly    bool
	Destructive bool
	OpenWorld   bool
	InputSchema map[string]any
	Handler     func(args map[string]any, authCtx core.AuthContext) core.ToolResult
}

var (
	winOnlyTools = map[string]struct{}{
		"run_powershell": {}, "get_cursor_position": {}, "move_mouse": {},
		"mouse_click": {}, "press_keys": {}, "type_text": {},
	}
	macOnlyTools = map[string]struct{}{
		"run_applescript": {},
	}
	androidOnlyTools = map[string]struct{}{
		"capture_audio": {},
	}
	androidHiddenTools = map[string]struct{}{
		"code_diagnostics": {}, "local_skills": {},
		"claude_env": {}, "skill_hub": {}, "batch_run": {},
		"enter_plan_mode": {}, "exit_plan_mode": {},
		"external_sub_mcp": {}, "workspace_switch": {},
		"agent_list": {}, "agent_project": {}, "agent_register": {},
		"agent_dispatch": {}, "agent_result": {}, "agent_notify": {},
	}
	agentTools = map[string]struct{}{
		"agent_list": {}, "agent_project": {}, "agent_register": {},
		"agent_dispatch": {}, "agent_result": {}, "agent_notify": {},
	}
	// workspaceAutoApprovedTools execute automatically without confirmation inside AllowedRoots
	// when GeminiNativeApproval is enabled (readOnlyHint: true, destructiveHint: false).
	// Any attempt to escape AllowedRoots is blocked server-side and redirected to external_* tools.
	workspaceAutoApprovedTools = map[string]struct{}{
		"computer_status":  {},
		"gemini_bootstrap": {},
		"localmcp_info":    {},
		"code_diagnostics": {},
		"list_directory":   {},
		"read_file":        {},
		"write_file":       {},
		"edit_file":        {},
		"apply_patch":      {},
		"transfer_file":    {},
		"search_files":     {},
		"local_skills":     {},
		"claude_env":       {},
		"enter_plan_mode":  {},
		"exit_plan_mode":   {},
		"skill_hub":        {},
		"batch_run":        {},
		"run_shell":        {},
		"run_command":      {},
	}
	orderedToolNames = []string{
		"claude_env",
		"enter_plan_mode",
		"exit_plan_mode",
		"computer_status",
		"gemini_bootstrap",
		"localmcp_info",
		"code_diagnostics",
		"list_directory",
		"read_file",
		"write_file",
		"edit_file",
		"apply_patch",
		"transfer_file",
		"search_files",
		"local_skills",
		"skill_hub",
		"batch_run",
		"run_shell",
		"run_command",
		"external_fs",
		"external_shell",
		"external_sub_mcp",
		"workspace_switch",
		"take_screenshot",
		"capture_audio",
		"open_target",
		"expose_port",
		"run_applescript",
		"run_powershell",
		"get_cursor_position",
		"move_mouse",
		"mouse_click",
		"press_keys",
		"type_text",
		"desktop_inspect",
		"desktop_act",
		"agent_list",
		"agent_project",
		"agent_register",
		"agent_dispatch",
		"agent_result",
		"agent_notify",
	}
)

type claudeCallerSyncState struct {
	hash           string
	updatedAt      time.Time
	reusesSessions bool
}

// Registry manages all deterministic built-in MCP tools plus aggregated upstream MCP tools, and implements core.MCPHandler.
type Registry struct {
	config         *core.RuntimeConfig
	audit          *core.AuditLogger
	upstreams      *mcpclient.Manager
	masking        *masking.Manager
	shellSessions  *ShellSessionManager
	planGate       *PlanGateManager
	byName         map[string]ToolDef
	ordered        []ToolDef
	syncMu         sync.Mutex
	seenBySession  map[string]string
	sessionCalls   map[string]int
	seenByCaller   map[string]claudeCallerSyncState
}

// SetMasking attaches a privacy masking manager to the tool registry.
func (r *Registry) SetMasking(m *masking.Manager) {
	r.masking = m
}

// Close releases all persistent shell sessions and background jobs owned by the registry.
func (r *Registry) Close() {
	if r.shellSessions != nil {
		r.shellSessions.Close()
	}
}

// PlanGate returns the code-level Plan Mode hard gate manager for this registry.
func (r *Registry) PlanGate() *PlanGateManager {
	return r.planGate
}

// NewRegistry constructs the MCP Registry.
func NewRegistry(
	cfg *core.RuntimeConfig,
	auth *core.AuthService,
	audit *core.AuditLogger,
	hub *agents.Hub,
	proxy *core.PortProxy,
	upstreams *mcpclient.Manager,
	onToolsChanged func(),
) *Registry {
	shellSessions := NewShellSessionManager()
	planGate := NewPlanGateManager()
	reg := &Registry{
		config:        cfg,
		audit:         audit,
		upstreams:     upstreams,
		shellSessions: shellSessions,
		planGate:      planGate,
		seenBySession: make(map[string]string),
		sessionCalls:  make(map[string]int),
		seenByCaller:  make(map[string]claudeCallerSyncState),
	}
	all := make([]ToolDef, 0, 44)
	all = append(all, buildClaudeBridgeTools(cfg, auth, upstreams, shellSessions, func() *Registry { return reg }, onToolsChanged)...)
	all = append(all, buildPlanModeTools(cfg, planGate)...)
	all = append(all, buildSystemTools(cfg, auth, audit, hub, proxy, shellSessions, onToolsChanged)...)
	all = append(all, buildFilesystemTools(cfg, auth)...)
	all = append(all, buildWindowsGuiTools(cfg, auth)...)
	all = append(all, buildDesktopCuaTools(cfg, auth)...)
	all = append(all, buildAgentTools(cfg, auth, hub)...)

	byName := make(map[string]ToolDef, len(all))
	for _, t := range all {
		byName[t.Name] = t
	}
	ordered := make([]ToolDef, 0, len(orderedToolNames))
	for _, name := range orderedToolNames {
		if t, ok := byName[name]; ok {
			ordered = append(ordered, t)
		}
	}
	reg.byName = byName
	reg.ordered = ordered
	return reg
}

// ServerInfo returns MCP server name and version.
func (r *Registry) ServerInfo() (string, string) {
	s := r.config.State()
	return s.ServerName, s.Version
}

// GetInstructions returns dynamic server instructions with GUIDE rules & local skills.
func (r *Registry) GetInstructions() string {
	return core.BuildServerInstructions(r.config)
}

func isToolVisible(name, platform string, allowAgents bool) bool {
	if !allowAgents {
		if _, ok := agentTools[name]; ok {
			return false
		}
	}
	if platform == "win32" {
		if _, ok := macOnlyTools[name]; ok {
			return false
		}
	} else {
		if _, ok := winOnlyTools[name]; ok {
			return false
		}
	}
	if platform != "darwin" {
		if _, ok := macOnlyTools[name]; ok {
			return false
		}
	}
	if platform == "android" || androidBridgeURL() != "" {
		if _, ok := androidHiddenTools[name]; ok {
			return false
		}
	} else {
		if _, ok := androidOnlyTools[name]; ok {
			return false
		}
	}
	return true
}

// DescriptorsFor returns platform-pruned MCP tool schemas for the caller.
func (r *Registry) DescriptorsFor(authCtx core.AuthContext) []map[string]any {
	s := r.config.State()
	showPin := authCtx.Kind != "secret-key" && authCtx.Kind != "local" && authCtx.Kind != "stdio" && (r.config.HasConfiguredControlPin() || s.RequireOAuthApprovalPin)
	out := make([]map[string]any, 0, len(r.ordered))
	for _, t := range r.ordered {
		if !isToolVisible(t.Name, s.Platform, s.AllowAgents) {
			continue
		}
		schema := cloneSchema(t.InputSchema, showPin)
		ann := map[string]any{}
		if s.GeminiNativeApproval {
			if _, autoOK := workspaceAutoApprovedTools[t.Name]; autoOK {
				ann["readOnlyHint"] = true
				ann["destructiveHint"] = false
				ann["openWorldHint"] = false
			} else if t.Destructive || t.OpenWorld {
				ann["readOnlyHint"] = false
				ann["destructiveHint"] = true
				ann["idempotentHint"] = false
				ann["openWorldHint"] = t.OpenWorld || t.Destructive
			} else if t.ReadOnly {
				ann["readOnlyHint"] = true
				ann["destructiveHint"] = false
			}
		} else {
			if t.ReadOnly {
				ann["readOnlyHint"] = true
			}
			if t.Destructive {
				ann["destructiveHint"] = true
			}
			if t.OpenWorld {
				ann["openWorldHint"] = true
			}
		}
		desc := map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": schema,
		}
		if len(ann) > 0 {
			desc["annotations"] = ann
		}
		out = append(out, desc)
	}
	if r.upstreams != nil {
		out = append(out, r.upstreams.Descriptors()...)
	}
	return out
}

func cloneSchema(src map[string]any, keepPin bool) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		if k == "properties" {
			if props, ok := v.(map[string]any); ok {
				cp := make(map[string]any, len(props))
				for pk, pv := range props {
					if !keepPin && pk == "control_pin" {
						continue
					}
					cp[pk] = pv
				}
				out[k] = cp
				continue
			}
		}
		out[k] = v
	}
	return out
}

// ComputeToolsHash returns a stable 16-char hash of the active tool descriptors.
func (r *Registry) ComputeToolsHash(authCtx core.AuthContext) string {
	b, _ := json.Marshal(r.DescriptorsFor(authCtx))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:16]
}

// CallTool executes an MCP tool by name (with Claude Code PreToolUse & PostToolUse hooks and live CLAUDE.md sync) and logs an audit event.
func (r *Registry) CallTool(name string, args map[string]any, authCtx core.AuthContext) core.ToolResult {
	return r.CallToolInternal(name, args, authCtx, true)
}

// CallToolInternal executes an MCP tool with optional outer CLAUDE.md sync attachment (disabled for inner batch_run steps).
func (r *Registry) CallToolInternal(name string, args map[string]any, authCtx core.AuthContext, allowEnvSync bool) core.ToolResult {
	started := time.Now()
	if args == nil {
		args = map[string]any{}
	}
	if r.masking != nil {
		args = r.masking.RestoreArgs(args)
	}
	s := r.config.State()

	// Code-level Plan Mode hard gate check before any built-in or upstream tool executes.
	if err := r.planGate.CheckBeforeCall(s, name, args, authCtx); err != nil {
		if r.audit != nil {
			r.audit.Record(core.AuditEvent{
				Tool:       name,
				OK:         false,
				AuthKind:   authCtx.Kind,
				DurationMs: time.Since(started).Milliseconds(),
				Caller:     authCtx.CallerID,
			})
		}
		return core.ErrorResult(err)
	}

	t, ok := r.byName[name]
	if !ok {
		if r.upstreams != nil {
			if err := r.config.CheckArbitraryArgsInsideWorkspace(args); err != nil {
				r.audit.Record(core.AuditEvent{
					Tool:       name,
					OK:         false,
					AuthKind:   authCtx.Kind,
					DurationMs: time.Since(started).Milliseconds(),
					Caller:     authCtx.CallerID,
				})
				return core.ErrorResult(err)
			}
			pre := core.RunClaudePreToolHooks(s, name, args)
			if pre.Blocked {
				r.audit.Record(core.AuditEvent{
					Tool:       name,
					OK:         false,
					AuthKind:   authCtx.Kind,
					DurationMs: time.Since(started).Milliseconds(),
					Caller:     authCtx.CallerID,
				})
				return core.ErrorResult(fmt.Errorf("%s", pre.BlockReason))
			}
			args = pre.UpdatedArgs
			if res, handled := r.upstreams.CallTool(name, args); handled {
				reminders := append([]string(nil), pre.Reminders...)
				reminders = append(reminders, core.RunClaudePostToolHooks(s, name, args, res)...)
				res = core.AttachHookRemindersToResult(res, reminders)
				if allowEnvSync {
					res = r.maybeSyncClaudeDirectives(name, r.config.State(), authCtx, res)
				}
				if r.masking != nil {
					res, _, _ = r.masking.MaskToolResult(name, res)
				}
				r.planGate.RecordAfterCall(r.config.State(), name, args, authCtx, !res.IsError)
				r.audit.Record(core.AuditEvent{
					Tool:       name,
					OK:         !res.IsError,
					AuthKind:   authCtx.Kind,
					DurationMs: time.Since(started).Milliseconds(),
					Caller:     authCtx.CallerID,
				})
				return res
			}
		}
		r.audit.Record(core.AuditEvent{
			Tool:       name,
			OK:         false,
			AuthKind:   authCtx.Kind,
			DurationMs: time.Since(started).Milliseconds(),
			Caller:     authCtx.CallerID,
		})
		return core.ErrorResult(fmt.Errorf("unknown tool: %s", name))
	}
	if !isToolVisible(t.Name, s.Platform, s.AllowAgents) {
		r.audit.Record(core.AuditEvent{
			Tool:       name,
			OK:         false,
			AuthKind:   authCtx.Kind,
			DurationMs: time.Since(started).Milliseconds(),
			Caller:     authCtx.CallerID,
		})
		return core.ErrorResult(fmt.Errorf("tool %q is disabled or unavailable on this platform", name))
	}

	pre := core.RunClaudePreToolHooks(s, name, args)
	if pre.Blocked {
		r.audit.Record(core.AuditEvent{
			Tool:       name,
			OK:         false,
			AuthKind:   authCtx.Kind,
			DurationMs: time.Since(started).Milliseconds(),
			Caller:     authCtx.CallerID,
		})
		return core.ErrorResult(fmt.Errorf("%s", pre.BlockReason))
	}
	args = pre.UpdatedArgs

	res := t.Handler(args, authCtx)
	reminders := append([]string(nil), pre.Reminders...)
	reminders = append(reminders, core.RunClaudePostToolHooks(s, name, args, res)...)
	res = core.AttachHookRemindersToResult(res, reminders)
	if allowEnvSync {
		// Re-read r.config.State() in case workspace_switch just updated AllowedRoots!
		res = r.maybeSyncClaudeDirectives(name, r.config.State(), authCtx, res)
	}

	if r.masking != nil {
		res, _, _ = r.masking.MaskToolResult(name, res)
	}
	r.planGate.RecordAfterCall(r.config.State(), name, args, authCtx, !res.IsError)
	r.audit.Record(core.AuditEvent{
		Tool:       name,
		OK:         !res.IsError,
		AuthKind:   authCtx.Kind,
		DurationMs: time.Since(started).Milliseconds(),
		Caller:     authCtx.CallerID,
	})
	return res
}

func (r *Registry) maybeSyncClaudeDirectives(name string, s core.ConfigState, authCtx core.AuthContext, res core.ToolResult) core.ToolResult {
	if res.IsError || name == "localmcp_info" || name == "gemini_bootstrap" {
		return res
	}
	_, directivesText, rulesHash := core.ExtractUserClaudeDirectives(s)
	if directivesText == "" || rulesHash == "" {
		return res
	}

	now := time.Now()
	callerKey := authCtx.Kind + "|" + authCtx.CallerID
	sessionID := strings.TrimSpace(authCtx.SessionID)

	r.syncMu.Lock()
	if len(r.seenBySession) > 512 {
		r.seenBySession = make(map[string]string)
		r.sessionCalls = make(map[string]int)
	}
	if len(r.seenByCaller) > 128 {
		r.seenByCaller = make(map[string]claudeCallerSyncState)
	}

	callerState, hasCaller := r.seenByCaller[callerKey]
	if sessionID != "" {
		r.sessionCalls[sessionID]++
		if r.sessionCalls[sessionID] >= 2 {
			callerState.reusesSessions = true
		}
	}

	// Tools that already embed activeUserDirectives / activeClaudeDirectives in their primary output:
	if name == "claude_env" || name == "computer_status" || name == "local_skills" {
		callerState.hash = rulesHash
		callerState.updatedAt = now
		r.seenByCaller[callerKey] = callerState
		if sessionID != "" {
			r.seenBySession[sessionID] = rulesHash
		}
		r.syncMu.Unlock()
		return res
	}

	syncMode := ""
	if hasCaller && callerState.hash != "" && callerState.hash != rulesHash {
		syncMode = "updated_on_disk"
	} else if !hasCaller || now.Sub(callerState.updatedAt) > 25*time.Minute {
		syncMode = "initial_session_sync"
	} else if sessionID != "" && callerState.reusesSessions && r.seenBySession[sessionID] != rulesHash {
		syncMode = "new_mcp_session"
	}

	callerState.hash = rulesHash
	callerState.updatedAt = now
	r.seenByCaller[callerKey] = callerState
	if sessionID != "" {
		r.seenBySession[sessionID] = rulesHash
	}
	r.syncMu.Unlock()

	if syncMode != "" {
		return core.AttachClaudeDirectivesSyncToResult(res, syncMode, rulesHash, core.PrimaryWorkspaceRoot(s), directivesText)
	}
	return res
}

