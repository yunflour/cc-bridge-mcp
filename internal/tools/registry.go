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

type directiveScope struct{ kind, caller, session string }

type claudeCallerSyncState struct {
	hash        string
	previewHash string
	updatedAt   time.Time
}

// Registry manages all deterministic built-in MCP tools plus aggregated upstream MCP tools, and implements core.MCPHandler.
type Registry struct {
	config        *core.RuntimeConfig
	audit         *core.AuditLogger
	upstreams     *mcpclient.Manager
	masking       *masking.Manager
	shellSessions *ShellSessionManager
	planGate      *PlanGateManager
	byName        map[string]ToolDef
	ordered       []ToolDef
	syncMu        sync.Mutex
	seenByCaller  map[directiveScope]claudeCallerSyncState
	envPages      envPageCache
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
		seenByCaller:  make(map[directiveScope]claudeCallerSyncState),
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
				res = r.finishToolResult(name, args, authCtx, res, allowEnvSync)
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

	var res core.ToolResult
	if cursor := strings.TrimSpace(strArg(args, "cursor")); name == "claude_env" && cursor != "" && cursor != "0" {
		// 续页不重新发现文件、启动上游、执行钩子或对已脱敏的快照二次脱敏。
		res = r.envPages.resume(r.envOwner(s, authCtx, args), cursor)
		if allowEnvSync && !res.IsError && res.DeliveredRulesHash != nil {
			r.noteDelivery(authCtx, *res.DeliveredRulesHash, false)
		}
	} else {
		res = t.Handler(args, authCtx)
		reminders := append([]string(nil), pre.Reminders...)
		reminders = append(reminders, core.RunClaudePostToolHooks(s, name, args, res)...)
		res = core.AttachHookRemindersToResult(res, reminders)
		res = r.finishToolResult(name, args, authCtx, res, allowEnvSync)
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

func deliveryScope(auth core.AuthContext) directiveScope {
	return directiveScope{auth.Kind, auth.CallerID, strings.TrimSpace(auth.SessionID)}
}

func (r *Registry) noteDelivery(auth core.AuthContext, hash string, preview bool) {
	r.syncMu.Lock()
	defer r.syncMu.Unlock()
	key := deliveryScope(auth)
	if hash == "" {
		delete(r.seenByCaller, key)
		return
	}
	if len(r.seenByCaller) >= 512 {
		var oldest directiveScope
		var when time.Time
		for k, v := range r.seenByCaller {
			if when.IsZero() || v.updatedAt.Before(when) {
				oldest, when = k, v.updatedAt
			}
		}
		delete(r.seenByCaller, oldest)
	}
	state := claudeCallerSyncState{updatedAt: time.Now()}
	if preview {
		state.previewHash = hash
	} else {
		state.hash = hash
	}
	r.seenByCaller[key] = state
}

// finishToolResult 先准备同步内容，再脱敏、分页。失败或未交付的响应不推进同步版本。
func (r *Registry) finishToolResult(name string, args map[string]any, auth core.AuthContext, res core.ToolResult, syncRules bool) core.ToolResult {
	s := r.config.State() // workspace_switch 可能已更换主工作区。
	preview := false
	if syncRules && !res.IsError && len(res.Content) > 0 && name != "localmcp_info" && name != "gemini_bootstrap" {
		r.syncMu.Lock()
		previous, seen := r.seenByCaller[deliveryScope(auth)]
		r.syncMu.Unlock()
		switch {
		case res.DeliveredRulesHash != nil:
			if *res.DeliveredRulesHash == "" && seen {
				res = core.AttachClaudeDirectivesSyncToResult(res, "cleared", "", core.PrimaryWorkspaceRoot(s), "")
			}
		case name == "claude_env" || name == "computer_status" || name == "local_skills":
			// describeTool、includePrompts=false、local_skills(read) 和截断摘要均不冒充完整正文。
		default:
			_, text, hash := core.ExtractUserClaudeDirectives(s)
			mode := ""
			switch {
			case hash == "" && seen:
				mode = "cleared"
			case hash == "":
			case !seen:
				mode = "initial_session_sync"
			case previous.hash != hash && previous.previewHash != hash:
				mode = "updated_on_disk"
			case time.Since(previous.updatedAt) > 25*time.Minute:
				mode = "initial_session_sync"
			}
			if mode != "" {
				res = core.AttachClaudeDirectivesSyncToResult(res, mode, hash, core.PrimaryWorkspaceRoot(s), text)
				preview = len(text) > core.DirectivePreviewBytes
				res.DeliveredRulesHash = &hash
			}
		}
	}
	if r.masking != nil {
		res, _, _ = r.masking.MaskToolResult(name, res)
	}
	if res.IsError {
		return res
	}
	if name == "claude_env" && strings.TrimSpace(strArg(args, "describeTool")) == "" && len(res.Content) > 0 {
		if len(res.Content[0].Text) > claudeEnvPageBytes || strings.TrimSpace(strArg(args, "cursor")) == "0" {
			res = r.envPages.start(r.envOwner(s, auth, args), res)
		}
	}
	if syncRules && !res.IsError && res.DeliveredRulesHash != nil {
		r.noteDelivery(auth, *res.DeliveredRulesHash, preview)
	}
	return res
}
