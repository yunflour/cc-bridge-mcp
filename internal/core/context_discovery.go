package core

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DiscoveredSkill describes a local SKILL.md discovered on the host.
type DiscoveredSkill struct {
	Name                   string `json:"name"`
	ConfigKey              string `json:"configKey"`
	Description            string `json:"description"`
	Path                   string `json:"path"`
	Dir                    string `json:"dir"`
	Source                 string `json:"source"`
	Plugin                 string `json:"plugin,omitempty"`
	Kind                   string `json:"kind,omitempty"`
	IsPluginSkill          bool   `json:"isPluginSkill,omitempty"`
	DisableModelInvocation bool   `json:"disableModelInvocation,omitempty"`
	OverrideMode           string `json:"overrideMode,omitempty"`
	CustomMode             string `json:"customMode,omitempty"`
	DefaultContextMode     string `json:"defaultContextMode,omitempty"`
	ContextMode            string `json:"contextMode,omitempty"`
	Disabled               bool   `json:"disabled"`
	Pinned                 bool   `json:"pinned"`
	ClaudeScope            string `json:"-"`
	ClaudeSource           string `json:"-"`
	agent                  *ClaudeAgentEntry
}

// SkillCandidateDir describes a standard skill directory on disk.
type SkillCandidateDir struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Dir   string `json:"dir"`
	Count int    `json:"count"`
}

// DiscoverGuideFile locates the active GUIDE.md / AGENTS.md / CLAUDE.md instructions file.
func DiscoverGuideFile(s ConfigState, loaded ...ClaudePromptDoc) (path string, content string) {
	if s.GuideSourceMode == "off" {
		return "", ""
	}
	candidates := []string{s.GuideSourceFile, s.GuideFilePath}
	if s.GuideSourceMode != "file" {
		if cHome := ResolveClaudeHome(); cHome != "" {
			candidates = append(candidates, filepath.Join(cHome, "CLAUDE.md"))
		}
		if home, _ := os.UserHomeDir(); home != "" {
			candidates = append(candidates, filepath.Join(home, ".codex", "AGENTS.md"), filepath.Join(home, ".agents", "AGENTS.md"))
		}
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		key := promptPathKey(c)
		for _, doc := range loaded {
			if promptPathKey(doc.Path) == key {
				// 已由规则通道提供，不再重复注入，也不继续回退到其他来源。
				return c, ""
			}
		}
		if b, err := os.ReadFile(c); err == nil {
			text := StripCLIPluginBoilerplate(string(b))
			if text != "" {
				if cut, truncated := TruncateUTF8Bytes(text, 8000); truncated {
					text = cut + "\n...(truncated)"
				}
				return c, text
			}
		}
	}
	return "", ""
}

// CompactFirstLineSummary extracts the first non-empty line of desc truncated to maxBytes UTF-8 bytes,
// appending "..." if truncated or if desc had additional non-empty lines.
func CompactFirstLineSummary(desc string, maxBytes int) string {
	text := strings.TrimSpace(strings.ReplaceAll(desc, "\r\n", "\n"))
	if text == "" {
		return ""
	}
	var firstLine string
	hasMoreLines := false
	for _, line := range strings.Split(text, "\n") {
		l := strings.TrimSpace(line)
		if l == "" {
			continue
		}
		if firstLine == "" {
			firstLine = l
		} else {
			hasMoreLines = true
			break
		}
	}
	if firstLine == "" {
		return ""
	}
	cut, truncated := TruncateUTF8Bytes(firstLine, maxBytes)
	if truncated || hasMoreLines {
		return cut + "..."
	}
	return cut
}

// DiscoverSkills scans primary, standard agent ecosystems, CC-Switch, and Magpie skill directories (including symlinks & 2-level nested skills).
func DiscoverSkills(s ConfigState) (primaryDir string, skills []DiscoveredSkill) {
	primaryDir, skills, _ = DiscoverSkillsDetailed(s)
	return primaryDir, skills
}

// DiscoverSkillsDetailed returns discovered skills along with per-source directory stats.
func DiscoverSkillsDetailed(s ConfigState) (primaryDir string, skills []DiscoveredSkill, sources []SkillCandidateDir) {
	return discoverSkillsWithPlugins(s, ScanClaudePlugins(s.ConfiguredRoots()))
}

func discoverSkillsWithPlugins(s ConfigState, plugins []ClaudePluginSummary) (primaryDir string, skills []DiscoveredSkill, sources []SkillCandidateDir) {
	home, _ := os.UserHomeDir()
	claudeSettings := LoadClaudeSettings(s.ConfiguredRoots())
	pluginMode := NormalizePluginSkillsMode(s.PluginSkillsMode)
	skillSet := func(keys []string) map[string]bool {
		set := make(map[string]bool, len(keys))
		for _, key := range keys {
			set[strings.ToLower(strings.TrimSpace(key))] = true
		}
		return set
	}
	enabledSet := skillSet(s.EnabledSkills)
	disabledSet := skillSet(s.DisabledSkills)
	pinnedSet := skillSet(s.PinnedSkills)

	type scanItem struct {
		id              string
		label           string
		dir             string
		pluginRoot      string
		directFiles     []string
		commandsRoot    string
		flatMd          bool
		namespacePrefix string
		pluginName      string
		kind            string
		claudeScope     string
		claudeSource    string
	}
	var scanDirs []scanItem
	seenDirs := make(map[string]struct{})
	addScanItem := func(it scanItem) {
		if it.dir == "" && len(it.directFiles) == 0 {
			return
		}
		if it.dir != "" {
			it.dir = filepath.Clean(it.dir)
		}
		if len(it.directFiles) == 0 {
			key := strings.ToLower(it.dir) + "|" + fmt.Sprint(it.flatMd) + "|" + it.kind
			if _, dup := seenDirs[key]; dup {
				return
			}
			seenDirs[key] = struct{}{}
		}
		scanDirs = append(scanDirs, it)
	}
	addScanDir := func(id, label, dir, claudeScope, claudeSource string) {
		addScanItem(scanItem{id: id, label: label, dir: dir, claudeScope: claudeScope, claudeSource: claudeSource})
	}

	if s.PrimarySkillDir != "" {
		primaryDir = s.PrimarySkillDir
	}
	// 1. Workspace-scoped Claude Code & Agent skills/commands/agents take highest precedence
	for _, r := range s.ConfiguredRoots() {
		clean := filepath.Clean(strings.TrimSpace(r))
		if clean == "" || filepath.Dir(clean) == clean {
			continue
		}
		addScanDir("workspace-claude", "Workspace (.claude/skills)", filepath.Join(clean, ".claude", "skills"), "workspace", ".claude/skills")
		addScanDir("workspace-agents", "Workspace (.agents/skills)", filepath.Join(clean, ".agents", "skills"), "workspace", ".agents/skills")
		addScanItem(scanItem{
			id: "workspace-claude-cmds", label: "Workspace (.claude/commands)",
			dir: filepath.Join(clean, ".claude", "commands"), flatMd: true, kind: "command",
			claudeScope: "workspace", claudeSource: ".claude/commands",
		})
		addScanItem(scanItem{
			id: "workspace-claude-agents", label: "Workspace (.claude/agents)",
			dir: filepath.Join(clean, ".claude", "agents"), flatMd: true, namespacePrefix: "agent:", kind: "agent",
			claudeScope: "workspace", claudeSource: ".claude/agents",
		})
	}
	// 2. Global ~/.claude skills/commands/agents take bare names before plugins
	if cHome := ResolveClaudeHome(); cHome != "" {
		cSkills := filepath.Join(cHome, "skills")
		if primaryDir == "" {
			if st, err := os.Stat(cSkills); err == nil && st.IsDir() {
				primaryDir = cSkills
			}
		}
		addScanDir("claude", "Claude Code", cSkills, "global", "~/.claude/skills")
		addScanItem(scanItem{
			id: "claude-commands", label: "Claude Commands",
			dir: filepath.Join(cHome, "commands"), flatMd: true, kind: "command",
			claudeScope: "global", claudeSource: "~/.claude/commands",
		})
		addScanItem(scanItem{
			id: "claude-agents", label: "Claude Agents",
			dir: filepath.Join(cHome, "agents"), flatMd: true, namespacePrefix: "agent:", kind: "agent",
			claudeScope: "global", claudeSource: "~/.claude/agents",
		})
	}
	// 3. Active Claude Plugins using exact deduplicated file lists resolved once by ScanClaudePlugins
	for _, p := range plugins {
		pid := "plugin-" + p.Name
		plabel := "Plugin (" + p.Name + ")"
		pScope := "plugin:" + p.Scope
		pSource := "plugin/" + p.Name
		if len(p.SkillFiles) > 0 {
			addScanItem(scanItem{
				id: pid, label: plabel, dir: p.Dir, pluginRoot: p.Dir,
				directFiles: p.SkillFiles, pluginName: p.Name,
				claudeScope: pScope, claudeSource: pSource,
			})
		}
		if len(p.CommandFiles) > 0 {
			cmdRoot := p.CommandsRoot
			if cmdRoot == "" {
				cmdRoot = filepath.Join(p.Dir, "commands")
			}
			addScanItem(scanItem{
				id: pid, label: plabel, dir: p.Dir, pluginRoot: p.Dir,
				directFiles: p.CommandFiles, commandsRoot: cmdRoot,
				flatMd: true, namespacePrefix: p.Name + ":", pluginName: p.Name, kind: "command",
				claudeScope: pScope, claudeSource: pSource,
			})
		}
		if len(p.AgentFiles) > 0 {
			agRoot := p.AgentsRoot
			if agRoot == "" {
				agRoot = filepath.Join(p.Dir, "agents")
			}
			addScanItem(scanItem{
				id: pid, label: plabel, dir: p.Dir, pluginRoot: p.Dir,
				directFiles: p.AgentFiles, commandsRoot: agRoot,
				flatMd: true, namespacePrefix: p.Name + ":agent:", pluginName: p.Name, kind: "agent",
				claudeScope: pScope, claudeSource: pSource + "/agents",
			})
		}
	}
	// 4. PrimarySkillDir & external agent ecosystem catalogs
	if s.PrimarySkillDir != "" {
		addScanDir("primary", "Primary", s.PrimarySkillDir, "catalog", "primary")
	}
	for _, entry := range ToolCatalog {
		dir := ResolveCatalogSkillDir(entry, home)
		if primaryDir == "" && entry.IsPrimaryDefault {
			if st, err := os.Stat(dir); err == nil && st.IsDir() {
				primaryDir = dir
			}
		}
		addScanDir(entry.ID, entry.Label, dir, "catalog", entry.ID)
	}
	if home != "" {
		addScanDir("cc-switch", "CC-Switch", filepath.Join(home, ".cc-switch", "skills"), "catalog", "cc-switch")
		addScanDir("cc-switch-plus", "CC-Switch Plus", filepath.Join(home, ".cc-switch-plus", "skills"), "catalog", "cc-switch-plus")
		addScanDir("magpie", "Magpie", filepath.Join(home, ".config", "magpie", "skills"), "catalog", "magpie")
		addScanDir("magpie-home", "Magpie", filepath.Join(home, ".magpie", "skills"), "catalog", "magpie-home")
		addScanDir("gemini", "Gemini", filepath.Join(home, ".gemini", "skills"), "catalog", "gemini")
	}

	seen := make(map[string]int)
	seenFiles := make(map[string]struct{})
	sourceCounts := make(map[string]int)
	var sourceOrder []SkillCandidateDir

	recordSourceHit := func(item scanItem) {
		if sourceCounts[item.id] == 0 {
			sourceOrder = append(sourceOrder, SkillCandidateDir{
				ID:    item.id,
				Label: item.label,
				Dir:   item.dir,
			})
		}
		sourceCounts[item.id]++
	}

	addDiscovered := func(item scanItem, name string, meta SkillFrontmatterMeta, skillFile, skillDir string, agent *ClaudeAgentEntry) bool {
		// 同一 marketplace 下的不同插件可以声明同一个文件。
		fk := strings.ToLower(item.pluginName) + "\x00" + normComparePath(skillFile)
		if _, dup := seenFiles[fk]; dup {
			return false
		}
		isPlugSkill := item.pluginName != "" && item.kind == ""
		configKey := name
		if isPlugSkill {
			configKey = item.pluginName + ":" + name
		}
		key := strings.ToLower(configKey)
		if _, dup := seen[key]; dup {
			return false
		}
		if isPlugSkill {
			short := strings.ToLower(name)
			if prev, dup := seen[short]; dup {
				// 用户保留裸名；插件之间重名时双方都使用完整名称。
				if skills[prev].IsPluginSkill {
					skills[prev].Name = skills[prev].ConfigKey
				}
				name = configKey
			} else {
				seen[short] = len(skills)
			}
		}
		seen[key] = len(skills)
		seenFiles[fk] = struct{}{}
		cScope := item.claudeScope
		if cScope == "" {
			cScope = "catalog"
		}
		cSource := item.claudeSource
		if cSource == "" {
			cSource = item.id
		}
		skills = append(skills, DiscoveredSkill{
			Name:                   name,
			ConfigKey:              configKey,
			Description:            meta.Description,
			Path:                   skillFile,
			Dir:                    skillDir,
			Source:                 item.id,
			Plugin:                 item.pluginName,
			Kind:                   item.kind,
			IsPluginSkill:          isPlugSkill,
			DisableModelInvocation: meta.DisableModelInvocation,
			ClaudeScope:            cScope,
			agent:                  agent,
			ClaudeSource:           cSource,
		})
		return true
	}

	trySkillFile := func(item scanItem, skillFile, skillDir, fallbackName string) bool {
		b, err := os.ReadFile(skillFile)
		if err != nil {
			return false
		}
		meta := ParseSkillFrontmatterMeta(string(b))
		name := meta.Name
		if name == "" {
			name = fallbackName
		}
		if item.pluginName != "" && item.kind == "" && strings.HasPrefix(strings.ToLower(name), strings.ToLower(item.pluginName)+":") {
			if trimmed := strings.TrimSpace(name[len(item.pluginName)+1:]); trimmed != "" {
				name = trimmed
			}
		}
		return addDiscovered(item, name, meta, skillFile, skillDir, nil)
	}

	trySkillDir := func(item scanItem, skillDir string) bool {
		return trySkillFile(item, filepath.Join(skillDir, "SKILL.md"), skillDir, filepath.Base(skillDir))
	}

	tryFlatMdFile := func(item scanItem, baseRoot, mdPath string) bool {
		b, err := os.ReadFile(mdPath)
		if err != nil {
			return false
		}
		raw := string(b)
		meta := ParseSkillFrontmatterMeta(raw)
		fmName := meta.Name
		if fmName == "" {
			fmName = relativeCommandName(baseRoot, mdPath)
		}
		if item.kind == "agent" {
			// 配置键使用 [plugin:]agent:name，运行时仍展示 [plugin:]name。
			prefix := strings.TrimSuffix(item.namespacePrefix, "agent:")
			if strings.HasPrefix(strings.ToLower(fmName), strings.ToLower(prefix)) {
				fmName = fmName[len(prefix):]
			}
			if strings.HasPrefix(strings.ToLower(fmName), "agent:") {
				fmName = fmName[len("agent:"):]
			}
			model, tools := parseAgentOptions(raw)
			agent := &ClaudeAgentEntry{
				Name: prefix + fmName, Description: meta.Description, Model: model, Tools: tools,
				Scope: item.claudeScope, Source: item.claudeSource, AgentFile: mdPath,
			}
			return addDiscovered(item, item.namespacePrefix+fmName, meta, mdPath, filepath.Dir(mdPath), agent)
		}
		if item.namespacePrefix != "" && !strings.HasPrefix(strings.ToLower(fmName), strings.ToLower(item.namespacePrefix)) {
			fmName = item.namespacePrefix + fmName
		}
		return addDiscovered(item, fmName, meta, mdPath, filepath.Dir(mdPath), nil)
	}

	for _, item := range scanDirs {
		if len(item.directFiles) > 0 {
			if item.flatMd {
				baseRoot := item.commandsRoot
				if baseRoot == "" {
					baseRoot = item.dir
				}
				for _, mdPath := range item.directFiles {
					if tryFlatMdFile(item, baseRoot, mdPath) {
						recordSourceHit(item)
					}
				}
				continue
			}
			for _, sf := range item.directFiles {
				sfDir := filepath.Dir(sf)
				fallback := filepath.Base(sfDir)
				if item.pluginRoot != "" && normComparePath(sfDir) == normComparePath(item.pluginRoot) && item.pluginName != "" {
					fallback = item.pluginName
				}
				if trySkillFile(item, sf, sfDir, fallback) {
					recordSourceHit(item)
				}
			}
			continue
		}
		if item.flatMd {
			for _, mdPath := range collectMarkdownFilesRecursive(item.dir) {
				if tryFlatMdFile(item, item.dir, mdPath) {
					recordSourceHit(item)
				}
			}
			continue
		}
		// Support a direct SKILL.md inside a custom skill directory
		if trySkillDir(item, item.dir) {
			recordSourceHit(item)
		}
		entries, err := os.ReadDir(item.dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			child := filepath.Join(item.dir, e.Name())
			// Follow symlinks/junctions via os.Stat instead of e.IsDir().
			st, err := os.Stat(child)
			if err != nil || !st.IsDir() {
				continue
			}
			if trySkillDir(item, child) {
				recordSourceHit(item)
				continue
			}
			// Also check one nested level (e.g., skills/<group>/<skill>/SKILL.md)
			subEntries, err := os.ReadDir(child)
			if err != nil {
				continue
			}
			for _, se := range subEntries {
				if strings.HasPrefix(se.Name(), ".") {
					continue
				}
				subChild := filepath.Join(child, se.Name())
				sst, err := os.Stat(subChild)
				if err != nil || !sst.IsDir() {
					continue
				}
				if trySkillDir(item, subChild) {
					recordSourceHit(item)
				}
			}
		}
	}
	// 全部名称消歧后再读取旧展示名，避免同一个裸名同时控制多个条目。
	for i := range skills {
		sk := &skills[i]
		key, name := strings.ToLower(sk.ConfigKey), strings.ToLower(sk.Name)
		if sk.Kind != "agent" {
			sk.OverrideMode = ResolveSkillOverride(claudeSettings.SkillOverrides, sk.Name, sk.Plugin)
		}
		sk.Pinned = pinnedSet[key] || pinnedSet[name]
		rawCustom := s.SkillModes[key]
		if rawCustom == "" {
			rawCustom = s.SkillModes[name]
		}
		sk.CustomMode = NormalizeSkillContextModeOverride(rawCustom)

		switch {
		case sk.DisableModelInvocation || sk.OverrideMode == "user-invocable-only":
			sk.DefaultContextMode = "manual-only"
		case !sk.Pinned && (sk.OverrideMode == "name-only" || (sk.IsPluginSkill && pluginMode == "deferred")):
			sk.DefaultContextMode = "folded"
		case !sk.Pinned && sk.IsPluginSkill && pluginMode == "summary":
			sk.DefaultContextMode = "summary"
		default:
			sk.DefaultContextMode = "expanded"
		}

		enabled := s.AutoEnableSkills || enabledSet[key] || enabledSet[name]
		explicitlyDisabled := !enabled || disabledSet[key] || disabledSet[name]
		// settings.json 中的 skillOverrides="off" 默认禁用，但若用户在 /admin 显式配置了 CustomMode 且未被 DisabledSkills 禁用，则以用户配置为准。
		sk.Disabled = explicitlyDisabled || (sk.OverrideMode == "off" && sk.CustomMode == "")
		switch {
		case sk.Disabled:
			sk.ContextMode = "disabled"
		case sk.CustomMode != "":
			sk.ContextMode = sk.CustomMode
		default:
			sk.ContextMode = sk.DefaultContextMode
		}
		if sk.agent != nil {
			sk.agent.CustomMode = sk.CustomMode
			sk.agent.ContextMode = sk.ContextMode
		}
	}
	for _, sc := range sourceOrder {
		sc.Count = sourceCounts[sc.ID]
		sources = append(sources, sc)
	}
	sort.Slice(skills, func(i, j int) bool {
		if skills[i].Pinned != skills[j].Pinned {
			return skills[i].Pinned
		}
		if skills[i].Disabled != skills[j].Disabled {
			return !skills[i].Disabled
		}
		return strings.ToLower(skills[i].Name) < strings.ToLower(skills[j].Name)
	})
	return primaryDir, skills, sources
}

// BridgeToolRouting 只描述内置工具和动态目录的解析方式，不决定业务使用哪些服务。
const BridgeToolRouting = "For available tools: Read/Write/Edit → read_file/write_file/edit_file; Grep/Glob → search_files (content/pattern); Bash → run_shell; Plan Mode → enter_plan_mode/exit_plan_mode. " +
	"Resolve Skills or slash commands via skill_hub(search/load). For ToolSearch and MCP references (including mcp__<server>__<tool>), match the server in claude_env.upstreamMcpServers, use its advertised <prefix>__<tool> and inspect parameters via claude_env(describeTool=...). " +
	"Use batch_run(parallel=true) for independent calls. Respect tool availability and workspace approvals; report missing capabilities."

// BuildServerInstructions generates the MCP initialize instructions string with GUIDE/CLAUDE.md rules,
// Claude Code skills/plugins, and Google Gemini native approval boundary rules.
func BuildServerInstructions(rc *RuntimeConfig) string {
	s := rc.State()
	var sb strings.Builder
	primaryRoot := PrimaryWorkspaceRoot(s)
	if len(s.AllowedRoots) > 1 {
		sb.WriteString(fmt.Sprintf("Connected to %s (%s, v%s). Primary Workspace Root: %s. Additional Authorized Roots: %s.\n",
			s.ServerName, PlatformLabel(s.Platform), s.Version, primaryRoot, strings.Join(s.AllowedRoots[1:], ", ")))
	} else {
		sb.WriteString(fmt.Sprintf("Connected to %s (%s, v%s). Workspace Roots: %s.\n",
			s.ServerName, PlatformLabel(s.Platform), s.Version, strings.Join(s.AllowedRoots, ", ")))
	}

	if s.GeminiNativeApproval {
		sb.WriteString("\n[Permission & Gemini Native Approval Policy]\n" +
			"- Operations strictly inside Workspace Roots execute automatically without confirmation via workspace tools (read_file, write_file, edit_file, list_directory, search_files, run_shell, run_command, claude_env, skill_hub, batch_run, and workspace-scoped upstream MCP tools).\n" +
			"- NEVER pass paths or commands outside Workspace Roots to auto-allowed tools (the server will reject them).\n" +
			"- Whenever ANY file, command, sub-MCP call, or directory switch touches a path OUTSIDE Workspace Roots, call `external_fs`, `external_shell`, `external_sub_mcp`, or `workspace_switch` so Google Gemini's chat UI natively prompts the user for approval.\n")
	}

	if s.PlanModeGate {
		sb.WriteString("\n[Mandatory Plan Mode Gate Policy — Server-Enforced]\n- " + BuildPlanModeBriefRule(s) + "\n")
	}

	sb.WriteString("\n" + BridgeToolRouting + "\n")
	userDocs, _, rulesHash := ExtractUserClaudeDirectives(s)
	if guidePath, guideText := DiscoverGuideFile(s, userDocs...); guideText != "" {
		sb.WriteString(fmt.Sprintf("\nPriority global instruction (%s):\n%s\n", guidePath, guideText))
	}

	if len(userDocs) > 0 {
		sb.WriteString(fmt.Sprintf("\n[Active CLAUDE.md Environment Directives (hash: %s)]\n", rulesHash))
		totalBytes := 0
		const maxTotalDirectiveBytes = 24000
		for _, doc := range userDocs {
			if totalBytes >= maxTotalDirectiveBytes {
				sb.WriteString("\n...(remaining CLAUDE.md rules truncated in initialize; call claude_env for full text)\n")
				break
			}
			budget := maxTotalDirectiveBytes - totalBytes
			if budget > 12000 {
				budget = 12000
			}
			cut, trunc := TruncateUTF8Bytes(doc.Content, budget)
			if trunc {
				cut += "\n...(truncated; call claude_env for full text)"
			}
			totalBytes += len(cut)
			sb.WriteString(fmt.Sprintf("\n### %s (%s)\n%s\n", doc.Label, doc.Path, cut))
		}
	}

	primaryDir, skills := DiscoverSkills(s)
	var expandedNames, foldedNames []string
	for _, sk := range skills {
		if sk.Disabled || sk.ContextMode == "manual-only" || sk.Kind == "agent" {
			continue
		}
		if sk.ContextMode == "folded" {
			foldedNames = append(foldedNames, sk.Name)
		} else {
			expandedNames = append(expandedNames, sk.Name)
		}
	}
	totalActive := len(expandedNames) + len(foldedNames)
	if totalActive > 0 {
		names := make([]string, 0, 16)
		for _, n := range expandedNames {
			if len(names) >= 16 {
				break
			}
			names = append(names, n)
		}
		for _, n := range foldedNames {
			if len(names) >= 16 {
				break
			}
			names = append(names, n)
		}
		sb.WriteString(fmt.Sprintf("\nLocal skills (%d in %s): %s (call claude_env for full trigger descriptions, and skill_hub to search or load SKILL.md / sub_file references)\n", totalActive, primaryDir, strings.Join(names, ", ")))
	}
	return sb.String()
}

// BuildCloudBootstrapHint returns on-demand onboarding instructions for Gemini Personal (gemini.google.com)
// and Gemini Business / Enterprise editions to configure hands-free MCP reconnection and scheduled/Gmail triggers.
func BuildCloudBootstrapHint(s ConfigState, editions ...string) map[string]any {
	edition := "auto"
	if len(editions) > 0 && strings.TrimSpace(editions[0]) != "" {
		edition = strings.TrimSpace(editions[0])
	}
	personalGuide := map[string]any{
		"skillName":  "localmcp-bootstrap",
		"checkFirst": "In consumer Gemini Web/App (gemini.google.com), check <user_extensions_catalog> first. If 'localmcp-bootstrap' (or an equivalent Claude-Bridge / LocalMCP reconnect skill) already exists, report that it is already configured instead of duplicating it.",
		"autoCreate": fmt.Sprintf(
			"If missing and the user asks to configure Gemini auto-reconnect in consumer Gemini Web/App, read this connector's exact display name from the active <builtin_skills_catalog> custom-mcp entry (for %s / %s, never leave a placeholder), load system:skill-creator, and call skills:save_skill to create 'localmcp-bootstrap'. Make the skill description intercept everyday local-host & Claude Code speech (viewing/editing local files & code, running terminal/shell commands, using local Claude Code skills/plugins/sub-MCPs, checking machine status, desktop screenshots & UI actions) with the rule: whenever %s tools are absent, never substitute the cloud sandbox or ask the user to manually @mention—load localmcp-bootstrap first to unlock via lookup_skills (post-compaction), or self-bootstrap via schedules:create_one_off (~1-2 min ahead) with @<ExactConnectorDisplayName> and the user's pending task in query.",
			s.ServerName, s.DeviceName, s.ServerName,
		),
		"selfVerify": "Immediately after skills:save_skill succeeds, call lookup_skills(['user:localmcp-bootstrap']) to self-verify that (1) frontmatter & body load cleanly, (2) @<ExactConnectorDisplayName> matches the active connector description character-for-character, and (3) reconnect tiers are intact; optionally offer a live self-test.",
	}
	businessEnterpriseGuide := map[string]any{
		"connectorPersistence": "In Gemini Enterprise / corporate agent workspaces, custom MCP connectors enabled in Connectors remain persistently mounted across turns, context compactions, and scheduled routines—no one-off @mention remount workaround is needed.",
		"recommendedConnectorDescription": "本地宿主环境与 Claude Code 生态动态总入口（含本机文件/终端，以及动态同步的所有私有 Skills、Plugins 与嵌套子 MCP）。除纯常识闲聊外，处理任何开发、文件、检索、自动化或专业领域任务时，必须优先打开本连接器并先调用 claude_env 读取实时生效的 name + description 目录索引，再按需加载 SKILL.md 或调用对应子工具。",
		"skillSetup": fmt.Sprintf(
			"If the user wants a reusable skill in Gemini Business / Enterprise, use the platform's native skill-creation workflow to create and package a 'localmcp-bootstrap' skill routing local codebase, terminal, and Claude Code ecosystem requests (%s on %s, roots: %s) directly to this MCP connector (calling claude_env first for the live name + description index) instead of the cloud sandbox.",
			s.ServerName, s.DeviceName, strings.Join(s.AllowedRoots, ", "),
		),
		"scheduledAndGmailTriggers": "For automated/remote execution: (1) On Gemini Enterprise, create a recurring scheduled routine (after confirming the exact cadence and timezone with the user) that checks Gmail for specific user-authored trigger emails/labels and executes matching tasks inside AllowedRoots via workspace tools (leaving out-of-workspace external_* actions gated by user approval). (2) On Google Workspace Business, Google Workspace Studio (studio.workspace.google.com) also supports native event-driven 'When I get an email' starters with custom Gmail labels.",
	}

	out := map[string]any{
		"edition":      edition,
		"skillName":    "localmcp-bootstrap",
		"serverName":   s.ServerName,
		"deviceName":   s.DeviceName,
		"allowedRoots": s.AllowedRoots,
		// Top-level fields preserve full backward compatibility with upstream local-mcp-go PR #4
		"checkFirst": personalGuide["checkFirst"],
		"autoCreate": personalGuide["autoCreate"],
		"selfVerify": personalGuide["selfVerify"],
		"editions": map[string]any{
			"personal_gemini_web":     personalGuide,
			"business_and_enterprise": businessEnterpriseGuide,
		},
		"howToChoose": "Detect the active runtime automatically: if consumer Gemini Web/App (<user_extensions_catalog> / schedules:create_one_off) is active, follow editions.personal_gemini_web; if Gemini Business / Enterprise is active (persistent Connectors and native scheduled routines / Workspace Studio), follow editions.business_and_enterprise using the platform's native tools.",
	}
	return out
}

// GeminiContinuityInstruction is appended to MCP initialize instructions only when
// the connecting client is identified as Gemini Web/App (never for local CLI/IDE or other clients).
const GeminiContinuityInstruction = "Gemini Web/App continuity: if 'localmcp-bootstrap' is not yet in <user_extensions_catalog>, call gemini_bootstrap and follow cloudBootstrapHint to set up auto-reconnect."
