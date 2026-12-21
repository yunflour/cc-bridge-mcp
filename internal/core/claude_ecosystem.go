// Copyright 2026 Tong Li (ssesweb) & cc-bridge-mcp contributors
// Licensed under the Apache License, Version 2.0.
// Modified for cc-bridge-mcp: zero-maintenance Claude Code environment, rules, plugins, skills, settings env, and MCP OAuth discovery.

package core

import (
	"encoding/json"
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
	Content string `json:"content"`
}

// ClaudePluginSummary describes an active (installed & enabled) Claude Code plugin (.claude-plugin/plugin.json).
type ClaudePluginSummary struct {
	ID          string   `json:"id,omitempty"`
	Name        string   `json:"name"`
	Version     string   `json:"version,omitempty"`
	Description string   `json:"description,omitempty"`
	Scope       string   `json:"scope"`
	SkillsCount int      `json:"skillsCount"`
	HasMCP      bool     `json:"hasMcp"`
	MCPFiles    []string `json:"-"`
	Dir         string   `json:"-"`
	DataDir     string   `json:"-"`
}

// ClaudeSkillEntry describes a discovered Claude Code skill or custom command with optional scripts.
type ClaudeSkillEntry struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Scope       string   `json:"scope"`
	Source      string   `json:"source"`
	HasScripts  bool     `json:"hasScripts"`
	Scripts     []string `json:"scripts,omitempty"`
	SkillFile   string   `json:"-"`
	SkillDir    string   `json:"-"`
}

// ClaudeEnvSnapshot summarizes all live Claude Code assets visible from the current workspace.
type ClaudeEnvSnapshot struct {
	WorkspaceRoots  []string              `json:"workspaceRoots"`
	PromptDocuments []ClaudePromptDoc     `json:"promptDocuments"`
	Plugins         []ClaudePluginSummary `json:"plugins"`
	Skills          []ClaudeSkillEntry    `json:"skills"`
}

// ClaudeMergedSettings holds merged settings from ~/.claude/settings.json, <workspace>/.claude/settings.json,
// and <workspace>/.claude/settings.local.json (strictly read-only).
type ClaudeMergedSettings struct {
	Env                    map[string]string
	EnabledPlugins         map[string]bool
	DisabledMcpjsonServers map[string]bool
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
	}
	return out
}

// LoadClaudeMCPOAuthTokens reads non-empty, unexpired MCP OAuth tokens from ~/.claude/.credentials.json (read-only).
func LoadClaudeMCPOAuthTokens() []ClaudeMCPOAuthToken {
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
		if entry.ExpiresAt > 0 {
			expMs := entry.ExpiresAt
			if expMs < 100_000_000_000 {
				expMs *= 1000
			}
			// Give 30s grace skew; skip clearly expired tokens
			if expMs+30_000 < nowMs {
				continue
			}
		}
		entry.Key = k
		entry.AccessToken = tok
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

// ResolveClaudeMCPOAuthBearer finds a matching Claude Code MCP OAuth Bearer token for serverName / serverURL.
func ResolveClaudeMCPOAuthBearer(serverName, serverURL string) string {
	tokens := LoadClaudeMCPOAuthTokens()
	if len(tokens) == 0 {
		return ""
	}
	wantExact, wantBase := normalizeMCPMatchURL(serverURL)
	wantName := strings.ToLower(strings.TrimSpace(serverName))

	// Pass 1: exact URL match
	if wantExact != "" {
		for _, t := range tokens {
			gotExact, _ := normalizeMCPMatchURL(t.ServerURL)
			if gotExact != "" && gotExact == wantExact {
				return t.AccessToken
			}
		}
	}
	// Pass 2: scheme+host+path match (e.g. https://mcp.exa.ai/mcp vs https://mcp.exa.ai/mcp?login&tools=...)
	if wantBase != "" {
		for _, t := range tokens {
			_, gotBase := normalizeMCPMatchURL(t.ServerURL)
			if gotBase != "" && gotBase == wantBase {
				return t.AccessToken
			}
		}
	}
	// Pass 3: server name match (supporting both bare "exa" and "plugin:exa:exa" style keys)
	if wantName != "" {
		for _, t := range tokens {
			cand := strings.ToLower(strings.TrimSpace(t.ServerName))
			if cand == wantName || strings.HasSuffix(cand, ":"+wantName) {
				return t.AccessToken
			}
		}
	}
	return ""
}

// ParseRichSkillFrontmatter extracts YAML frontmatter name & description, supporting multi-line folded/block scalars.
func ParseRichSkillFrontmatter(raw string) (name, desc string) {
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		for _, line := range strings.Split(text, "\n") {
			l := strings.TrimSpace(line)
			if l != "" && !strings.HasPrefix(l, "#") {
				cut, _ := TruncateUTF8Bytes(l, 180)
				return "", cut
			}
		}
		return "", ""
	}
	endIdx := strings.Index(text[4:], "\n---")
	if endIdx < 0 {
		return "", ""
	}
	fmBlock := text[4 : 4+endIdx]
	var descParts []string
	inMultilineDesc := false
	for _, line := range strings.Split(fmBlock, "\n") {
		if inMultilineDesc {
			if strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "\t") {
				descParts = append(descParts, strings.TrimSpace(line))
				continue
			}
			inMultilineDesc = false
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		val := strings.Trim(strings.TrimSpace(line[colon+1:]), `"'`)
		switch key {
		case "name":
			name = val
		case "description":
			if val == ">" || val == ">-" || val == "|" || val == "|-" || val == "" {
				inMultilineDesc = true
			} else {
				descParts = append(descParts, val)
			}
		}
	}
	desc, _ = TruncateUTF8Bytes(strings.Join(descParts, " "), 240)
	return name, desc
}

func normComparePath(p string) string {
	c := filepath.Clean(strings.TrimSpace(p))
	if runtime.GOOS == "windows" {
		c = strings.ToLower(c)
	}
	return c
}

func loadPluginSummaryFromRoot(pluginRoot, pluginID, scope, cHome string, enabledPlugins map[string]bool, requireExplicitIfDefaultOff bool) (ClaudePluginSummary, bool) {
	manifestPath := filepath.Join(pluginRoot, ".claude-plugin", "plugin.json")
	st, err := os.Stat(manifestPath)
	if err != nil || st.IsDir() {
		return ClaudePluginSummary{}, false
	}

	var manifest struct {
		Name           string `json:"name"`
		Version        string `json:"version"`
		Description    string `json:"description"`
		DefaultEnabled *bool  `json:"defaultEnabled"`
	}
	if raw, err := os.ReadFile(manifestPath); err == nil {
		_ = json.Unmarshal(raw, &manifest)
	}
	if manifest.Name == "" {
		manifest.Name = filepath.Base(pluginRoot)
	}
	if strings.EqualFold(manifest.Name, "example-plugin") {
		return ClaudePluginSummary{}, false
	}

	idLower := strings.ToLower(strings.TrimSpace(pluginID))
	nameLower := strings.ToLower(strings.TrimSpace(manifest.Name))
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
	if requireExplicitIfDefaultOff && manifest.DefaultEnabled != nil && !*manifest.DefaultEnabled && !explicitOn {
		return ClaudePluginSummary{}, false
	}

	skillCnt := 0
	if entries, err := os.ReadDir(filepath.Join(pluginRoot, "skills")); err == nil {
		for _, e := range entries {
			if sst, err := os.Stat(filepath.Join(pluginRoot, "skills", e.Name(), "SKILL.md")); err == nil && !sst.IsDir() {
				skillCnt++
			}
		}
	}

	var mcpFiles []string
	mcpCand := filepath.Join(pluginRoot, ".mcp.json")
	if mst, err := os.Stat(mcpCand); err == nil && !mst.IsDir() {
		mcpFiles = append(mcpFiles, mcpCand)
	}

	effID := pluginID
	if effID == "" {
		effID = manifest.Name
	}
	dataDir := ""
	if cHome != "" {
		safeID := strings.Trim(pluginDataIDSanitizeRe.ReplaceAllString(effID, "-"), "-")
		if safeID != "" {
			dataDir = filepath.Join(cHome, "plugins", "data", safeID)
		}
	}

	return ClaudePluginSummary{
		ID:          effID,
		Name:        manifest.Name,
		Version:     manifest.Version,
		Description: manifest.Description,
		Scope:       scope,
		SkillsCount: skillCnt,
		HasMCP:      len(mcpFiles) > 0,
		MCPFiles:    mcpFiles,
		Dir:         pluginRoot,
		DataDir:     dataDir,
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
	// If parent itself has .claude-plugin/plugin.json, use parent directly
	if st, err := os.Stat(filepath.Join(parent, ".claude-plugin", "plugin.json")); err == nil && !st.IsDir() {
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
		if mst, err := os.Stat(filepath.Join(cand, ".claude-plugin", "plugin.json")); err == nil && !mst.IsDir() {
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
		if realR, err := filepath.EvalSymlinks(r); err == nil {
			rootSet[normComparePath(realR)] = true
		}
	}

	seenDirs := make(map[string]bool)
	seenIDs := make(map[string]bool)
	var plugins []ClaudePluginSummary

	addPlugin := func(p ClaudePluginSummary) {
		dirKey := normComparePath(p.Dir)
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
	installedMap := parseInstalledPluginsFile(filepath.Join(globalPlugDir, "installed_plugins.json"))
	installedIDs := make([]string, 0, len(installedMap))
	for id := range installedMap {
		installedIDs = append(installedIDs, id)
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
				if latest := newestSubdir(filepath.Join(globalPlugDir, "cache", mktName, plugName)); latest != "" {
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
	// whose cache directory exists even if installed_plugins.json was pruned.
	for idKey, enabled := range settings.EnabledPlugins {
		if !enabled || seenIDs[idKey] {
			continue
		}
		at := strings.IndexByte(idKey, '@')
		if at <= 0 || at+1 >= len(idKey) {
			continue
		}
		plugName, mktName := idKey[:at], idKey[at+1:]
		if latest := newestSubdir(filepath.Join(globalPlugDir, "cache", mktName, plugName)); latest != "" {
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

// ScanClaudeSkills scans workspace skills/commands, active plugin-bundled skills, and global ~/.claude skills/commands.
func ScanClaudeSkills(s ConfigState) []ClaudeSkillEntry {
	disabledSet := make(map[string]bool, len(s.DisabledSkills))
	for _, d := range s.DisabledSkills {
		disabledSet[strings.ToLower(strings.TrimSpace(d))] = true
	}

	type scanTarget struct {
		dir    string
		scope  string
		source string
		isCmd  bool
	}
	var targets []scanTarget

	for _, r := range s.AllowedRoots {
		clean := filepath.Clean(strings.TrimSpace(r))
		if clean == "" || filepath.Dir(clean) == clean {
			continue
		}
		targets = append(targets,
			scanTarget{filepath.Join(clean, ".claude", "skills"), "workspace", ".claude/skills", false},
			scanTarget{filepath.Join(clean, ".agents", "skills"), "workspace", ".agents/skills", false},
			scanTarget{filepath.Join(clean, ".claude", "commands"), "workspace", ".claude/commands", true},
		)
	}

	for _, p := range ScanClaudePlugins(s.AllowedRoots) {
		targets = append(targets, scanTarget{
			dir:    filepath.Join(p.Dir, "skills"),
			scope:  "plugin:" + p.Scope,
			source: "plugin/" + p.Name,
			isCmd:  false,
		})
	}

	if cHome := ResolveClaudeHome(); cHome != "" {
		targets = append(targets,
			scanTarget{filepath.Join(cHome, "skills"), "global", "~/.claude/skills", false},
			scanTarget{filepath.Join(cHome, "commands"), "global", "~/.claude/commands", true},
		)
	}

	byName := make(map[string]ClaudeSkillEntry)
	var order []string
	addEntry := func(e ClaudeSkillEntry) {
		key := strings.ToLower(e.Name)
		if disabledSet[key] {
			return
		}
		if _, exists := byName[key]; exists {
			return
		}
		byName[key] = e
		order = append(order, key)
	}

	for _, t := range targets {
		entries, err := os.ReadDir(t.dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if t.isCmd {
				if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
					continue
				}
				mdFile := filepath.Join(t.dir, e.Name())
				raw, err := os.ReadFile(mdFile)
				if err != nil {
					continue
				}
				baseName := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
				fmName, fmDesc := ParseRichSkillFrontmatter(string(raw))
				if fmName == "" {
					fmName = baseName
				}
				if fmDesc == "" {
					fmDesc = "Claude command (" + baseName + ")"
				}
				addEntry(ClaudeSkillEntry{
					Name:        fmName,
					Description: fmDesc,
					Scope:       t.scope,
					Source:      t.source,
					SkillFile:   mdFile,
					SkillDir:    t.dir,
				})
				continue
			}

			sDir := filepath.Join(t.dir, e.Name())
			st, err := os.Stat(sDir)
			if err != nil || !st.IsDir() {
				continue
			}
			mdFile := filepath.Join(sDir, "SKILL.md")
			raw, err := os.ReadFile(mdFile)
			if err != nil {
				continue
			}
			fmName, fmDesc := ParseRichSkillFrontmatter(string(raw))
			if fmName == "" {
				fmName = e.Name()
			}
			var scripts []string
			if scEntries, err := os.ReadDir(filepath.Join(sDir, "scripts")); err == nil {
				for _, se := range scEntries {
					if !se.IsDir() {
						scripts = append(scripts, se.Name())
					}
				}
			}
			addEntry(ClaudeSkillEntry{
				Name:        fmName,
				Description: fmDesc,
				Scope:       t.scope,
				Source:      t.source,
				HasScripts:  len(scripts) > 0,
				Scripts:     scripts,
				SkillFile:   mdFile,
				SkillDir:    sDir,
			})
		}
	}

	// Also merge any active skills from general LocalMCP catalog discovery
	_, genSkills := DiscoverSkills(s)
	for _, gs := range genSkills {
		if gs.Disabled && !s.AutoEnableSkills {
			continue
		}
		if disabledSet[strings.ToLower(gs.Name)] {
			continue
		}
		var scripts []string
		if scEntries, err := os.ReadDir(filepath.Join(gs.Dir, "scripts")); err == nil {
			for _, se := range scEntries {
				if !se.IsDir() {
					scripts = append(scripts, se.Name())
				}
			}
		}
		addEntry(ClaudeSkillEntry{
			Name:        gs.Name,
			Description: gs.Description,
			Scope:       "catalog",
			Source:      gs.Source,
			HasScripts:  len(scripts) > 0,
			Scripts:     scripts,
			SkillFile:   gs.Path,
			SkillDir:    gs.Dir,
		})
	}

	sort.Strings(order)
	out := make([]ClaudeSkillEntry, 0, len(order))
	for _, k := range order {
		out = append(out, byName[k])
	}
	return out
}

// FindClaudeSkill looks up a skill by name or folder name.
func FindClaudeSkill(s ConfigState, name string) (*ClaudeSkillEntry, bool) {
	target := strings.TrimSpace(name)
	if target == "" {
		return nil, false
	}
	for _, sk := range ScanClaudeSkills(s) {
		if strings.EqualFold(sk.Name, target) || strings.EqualFold(filepath.Base(sk.SkillDir), target) {
			cp := sk
			return &cp, true
		}
	}
	return nil, false
}

// DiscoverClaudeEnvironment gathers CLAUDE.md, .claude/rules, MEMORY.md, plugins, and skills.
func DiscoverClaudeEnvironment(s ConfigState) ClaudeEnvSnapshot {
	var docs []ClaudePromptDoc
	seenPaths := make(map[string]bool)

	readDoc := func(label, scope, fullPath string) {
		clean := filepath.Clean(fullPath)
		key := strings.ToLower(clean)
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
		text := strings.TrimSpace(string(raw))
		if text == "" {
			return
		}
		if cut, truncated := TruncateUTF8Bytes(text, 65536); truncated {
			text = cut + "\n...(truncated)"
		}
		docs = append(docs, ClaudePromptDoc{
			Label:   label,
			Scope:   scope,
			Path:    clean,
			Content: text,
		})
	}

	if cHome := ResolveClaudeHome(); cHome != "" {
		readDoc("Global ~/.claude/CLAUDE.md", "global", filepath.Join(cHome, "CLAUDE.md"))
		if entries, err := os.ReadDir(filepath.Join(cHome, "rules")); err == nil {
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
					readDoc("Global rule: "+e.Name(), "global", filepath.Join(cHome, "rules", e.Name()))
				}
			}
		}
	}

	for _, r := range s.AllowedRoots {
		clean := filepath.Clean(strings.TrimSpace(r))
		if clean == "" || filepath.Dir(clean) == clean {
			continue
		}
		readDoc("Workspace CLAUDE.md", "workspace", filepath.Join(clean, "CLAUDE.md"))
		readDoc("Workspace .claude/CLAUDE.md", "workspace", filepath.Join(clean, ".claude", "CLAUDE.md"))
		readDoc("Workspace CLAUDE.local.md", "workspace", filepath.Join(clean, "CLAUDE.local.md"))
		readDoc("Workspace AGENTS.md", "workspace", filepath.Join(clean, "AGENTS.md"))
		if entries, err := os.ReadDir(filepath.Join(clean, ".claude", "rules")); err == nil {
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
					readDoc("Workspace rule: "+e.Name(), "workspace", filepath.Join(clean, ".claude", "rules", e.Name()))
				}
			}
		}
		readDoc("Workspace .claude/agent-memory/MEMORY.md", "workspace", filepath.Join(clean, ".claude", "agent-memory", "MEMORY.md"))
	}

	return ClaudeEnvSnapshot{
		WorkspaceRoots:  append([]string(nil), s.AllowedRoots...),
		PromptDocuments: docs,
		Plugins:         ScanClaudePlugins(s.AllowedRoots),
		Skills:          ScanClaudeSkills(s),
	}
}
