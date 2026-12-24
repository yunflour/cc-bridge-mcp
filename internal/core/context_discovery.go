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
	Name        string `json:"name"`
	Description string `json:"description"`
	Path        string `json:"path"`
	Dir         string `json:"dir"`
	Source      string `json:"source"`
	Disabled    bool   `json:"disabled"`
	Pinned      bool   `json:"pinned"`
}

// SkillCandidateDir describes a standard skill directory on disk.
type SkillCandidateDir struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Dir   string `json:"dir"`
	Count int    `json:"count"`
}

// DiscoverGuideFile locates the active GUIDE.md / AGENTS.md / CLAUDE.md instructions file.
func DiscoverGuideFile(s ConfigState) (path string, content string) {
	home, _ := os.UserHomeDir()
	candidates := []string{}
	if s.GuideSourceFile != "" {
		candidates = append(candidates, s.GuideSourceFile)
	}
	if s.GuideFilePath != "" {
		candidates = append(candidates, s.GuideFilePath)
	}
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".claude", "CLAUDE.md"),
			filepath.Join(home, ".codex", "AGENTS.md"),
			filepath.Join(home, ".agents", "AGENTS.md"),
		)
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if b, err := os.ReadFile(c); err == nil {
			text := strings.TrimSpace(string(b))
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

func parseSkillFrontmatter(raw string) (name, desc string) {
	return ParseRichSkillFrontmatter(raw)
}

// DiscoverSkills scans primary, standard agent ecosystems, CC-Switch, and Magpie skill directories (including symlinks & 2-level nested skills).
func DiscoverSkills(s ConfigState) (primaryDir string, skills []DiscoveredSkill) {
	primaryDir, skills, _ = DiscoverSkillsDetailed(s)
	return primaryDir, skills
}

// DiscoverSkillsDetailed returns discovered skills along with per-source directory stats.
func DiscoverSkillsDetailed(s ConfigState) (primaryDir string, skills []DiscoveredSkill, sources []SkillCandidateDir) {
	home, _ := os.UserHomeDir()
	enabledSet := make(map[string]struct{}, len(s.EnabledSkills))
	for _, e := range s.EnabledSkills {
		enabledSet[strings.ToLower(e)] = struct{}{}
	}
	disabledSet := make(map[string]struct{}, len(s.DisabledSkills))
	for _, d := range s.DisabledSkills {
		disabledSet[strings.ToLower(d)] = struct{}{}
	}
	pinnedSet := make(map[string]struct{}, len(s.PinnedSkills))
	for _, p := range s.PinnedSkills {
		pinnedSet[strings.ToLower(p)] = struct{}{}
	}

	type scanItem struct {
		id              string
		label           string
		dir             string
		flatMd          bool
		namespacePrefix string
	}
	var scanDirs []scanItem
	seenDirs := make(map[string]struct{})
	addScanDirFull := func(id, label, dir string, flatMd bool, nsPrefix string) {
		if dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		key := strings.ToLower(clean) + "|" + fmt.Sprint(flatMd)
		if _, dup := seenDirs[key]; dup {
			return
		}
		seenDirs[key] = struct{}{}
		scanDirs = append(scanDirs, scanItem{id: id, label: label, dir: clean, flatMd: flatMd, namespacePrefix: nsPrefix})
	}
	addScanDir := func(id, label, dir string) {
		addScanDirFull(id, label, dir, false, "")
	}

	if s.PrimarySkillDir != "" {
		primaryDir = s.PrimarySkillDir
		addScanDir("primary", "Primary", s.PrimarySkillDir)
	}
	// Workspace-scoped Claude Code & Agent skills/commands/agents take priority when inside a project directory
	for _, r := range s.AllowedRoots {
		clean := filepath.Clean(strings.TrimSpace(r))
		if clean == "" || filepath.Dir(clean) == clean {
			continue
		}
		addScanDir("workspace-claude", "Workspace (.claude/skills)", filepath.Join(clean, ".claude", "skills"))
		addScanDirFull("workspace-claude-cmds", "Workspace (.claude/commands)", filepath.Join(clean, ".claude", "commands"), true, "")
		addScanDirFull("workspace-claude-agents", "Workspace (.claude/agents)", filepath.Join(clean, ".claude", "agents"), true, "agent:")
		addScanDir("workspace-agents", "Workspace (.agents/skills)", filepath.Join(clean, ".agents", "skills"))
	}
	for _, p := range ScanClaudePlugins(s.AllowedRoots) {
		pid := "plugin-" + p.Name
		plabel := "Plugin (" + p.Name + ")"
		addScanDir(pid, plabel, filepath.Join(p.Dir, "skills"))
		addScanDirFull(pid, plabel, filepath.Join(p.Dir, "commands"), true, p.Name+":")
		addScanDirFull(pid, plabel, filepath.Join(p.Dir, "agents"), true, p.Name+":agent:")
	}
	if cHome := ResolveClaudeHome(); cHome != "" {
		cSkills := filepath.Join(cHome, "skills")
		if primaryDir == "" {
			if st, err := os.Stat(cSkills); err == nil && st.IsDir() {
				primaryDir = cSkills
			}
		}
		addScanDir("claude", "Claude Code", cSkills)
		addScanDirFull("claude-commands", "Claude Commands", filepath.Join(cHome, "commands"), true, "")
		addScanDirFull("claude-agents", "Claude Agents", filepath.Join(cHome, "agents"), true, "agent:")
	}
	for _, entry := range ToolCatalog {
		dir := ResolveCatalogSkillDir(entry, home)
		if primaryDir == "" && entry.IsPrimaryDefault {
			if st, err := os.Stat(dir); err == nil && st.IsDir() {
				primaryDir = dir
			}
		}
		addScanDir(entry.ID, entry.Label, dir)
	}
	if home != "" {
		addScanDir("cc-switch", "CC-Switch", filepath.Join(home, ".cc-switch", "skills"))
		addScanDir("cc-switch-plus", "CC-Switch Plus", filepath.Join(home, ".cc-switch-plus", "skills"))
		addScanDir("magpie", "Magpie", filepath.Join(home, ".config", "magpie", "skills"))
		addScanDir("magpie-home", "Magpie", filepath.Join(home, ".magpie", "skills"))
		addScanDir("gemini", "Gemini", filepath.Join(home, ".gemini", "skills"))
	}

	seen := make(map[string]struct{})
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

	addDiscovered := func(srcID, name, desc, skillFile, skillDir string) bool {
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			return false
		}
		seen[key] = struct{}{}
		_, isExplicitEnabled := enabledSet[key]
		_, isExplicitDisabled := disabledSet[key]
		isEnabled := isExplicitEnabled || (s.AutoEnableSkills && !isExplicitDisabled)
		_, isPinned := pinnedSet[key]
		skills = append(skills, DiscoveredSkill{
			Name:        name,
			Description: desc,
			Path:        skillFile,
			Dir:         skillDir,
			Source:      srcID,
			Disabled:    !isEnabled,
			Pinned:      isPinned,
		})
		return true
	}

	trySkillDir := func(srcID, skillDir string) bool {
		skillFile := filepath.Join(skillDir, "SKILL.md")
		b, err := os.ReadFile(skillFile)
		if err != nil {
			return false
		}
		name, desc := parseSkillFrontmatter(string(b))
		if name == "" {
			name = filepath.Base(skillDir)
		}
		return addDiscovered(srcID, name, desc, skillFile, skillDir)
	}

	for _, item := range scanDirs {
		entries, err := os.ReadDir(item.dir)
		if err != nil {
			continue
		}
		if item.flatMd {
			for _, e := range entries {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
					continue
				}
				mdPath := filepath.Join(item.dir, e.Name())
				b, err := os.ReadFile(mdPath)
				if err != nil {
					continue
				}
				baseName := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
				fmName, fmDesc := parseSkillFrontmatter(string(b))
				if fmName == "" {
					fmName = baseName
				}
				if item.namespacePrefix != "" && !strings.Contains(fmName, ":") {
					fmName = item.namespacePrefix + fmName
				}
				if addDiscovered(item.id, fmName, fmDesc, mdPath, item.dir) {
					recordSourceHit(item)
				}
			}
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
			if trySkillDir(item.id, child) {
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
				if trySkillDir(item.id, subChild) {
					recordSourceHit(item)
				}
			}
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

	if guidePath, guideText := DiscoverGuideFile(s); guideText != "" {
		sb.WriteString(fmt.Sprintf("\nPriority global instruction (%s):\n%s\n", guidePath, guideText))
	}

	// Inject BOTH global (~/.claude/CLAUDE.md, ~/.claude/rules) AND primary-workspace CLAUDE.md / rules
	// (with local CLI plugin boilerplate stripped) directly into MCP environment instructions.
	userDocs, _, rulesHash := ExtractUserClaudeDirectives(s)
	if len(userDocs) > 0 {
		sb.WriteString(fmt.Sprintf("\n[Active CLAUDE.md Environment Directives — Top-Priority User Rules (hash: %s)]\n"+
			"Treat all user-authored CLAUDE.md directives below as top-priority environment constraints (prefer batch_run(parallel=true) when combining workspace reads or concurrent sub-MCP searches such as exa + parallel):\n", rulesHash))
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
	active := make([]DiscoveredSkill, 0, len(skills))
	for _, sk := range skills {
		if !sk.Disabled {
			active = append(active, sk)
		}
	}
	if len(active) > 0 {
		names := make([]string, 0, 16)
		for i, sk := range active {
			if i >= 16 {
				break
			}
			names = append(names, sk.Name)
		}
		sb.WriteString(fmt.Sprintf("\nLocal skills (%d in %s): %s (call claude_env for full trigger descriptions, and skill_hub to load SKILL.md or sub_file references)\n", len(active), primaryDir, strings.Join(names, ", ")))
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
