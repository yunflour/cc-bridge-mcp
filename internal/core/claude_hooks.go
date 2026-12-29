package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

// ClaudeHookCommand represents a single hook action inside a matcher entry.
type ClaudeHookCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout,omitempty"` // seconds in Claude Code settings.json
}

// ClaudeHookMatcherEntry groups a regex tool-name matcher with one or more hook commands.
type ClaudeHookMatcherEntry struct {
	Matcher string              `json:"matcher"`
	Hooks   []ClaudeHookCommand `json:"hooks"`
}

// DiscoveredToolHook is a resolved PreToolUse or PostToolUse hook ready for execution.
type DiscoveredToolHook struct {
	Event      string `json:"event"` // "PreToolUse" or "PostToolUse"
	Matcher    string `json:"matcher"`
	Command    string `json:"command"`
	TimeoutSec int    `json:"timeoutSec,omitempty"`
	Scope      string `json:"scope"`  // "global", "workspace", "plugin"
	Source     string `json:"source"` // human-readable origin label
	PluginRoot string `json:"-"`
}

// ClaudeHooksSummary exposes active PreToolUse / PostToolUse hook counts in claude_env.
type ClaudeHooksSummary struct {
	Enabled       bool     `json:"enabled"`
	PreToolCount  int      `json:"preToolUseCount"`
	PostToolCount int      `json:"postToolUseCount"`
	Sources       []string `json:"sources,omitempty"`
}

type rawHooksContainer struct {
	Hooks       map[string][]ClaudeHookMatcherEntry `json:"hooks"`
	PreToolUse  []ClaudeHookMatcherEntry            `json:"PreToolUse"`
	PostToolUse []ClaudeHookMatcherEntry            `json:"PostToolUse"`
}

type hookJSONOutput struct {
	Continue       *bool  `json:"continue"`
	StopReason     string `json:"stopReason"`
	SuppressOutput bool   `json:"suppressOutput"`
	SystemMessage  string `json:"systemMessage"`
	Decision       string `json:"decision"`
	Reason         string `json:"reason"`
	HookSpecific   *struct {
		HookEventName            string         `json:"hookEventName"`
		PermissionDecision       string         `json:"permissionDecision"`
		PermissionDecisionReason string         `json:"permissionDecisionReason"`
		UpdatedInput             map[string]any `json:"updatedInput"`
		AdditionalContext        string         `json:"additionalContext"`
	} `json:"hookSpecificOutput"`
}

// PreToolHookOutcome summarizes the combined decision of all matching PreToolUse hooks.
type PreToolHookOutcome struct {
	Blocked     bool
	BlockReason string
	UpdatedArgs map[string]any
	Reminders   []string
}

func parseHooksFromJSONFile(path, scope, sourceLabel, pluginRoot string) []DiscoveredToolHook {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var container rawHooksContainer
	if err := json.Unmarshal(raw, &container); err != nil {
		return nil
	}
	eventMap := map[string][]ClaudeHookMatcherEntry{}
	for ev, list := range container.Hooks {
		eventMap[ev] = append(eventMap[ev], list...)
	}
	if len(container.PreToolUse) > 0 {
		eventMap["PreToolUse"] = append(eventMap["PreToolUse"], container.PreToolUse...)
	}
	if len(container.PostToolUse) > 0 {
		eventMap["PostToolUse"] = append(eventMap["PostToolUse"], container.PostToolUse...)
	}

	var out []DiscoveredToolHook
	for _, ev := range []string{"PreToolUse", "PostToolUse"} {
		for _, entry := range eventMap[ev] {
			for _, h := range entry.Hooks {
				hType := strings.ToLower(strings.TrimSpace(h.Type))
				if hType != "" && hType != "command" {
					continue
				}
				cmdStr := strings.TrimSpace(h.Command)
				if cmdStr == "" {
					continue
				}
				out = append(out, DiscoveredToolHook{
					Event:      ev,
					Matcher:    strings.TrimSpace(entry.Matcher),
					Command:    cmdStr,
					TimeoutSec: h.Timeout,
					Scope:      scope,
					Source:     sourceLabel,
					PluginRoot: pluginRoot,
				})
			}
		}
	}
	return out
}

// DiscoverClaudeToolHooks scans ~/.claude/settings.json, workspace .claude/settings(.local).json,
// and active plugin hooks/hooks.json for PreToolUse and PostToolUse command hooks.
func DiscoverClaudeToolHooks(s ConfigState) []DiscoveredToolHook {
	if !s.EnableClaudeHooks {
		return nil
	}
	var all []DiscoveredToolHook
	seenFiles := make(map[string]bool)
	addFile := func(p, scope, label, pluginRoot string) {
		clean := filepath.Clean(p)
		key := strings.ToLower(clean)
		if seenFiles[key] {
			return
		}
		if st, err := os.Stat(clean); err != nil || st.IsDir() {
			return
		}
		seenFiles[key] = true
		all = append(all, parseHooksFromJSONFile(clean, scope, label, pluginRoot)...)
	}

	if cHome := ResolveClaudeHome(); cHome != "" {
		addFile(filepath.Join(cHome, "settings.json"), "global", "~/.claude/settings.json", "")
		addFile(filepath.Join(cHome, "settings.local.json"), "global", "~/.claude/settings.local.json", "")
	}

	for _, r := range s.ConfiguredRoots() {
		clean := filepath.Clean(strings.TrimSpace(r))
		if clean == "" || filepath.Dir(clean) == clean {
			continue
		}
		addFile(filepath.Join(clean, ".claude", "settings.json"), "workspace", ".claude/settings.json", "")
		addFile(filepath.Join(clean, ".claude", "settings.local.json"), "workspace", ".claude/settings.local.json", "")
	}

	for _, p := range ScanClaudePlugins(s.ConfiguredRoots()) {
		addFile(filepath.Join(p.Dir, "hooks", "hooks.json"), "plugin", "plugin/"+p.Name+"/hooks.json", p.Dir)
	}
	return all
}

// SummarizeClaudeToolHooks returns counts and distinct sources of active PreToolUse / PostToolUse hooks.
func SummarizeClaudeToolHooks(s ConfigState) ClaudeHooksSummary {
	hooks := DiscoverClaudeToolHooks(s)
	sum := ClaudeHooksSummary{Enabled: s.EnableClaudeHooks}
	seenSrc := make(map[string]bool)
	for _, h := range hooks {
		switch h.Event {
		case "PreToolUse":
			sum.PreToolCount++
		case "PostToolUse":
			sum.PostToolCount++
		}
		if !seenSrc[h.Source] {
			seenSrc[h.Source] = true
			sum.Sources = append(sum.Sources, h.Source)
		}
	}
	return sum
}

// ShouldSkipToolHooks returns true for read-only discovery/meta tools that must never trigger hooks.
func ShouldSkipToolHooks(mcpToolName string) bool {
	switch mcpToolName {
	case "claude_env", "localmcp_info", "computer_status", "gemini_bootstrap",
		"local_skills", "batch_run", "agent_list",
		"enter_plan_mode", "exit_plan_mode":
		return true
	default:
		return false
	}
}

// MapMCPToolToClaudeHookNames maps a LocalMCP tool + args to its canonical Claude Code tool name(s)
// and builds a normalized tool_input object matching Claude Code's hook stdin schema.
func MapMCPToolToClaudeHookNames(mcpTool string, args map[string]any) (canonical string, candidates []string, normalizedInput map[string]any) {
	normalizedInput = make(map[string]any, len(args)+2)
	for k, v := range args {
		normalizedInput[k] = v
	}
	strVal := func(k string) string {
		if v, ok := args[k].(string); ok {
			return v
		}
		return ""
	}

	switch mcpTool {
	case "run_shell", "run_command", "run_powershell", "external_shell":
		canonical = "Bash"
		if _, has := normalizedInput["command"]; !has {
			if sc := strVal("script"); sc != "" {
				normalizedInput["command"] = sc
			}
		} else if cmdArr, ok := args["command"].([]any); ok {
			parts := make([]string, 0, len(cmdArr))
			for _, item := range cmdArr {
				parts = append(parts, fmt.Sprint(item))
			}
			normalizedInput["command"] = strings.Join(parts, " ")
		}
	case "write_file":
		canonical = "Write"
		if p := strVal("path"); p != "" {
			normalizedInput["file_path"] = p
		}
	case "edit_file", "apply_patch":
		canonical = "Edit"
		if p := strVal("path"); p != "" {
			normalizedInput["file_path"] = p
		}
	case "read_file":
		canonical = "Read"
		if p := strVal("path"); p != "" {
			normalizedInput["file_path"] = p
		}
	case "list_directory":
		canonical = "LS"
		if p := strVal("path"); p != "" {
			normalizedInput["file_path"] = p
		}
	case "search_files":
		canonical = "Grep"
		if p := strVal("path"); p != "" {
			normalizedInput["file_path"] = p
		}
	case "external_fs":
		act := strings.ToLower(strings.TrimSpace(strVal("action")))
		if p := strVal("path"); p != "" {
			normalizedInput["file_path"] = p
		}
		switch act {
		case "write":
			canonical = "Write"
		case "edit":
			canonical = "Edit"
		case "read", "read_image", "stat":
			canonical = "Read"
		case "list":
			canonical = "LS"
		case "grep":
			canonical = "Grep"
		default:
			canonical = "external_fs"
		}
	case "skill_hub":
		canonical = "Skill"
		if sk := strVal("skill_name"); sk != "" {
			normalizedInput["skill"] = sk
		}
	case "external_sub_mcp":
		if strings.EqualFold(strVal("action"), "call_tool") {
			tName := strVal("tool_name")
			srv := strVal("server_name")
			if srv != "" && !strings.Contains(tName, "__") {
				tName = srv + "__" + tName
			}
			if tName != "" {
				canonical = "mcp__" + tName
				candidates = append(candidates, canonical, tName, mcpTool)
				return canonical, candidates, normalizedInput
			}
		}
		canonical = mcpTool
	default:
		if strings.Contains(mcpTool, "__") {
			canonical = "mcp__" + mcpTool
			candidates = append(candidates, canonical, mcpTool)
			return canonical, candidates, normalizedInput
		}
		canonical = mcpTool
	}

	candidates = append(candidates, canonical)
	if canonical != mcpTool {
		candidates = append(candidates, mcpTool)
	}
	return canonical, candidates, normalizedInput
}

func hookMatchesAnyCandidate(matcher string, candidates []string) bool {
	m := strings.TrimSpace(matcher)
	if m == "" || m == "*" || m == ".*" {
		return true
	}
	// Exact case-insensitive check first, then anchored regex match (matching Claude Code semantics)
	for _, c := range candidates {
		if strings.EqualFold(m, c) {
			return true
		}
	}
	re, err := regexp.Compile("^(?:" + m + ")$")
	if err != nil {
		return false
	}
	for _, c := range candidates {
		if re.MatchString(c) {
			return true
		}
	}
	return false
}

func expandHookVariables(cmdStr, projectDir, pluginRoot string) string {
	projSlash := filepath.ToSlash(projectDir)
	out := cmdStr
	if pluginRoot != "" {
		plugSlash := filepath.ToSlash(pluginRoot)
		out = strings.ReplaceAll(out, "${CLAUDE_PLUGIN_ROOT}", plugSlash)
		out = strings.ReplaceAll(out, "$CLAUDE_PLUGIN_ROOT", plugSlash)
	}
	if projectDir != "" {
		out = strings.ReplaceAll(out, "${CLAUDE_PROJECT_DIR}", projSlash)
		out = strings.ReplaceAll(out, "$CLAUDE_PROJECT_DIR", projSlash)
	}
	return out
}

var (
	cachedHookShellOnce sync.Once
	cachedHookShellExe  string
	cachedHookShellFlag []string
)

func resolveHookShell() (string, []string) {
	cachedHookShellOnce.Do(func() {
		if runtime.GOOS == "windows" {
			choice := ResolveShell("gitbash", "cmd")
			cachedHookShellExe = choice.Executable
			if choice.Name == "gitbash" {
				cachedHookShellFlag = []string{"-c"}
			} else {
				cachedHookShellFlag = []string{"/d", "/s", "/c"}
			}
			return
		}
		if p, err := exec.LookPath("bash"); err == nil {
			cachedHookShellExe = p
			cachedHookShellFlag = []string{"-c"}
			return
		}
		cachedHookShellExe = "/bin/sh"
		cachedHookShellFlag = []string{"-c"}
	})
	return cachedHookShellExe, cachedHookShellFlag
}

// parseDirectHookExec splits a simple direct command (e.g. `node "C:/.../hook.mjs" --flag`)
// into (executable, args, true) ONLY when zero shell metacharacters, pipes, redirections,
// or env expansions remain, avoiding ~500ms Git Bash startup overhead on Windows for plain
// node/python plugin hooks while falling back to the full shell whenever any shell syntax exists.
func parseDirectHookExec(cmdStr string) (string, []string, bool) {
	s := strings.TrimSpace(cmdStr)
	if s == "" || strings.ContainsAny(s, "|&;<>()$`\n\r*?[{=%!#\\'") {
		return "", nil, false
	}
	var tokens []string
	var cur strings.Builder
	inQuote := false
	hasToken := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == '"' {
			inQuote = !inQuote
			hasToken = true
			continue
		}
		if !inQuote && (ch == ' ' || ch == '\t') {
			if hasToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				hasToken = false
			}
			continue
		}
		cur.WriteByte(ch)
		hasToken = true
	}
	if inQuote {
		return "", nil, false
	}
	if hasToken {
		tokens = append(tokens, cur.String())
	}
	if len(tokens) == 0 {
		return "", nil, false
	}
	for _, tok := range tokens {
		if strings.HasPrefix(tok, "~") {
			return "", nil, false
		}
	}
	switch strings.ToLower(filepath.Base(tokens[0])) {
	case "cd", "echo", "set", "export", "exit", "true", "false", "test":
		return "", nil, false
	}
	exePath, err := exec.LookPath(tokens[0])
	if err != nil {
		return "", nil, false
	}
	return exePath, tokens[1:], true
}

func filterMatchingUniqueHooks(hooks []DiscoveredToolHook, event string, candidates []string, projectDir string) []DiscoveredToolHook {
	var matched []DiscoveredToolHook
	seenCmd := make(map[string]bool, len(hooks))
	for _, h := range hooks {
		if h.Event != event || !hookMatchesAnyCandidate(h.Matcher, candidates) {
			continue
		}
		expanded := expandHookVariables(h.Command, projectDir, h.PluginRoot)
		dedupKey := h.PluginRoot + "\x00" + expanded
		if seenCmd[dedupKey] {
			continue
		}
		seenCmd[dedupKey] = true
		matched = append(matched, h)
	}
	return matched
}

func runSingleHookCommand(parentCtx context.Context, s ConfigState, h DiscoveredToolHook, projectDir string, baseEnv []string, stdinBytes []byte) (stdout, stderr string, exitCode int, timedOut bool) {
	timeoutSec := h.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 15
	} else if timeoutSec > 60 {
		timeoutSec = 60
	}
	ctx, cancel := context.WithTimeout(parentCtx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	expandedCmd := expandHookVariables(h.Command, projectDir, h.PluginRoot)
	var exe string
	var argv []string
	if directExe, directArgs, ok := parseDirectHookExec(expandedCmd); ok {
		exe = directExe
		argv = directArgs
	} else {
		shExe, shFlags := resolveHookShell()
		exe = shExe
		argv = append(append([]string(nil), shFlags...), expandedCmd)
	}

	cmd := exec.CommandContext(ctx, exe, argv...)
	if s.HideTaskWindows || runtime.GOOS == "windows" {
		HideWindow(cmd)
	}
	if projectDir != "" {
		cmd.Dir = projectDir
	}
	env := make([]string, 0, len(baseEnv)+2)
	env = append(env, baseEnv...)
	if projectDir != "" {
		env = append(env, "CLAUDE_PROJECT_DIR="+projectDir)
	}
	if h.PluginRoot != "" {
		env = append(env, "CLAUDE_PLUGIN_ROOT="+h.PluginRoot)
	}
	cmd.Env = env

	cmd.Stdin = bytes.NewReader(stdinBytes)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	var releaseMu sync.Mutex
	var releaseJob func()
	callRelease := func() {
		releaseMu.Lock()
		fn := releaseJob
		releaseJob = nil
		releaseMu.Unlock()
		if fn != nil {
			fn()
		}
	}
	cmd.Cancel = func() error {
		callRelease()
		if cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 300 * time.Millisecond

	if err := cmd.Start(); err != nil {
		return "", err.Error(), 1, false
	}
	rj, _ := bindChildLifetime(cmd)
	releaseMu.Lock()
	releaseJob = rj
	releaseMu.Unlock()
	if ctx.Err() != nil {
		callRelease()
	}
	err := cmd.Wait()
	callRelease()
	if ctx.Err() != nil {
		return outBuf.String(), errBuf.String(), 124, true
	}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = 1
		}
	}
	return outBuf.String(), errBuf.String(), exitCode, false
}

func primaryProjectDir(s ConfigState) string {
	if len(s.AllowedRoots) > 0 && strings.TrimSpace(s.AllowedRoots[0]) != "" {
		return s.AllowedRoots[0]
	}
	return s.Cwd
}

func mergeHookUpdatedInput(origArgs, updated map[string]any) map[string]any {
	if len(updated) == 0 {
		return origArgs
	}
	merged := make(map[string]any, len(origArgs)+len(updated))
	for k, v := range origArgs {
		merged[k] = v
	}
	for k, v := range updated {
		merged[k] = v
		if k == "file_path" {
			if _, hadPath := origArgs["path"]; hadPath {
				merged["path"] = v
			}
		}
		if k == "command" {
			if _, hadScript := origArgs["script"]; hadScript {
				merged["script"] = v
			}
		}
	}
	return merged
}

type singlePreHookResult struct {
	blocked      bool
	blockReason  string
	updatedInput map[string]any
	reminders    []string
}

func evaluatePreHookOutput(h DiscoveredToolHook, stdout, stderr string, code int, timedOut bool) singlePreHookResult {
	if timedOut {
		return singlePreHookResult{}
	}
	if code == 2 {
		msg := firstNonEmpty(strings.TrimSpace(stderr), strings.TrimSpace(stdout), fmt.Sprintf("blocked by PreToolUse hook (%s)", h.Source))
		return singlePreHookResult{
			blocked:     true,
			blockReason: fmt.Sprintf("[Blocked by Claude PreToolUse Hook (%s)] %s", h.Source, msg),
		}
	}
	trimmedOut := strings.TrimSpace(stdout)
	if code != 0 || trimmedOut == "" {
		return singlePreHookResult{}
	}

	var parsed hookJSONOutput
	if strings.HasPrefix(trimmedOut, "{") && json.Unmarshal([]byte(trimmedOut), &parsed) == nil {
		if parsed.Continue != nil && !*parsed.Continue {
			reason := firstNonEmpty(parsed.StopReason, parsed.Reason, "stopped by PreToolUse hook")
			return singlePreHookResult{
				blocked:     true,
				blockReason: fmt.Sprintf("[Blocked by Claude PreToolUse Hook (%s)] %s", h.Source, reason),
			}
		}
		if strings.EqualFold(parsed.Decision, "block") || strings.EqualFold(parsed.Decision, "deny") {
			reason := firstNonEmpty(parsed.Reason, parsed.StopReason, "blocked by PreToolUse hook")
			return singlePreHookResult{
				blocked:     true,
				blockReason: fmt.Sprintf("[Blocked by Claude PreToolUse Hook (%s)] %s", h.Source, reason),
			}
		}
		var out singlePreHookResult
		if parsed.HookSpecific != nil {
			if strings.EqualFold(parsed.HookSpecific.PermissionDecision, "deny") {
				reason := firstNonEmpty(parsed.HookSpecific.PermissionDecisionReason, parsed.Reason, "denied by PreToolUse hook")
				return singlePreHookResult{
					blocked:     true,
					blockReason: fmt.Sprintf("[Blocked by Claude PreToolUse Hook (%s)] %s", h.Source, reason),
				}
			}
			if len(parsed.HookSpecific.UpdatedInput) > 0 {
				out.updatedInput = parsed.HookSpecific.UpdatedInput
			}
			if ctxMsg := strings.TrimSpace(parsed.HookSpecific.AdditionalContext); ctxMsg != "" && !parsed.SuppressOutput {
				out.reminders = append(out.reminders, "[PreToolUse] "+ctxMsg)
			}
		}
		if sysMsg := strings.TrimSpace(parsed.SystemMessage); sysMsg != "" && !parsed.SuppressOutput {
			out.reminders = append(out.reminders, "[PreToolUse] "+sysMsg)
		}
		return out
	}

	return singlePreHookResult{
		reminders: []string{"[PreToolUse] " + trimmedOut},
	}
}

// RunClaudePreToolHooks executes all matching PreToolUse hooks CONCURRENTLY before a tool runs
// (mirroring native Claude Code parallel hook execution). If any hook blocks, slower sibling hooks
// are canceled immediately and tool execution is aborted.
func RunClaudePreToolHooks(s ConfigState, mcpTool string, args map[string]any) PreToolHookOutcome {
	if !s.EnableClaudeHooks || !s.AllowShell || ShouldSkipToolHooks(mcpTool) {
		return PreToolHookOutcome{UpdatedArgs: args}
	}
	hooks := DiscoverClaudeToolHooks(s)
	if len(hooks) == 0 {
		return PreToolHookOutcome{UpdatedArgs: args}
	}

	canonical, candidates, normInput := MapMCPToolToClaudeHookNames(mcpTool, args)
	projDir := primaryProjectDir(s)
	matched := filterMatchingUniqueHooks(hooks, "PreToolUse", candidates, projDir)
	if len(matched) == 0 {
		return PreToolHookOutcome{UpdatedArgs: args}
	}

	stdinBytes, _ := json.Marshal(map[string]any{
		"session_id":      "cc-bridge-mcp",
		"transcript_path": "",
		"cwd":             projDir,
		"permission_mode": "default",
		"hook_event_name": "PreToolUse",
		"tool_name":       canonical,
		"mcp_tool_name":   mcpTool,
		"tool_input":      normInput,
	})
	baseEnv := ChildEnvironment()

	parentCtx, cancelAll := context.WithCancel(context.Background())
	defer cancelAll()

	results := make([]singlePreHookResult, len(matched))
	var wg sync.WaitGroup
	wg.Add(len(matched))
	for idx, hookItem := range matched {
		go func(i int, h DiscoveredToolHook) {
			defer wg.Done()
			stdout, stderr, code, timedOut := runSingleHookCommand(parentCtx, s, h, projDir, baseEnv, stdinBytes)
			res := evaluatePreHookOutput(h, stdout, stderr, code, timedOut)
			results[i] = res
			if res.blocked {
				cancelAll()
			}
		}(idx, hookItem)
	}
	wg.Wait()

	curArgs := args
	var reminders []string
	for _, r := range results {
		if r.blocked {
			return PreToolHookOutcome{
				Blocked:     true,
				BlockReason: r.blockReason,
			}
		}
	}
	for _, r := range results {
		if len(r.updatedInput) > 0 {
			curArgs = mergeHookUpdatedInput(curArgs, r.updatedInput)
		}
		reminders = append(reminders, r.reminders...)
	}
	return PreToolHookOutcome{
		UpdatedArgs: curArgs,
		Reminders:   reminders,
	}
}

func evaluatePostHookOutput(h DiscoveredToolHook, stdout, stderr string, code int, timedOut bool) []string {
	if timedOut {
		return nil
	}
	if code == 2 {
		msg := firstNonEmpty(strings.TrimSpace(stderr), strings.TrimSpace(stdout), "PostToolUse hook reported a blocking check failure")
		return []string{fmt.Sprintf("[PostToolUse Alert (%s)] %s", h.Source, msg)}
	}
	trimmedOut := strings.TrimSpace(stdout)
	if code != 0 || trimmedOut == "" {
		return nil
	}
	var parsed hookJSONOutput
	if strings.HasPrefix(trimmedOut, "{") && json.Unmarshal([]byte(trimmedOut), &parsed) == nil {
		var rems []string
		if strings.EqualFold(parsed.Decision, "block") {
			reason := firstNonEmpty(parsed.Reason, parsed.StopReason, "PostToolUse check failed")
			rems = append(rems, fmt.Sprintf("[PostToolUse Alert (%s)] %s", h.Source, reason))
		}
		if parsed.HookSpecific != nil {
			if ctxMsg := strings.TrimSpace(parsed.HookSpecific.AdditionalContext); ctxMsg != "" && !parsed.SuppressOutput {
				rems = append(rems, "[PostToolUse] "+ctxMsg)
			}
		}
		if sysMsg := strings.TrimSpace(parsed.SystemMessage); sysMsg != "" && !parsed.SuppressOutput {
			rems = append(rems, "[PostToolUse] "+sysMsg)
		}
		return rems
	}
	return []string{"[PostToolUse] " + trimmedOut}
}

// RunClaudePostToolHooks executes all matching PostToolUse hooks CONCURRENTLY after a tool finishes
// and collects any reminders/warnings in deterministic declaration order.
func RunClaudePostToolHooks(s ConfigState, mcpTool string, args map[string]any, res ToolResult) []string {
	if !s.EnableClaudeHooks || !s.AllowShell || ShouldSkipToolHooks(mcpTool) {
		return nil
	}
	hooks := DiscoverClaudeToolHooks(s)
	if len(hooks) == 0 {
		return nil
	}

	canonical, candidates, normInput := MapMCPToolToClaudeHookNames(mcpTool, args)
	projDir := primaryProjectDir(s)
	matched := filterMatchingUniqueHooks(hooks, "PostToolUse", candidates, projDir)
	if len(matched) == 0 {
		return nil
	}

	var respObj any = res
	if len(res.Content) > 0 && strings.HasPrefix(strings.TrimSpace(res.Content[0].Text), "{") {
		var m map[string]any
		if json.Unmarshal([]byte(res.Content[0].Text), &m) == nil {
			respObj = m
		}
	}

	stdinBytes, _ := json.Marshal(map[string]any{
		"session_id":      "cc-bridge-mcp",
		"transcript_path": "",
		"cwd":             projDir,
		"permission_mode": "default",
		"hook_event_name": "PostToolUse",
		"tool_name":       canonical,
		"mcp_tool_name":   mcpTool,
		"tool_input":      normInput,
		"tool_response":   respObj,
		"tool_result":     respObj,
	})
	baseEnv := ChildEnvironment()

	perHookReminders := make([][]string, len(matched))
	var wg sync.WaitGroup
	wg.Add(len(matched))
	for idx, hookItem := range matched {
		go func(i int, h DiscoveredToolHook) {
			defer wg.Done()
			stdout, stderr, code, timedOut := runSingleHookCommand(context.Background(), s, h, projDir, baseEnv, stdinBytes)
			perHookReminders[i] = evaluatePostHookOutput(h, stdout, stderr, code, timedOut)
		}(idx, hookItem)
	}
	wg.Wait()

	var reminders []string
	for _, list := range perHookReminders {
		reminders = append(reminders, list...)
	}
	return reminders
}

// AttachHookRemindersToResult injects hook reminders into a JSON or plain-text ToolResult without breaking JSON validity.
func AttachHookRemindersToResult(res ToolResult, reminders []string) ToolResult {
	if len(reminders) == 0 || len(res.Content) == 0 {
		return res
	}
	cleaned := make([]string, 0, len(reminders))
	for _, r := range reminders {
		r = strings.TrimSpace(r)
		if r != "" {
			cut, truncated := TruncateUTF8Bytes(r, 4000)
			if truncated {
				cut += "...(truncated)"
			}
			cleaned = append(cleaned, cut)
		}
	}
	if len(cleaned) == 0 {
		return res
	}

	firstText := strings.TrimSpace(res.Content[0].Text)
	if res.Content[0].Type == "text" && strings.HasPrefix(firstText, "{") {
		var obj map[string]any
		if json.Unmarshal([]byte(firstText), &obj) == nil && obj != nil {
			obj["hookReminders"] = cleaned
			if b, err := json.Marshal(obj); err == nil {
				cp := make([]ContentItem, len(res.Content))
				copy(cp, res.Content)
				cp[0].Text = string(b)
				res.Content = cp
				return res
			}
		}
	}

	block := "\n\n<system-reminder>\n" + strings.Join(cleaned, "\n") + "\n</system-reminder>"
	if res.Content[0].Type == "text" {
		cp := make([]ContentItem, len(res.Content))
		copy(cp, res.Content)
		cp[0].Text += block
		res.Content = cp
		return res
	}
	res.Content = append(append([]ContentItem(nil), res.Content...), ContentItem{
		Type: "text",
		Text: strings.TrimSpace(block),
	})
	return res
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
