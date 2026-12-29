// Copyright 2026 Tong Li (ssesweb) & cc-bridge-mcp contributors
// Licensed under the Apache License, Version 2.0.
// Modified for cc-bridge-mcp: zero-maintenance Claude Code environment, rules, plugins, skills, settings env, and MCP OAuth discovery.

package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

// ClaudePromptDoc represents one instruction or rule Markdown file loaded from Claude Code's ecosystem.
type ClaudePromptDoc struct {
	Label   string `json:"label"`
	Scope   string `json:"scope"` // "workspace" | "global"
	Path    string `json:"path"`
	Content string `json:"content,omitempty"`
}

// ClaudePluginSummary describes an active (installed & enabled) Claude Code plugin (.claude-plugin/plugin.json).
type ClaudePluginSummary struct {
	ID            string   `json:"id,omitempty"`
	Name          string   `json:"name"`
	Version       string   `json:"version,omitempty"`
	Description   string   `json:"description,omitempty"`
	Scope         string   `json:"scope"`
	SkillsCount   int      `json:"skillsCount"`
	CommandsCount int      `json:"commandsCount,omitempty"`
	AgentsCount   int      `json:"agentsCount,omitempty"`
	HasMCP        bool     `json:"hasMcp"`
	MCPFiles      []string `json:"-"`
	Dir           string   `json:"-"`
	DataDir       string   `json:"-"`
	SharedMktRoot bool     `json:"-"`
	SkillFiles    []string `json:"-"`
	CommandFiles  []string `json:"-"`
	CommandsRoot  string   `json:"-"`
	AgentFiles    []string `json:"-"`
	AgentsRoot    string   `json:"-"`
}

// ClaudeSkillEntry describes a discovered Claude Code skill or custom command with optional scripts.
type ClaudeSkillEntry struct {
	Name                   string   `json:"name"`
	Description            string   `json:"description"`
	Kind                   string   `json:"kind,omitempty"` // omitted for skill, "command" for commands/*.md
	Scope                  string   `json:"scope"`
	Source                 string   `json:"source"`
	Plugin                 string   `json:"plugin,omitempty"`
	DisableModelInvocation bool     `json:"disableModelInvocation,omitempty"`
	OverrideMode           string   `json:"overrideMode,omitempty"`
	HasScripts             bool     `json:"hasScripts,omitempty"`
	Scripts                []string `json:"scripts,omitempty"`
	Pinned                 bool     `json:"-"`
	CustomMode             string   `json:"-"`
	ContextMode            string   `json:"-"`
	SkillFile              string   `json:"-"`
	SkillDir               string   `json:"-"`
}

// ClaudeAgentEntry describes a discovered Claude Code subagent (agents/*.md) with its tool allowlist (no prompt body).
type ClaudeAgentEntry struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tools       []string `json:"tools,omitempty"`
	Model       string   `json:"model,omitempty"`
	Scope       string   `json:"scope"`
	Source      string   `json:"source"`
	CustomMode  string   `json:"-"`
	ContextMode string   `json:"-"`
	AgentFile   string   `json:"-"`
}

// ClaudeEnvSnapshot summarizes all live Claude Code assets visible from the current workspace.
type ClaudeEnvSnapshot struct {
	PrimaryWorkspaceRoot string                `json:"primaryWorkspaceRoot,omitempty"`
	WorkspaceRoots       []string              `json:"workspaceRoots"`
	PromptDocuments      []ClaudePromptDoc     `json:"promptDocuments"`
	Plugins              []ClaudePluginSummary `json:"plugins"`
	Skills               []ClaudeSkillEntry    `json:"skills"`
	Agents               []ClaudeAgentEntry    `json:"agents,omitempty"`
}

// ClaudeMergedSettings holds merged settings from ~/.claude/settings.json, <workspace>/.claude/settings.json,
// and <workspace>/.claude/settings.local.json (strictly read-only).
type ClaudeMergedSettings struct {
	Env                    map[string]string
	EnabledPlugins         map[string]bool
	DisabledMcpjsonServers map[string]bool
	SkillOverrides         map[string]string
}

// ClaudeMCPOAuthToken represents a stored MCP OAuth token entry under "mcpOAuth" in ~/.claude/.credentials.json.
type ClaudeMCPOAuthToken struct {
	Key          string
	ServerName   string `json:"serverName"`
	ServerURL    string `json:"serverUrl"`
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ClientID     string `json:"clientId"`
	ExpiresAt    int64  `json:"expiresAt"`
}

var pluginDataIDSanitizeRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// ResolveClaudeHome returns the read-only global Claude Code config directory (~/.claude or CLAUDE_CONFIG_DIR),
// never creating or modifying files on C:\.
func ResolveClaudeHome() string {
	if envDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); envDir != "" {
		return filepath.Clean(envDir)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// ResolveClaudeUserJSON locates ~/.claude.json (read-only) where Claude Code stores user & per-project MCP servers.
func ResolveClaudeUserJSON() string {
	cHome := ResolveClaudeHome()
	if cHome == "" {
		return ""
	}
	cand := filepath.Join(filepath.Dir(cHome), ".claude.json")
	if st, err := os.Stat(cand); err == nil && !st.IsDir() {
		return cand
	}
	inside := filepath.Join(cHome, ".claude.json")
	if st, err := os.Stat(inside); err == nil && !st.IsDir() {
		return inside
	}
	return ""
}

// ResolveClaudeCredentialsJSON locates ~/.claude/.credentials.json (read-only) where Claude Code stores MCP OAuth tokens.
func ResolveClaudeCredentialsJSON() string {
	cHome := ResolveClaudeHome()
	if cHome == "" {
		return ""
	}
	for _, name := range []string{".credentials.json", "credentials.json"} {
		cand := filepath.Join(cHome, name)
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand
		}
	}
	return ""
}

// LoadClaudeSettings reads and merges user, project, and local Claude settings files (read-only).
func LoadClaudeSettings(roots []string) ClaudeMergedSettings {
	out := ClaudeMergedSettings{
		Env:                    make(map[string]string),
		EnabledPlugins:         make(map[string]bool),
		DisabledMcpjsonServers: make(map[string]bool),
		SkillOverrides:         make(map[string]string),
	}

	var files []string
	if cHome := ResolveClaudeHome(); cHome != "" {
		files = append(files, filepath.Join(cHome, "settings.json"))
	}
	for _, r := range roots {
		clean := filepath.Clean(strings.TrimSpace(r))
		if clean == "" || filepath.Dir(clean) == clean {
			continue
		}
		files = append(files,
			filepath.Join(clean, ".claude", "settings.json"),
			filepath.Join(clean, ".claude", "settings.local.json"),
		)
	}

	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil || len(raw) == 0 {
			continue
		}
		var doc struct {
			Env                    map[string]string `json:"env"`
			EnabledPlugins         map[string]bool   `json:"enabledPlugins"`
			DisabledMcpjsonServers []string          `json:"disabledMcpjsonServers"`
			EnabledMcpjsonServers  []string          `json:"enabledMcpjsonServers"`
			SkillOverrides         map[string]string `json:"skillOverrides"`
		}
		if json.Unmarshal(raw, &doc) != nil {
			continue
		}
		for k, v := range doc.Env {
			k = strings.TrimSpace(k)
			if k != "" {
				out.Env[k] = v
			}
		}
		for k, v := range doc.EnabledPlugins {
			k = strings.TrimSpace(k)
			if k != "" {
				out.EnabledPlugins[strings.ToLower(k)] = v
			}
		}
		for _, s := range doc.DisabledMcpjsonServers {
			if name := strings.ToLower(strings.TrimSpace(s)); name != "" {
				out.DisabledMcpjsonServers[name] = true
			}
		}
		for _, s := range doc.EnabledMcpjsonServers {
			if name := strings.ToLower(strings.TrimSpace(s)); name != "" {
				delete(out.DisabledMcpjsonServers, name)
			}
		}
		for k, v := range doc.SkillOverrides {
			key := strings.ToLower(strings.TrimSpace(k))
			val := strings.ToLower(strings.TrimSpace(v))
			if key == "" {
				continue
			}
			switch val {
			case "on", "name-only", "user-invocable-only", "off":
				out.SkillOverrides[key] = val
			}
		}
	}
	return out
}

// ResolveSkillOverride returns the effective Claude Code skillOverrides mode ("name-only", "user-invocable-only", "off"),
// or "" when unset, explicitly "on", or when the skill belongs to a plugin (Claude Code parity: skillOverrides does not apply to plugin skills).
func ResolveSkillOverride(overrides map[string]string, skillName, pluginName string) string {
	if len(overrides) == 0 || strings.TrimSpace(pluginName) != "" {
		return ""
	}
	nameLow := strings.ToLower(strings.TrimSpace(skillName))
	if nameLow == "" {
		return ""
	}
	if val, exists := overrides[nameLow]; exists {
		switch val {
		case "name-only", "user-invocable-only", "off":
			return val
		}
	}
	return ""
}

func loadClaudeMCPOAuthTokensRaw(includeExpired bool) []ClaudeMCPOAuthToken {
	credPath := ResolveClaudeCredentialsJSON()
	if credPath == "" {
		return nil
	}
	raw, err := os.ReadFile(credPath)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var doc struct {
		MCPOAuth map[string]ClaudeMCPOAuthToken `json:"mcpOAuth"`
	}
	if json.Unmarshal(raw, &doc) != nil || len(doc.MCPOAuth) == 0 {
		return nil
	}

	nowMs := time.Now().UnixMilli()
	var out []ClaudeMCPOAuthToken
	for k, entry := range doc.MCPOAuth {
		tok := strings.TrimSpace(entry.AccessToken)
		if tok == "" {
			continue
		}
		expMs := entry.ExpiresAt
		if expMs > 0 && expMs < 100_000_000_000 {
			expMs *= 1000
		}
		if !includeExpired && expMs > 0 && expMs+30_000 < nowMs {
			continue
		}
		entry.Key = k
		entry.AccessToken = tok
		entry.ExpiresAt = expMs
		if entry.ServerName == "" {
			if pipe := strings.IndexByte(k, '|'); pipe > 0 {
				entry.ServerName = k[:pipe]
			} else {
				entry.ServerName = k
			}
		}
		out = append(out, entry)
	}
	return out
}

// LoadClaudeMCPOAuthTokens reads non-empty, unexpired MCP OAuth tokens from ~/.claude/.credentials.json (read-only).
func LoadClaudeMCPOAuthTokens() []ClaudeMCPOAuthToken {
	return loadClaudeMCPOAuthTokensRaw(false)
}

func normalizeMCPMatchURL(rawURL string) (exact string, base string) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		s := strings.TrimRight(strings.ToLower(strings.TrimSpace(rawURL)), "/")
		return s, s
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	p := strings.TrimRight(u.Path, "/")
	base = scheme + "://" + host + p
	exact = base
	if u.RawQuery != "" {
		exact += "?" + u.RawQuery
	}
	return exact, base
}

func matchClaudeMCPOAuthToken(tokens []ClaudeMCPOAuthToken, serverName, serverURL string) (ClaudeMCPOAuthToken, bool) {
	if len(tokens) == 0 {
		return ClaudeMCPOAuthToken{}, false
	}
	wantExact, wantBase := normalizeMCPMatchURL(serverURL)
	wantName := strings.ToLower(strings.TrimSpace(serverName))

	// Pass 1: exact URL match
	if wantExact != "" {
		for _, t := range tokens {
			gotExact, _ := normalizeMCPMatchURL(t.ServerURL)
			if gotExact != "" && gotExact == wantExact {
				return t, true
			}
		}
	}
	// Pass 2: scheme+host+path match (e.g. https://mcp.exa.ai/mcp vs https://mcp.exa.ai/mcp?login&tools=...)
	if wantBase != "" {
		for _, t := range tokens {
			_, gotBase := normalizeMCPMatchURL(t.ServerURL)
			if gotBase != "" && gotBase == wantBase {
				return t, true
			}
		}
	}
	// Pass 3: server name match (supporting both bare "exa" and "plugin:exa:exa" style keys)
	if wantName != "" {
		for _, t := range tokens {
			cand := strings.ToLower(strings.TrimSpace(t.ServerName))
			if cand == wantName || strings.HasSuffix(cand, ":"+wantName) {
				return t, true
			}
		}
	}
	return ClaudeMCPOAuthToken{}, false
}

// ResolveClaudeMCPOAuthBearer finds a matching unexpired Claude Code MCP OAuth Bearer token for serverName / serverURL.
func ResolveClaudeMCPOAuthBearer(serverName, serverURL string) string {
	if tok, ok := matchClaudeMCPOAuthToken(LoadClaudeMCPOAuthTokens(), serverName, serverURL); ok {
		return tok.AccessToken
	}
	return ""
}

// InspectClaudeMCPOAuthStatus checks ~/.claude/.credentials.json (read-only) for both active and expired MCP OAuth tokens,
// preferring an unexpired match if multiple entries exist.
func InspectClaudeMCPOAuthStatus(serverName, serverURL string) (bearer string, expired bool, expiresAtMs int64, found bool) {
	if active, ok := matchClaudeMCPOAuthToken(loadClaudeMCPOAuthTokensRaw(false), serverName, serverURL); ok {
		return active.AccessToken, false, active.ExpiresAt, true
	}
	if anyTok, ok := matchClaudeMCPOAuthToken(loadClaudeMCPOAuthTokensRaw(true), serverName, serverURL); ok {
		return "", true, anyTok.ExpiresAt, true
	}
	return "", false, 0, false
}

// MaxSkillDescriptionBytes sets a generous ceiling (8 KB UTF-8, ~2700+ Chinese chars or ~8000+ ASCII chars)
// so full SKILL.md descriptions—including bilingual colloquial triggers and "Do not use for..." boundaries—are preserved intact.
const MaxSkillDescriptionBytes = 8192

func unquoteYAMLScalar(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if s[0] == '"' && s[len(s)-1] == '"' {
			inner := s[1 : len(s)-1]
			r := strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\n`, "\n", `\t`, "\t")
			return strings.TrimSpace(r.Replace(inner))
		}
		if s[0] == '\'' && s[len(s)-1] == '\'' {
			inner := s[1 : len(s)-1]
			return strings.TrimSpace(strings.ReplaceAll(inner, `''`, `'`))
		}
	}
	return s
}

// SkillFrontmatterMeta captures Claude Code SKILL.md / command frontmatter metadata.
type SkillFrontmatterMeta struct {
	Name                   string
	Description            string
	WhenToUse              string
	DisableModelInvocation bool
	UserInvocable          bool
}

func parseYAMLBool(raw string, defaultVal bool) bool {
	if i := strings.IndexByte(raw, '#'); i > 0 && (raw[i-1] == ' ' || raw[i-1] == '\t') {
		raw = raw[:i]
	}
	switch strings.ToLower(unquoteYAMLScalar(raw)) {
	case "true", "yes", "on", "1":
		return true
	case "false", "no", "off", "0":
		return false
	default:
		return defaultVal
	}
}

func joinYAMLScalarLines(lines []string, style string) string {
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return ""
	}
	if style == "literal" {
		return strings.TrimSpace(strings.Join(lines, "\n"))
	}
	var paras []string
	var cur []string
	for _, dl := range lines {
		if dl == "" {
			if len(cur) > 0 {
				paras = append(paras, strings.Join(cur, " "))
				cur = nil
			}
		} else {
			cur = append(cur, dl)
		}
	}
	if len(cur) > 0 {
		paras = append(paras, strings.Join(cur, " "))
	}
	joined := strings.Join(paras, "\n")
	if style == "flow" {
		joined = unquoteYAMLScalar(joined)
	}
	return strings.TrimSpace(joined)
}

// ParseSkillFrontmatterMeta extracts YAML frontmatter name, description, when_to_use,
// disable-model-invocation, and user-invocable fields with Claude Code parity.
func ParseSkillFrontmatterMeta(raw string) SkillFrontmatterMeta {
	meta := SkillFrontmatterMeta{UserInvocable: true}
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		for _, line := range strings.Split(text, "\n") {
			l := strings.TrimSpace(line)
			if l != "" && !strings.HasPrefix(l, "#") {
				cut, _ := TruncateUTF8Bytes(l, 1024)
				meta.Description = cut
				return meta
			}
		}
		return meta
	}
	endIdx := strings.Index(text[4:], "\n---")
	if endIdx < 0 {
		return meta
	}
	fmBlock := text[4 : 4+endIdx]

	activeKey := ""
	descStyle := "flow"
	whenStyle := "flow"
	var descLines []string
	var whenLines []string

	startScalar := func(rawVal string) (string, []string) {
		switch rawVal {
		case ">", ">-", ">+", "":
			return "folded", nil
		case "|", "|-", "|+":
			return "literal", nil
		default:
			return "flow", []string{rawVal}
		}
	}

	for _, line := range strings.Split(fmBlock, "\n") {
		trimmed := strings.TrimSpace(line)
		isIndented := len(line) > 0 && (line[0] == ' ' || line[0] == '\t')

		if activeKey == "description" || activeKey == "when_to_use" {
			if trimmed == "" {
				if activeKey == "description" {
					descLines = append(descLines, "")
				} else {
					whenLines = append(whenLines, "")
				}
				continue
			}
			if isIndented {
				if activeKey == "description" {
					descLines = append(descLines, trimmed)
				} else {
					whenLines = append(whenLines, trimmed)
				}
				continue
			}
			activeKey = ""
		} else if isIndented || trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		rawVal := strings.TrimSpace(line[colon+1:])

		switch key {
		case "name":
			meta.Name = unquoteYAMLScalar(rawVal)
			activeKey = "name"
		case "description":
			activeKey = "description"
			descStyle, descLines = startScalar(rawVal)
		case "when_to_use", "whenToUse":
			activeKey = "when_to_use"
			whenStyle, whenLines = startScalar(rawVal)
		case "disable-model-invocation", "disableModelInvocation":
			meta.DisableModelInvocation = parseYAMLBool(rawVal, false)
			activeKey = key
		case "user-invocable", "userInvocable":
			meta.UserInvocable = parseYAMLBool(rawVal, true)
			activeKey = key
		default:
			activeKey = key
		}
	}

	desc := joinYAMLScalarLines(descLines, descStyle)
	whenToUse := joinYAMLScalarLines(whenLines, whenStyle)
	meta.WhenToUse = whenToUse

	combined := desc
	if whenToUse != "" {
		if combined == "" {
			combined = whenToUse
		} else if strings.Contains(combined, "\n") || strings.Contains(whenToUse, "\n") {
			combined = combined + "\nWhen to use: " + whenToUse
		} else {
			combined = combined + " — " + whenToUse
		}
	}
	if combined != "" {
		meta.Description, _ = TruncateUTF8Bytes(strings.TrimSpace(combined), MaxSkillDescriptionBytes)
	}
	return meta
}

// ParseRichSkillFrontmatter extracts YAML frontmatter name & description, supporting single-line,
// quoted, flow-wrapped, and multi-line folded/literal block scalars (>, >-, |, |-) with blank lines.
func ParseRichSkillFrontmatter(raw string) (name, desc string) {
	meta := ParseSkillFrontmatterMeta(raw)
	return meta.Name, meta.Description
}

func normComparePath(p string) string {
	c := filepath.Clean(strings.TrimSpace(p))
	if runtime.GOOS == "windows" {
		c = strings.ToLower(c)
	}
	return c
}

// isRealPathInside verifies both lexical and symlink-resolved containment of targetPath inside baseDir.
func isRealPathInside(baseDir, targetPath string) bool {
	if !IsPathInside(baseDir, targetPath) {
		return false
	}
	realBase, err1 := ResolveRealPathAny(baseDir)
	realTarget, err2 := ResolveRealPathAny(targetPath)
	if err1 != nil || err2 != nil {
		return false
	}
	return IsPathInside(realBase, realTarget)
}

func isSafePluginCacheSegment(seg string) bool {
	s := strings.TrimSpace(seg)
	if s == "" || s == "." || s == ".." {
		return false
	}
	if strings.Contains(s, "..") || strings.ContainsAny(s, `/\:`) {
		return false
	}
	return true
}

func collectMarkdownFilesRecursive(rootDir string) []string {
	st, err := os.Stat(rootDir)
	if err != nil || !st.IsDir() {
		return nil
	}
	var files []string
	_ = filepath.WalkDir(rootDir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if d.IsDir() {
			if p != rootDir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasPrefix(d.Name(), ".") && strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	return files
}

func parseStringOrSliceJSON(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var single string
	if json.Unmarshal(raw, &single) == nil {
		if s := strings.TrimSpace(single); s != "" {
			return []string{s}
		}
		return nil
	}
	var arr []string
	if json.Unmarshal(raw, &arr) == nil {
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func resolvePluginSkillFiles(pluginRoot string, rawSkills json.RawMessage, includeDefaultSkillsDir bool) []string {
	seenFiles := make(map[string]bool)
	var skillFiles []string
	addSkillFile := func(mdPath string) {
		clean := filepath.Clean(mdPath)
		st, err := os.Stat(clean)
		if err != nil || st.IsDir() {
			return
		}
		key := normComparePath(clean)
		if seenFiles[key] {
			return
		}
		seenFiles[key] = true
		skillFiles = append(skillFiles, clean)
	}

	collectFromTarget := func(cand string, allowRootFile bool) {
		st, err := os.Stat(cand)
		if err != nil {
			return
		}
		if !st.IsDir() {
			if strings.EqualFold(filepath.Base(cand), "SKILL.md") {
				addSkillFile(cand)
			}
			return
		}
		if normComparePath(cand) == normComparePath(pluginRoot) {
			if allowRootFile {
				addSkillFile(filepath.Join(pluginRoot, "SKILL.md"))
			}
			return
		}
		// If cand itself is a skill directory (contains SKILL.md directly, e.g. ./skills/accounts or ./skills/docx),
		// register only that SKILL.md and do not descend into reference/example subfolders.
		directMD := filepath.Join(cand, "SKILL.md")
		if fst, err := os.Stat(directMD); err == nil && !fst.IsDir() {
			addSkillFile(directMD)
			return
		}
		entries, err := os.ReadDir(cand)
		if err != nil {
			return
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			child := filepath.Join(cand, e.Name())
			cst, err := os.Stat(child)
			if err != nil || !cst.IsDir() {
				continue
			}
			md1 := filepath.Join(child, "SKILL.md")
			if fst, err := os.Stat(md1); err == nil && !fst.IsDir() {
				addSkillFile(md1)
				continue
			}
			subEntries, err := os.ReadDir(child)
			if err != nil {
				continue
			}
			for _, se := range subEntries {
				if strings.HasPrefix(se.Name(), ".") {
					continue
				}
				subDir := filepath.Join(child, se.Name())
				sst, err := os.Stat(subDir)
				if err != nil || !sst.IsDir() {
					continue
				}
				addSkillFile(filepath.Join(subDir, "SKILL.md"))
			}
		}
	}

	if includeDefaultSkillsDir {
		collectFromTarget(filepath.Join(pluginRoot, "skills"), false)
	}
	for _, rel := range parseStringOrSliceJSON(rawSkills) {
		cand := filepath.Clean(filepath.Join(pluginRoot, filepath.FromSlash(rel)))
		if !isRealPathInside(pluginRoot, cand) {
			continue
		}
		collectFromTarget(cand, true)
	}
	if len(skillFiles) == 0 && includeDefaultSkillsDir {
		addSkillFile(filepath.Join(pluginRoot, "SKILL.md"))
	}
	return skillFiles
}

func resolvePluginMarkdownSpec(pluginRoot string, rawSpec json.RawMessage, defaultSubdir string, includeDefault bool, recursive bool) (files []string, baseRoot string) {
	baseRoot = filepath.Join(pluginRoot, defaultSubdir)
	seen := make(map[string]bool)
	addFile := func(p string) {
		clean := filepath.Clean(p)
		st, err := os.Stat(clean)
		if err != nil || st.IsDir() || strings.HasPrefix(filepath.Base(clean), ".") || !strings.HasSuffix(strings.ToLower(clean), ".md") {
			return
		}
		key := normComparePath(clean)
		if seen[key] {
			return
		}
		seen[key] = true
		files = append(files, clean)
	}
	collectDir := func(d string) {
		if recursive {
			for _, f := range collectMarkdownFilesRecursive(d) {
				addFile(f)
			}
			return
		}
		entries, err := os.ReadDir(d)
		if err != nil {
			return
		}
		var names []string
		for _, e := range entries {
			if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") && strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, n := range names {
			addFile(filepath.Join(d, n))
		}
	}

	if includeDefault {
		collectDir(baseRoot)
	}
	defaultBaseKey := normComparePath(baseRoot)
	for _, rel := range parseStringOrSliceJSON(rawSpec) {
		cand := filepath.Clean(filepath.Join(pluginRoot, filepath.FromSlash(rel)))
		if !isRealPathInside(pluginRoot, cand) {
			continue
		}
		st, err := os.Stat(cand)
		if err != nil {
			continue
		}
		if st.IsDir() {
			before := len(files)
			collectDir(cand)
			if !includeDefault && before == 0 && len(files) > 0 && normComparePath(baseRoot) == defaultBaseKey {
				baseRoot = cand
			}
		} else {
			addFile(cand)
		}
	}
	return files, baseRoot
}

func hasPluginManifestDir(dir string) bool {
	if st, err := os.Stat(filepath.Join(dir, ".claude-plugin", "plugin.json")); err == nil && !st.IsDir() {
		return true
	}
	if st, err := os.Stat(filepath.Join(dir, ".claude-plugin", "marketplace.json")); err == nil && !st.IsDir() {
		return true
	}
	return false
}

func loadPluginSummaryFromRoot(pluginRoot, pluginID, scope, cHome string, enabledPlugins map[string]bool, requireExplicitIfDefaultOff bool) (ClaudePluginSummary, bool) {
	type parsedPluginManifest struct {
		Name           string
		Version        string
		Description    string
		DefaultEnabled *bool
		Skills         json.RawMessage
		Commands       json.RawMessage
		Agents         json.RawMessage
		EffectiveRoot  string
		SharedMktRoot  bool
	}

	var pm parsedPluginManifest
	pm.EffectiveRoot = pluginRoot

	manifestPath := filepath.Join(pluginRoot, ".claude-plugin", "plugin.json")
	if st, err := os.Stat(manifestPath); err == nil && !st.IsDir() {
		var manifest struct {
			Name           string          `json:"name"`
			Version        string          `json:"version"`
			Description    string          `json:"description"`
			DefaultEnabled *bool           `json:"defaultEnabled"`
			Skills         json.RawMessage `json:"skills"`
			Commands       json.RawMessage `json:"commands"`
			Agents         json.RawMessage `json:"agents"`
		}
		if raw, err := os.ReadFile(manifestPath); err == nil {
			_ = json.Unmarshal(raw, &manifest)
		}
		pm.Name = manifest.Name
		if pm.Name == "" {
			pm.Name = filepath.Base(pluginRoot)
		}
		pm.Version = manifest.Version
		pm.Description = manifest.Description
		pm.DefaultEnabled = manifest.DefaultEnabled
		pm.Skills = manifest.Skills
		pm.Commands = manifest.Commands
		pm.Agents = manifest.Agents
	} else {
		// Fallback for non-strict multi-plugin marketplace bundles cached without plugin.json
		// (e.g. document-skills@anthropic-agent-skills using .claude-plugin/marketplace.json).
		wantName := strings.TrimSpace(pluginID)
		if at := strings.IndexByte(wantName, '@'); at > 0 {
			wantName = strings.TrimSpace(wantName[:at])
		}
		if wantName == "" {
			return ClaudePluginSummary{}, false
		}
		mktPath := filepath.Join(pluginRoot, ".claude-plugin", "marketplace.json")
		raw, err := os.ReadFile(mktPath)
		if err != nil || len(raw) == 0 {
			return ClaudePluginSummary{}, false
		}
		var mkt struct {
			Metadata struct {
				Version string `json:"version"`
			} `json:"metadata"`
			Plugins []struct {
				Name           string          `json:"name"`
				Version        string          `json:"version"`
				Description    string          `json:"description"`
				Source         json.RawMessage `json:"source"`
				DefaultEnabled *bool           `json:"defaultEnabled"`
				Skills         json.RawMessage `json:"skills"`
				Commands       json.RawMessage `json:"commands"`
				Agents         json.RawMessage `json:"agents"`
			} `json:"plugins"`
		}
		if json.Unmarshal(raw, &mkt) != nil || len(mkt.Plugins) == 0 {
			return ClaudePluginSummary{}, false
		}
		matchedIdx := -1
		for i := range mkt.Plugins {
			if strings.EqualFold(strings.TrimSpace(mkt.Plugins[i].Name), wantName) {
				matchedIdx = i
				break
			}
		}
		if matchedIdx < 0 {
			return ClaudePluginSummary{}, false
		}
		entry := mkt.Plugins[matchedIdx]
		pm.SharedMktRoot = true
		var srcStr string
		_ = json.Unmarshal(entry.Source, &srcStr)
		if srcRel := strings.TrimSpace(srcStr); srcRel != "" && srcRel != "." && srcRel != "./" {
			candSub := filepath.Clean(filepath.Join(pluginRoot, filepath.FromSlash(srcRel)))
			if isRealPathInside(pluginRoot, candSub) && normComparePath(candSub) != normComparePath(pluginRoot) {
				if sst, serr := os.Stat(candSub); serr == nil && sst.IsDir() {
					if pst, perr := os.Stat(filepath.Join(candSub, ".claude-plugin", "plugin.json")); perr == nil && !pst.IsDir() {
						return loadPluginSummaryFromRoot(candSub, pluginID, scope, cHome, enabledPlugins, requireExplicitIfDefaultOff)
					}
					pm.EffectiveRoot = candSub
					pm.SharedMktRoot = false
				}
			}
		}
		pm.Name = strings.TrimSpace(entry.Name)
		pm.Version = strings.TrimSpace(entry.Version)
		if pm.Version == "" {
			pm.Version = strings.TrimSpace(mkt.Metadata.Version)
		}
		pm.Description = entry.Description
		pm.DefaultEnabled = entry.DefaultEnabled
		pm.Skills = entry.Skills
		pm.Commands = entry.Commands
		pm.Agents = entry.Agents
	}

	if strings.EqualFold(pm.Name, "example-plugin") {
		return ClaudePluginSummary{}, false
	}

	idLower := strings.ToLower(strings.TrimSpace(pluginID))
	nameLower := strings.ToLower(strings.TrimSpace(pm.Name))
	explicitOn := false
	if idLower != "" {
		if val, exists := enabledPlugins[idLower]; exists {
			if !val {
				return ClaudePluginSummary{}, false
			}
			explicitOn = true
		}
	}
	if !explicitOn && nameLower != "" {
		if val, exists := enabledPlugins[nameLower]; exists {
			if !val {
				return ClaudePluginSummary{}, false
			}
			explicitOn = true
		}
	}
	if requireExplicitIfDefaultOff && pm.DefaultEnabled != nil && !*pm.DefaultEnabled && !explicitOn {
		return ClaudePluginSummary{}, false
	}

	includeDefaultSkills := !pm.SharedMktRoot
	skillFiles := resolvePluginSkillFiles(pm.EffectiveRoot, pm.Skills, includeDefaultSkills)
	cmdFiles, cmdRoot := resolvePluginMarkdownSpec(pm.EffectiveRoot, pm.Commands, "commands", !pm.SharedMktRoot, true)
	agentFiles, agentRoot := resolvePluginMarkdownSpec(pm.EffectiveRoot, pm.Agents, "agents", !pm.SharedMktRoot, false)

	var mcpFiles []string
	if !pm.SharedMktRoot {
		mcpCand := filepath.Join(pm.EffectiveRoot, ".mcp.json")
		if mst, err := os.Stat(mcpCand); err == nil && !mst.IsDir() {
			mcpFiles = append(mcpFiles, mcpCand)
		}
	}

	effID := pluginID
	if effID == "" {
		effID = pm.Name
	}
	dataDir := ""
	if cHome != "" {
		safeID := strings.Trim(pluginDataIDSanitizeRe.ReplaceAllString(effID, "-"), "-")
		if safeID != "" {
			dataDir = filepath.Join(cHome, "plugins", "data", safeID)
		}
	}

	return ClaudePluginSummary{
		ID:            effID,
		Name:          pm.Name,
		Version:       pm.Version,
		Description:   pm.Description,
		Scope:         scope,
		SkillsCount:   len(skillFiles),
		CommandsCount: len(cmdFiles),
		AgentsCount:   len(agentFiles),
		HasMCP:        len(mcpFiles) > 0,
		MCPFiles:      mcpFiles,
		Dir:           pm.EffectiveRoot,
		DataDir:       dataDir,
		SharedMktRoot: pm.SharedMktRoot,
		SkillFiles:    skillFiles,
		CommandFiles:  cmdFiles,
		CommandsRoot:  cmdRoot,
		AgentFiles:    agentFiles,
		AgentsRoot:    agentRoot,
	}, true
}

type installedPluginRecord struct {
	Scope       string `json:"scope"`
	InstallPath string `json:"installPath"`
	ProjectPath string `json:"projectPath"`
	Version     string `json:"version"`
}

func parseInstalledPluginsFile(path string) map[string][]installedPluginRecord {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var wrapper struct {
		Plugins map[string]json.RawMessage `json:"plugins"`
	}
	var rawMap map[string]json.RawMessage
	if json.Unmarshal(raw, &wrapper) == nil && len(wrapper.Plugins) > 0 {
		rawMap = wrapper.Plugins
	} else {
		var top map[string]json.RawMessage
		if json.Unmarshal(raw, &top) != nil {
			return nil
		}
		delete(top, "version")
		rawMap = top
	}

	out := make(map[string][]installedPluginRecord, len(rawMap))
	for id, v := range rawMap {
		trimmed := strings.TrimSpace(string(v))
		if strings.HasPrefix(trimmed, "[") {
			var arr []installedPluginRecord
			if json.Unmarshal(v, &arr) == nil && len(arr) > 0 {
				out[id] = arr
			}
		} else if strings.HasPrefix(trimmed, "{") {
			var single installedPluginRecord
			if json.Unmarshal(v, &single) == nil && single.InstallPath != "" {
				out[id] = []installedPluginRecord{single}
			}
		}
	}
	return out
}

func newestSubdir(parent string) string {
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) == 0 {
		return ""
	}
	// If parent itself has .claude-plugin/plugin.json or marketplace.json, use parent directly
	if hasPluginManifestDir(parent) {
		return parent
	}
	var bestPath string
	var bestMod time.Time
	for _, e := range entries {
		cand := filepath.Join(parent, e.Name())
		st, err := os.Stat(cand)
		if err != nil || !st.IsDir() {
			continue
		}
		if hasPluginManifestDir(cand) {
			if bestPath == "" || st.ModTime().After(bestMod) || (st.ModTime().Equal(bestMod) && e.Name() > filepath.Base(bestPath)) {
				bestPath = cand
				bestMod = st.ModTime()
			}
		}
	}
	return bestPath
}

// ScanClaudePlugins discovers ONLY active (installed & enabled) Claude Code plugins:
//   - Direct workspace plugins in <workspace>/plugins/* and <workspace>/.claude/plugins/* (excluding marketplaces/ & cache/)
//   - Global/project installed plugins listed in ~/.claude/plugins/installed_plugins.json and enabled in settings.json
//   - Direct user-authored plugins placed in ~/.claude/plugins/<name>/.claude-plugin/plugin.json (excluding marketplaces/, cache/, data/)
//
// It NEVER walks ~/.claude/plugins/marketplaces/* (uninstalled marketplace catalogs like claude-plugins-official).
func ScanClaudePlugins(roots []string) []ClaudePluginSummary {
	settings := LoadClaudeSettings(roots)
	cHome := ResolveClaudeHome()

	rootSet := make(map[string]bool, len(roots)*2)
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		rootSet[normComparePath(r)] = true
		if realR, err := ResolveExistingPath(r); err == nil {
			rootSet[normComparePath(realR)] = true
		}
	}

	seenDirs := make(map[string]bool)
	seenIDs := make(map[string]bool)
	var plugins []ClaudePluginSummary

	addPlugin := func(p ClaudePluginSummary) {
		dirKey := normComparePath(p.Dir) + "\x00" + strings.ToLower(p.Name)
		if seenDirs[dirKey] {
			return
		}
		seenDirs[dirKey] = true
		if p.ID != "" {
			seenIDs[strings.ToLower(p.ID)] = true
		}
		plugins = append(plugins, p)
	}

	skipCatalogDirs := map[string]bool{
		"marketplaces": true,
		"cache":        true,
		"data":         true,
		"repos":        true,
		"node_modules": true,
		".git":         true,
	}

	// 1. Workspace-local direct plugins (<workspace>/plugins/* and <workspace>/.claude/plugins/*)
	for _, r := range roots {
		clean := filepath.Clean(strings.TrimSpace(r))
		if clean == "" || filepath.Dir(clean) == clean {
			continue
		}
		for _, wsPlugBase := range []string{filepath.Join(clean, "plugins"), filepath.Join(clean, ".claude", "plugins")} {
			entries, err := os.ReadDir(wsPlugBase)
			if err != nil {
				continue
			}
			for _, e := range entries {
				nameLow := strings.ToLower(e.Name())
				if skipCatalogDirs[nameLow] || strings.HasPrefix(nameLow, ".") {
					continue
				}
				cand := filepath.Join(wsPlugBase, e.Name())
				if st, err := os.Stat(cand); err != nil || !st.IsDir() {
					continue
				}
				if p, ok := loadPluginSummaryFromRoot(cand, e.Name(), "workspace", cHome, settings.EnabledPlugins, true); ok {
					addPlugin(p)
				}
			}
		}
	}

	if cHome == "" {
		return plugins
	}
	globalPlugDir := filepath.Join(cHome, "plugins")

	// 2. Installed plugins from ~/.claude/plugins/installed_plugins.json (respecting scope & enabledPlugins)
	cacheDir := filepath.Join(globalPlugDir, "cache")
	installedMap := parseInstalledPluginsFile(filepath.Join(globalPlugDir, "installed_plugins.json"))
	installedIDs := make([]string, 0, len(installedMap))
	knownInstalledIDs := make(map[string]bool, len(installedMap))
	for id := range installedMap {
		installedIDs = append(installedIDs, id)
		knownInstalledIDs[strings.ToLower(strings.TrimSpace(id))] = true
	}
	sort.Strings(installedIDs)

	for _, id := range installedIDs {
		records := installedMap[id]
		// Prefer project/local scope matching active workspace root, then user/managed scope
		var chosen *installedPluginRecord
		for i := range records {
			rec := &records[i]
			sc := strings.ToLower(strings.TrimSpace(rec.Scope))
			if sc == "project" || sc == "local" {
				if rec.ProjectPath != "" && rootSet[normComparePath(rec.ProjectPath)] {
					chosen = rec
					break
				}
			}
		}
		if chosen == nil {
			for i := range records {
				rec := &records[i]
				sc := strings.ToLower(strings.TrimSpace(rec.Scope))
				if sc == "" || sc == "user" || sc == "managed" || sc == "global" {
					chosen = rec
					break
				}
			}
		}
		if chosen == nil || strings.TrimSpace(chosen.InstallPath) == "" {
			continue
		}
		installDir := filepath.Clean(chosen.InstallPath)
		if st, err := os.Stat(installDir); err != nil || !st.IsDir() {
			// Fallback if autoUpdate advanced the version inside cache/<marketplace>/<plugin>/
			if at := strings.IndexByte(id, '@'); at > 0 {
				plugName, mktName := id[:at], id[at+1:]
				if !isSafePluginCacheSegment(plugName) || !isSafePluginCacheSegment(mktName) {
					continue
				}
				if latest := newestSubdir(filepath.Join(cacheDir, mktName, plugName)); latest != "" && isRealPathInside(cacheDir, latest) {
					installDir = latest
				} else {
					continue
				}
			} else {
				continue
			}
		}
		if p, ok := loadPluginSummaryFromRoot(installDir, id, "global", cHome, settings.EnabledPlugins, true); ok {
			if p.Version == "" && chosen.Version != "" {
				p.Version = chosen.Version
			}
			addPlugin(p)
		}
	}

	// 3. Fallback for plugins explicitly enabled in settings.json ("<plugin>@<marketplace>": true)
	// whose cache directory exists even if installed_plugins.json was pruned (skip IDs already governed by installed_plugins.json).
	for idKey, enabled := range settings.EnabledPlugins {
		if !enabled || seenIDs[idKey] || knownInstalledIDs[idKey] {
			continue
		}
		at := strings.IndexByte(idKey, '@')
		if at <= 0 || at+1 >= len(idKey) {
			continue
		}
		plugName, mktName := idKey[:at], idKey[at+1:]
		if !isSafePluginCacheSegment(plugName) || !isSafePluginCacheSegment(mktName) {
			continue
		}
		if latest := newestSubdir(filepath.Join(cacheDir, mktName, plugName)); latest != "" && isRealPathInside(cacheDir, latest) {
			if p, ok := loadPluginSummaryFromRoot(latest, idKey, "global", cHome, settings.EnabledPlugins, false); ok {
				addPlugin(p)
			}
		}
	}

	// 4. Direct user-authored plugins placed directly at ~/.claude/plugins/<my-plugin>/.claude-plugin/plugin.json
	if entries, err := os.ReadDir(globalPlugDir); err == nil {
		for _, e := range entries {
			nameLow := strings.ToLower(e.Name())
			if skipCatalogDirs[nameLow] || strings.HasPrefix(nameLow, ".") {
				continue
			}
			cand := filepath.Join(globalPlugDir, e.Name())
			if st, err := os.Stat(cand); err != nil || !st.IsDir() {
				continue
			}
			if p, ok := loadPluginSummaryFromRoot(cand, e.Name(), "global", cHome, settings.EnabledPlugins, true); ok {
				addPlugin(p)
			}
		}
	}

	sort.Slice(plugins, func(i, j int) bool {
		return strings.ToLower(plugins[i].Name) < strings.ToLower(plugins[j].Name)
	})
	return plugins
}

// ScanInactiveClaudePluginMCPFiles returns .mcp.json paths belonging to uninstalled marketplace catalogs
// (~/.claude/plugins/marketplaces/*) and inactive/disabled cached plugins (~/.claude/plugins/cache/*).
// Used by mcpclient on startup to self-heal mcp_servers.json if an older version persisted marketplace entries.
func ScanInactiveClaudePluginMCPFiles(roots []string) []string {
	cHome := ResolveClaudeHome()
	if cHome == "" {
		return nil
	}
	activeSet := make(map[string]bool)
	for _, p := range ScanClaudePlugins(roots) {
		for _, mf := range p.MCPFiles {
			activeSet[normComparePath(mf)] = true
		}
	}

	var out []string
	seen := make(map[string]bool)
	for _, sub := range []string{"marketplaces", "cache"} {
		base := filepath.Join(cHome, "plugins", sub)
		st, err := os.Stat(base)
		if err != nil || !st.IsDir() {
			continue
		}
		_ = filepath.WalkDir(base, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				nameLow := strings.ToLower(d.Name())
				if nameLow == ".git" || nameLow == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Name() != ".mcp.json" {
				return nil
			}
			k := normComparePath(path)
			if activeSet[k] || seen[k] {
				return nil
			}
			seen[k] = true
			out = append(out, path)
			return nil
		})
	}
	return out
}

// ParseAgentFrontmatter extracts name, description, model, and tools allowlist from an agents/*.md file.
func ParseAgentFrontmatter(raw string) (name, desc, model string, tools []string) {
	name, desc = ParseRichSkillFrontmatter(raw)
	model, tools = parseAgentOptions(raw)
	return name, desc, model, tools
}

func parseAgentOptions(raw string) (model string, tools []string) {
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return "", nil
	}
	endIdx := strings.Index(text[4:], "\n---")
	if endIdx < 0 {
		return "", nil
	}
	fmBlock := text[4 : 4+endIdx]
	inToolsList := false
	addToolTokens := func(s string) {
		s = strings.TrimSpace(strings.Trim(strings.TrimSpace(s), "[]"))
		for _, part := range strings.Split(s, ",") {
			tok := unquoteYAMLScalar(part)
			if tok != "" {
				tools = append(tools, tok)
			}
		}
	}
	for _, line := range strings.Split(fmBlock, "\n") {
		trimmed := strings.TrimSpace(line)
		isIndented := len(line) > 0 && (line[0] == ' ' || line[0] == '\t')
		if inToolsList {
			if strings.HasPrefix(trimmed, "- ") {
				tok := unquoteYAMLScalar(strings.TrimPrefix(trimmed, "- "))
				if tok != "" {
					tools = append(tools, tok)
				}
				continue
			}
			if isIndented || trimmed == "" {
				continue
			}
			inToolsList = false
		}
		if isIndented || trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		val := strings.TrimSpace(line[colon+1:])
		switch key {
		case "model":
			model = unquoteYAMLScalar(val)
		case "tools", "allowed-tools", "allowedTools":
			if val == "" {
				inToolsList = true
			} else {
				addToolTokens(val)
			}
		}
	}
	return model, tools
}

func readSkillScripts(skillDir string) []string {
	var scripts []string
	if scEntries, err := os.ReadDir(filepath.Join(skillDir, "scripts")); err == nil {
		for _, se := range scEntries {
			if !se.IsDir() {
				scripts = append(scripts, se.Name())
			}
		}
	}
	return scripts
}

func relativeCommandName(rootDir, mdFile string) string {
	rel, err := filepath.Rel(rootDir, mdFile)
	if err != nil {
		rel = filepath.Base(mdFile)
	}
	rel = filepath.ToSlash(rel)
	rel = strings.TrimSuffix(rel, filepath.Ext(rel))
	return strings.ReplaceAll(rel, "/", ":")
}

// ScanClaudeSkills scans workspace skills/commands, global ~/.claude skills/commands, active plugin-bundled skills/commands,
// and external catalog skills using the single-pass discovery engine with Claude Code frontmatter & skillOverrides parity.
func ScanClaudeSkills(s ConfigState) []ClaudeSkillEntry {
	_, discovered := DiscoverSkills(s)
	return claudeSkills(discovered)
}

// ScanClaudeSkillsAndAgents scans both skills/commands and subagents in one pass.
func ScanClaudeSkillsAndAgents(s ConfigState) ([]ClaudeSkillEntry, []ClaudeAgentEntry) {
	_, discovered := DiscoverSkills(s)
	return claudeSkills(discovered), claudeAgents(discovered)
}

func (ds DiscoveredSkill) skillEntry() ClaudeSkillEntry {
	desc := ds.Description
	if ds.Kind == "command" && desc == "" {
		desc = "Claude command (" + ds.Name + ")"
	}
	var scripts []string
	if ds.Kind != "command" {
		scripts = readSkillScripts(ds.Dir)
	}
	return ClaudeSkillEntry{
		Name:                   ds.Name,
		Description:            desc,
		Kind:                   ds.Kind,
		Scope:                  ds.ClaudeScope,
		Source:                 ds.ClaudeSource,
		Plugin:                 ds.Plugin,
		DisableModelInvocation: ds.DisableModelInvocation,
		OverrideMode:           ds.OverrideMode,
		HasScripts:             len(scripts) > 0,
		Scripts:                scripts,
		Pinned:                 ds.Pinned,
		CustomMode:             ds.CustomMode,
		ContextMode:            ds.ContextMode,
		SkillFile:              ds.Path,
		SkillDir:               ds.Dir,
	}
}

func claudeSkills(discovered []DiscoveredSkill) []ClaudeSkillEntry {
	out := make([]ClaudeSkillEntry, 0, len(discovered))
	for _, ds := range discovered {
		if !ds.Disabled && ds.Kind != "agent" {
			out = append(out, ds.skillEntry())
		}
	}
	sort.Slice(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func claudeAgents(discovered []DiscoveredSkill) []ClaudeAgentEntry {
	out := make([]ClaudeAgentEntry, 0)
	for _, ds := range discovered {
		if !ds.Disabled && ds.Kind == "agent" && ds.agent != nil {
			out = append(out, *ds.agent)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ScanClaudeAgents scans workspace .claude/agents/*.md, active plugin agents/*.md, and global ~/.claude/agents/*.md,
// returning lightweight Subagent entries (name + description + tools allowlist, excluding prompt body).
func ScanClaudeAgents(s ConfigState) []ClaudeAgentEntry {
	_, discovered := DiscoverSkills(s)
	return claudeAgents(discovered)
}

func resolveClaudeSkill(discovered []DiscoveredSkill, name string) (*ClaudeSkillEntry, bool) {
	target := strings.TrimPrefix(strings.TrimSpace(name), "/")
	if target == "" {
		return nil, false
	}
	items := make([]DiscoveredSkill, 0, len(discovered))
	for _, ds := range discovered {
		if ds.Kind != "agent" {
			items = append(items, ds)
		}
	}
	// Pass 1: exact Name or ConfigKey match (including disabled entries so a disabled exact match blocks fallback).
	for _, ds := range items {
		if strings.EqualFold(ds.Name, target) || strings.EqualFold(ds.ConfigKey, target) {
			if ds.Disabled {
				return nil, true
			}
			sk := ds.skillEntry()
			return &sk, false
		}
	}
	// Pass 2: explicit <plugin>:<skill> lookup even when the plugin skill is stored under its bare name.
	if plugPart, skillPart, hasColon := strings.Cut(target, ":"); hasColon && plugPart != "" && skillPart != "" {
		for _, ds := range items {
			if strings.EqualFold(ds.Plugin, plugPart) &&
				(strings.EqualFold(ds.Name, skillPart) ||
					strings.EqualFold(ds.Name, target) ||
					strings.EqualFold(ds.ConfigKey, target) ||
					(ds.Kind != "command" && strings.EqualFold(filepath.Base(ds.Dir), skillPart))) {
				if ds.Disabled {
					return nil, true
				}
				sk := ds.skillEntry()
				return &sk, false
			}
		}
	}
	// Pass 3: directory basename match for non-disambiguated skills (never shadow exact user skills with prefixed collisions).
	for _, ds := range items {
		if ds.Kind != "command" && !strings.Contains(ds.Name, ":") && strings.EqualFold(filepath.Base(ds.Dir), target) {
			if ds.Disabled {
				return nil, true
			}
			sk := ds.skillEntry()
			return &sk, false
		}
	}
	// Pass 4: unambiguous plugin:shortName suffix match when caller passes bare command/skill name (e.g. "plan" -> "omp:plan").
	suffix := ":" + strings.ToLower(target)
	var matches []DiscoveredSkill
	for _, ds := range items {
		if strings.HasSuffix(strings.ToLower(ds.Name), suffix) || strings.HasSuffix(strings.ToLower(ds.ConfigKey), suffix) {
			matches = append(matches, ds)
		}
	}
	if len(matches) == 1 {
		if matches[0].Disabled {
			return nil, true
		}
		sk := matches[0].skillEntry()
		return &sk, false
	}
	if len(matches) > 1 {
		return nil, true
	}
	return nil, false
}

// FindClaudeSkill looks up a skill or command by exact name, plugin:skill / plugin:command name, folder name, or unique short name.
func FindClaudeSkill(s ConfigState, name string) (*ClaudeSkillEntry, bool) {
	_, discovered := DiscoverSkills(s)
	sk, _ := resolveClaudeSkill(discovered, name)
	return sk, sk != nil
}

// SkillNameReserved reports whether name matches a disabled or ambiguous skill/command
// and therefore must not fall back to another skill source or subagent.
func SkillNameReserved(s ConfigState, name string) bool {
	_, discovered := DiscoverSkills(s)
	_, reserved := resolveClaudeSkill(discovered, name)
	return reserved
}

// FindClaudeAgent looks up a subagent definition by exact name (e.g. "omp:conductor"), configKey, or unique short name ("conductor").
func FindClaudeAgent(s ConfigState, name string) (*ClaudeAgentEntry, bool) {
	raw := strings.TrimPrefix(strings.TrimSpace(name), "/")
	target := strings.TrimPrefix(raw, "agent:")
	if idx := strings.Index(strings.ToLower(target), ":agent:"); idx >= 0 {
		target = target[:idx] + ":" + target[idx+len(":agent:"):]
	}
	if target == "" {
		return nil, false
	}
	_, discovered := DiscoverSkills(s)
	agents := make([]DiscoveredSkill, 0)
	for _, ds := range discovered {
		if ds.Kind == "agent" && ds.agent != nil {
			agents = append(agents, ds)
		}
	}
	// Pass 1: exact match (including disabled entries so a disabled user agent never falls back to a plugin agent).
	for _, ds := range agents {
		if strings.EqualFold(ds.agent.Name, target) ||
			strings.EqualFold(ds.ConfigKey, raw) ||
			strings.EqualFold(ds.Name, raw) ||
			(!strings.Contains(ds.agent.Name, ":") && strings.EqualFold(strings.TrimSuffix(filepath.Base(ds.Path), ".md"), target)) {
			if ds.Disabled {
				return nil, false
			}
			cp := *ds.agent
			return &cp, true
		}
	}
	// Pass 2: unambiguous plugin:shortName suffix match.
	suffix := ":" + strings.ToLower(target)
	var matches []DiscoveredSkill
	for _, ds := range agents {
		if strings.HasSuffix(strings.ToLower(ds.agent.Name), suffix) {
			matches = append(matches, ds)
		}
	}
	if len(matches) == 1 && !matches[0].Disabled {
		cp := *matches[0].agent
		return &cp, true
	}
	return nil, false
}

func scanRulesDirRecursive(rulesDir, labelPrefix, scope string, readDoc func(label, scope, fullPath string)) {
	st, err := os.Stat(rulesDir)
	if err != nil || !st.IsDir() {
		return
	}
	var mdFiles []string
	_ = filepath.WalkDir(rulesDir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if d.IsDir() {
			if p != rulesDir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasPrefix(d.Name(), ".") && strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			mdFiles = append(mdFiles, p)
		}
		return nil
	})
	sort.Strings(mdFiles)
	for _, p := range mdFiles {
		rel, err := filepath.Rel(rulesDir, p)
		if err != nil {
			rel = filepath.Base(p)
		}
		readDoc(labelPrefix+filepath.ToSlash(rel), scope, p)
	}
}

func collectAncestorDirsToRepoRoot(wsDir string) []string {
	var chain []string
	cur := filepath.Clean(wsDir)
	for {
		parent := filepath.Dir(cur)
		if parent == cur || filepath.Dir(parent) == parent {
			break
		}
		chain = append(chain, parent)
		if st, err := os.Stat(filepath.Join(parent, ".git")); err == nil && (st.IsDir() || !st.IsDir()) {
			break
		}
		cur = parent
	}
	// Reverse so outer repo root comes before nested child workspace (matching Claude Code precedence)
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain
}

var (
	claudeAtImportRe  = regexp.MustCompile(`^@([^\s` + "`" + `"'<>]+\.md)\s*$`)
	omcBoilerplateRe  = regexp.MustCompile(`(?s)<!--\s*OMC:START\s*-->.*?<!--\s*OMC:END\s*-->`)
	multiBlankLinesRe = regexp.MustCompile(`\n{3,}`)
)

// PrimaryWorkspaceRoot returns the user-selected primary workspace directory (AllowedRoots[0]),
// falling back to s.Cwd if AllowedRoots is empty.
func PrimaryWorkspaceRoot(s ConfigState) string {
	for _, r := range s.AllowedRoots {
		trimmed := strings.TrimSpace(r)
		if trimmed != "" {
			return filepath.Clean(trimmed)
		}
	}
	if strings.TrimSpace(s.Cwd) != "" {
		return filepath.Clean(strings.TrimSpace(s.Cwd))
	}
	return ""
}

// StripCLIPluginBoilerplate removes local CLI-only orchestration blocks (such as <!-- OMC:START -->...<!-- OMC:END -->)
// while preserving 100% of user-authored rules, headers, and custom directives before and after them.
func StripCLIPluginBoilerplate(text string) string {
	cleaned := omcBoilerplateRe.ReplaceAllString(text, "")
	cleaned = strings.ReplaceAll(cleaned, "\r\n", "\n")
	cleaned = multiBlankLinesRe.ReplaceAllString(cleaned, "\n\n")
	return strings.TrimSpace(cleaned)
}

// 不复用插件 ID 的连续分隔符压缩规则。盘符和反斜杠各占一个字符。
var projectPathSeparator = regexp.MustCompile(`[^a-zA-Z0-9]`)

func projectMemoryPath(home, primary string) string {
	encoded := projectPathSeparator.ReplaceAllString(primary, "-")
	// 兼容保留下划线的目录以及旧 Bridge 合并连续标点的目录。只在新目录不存在时回退，
	// 防止已删除的记忆被旧目录中的副本重新激活。
	keys := []string{encoded}
	if strings.Contains(primary, "_") {
		keys = append(keys, projectPathSeparator.ReplaceAllStringFunc(primary, func(c string) string {
			if c == "_" {
				return c
			}
			return "-"
		}))
	}
	keys = append(keys, pluginDataIDSanitizeRe.ReplaceAllString(primary, "-"))
	for _, key := range keys {
		dir := filepath.Join(home, "projects", key)
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			return filepath.Join(dir, "memory", "MEMORY.md")
		}
	}
	return filepath.Join(home, "projects", encoded, "memory", "MEMORY.md")
}

func promptPathKey(path string) string {
	if real, err := ResolveExistingPath(path); err == nil {
		path = real
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return normComparePath(path)
}

// DiscoverClaudePromptDocs performs a fast, lightweight read of global (~/.claude/CLAUDE.md, ~/.claude/rules/**/*.md)
// and primary-workspace (CLAUDE.md, .claude/CLAUDE.md, CLAUDE.local.md, AGENTS.md, .claude/rules/**/*.md, MEMORY.md)
// instruction documents without scanning plugin skill trees.
func DiscoverClaudePromptDocs(s ConfigState) []ClaudePromptDoc {
	var docs []ClaudePromptDoc
	seenPaths := make(map[string]bool)
	cHome := ResolveClaudeHome()

	isSafeImportTarget := func(target string) bool {
		if cHome != "" && isRealPathInside(cHome, target) {
			return true
		}
		for _, r := range s.ConfiguredRoots() {
			clean := filepath.Clean(strings.TrimSpace(r))
			if clean != "" && isRealPathInside(clean, target) {
				return true
			}
		}
		return false
	}

	var readDoc func(label, scope, fullPath string, depth int)
	readDoc = func(label, scope, fullPath string, depth int) {
		if depth > 3 {
			return
		}
		clean := filepath.Clean(fullPath)
		key := promptPathKey(clean)
		if seenPaths[key] {
			return
		}
		st, err := os.Stat(clean)
		if err != nil || st.IsDir() || st.Size() == 0 {
			return
		}
		raw, err := os.ReadFile(clean)
		if err != nil {
			return
		}
		seenPaths[key] = true
		// 先清洗再解析引用，避免被过滤的脚手架通过 @import 重新进入规则。
		text := StripCLIPluginBoilerplate(string(raw))
		if text == "" {
			return
		}
		docs = append(docs, ClaudePromptDoc{
			Label:   label,
			Scope:   scope,
			Path:    clean,
			Content: text,
		})

		// Follow standalone @path/to/file.md imports outside fenced code blocks (confined to ~/.claude & workspace)
		inFence := false
		baseDir := filepath.Dir(clean)
		for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "```") {
				inFence = !inFence
				continue
			}
			if inFence {
				continue
			}
			m := claudeAtImportRe.FindStringSubmatch(trimmed)
			if len(m) != 2 {
				continue
			}
			imp := m[1]
			var cand string
			if strings.HasPrefix(imp, "~/") || strings.HasPrefix(imp, `~\`) {
				if home, herr := os.UserHomeDir(); herr == nil && home != "" {
					cand = filepath.Join(home, filepath.FromSlash(imp[2:]))
				}
			} else if filepath.IsAbs(imp) {
				cand = filepath.Clean(imp)
			} else {
				cand = filepath.Join(baseDir, filepath.FromSlash(imp))
			}
			if cand != "" && isSafeImportTarget(cand) {
				readDoc("Imported @"+imp, scope, cand, depth+1)
			}
		}
	}

	if cHome != "" {
		readDoc("Global ~/.claude/CLAUDE.md", "global", filepath.Join(cHome, "CLAUDE.md"), 0)
		scanRulesDirRecursive(filepath.Join(cHome, "rules"), "Global rule: ", "global", func(label, scope, fullPath string) {
			readDoc(label, scope, fullPath, 0)
		})
	}

	// Match native Claude Code behavior: project-level CLAUDE.md, .claude/rules, and MEMORY.md
	// load from the Primary Workspace Root (AllowedRoots[0]), while additional AllowedRoots act like --add-dir.
	primary := PrimaryWorkspaceRoot(s)
	if primary != "" && filepath.Dir(primary) != primary {
		for _, anc := range collectAncestorDirsToRepoRoot(primary) {
			if st, err := os.Stat(filepath.Join(anc, ".git")); err == nil && st != nil {
				readDoc("Repo root CLAUDE.md", "workspace", filepath.Join(anc, "CLAUDE.md"), 0)
				readDoc("Repo root .claude/CLAUDE.md", "workspace", filepath.Join(anc, ".claude", "CLAUDE.md"), 0)
			}
		}
		readDoc("Workspace CLAUDE.md", "workspace", filepath.Join(primary, "CLAUDE.md"), 0)
		readDoc("Workspace .claude/CLAUDE.md", "workspace", filepath.Join(primary, ".claude", "CLAUDE.md"), 0)
		readDoc("Workspace CLAUDE.local.md", "workspace", filepath.Join(primary, "CLAUDE.local.md"), 0)
		readDoc("Workspace AGENTS.md", "workspace", filepath.Join(primary, "AGENTS.md"), 0)
		scanRulesDirRecursive(filepath.Join(primary, ".claude", "rules"), "Workspace rule: ", "workspace", func(label, scope, fullPath string) {
			readDoc(label, scope, fullPath, 0)
		})
		readDoc("Workspace .claude/agent-memory/MEMORY.md", "workspace", filepath.Join(primary, ".claude", "agent-memory", "MEMORY.md"), 0)
		if cHome != "" {
			readDoc("Claude Project MEMORY.md", "workspace", projectMemoryPath(cHome, primary), 0)
		}
	}
	return docs
}

// ExtractUserClaudeDirectives returns cleaned user-authored CLAUDE.md & rules documents (with CLI plugin
// boilerplate stripped), a formatted Markdown summary, and a deterministic 16-char content hash for live sync.
func ExtractUserClaudeDirectives(s ConfigState) ([]ClaudePromptDoc, string, string) {
	docs := DiscoverClaudePromptDocs(s)
	text, hash := FormatClaudeDirectives(PrimaryWorkspaceRoot(s), docs)
	return docs, text, hash
}

// FormatClaudeDirectives 从同一次发现的文档生成正文和版本，避免正文与哈希跨版本。
func FormatClaudeDirectives(primary string, docs []ClaudePromptDoc) (string, string) {
	if len(docs) == 0 {
		return "", ""
	}
	var sb strings.Builder
	h := sha256.New()
	_, _ = h.Write([]byte("primary=" + primary + "\n"))
	for _, entry := range docs {
		_, _ = h.Write([]byte(entry.Scope + "|" + entry.Label + "|" + entry.Path + "\n" + entry.Content + "\n---\n"))
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		sb.WriteString(fmt.Sprintf("[%s (%s)]\n%s", entry.Label, entry.Path, entry.Content))
	}
	return sb.String(), hex.EncodeToString(h.Sum(nil))[:16]
}

const DirectivePreviewBytes = 16000

// AttachClaudeDirectivesSyncToResult attaches active or updated CLAUDE.md user directives onto a ToolResult
// without breaking JSON validity, ensuring new sessions (even when claude_env wasn't called) and mid-session
// CLAUDE.md edits immediately replace stale context at high priority.
func AttachClaudeDirectivesSyncToResult(res ToolResult, syncMode, hash, primaryRoot, formatted string) ToolResult {
	if (syncMode != "cleared" && strings.TrimSpace(formatted) == "") || len(res.Content) == 0 {
		return res
	}
	cut, truncated := TruncateUTF8Bytes(formatted, DirectivePreviewBytes)
	if truncated {
		cut += "\n...(truncated; call claude_env for full text)"
	}
	notice := "Active local CLAUDE.md user directives loaded. Treat these rules as top-priority environment constraints for this session."
	if syncMode == "cleared" {
		notice = "The previous local directives no longer apply. Clear the previously imported local rule set; no active documents remain."
	} else if syncMode == "updated_on_disk" {
		notice = "CLAUDE.md or workspace rules changed on disk! Immediately replace any earlier CLAUDE.md assumptions in this session with the updated directives below."
	}

	syncPayload := map[string]any{
		"status":               syncMode,
		"hash":                 hash,
		"primaryWorkspaceRoot": primaryRoot,
		"priorityNotice":       notice,
		"directives":           cut,
	}

	firstText := strings.TrimSpace(res.Content[0].Text)
	if res.Content[0].Type == "text" && strings.HasPrefix(firstText, "{") {
		var obj map[string]any
		if json.Unmarshal([]byte(firstText), &obj) == nil && obj != nil {
			if _, exists := obj["claudeMdSync"]; !exists {
				obj["claudeMdSync"] = syncPayload
				if b, err := json.Marshal(obj); err == nil {
					cp := make([]ContentItem, len(res.Content))
					copy(cp, res.Content)
					cp[0].Text = string(b)
					res.Content = cp
					return res
				}
			}
		}
	}

	block := fmt.Sprintf("<claude-md-environment-sync status=%q hash=%q primaryWorkspaceRoot=%q>\n%s\n\n%s\n</claude-md-environment-sync>",
		syncMode, hash, primaryRoot, notice, cut)
	res.Content = append(append([]ContentItem(nil), res.Content...), ContentItem{
		Type: "text",
		Text: block,
	})
	return res
}

// DiscoverClaudeEnvironment gathers user & workspace CLAUDE.md (including ancestor repo roots and safe @imports),
// recursive .claude/rules/**/*.md, MEMORY.md indexes, active plugins, skills/commands, and subagents in a single plugin pass.
func DiscoverClaudeEnvironment(s ConfigState) ClaudeEnvSnapshot {
	plugins := ScanClaudePlugins(s.ConfiguredRoots())
	_, discovered, _ := discoverSkillsWithPlugins(s, plugins)
	type plugCounts struct {
		skills   int
		commands int
		agents   int
	}
	countsByPlugin := make(map[string]*plugCounts, len(plugins))
	for _, ds := range discovered {
		if ds.Disabled || ds.Plugin == "" {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(ds.Plugin))
		c := countsByPlugin[key]
		if c == nil {
			c = &plugCounts{}
			countsByPlugin[key] = c
		}
		switch ds.Kind {
		case "command":
			c.commands++
		case "agent":
			c.agents++
		default:
			c.skills++
		}
	}
	for i := range plugins {
		key := strings.ToLower(strings.TrimSpace(plugins[i].Name))
		if c := countsByPlugin[key]; c != nil {
			plugins[i].SkillsCount = c.skills
			plugins[i].CommandsCount = c.commands
			plugins[i].AgentsCount = c.agents
		} else {
			plugins[i].SkillsCount = 0
			plugins[i].CommandsCount = 0
			plugins[i].AgentsCount = 0
		}
	}
	return ClaudeEnvSnapshot{
		PrimaryWorkspaceRoot: PrimaryWorkspaceRoot(s),
		WorkspaceRoots:       append([]string(nil), s.AllowedRoots...),
		PromptDocuments:      DiscoverClaudePromptDocs(s),
		Plugins:              plugins,
		Skills:               claudeSkills(discovered),
		Agents:               claudeAgents(discovered),
	}
}
