// Copyright 2026 Tong Li (ssesweb) & cc-bridge-mcp contributors
// Licensed under the Apache License, Version 2.0.
// Code-level Plan Mode hard gate: enforces research -> structured plan -> automatic unlock per session.

package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/x500x/local-mcp-go/internal/core"
)

// SubmittedPlan stores the structured plan submitted via exit_plan_mode.
type SubmittedPlan struct {
	Goal         string   `json:"goal"`
	Findings     string   `json:"findings"`
	TargetFiles  []string `json:"targetFiles,omitempty"`
	Steps        []string `json:"steps"`
	Verification string   `json:"verification"`
	SubmittedAt  string   `json:"submittedAt"`
}

type planSessionState struct {
	SessionKey      string
	Phase           string // "locked", "planning", "unlocked"
	TaskSummary     string
	ResearchCalls   int
	ResearchedTools []string
	ApprovedPlan    *SubmittedPlan
	PlanFilePath    string
	UpdatedAt       time.Time
	UnlockedAt      time.Time
}

// PlanGateManager enforces code-level Plan Mode gating per MCP session.
type PlanGateManager struct {
	mu       sync.Mutex
	sessions map[string]*planSessionState
}

// NewPlanGateManager creates an empty PlanGateManager.
func NewPlanGateManager() *PlanGateManager {
	return &PlanGateManager{
		sessions: make(map[string]*planSessionState),
	}
}

func resolvePlanCallerKey(authCtx core.AuthContext) string {
	kind := strings.TrimSpace(authCtx.Kind)
	caller := strings.TrimSpace(authCtx.CallerID)
	if kind == "" && caller == "" {
		return "default"
	}
	if caller == "" {
		return kind + "|default"
	}
	return kind + "|" + caller
}

func (m *PlanGateManager) turnIdleDuration(s core.ConfigState) time.Duration {
	secs := s.PlanModeTurnIdleSeconds
	if secs < 1 {
		secs = core.DefaultPlanModeTurnIdleSecs
	}
	return time.Duration(secs) * time.Second
}

func (m *PlanGateManager) getOrInitLocked(key string, s core.ConfigState, now time.Time) *planSessionState {
	if len(m.sessions) > 512 {
		// Evict expired sessions before resetting.
		ttl := m.turnIdleDuration(s)
		for k, st := range m.sessions {
			if now.Sub(st.UpdatedAt) > ttl {
				delete(m.sessions, k)
			}
		}
		if len(m.sessions) > 512 {
			m.sessions = make(map[string]*planSessionState)
		}
	}
	st, ok := m.sessions[key]
	if !ok {
		st = &planSessionState{
			SessionKey: key,
			Phase:      "locked",
			UpdatedAt:  now,
		}
		m.sessions[key] = st
		return st
	}
	if !st.UpdatedAt.IsZero() && now.Sub(st.UpdatedAt) > m.turnIdleDuration(s) {
		st.Phase = "locked"
		st.TaskSummary = ""
		st.ResearchCalls = 0
		st.ResearchedTools = nil
		st.ApprovedPlan = nil
		st.PlanFilePath = ""
		st.UnlockedAt = time.Time{}
		st.UpdatedAt = now
	}
	return st
}

// TouchAfterCall refreshes the turn activity timestamp after a tool finishes executing,
// so a long-running shell/test command inside an unlocked turn never falsely expires the current turn.
func (m *PlanGateManager) TouchAfterCall(s core.ConfigState, authCtx core.AuthContext) {
	if m == nil || !s.PlanModeGate {
		return
	}
	key := resolvePlanCallerKey(authCtx)
	now := time.Now()
	m.mu.Lock()
	if st, ok := m.sessions[key]; ok {
		st.UpdatedAt = now
	}
	m.mu.Unlock()
}

// ResetAll resets all tracked sessions back to the "locked" phase and returns the number of cleared sessions.
func (m *PlanGateManager) ResetAll() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	count := len(m.sessions)
	m.sessions = make(map[string]*planSessionState)
	return count
}

// Summary returns a snapshot of active Plan Mode sessions for /admin display.
func (m *PlanGateManager) Summary(s core.ConfigState) map[string]any {
	if m == nil {
		return map[string]any{"enabled": s.PlanModeGate, "activeSessions": 0, "sessions": []any{}}
	}
	now := time.Now()
	ttl := m.turnIdleDuration(s)

	m.mu.Lock()
	type item struct {
		SessionKey      string   `json:"sessionKey"`
		Phase           string   `json:"phase"`
		TaskSummary     string   `json:"taskSummary,omitempty"`
		ResearchCalls   int      `json:"researchCalls"`
		ResearchedTools []string `json:"researchedTools,omitempty"`
		PlanGoal        string   `json:"planGoal,omitempty"`
		PlanFilePath    string   `json:"planFilePath,omitempty"`
		UpdatedAt       string   `json:"updatedAt"`
		UnlockedAt      string   `json:"unlockedAt,omitempty"`
		updatedRaw      time.Time
	}
	list := make([]item, 0, len(m.sessions))
	var latestPhase string
	var latestGoal string
	var latestResearch int
	var latestTime time.Time
	for k, st := range m.sessions {
		if !st.UpdatedAt.IsZero() && now.Sub(st.UpdatedAt) > ttl {
			delete(m.sessions, k)
			continue
		}
		entry := item{
			SessionKey:      st.SessionKey,
			Phase:           st.Phase,
			TaskSummary:     st.TaskSummary,
			ResearchCalls:   st.ResearchCalls,
			ResearchedTools: append([]string(nil), st.ResearchedTools...),
			PlanFilePath:    st.PlanFilePath,
			UpdatedAt:       st.UpdatedAt.UTC().Format(time.RFC3339),
			updatedRaw:      st.UpdatedAt,
		}
		if st.ApprovedPlan != nil {
			entry.PlanGoal = st.ApprovedPlan.Goal
		}
		if !st.UnlockedAt.IsZero() {
			entry.UnlockedAt = st.UnlockedAt.UTC().Format(time.RFC3339)
		}
		if st.UpdatedAt.After(latestTime) {
			latestTime = st.UpdatedAt
			latestPhase = st.Phase
			latestGoal = entry.PlanGoal
			latestResearch = st.ResearchCalls
		}
		list = append(list, entry)
	}
	m.mu.Unlock()

	sort.Slice(list, func(i, j int) bool {
		return list[i].updatedRaw.After(list[j].updatedRaw)
	})
	if len(list) > 20 {
		list = list[:20]
	}

	return map[string]any{
		"enabled":             s.PlanModeGate,
		"activeSessions":      len(list),
		"latestPhase":         latestPhase,
		"latestPlanGoal":      latestGoal,
		"latestResearchCalls": latestResearch,
		"sessions":            list,
	}
}

func effectivePlanWhitelist(s core.ConfigState) []string {
	if len(s.PlanModeWhitelist) > 0 {
		return s.PlanModeWhitelist
	}
	return core.DefaultPlanModeWhitelist()
}

// matchPlanWildcard supports '*' glob matching (case-insensitive) for tool whitelist rules like "exa__*" or "*__*".
func matchPlanWildcard(pattern, text string) bool {
	p := strings.ToLower(strings.TrimSpace(pattern))
	s := strings.ToLower(strings.TrimSpace(text))
	if p == "" {
		return false
	}
	if p == "*" {
		return true
	}
	if !strings.Contains(p, "*") {
		return p == s
	}
	parts := strings.Split(p, "*")
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for i := 1; i < len(parts)-1; i++ {
		if parts[i] == "" {
			continue
		}
		idx := strings.Index(s, parts[i])
		if idx < 0 {
			return false
		}
		s = s[idx+len(parts[i]):]
	}
	last := parts[len(parts)-1]
	return last == "" || strings.HasSuffix(s, last)
}

func isActionAllowedForReadRule(toolName string, args map[string]any) (bool, string) {
	act := strings.ToLower(strings.TrimSpace(strArg(args, "action")))
	switch toolName {
	case "skill_hub":
		switch act {
		case "", "list", "load", "load_agent":
			return true, ""
		default:
			return false, fmt.Sprintf("skill_hub action=%q 属于可执行/副作用操作，规划阶段仅放行只读动作 (list / load / load_agent)", act)
		}
	case "transfer_file":
		switch act {
		case "stat", "read", "read_chunk":
			return true, ""
		default:
			return false, fmt.Sprintf("transfer_file action=%q 属于写入/删除/网络传输操作，规划阶段仅放行只读动作 (stat / read / read_chunk)", act)
		}
	case "localmcp_info":
		switch act {
		case "", "info", "status", "stats", "check", "report_issue":
			return true, ""
		default:
			return false, fmt.Sprintf("localmcp_info action=%q 属于配置变更/更新动作，规划阶段仅放行只读动作", act)
		}
	default:
		return true, ""
	}
}

// IsToolAllowedInPlanPhase reports whether toolName (+ args) is permitted while Plan Mode is locked/planning.
func IsToolAllowedInPlanPhase(toolName string, args map[string]any, whitelist []string) (bool, string) {
	norm := strings.ToLower(strings.TrimSpace(toolName))
	switch norm {
	case "enter_plan_mode", "exit_plan_mode", "gemini_bootstrap":
		return true, ""
	}

	if len(whitelist) == 0 {
		whitelist = core.DefaultPlanModeWhitelist()
	}

	// Check explicit full-tool rule or wildcard first, then ":read" scoped rule.
	hasReadRule := false
	for _, rawRule := range whitelist {
		rule := strings.ToLower(strings.TrimSpace(rawRule))
		if rule == "" {
			continue
		}
		if base, suffix, hasColon := strings.Cut(rule, ":"); hasColon {
			if suffix == "read" && matchPlanWildcard(base, norm) {
				hasReadRule = true
			}
			continue
		}
		if matchPlanWildcard(rule, norm) {
			// localmcp_info always blocks mutating actions (apply/reload/configure) while locked unless explicitly unlocked.
			if norm == "localmcp_info" {
				return isActionAllowedForReadRule(norm, args)
			}
			return true, ""
		}
	}
	if hasReadRule {
		return isActionAllowedForReadRule(norm, args)
	}
	return false, ""
}

func isSubstantiveResearchTool(toolName string, args map[string]any) bool {
	norm := strings.ToLower(strings.TrimSpace(toolName))
	switch norm {
	case "enter_plan_mode", "exit_plan_mode", "gemini_bootstrap", "localmcp_info", "batch_run":
		return false
	case "read_file", "list_directory", "search_files", "claude_env", "code_diagnostics",
		"local_skills", "take_screenshot", "computer_status", "desktop_inspect", "agent_list":
		return true
	case "skill_hub":
		act := strings.ToLower(strings.TrimSpace(strArg(args, "action")))
		return act == "" || act == "list" || act == "load" || act == "load_agent"
	case "transfer_file":
		act := strings.ToLower(strings.TrimSpace(strArg(args, "action")))
		return act == "stat" || act == "read" || act == "read_chunk"
	default:
		// Upstream Sub-MCP research calls (e.g. exa__*, parallel__*, context7__*, etc.)
		return strings.Contains(norm, "__")
	}
}

func appendUniqueShort(list []string, item string, limit int) []string {
	for _, existing := range list {
		if existing == item {
			return list
		}
	}
	if len(list) >= limit {
		return list
	}
	return append(list, item)
}

// CheckBeforeCall enforces Plan Mode gating before executing any built-in or upstream MCP tool.
func (m *PlanGateManager) CheckBeforeCall(s core.ConfigState, toolName string, args map[string]any, authCtx core.AuthContext) error {
	if m == nil || !s.PlanModeGate {
		return nil
	}
	now := time.Now()
	key := resolvePlanCallerKey(authCtx)

	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.getOrInitLocked(key, s, now)

	if st.Phase == "unlocked" {
		st.UpdatedAt = now
		return nil
	}

	wl := effectivePlanWhitelist(s)
	allowed, detailReason := IsToolAllowedInPlanPhase(toolName, args, wl)
	if allowed {
		st.UpdatedAt = now
		if isSubstantiveResearchTool(toolName, args) {
			st.ResearchCalls++
			st.ResearchedTools = appendUniqueShort(st.ResearchedTools, toolName, 16)
		}
		return nil
	}

	reasonPart := fmt.Sprintf("工具 %q 不在规划调研白名单内", toolName)
	if detailReason != "" {
		reasonPart = detailReason
	}
	promptGuidance := core.RenderPlanModePrompt(s)
	return fmt.Errorf(
		"[Plan Mode 硬门禁拦截] 当前处于 %q 状态，禁止执行写入或命令类工具（%s）。\n"+
			"请严格遵守以下 Plan Mode 规则：\n%s",
		st.Phase,
		reasonPart,
		promptGuidance,
	)
}

func runeCountTrimmed(s string) int {
	return utf8.RuneCountInString(strings.TrimSpace(s))
}

func savePlanArchive(artifactDir string, plan SubmittedPlan) string {
	if strings.TrimSpace(artifactDir) == "" {
		return ""
	}
	plansDir := filepath.Join(artifactDir, "plans")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		return ""
	}
	name := fmt.Sprintf("plan_%s.md", time.Now().UTC().Format("20060102_150405_000"))
	fullPath := filepath.Join(plansDir, name)

	var sb strings.Builder
	sb.WriteString("# Plan Mode Archive\n\n")
	sb.WriteString("- **Submitted At**: " + plan.SubmittedAt + "\n")
	sb.WriteString("- **Goal**: " + plan.Goal + "\n\n")
	sb.WriteString("## Research Findings\n\n")
	sb.WriteString(plan.Findings + "\n\n")
	if len(plan.TargetFiles) > 0 {
		sb.WriteString("## Target Files\n\n")
		for _, f := range plan.TargetFiles {
			sb.WriteString("- `" + f + "`\n")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("## Implementation Steps\n\n")
	for i, step := range plan.Steps {
		sb.WriteString(fmt.Sprintf("%d. %s\n", i+1, step))
	}
	sb.WriteString("\n## Verification\n\n")
	sb.WriteString(plan.Verification + "\n")

	if err := os.WriteFile(fullPath, []byte(sb.String()), 0o600); err != nil {
		return ""
	}

	// Retain at most the newest 30 plan archives.
	entries, err := os.ReadDir(plansDir)
	if err == nil && len(entries) > 30 {
		var files []string
		for _, e := range entries {
			if !e.IsDir() && strings.HasPrefix(e.Name(), "plan_") && strings.HasSuffix(e.Name(), ".md") {
				files = append(files, e.Name())
			}
		}
		sort.Strings(files)
		for i := 0; i < len(files)-30; i++ {
			_ = os.Remove(filepath.Join(plansDir, files[i]))
		}
	}
	return fullPath
}

func buildPlanModeTools(cfg *core.RuntimeConfig, planGate *PlanGateManager) []ToolDef {
	return []ToolDef{
		{
			Name:        "enter_plan_mode",
			Description: "Enter Plan Mode for the current session (auto-allowed). Locks write/shell tools while permitting whitelisted research tools so you inspect the codebase before editing. Call exit_plan_mode with a verified plan to unlock execution.",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"task"},
				"properties": map[string]any{
					"task": map[string]any{
						"type":        "string",
						"minLength":   2,
						"description": "Concise summary of the task you are about to investigate and plan.",
					},
					"reset_research": map[string]any{
						"type":        "boolean",
						"description": "When true, resets prior research call counts for a brand-new task (automatically reset if re-entering from unlocked execution).",
					},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				task := strings.TrimSpace(strArg(args, "task"))
				if runeCountTrimmed(task) < 2 {
					return core.ErrorResult(fmt.Errorf("task is required and must describe what you are planning"))
				}
				s := cfg.State()
				now := time.Now()
				key := resolvePlanCallerKey(authCtx)

				planGate.mu.Lock()
				st := planGate.getOrInitLocked(key, s, now)
				wasUnlocked := st.Phase == "unlocked"
				if wasUnlocked || boolArg(args, "reset_research", false) {
					st.ResearchCalls = 0
					st.ResearchedTools = nil
					st.ApprovedPlan = nil
					st.PlanFilePath = ""
					st.UnlockedAt = time.Time{}
				}
				st.Phase = "planning"
				st.TaskSummary = task
				st.UpdatedAt = now
				researchCount := st.ResearchCalls
				researched := append([]string(nil), st.ResearchedTools...)
				planGate.mu.Unlock()

				wl := effectivePlanWhitelist(s)
				return core.JSONResult(map[string]any{
					"ok":                   true,
					"planModeGateEnabled":  s.PlanModeGate,
					"phase":                "planning",
					"task":                 task,
					"primaryWorkspaceRoot": core.PrimaryWorkspaceRoot(s),
					"turnIdleSeconds":      s.PlanModeTurnIdleSeconds,
					"researchCallsSoFar":   researchCount,
					"researchedTools":      researched,
					"allowedResearchTools": wl,
					"planningInstructions": core.RenderPlanModePrompt(s),
					"nextStep":             "Use the allowed research tools to inspect relevant files/context (at least 1 research call is required), then call exit_plan_mode(goal, findings, target_files, steps, verification) to automatically unlock all workspace write and shell tools for the rest of this reply turn.",
				})
			},
		},
		{
			Name:        "exit_plan_mode",
			Description: "Submit a structured, research-backed implementation plan to automatically unlock workspace write and shell tools for this session (auto-allowed once server-side validation passes).",
			ReadOnly:    true,
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"goal", "findings", "steps", "verification"},
				"properties": map[string]any{
					"goal": map[string]any{
						"type":        "string",
						"minLength":   8,
						"description": "Clear goal and problem definition (>= 8 characters).",
					},
					"findings": map[string]any{
						"type":        "string",
						"minLength":   15,
						"description": "Concrete facts discovered from reading workspace files/code/environment (>= 15 characters; do not guess).",
					},
					"target_files": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Optional list of expected files/modules to inspect or edit (informational; once unlocked, any file in workspaceRoots can be edited).",
					},
					"steps": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"minItems":    1,
						"description": "Ordered, concrete implementation steps (>= 1 step, >= 15 combined characters).",
					},
					"verification": map[string]any{
						"type":        "string",
						"minLength":   6,
						"description": "How you will test or verify the changes after editing (>= 6 characters).",
					},
				},
			},
			Handler: func(args map[string]any, authCtx core.AuthContext) core.ToolResult {
				s := cfg.State()
				goal := strings.TrimSpace(strArg(args, "goal"))
				findings := strings.TrimSpace(strArg(args, "findings"))
				verification := strings.TrimSpace(strArg(args, "verification"))
				targetFiles := strSliceArg(args, "target_files")
				rawSteps := strSliceArg(args, "steps")
				steps := make([]string, 0, len(rawSteps))
				combinedStepRunes := 0
				for _, stLine := range rawSteps {
					tLine := strings.TrimSpace(stLine)
					if tLine != "" {
						steps = append(steps, tLine)
						combinedStepRunes += utf8.RuneCountInString(tLine)
					}
				}

				now := time.Now()
				key := resolvePlanCallerKey(authCtx)

				planGate.mu.Lock()
				st := planGate.getOrInitLocked(key, s, now)

				if s.PlanModeGate && st.Phase == "locked" {
					planGate.mu.Unlock()
					return core.ErrorResult(fmt.Errorf("[Plan Mode 校验拒绝] 尚未进入规划态：请先调用 enter_plan_mode(task=...) 进入规划阶段，完成只读调研后再调用 exit_plan_mode。"))
				}
				if s.PlanModeGate && st.ResearchCalls < 1 {
					wl := effectivePlanWhitelist(s)
					planGate.mu.Unlock()
					return core.ErrorResult(fmt.Errorf(
						"[Plan Mode 校验拒绝] 检测到尚未调用任何调研工具读取工作区代码或上下文（researchCalls=0）。"+
							"请先使用白名单调研工具（%s）核实现有代码后，再调用 exit_plan_mode 提交计划。",
						strings.Join(wl, ", "),
					))
				}

				var missing []string
				if runeCountTrimmed(goal) < 8 {
					missing = append(missing, "goal 需至少 8 个有效字符以明确目标")
				}
				if runeCountTrimmed(findings) < 15 {
					missing = append(missing, "findings 需至少 15 个有效字符以说明调研到的现有代码/上下文事实")
				}
				if len(steps) == 0 || combinedStepRunes < 15 {
					missing = append(missing, "steps 需至少包含 1 条具体修改步骤且合并长度 >= 15 个字符")
				}
				if runeCountTrimmed(verification) < 6 {
					missing = append(missing, "verification 需至少 6 个有效字符以说明验证方式")
				}
				if len(missing) > 0 {
					planGate.mu.Unlock()
					return core.ErrorResult(fmt.Errorf("[Plan Mode 校验拒绝] 计划内容不完整或过于敷衍：%s。", strings.Join(missing, "；")))
				}

				plan := SubmittedPlan{
					Goal:         goal,
					Findings:     findings,
					TargetFiles:  targetFiles,
					Steps:        steps,
					Verification: verification,
					SubmittedAt:  now.UTC().Format(time.RFC3339),
				}
				archivePath := savePlanArchive(s.ArtifactDir, plan)

				st.Phase = "unlocked"
				st.ApprovedPlan = &plan
				st.PlanFilePath = archivePath
				st.UnlockedAt = now
				st.UpdatedAt = now
				researchCalls := st.ResearchCalls
				researched := append([]string(nil), st.ResearchedTools...)
				planGate.mu.Unlock()

				return core.JSONResult(map[string]any{
					"ok":              true,
					"phase":           "unlocked",
					"autoApproved":    true,
					"turnIdleSeconds": s.PlanModeTurnIdleSeconds,
					"researchCalls":   researchCalls,
					"researchedTools": researched,
					"planArchivePath": archivePath,
					"plan":            plan,
					"message":         "Plan validated and approved automatically. All workspace write and shell tools are now unlocked for the rest of this reply turn (do not re-enter plan mode until this turn is finished; the gate will auto-relock after idle between user turns).",
				})
			},
		},
	}
}
