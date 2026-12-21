package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

const meshSkillContent = `---
name: localmcp-mesh
description: Multi-agent cross-session orchestration skill pack for LocalMCP.
---
# LocalMCP Mesh

Use LocalMCP agent tools (` + "`agent_list`, `agent_project`, `agent_register`, `agent_dispatch`, `agent_result`, `agent_notify`" + `) to coordinate tasks across Codex, Claude Code, OpenCode, Gemini, Doubao, ZCode, WorkBuddy, DSH, and ACP engines on this machine.

## Desktop CUA Practical Guardrails
- Always inspect the UI tree (` + "`desktop_inspect`" + `) before clicking or typing, and re-inspect after key actions to verify state transitions.
- Never loop blindly when a background action returns ` + "`effect:\"unverifiable\"`" + ` or appears ignored.
- Chromium/Electron popup menus (` + "`Menu`/`MenuItem`" + `) and Qt/custom-rendered windows frequently ignore background synthetic clicks; switch to ` + "`focusFirst:true`" + ` or coordinate clicks when ` + "`_localmcpCompat.popupMenuActive`" + ` or ` + "`qtOrCustomScroll`" + ` is reported.
- Desktop apps without a CLI/CDP prompt interface (such as Google Gemini Desktop) can be driven via ` + "`desktop_inspect`" + ` and ` + "`desktop_act`" + ` (` + "`set_value`" + ` auto-restores prior foreground focus unless ` + "`LOCAL_MCP_CUA_RESTORE_FOCUS=0`" + `).
- When replying to an orchestrator via ` + "`agent_notify`" + `, prefer a Stable LocalMCP connector (name containing ` + "`Stable`" + ` / ` + "`stable`" + ` / ` + "`稳定`" + `) when available to avoid re-authorization prompts across preview updates.
`

// DetectCallerSessionID detects the invoking agent's session/conversation ID from
// standard environment variables (including Antigravity's ANTIGRAVITY_CONVERSATION_ID,
// ANTIGRAVITY_SESSION_ID, and ANTIGRAVITY_ROOT_CONVERSATION_ID).
func DetectCallerSessionID(getenv func(string) string) (engine string, sessionID string) {
	if getenv == nil {
		getenv = os.Getenv
	}
	for _, key := range []string{
		"ANTIGRAVITY_CONVERSATION_ID",
		"ANTIGRAVITY_SESSION_ID",
		"ANTIGRAVITY_ROOT_CONVERSATION_ID",
	} {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return "antigravity", v
		}
	}
	for _, kv := range [][2]string{
		{"CODEX_SESSION_ID", "codex"},
		{"CLAUDE_SESSION_ID", "claude"},
		{"GEMINI_SESSION_ID", "gemini"},
		{"DOUBAO_SESSION_ID", "doubao"},
		{"OPENCODE_SESSION_ID", "opencode"},
		{"DSH_SESSION_ID", "dsh"},
	} {
		if v := strings.TrimSpace(getenv(kv[0])); v != "" {
			return kv[1], v
		}
	}
	return "", ""
}

// PrefixReplyToDevice ensures cross-device reply_to addresses carry an immutable
// `@<selfDeviceId>/` prefix when forwarded to a remote peer.
func PrefixReplyToDevice(replyTo, selfDeviceID string) string {
	rt := strings.TrimSpace(replyTo)
	dev := strings.TrimSpace(selfDeviceID)
	if rt == "" || dev == "" {
		return rt
	}
	if strings.HasPrefix(rt, "@") {
		return rt
	}
	return "@" + dev + "/" + rt
}

const calendarSkillContent = `---
name: localmcp-calendar
description: Local calendar and reminders helper skill pack for Windows and macOS.
---
# LocalMCP Calendar

Inspect or schedule local system reminders/calendar items using platform shell tools on Windows or AppleScript on macOS.
`

// MeshInstallResult summarizes skill installation/uninstallation across agent ecosystems.
type MeshInstallResult struct {
	Action    string   `json:"action"`
	Installed []string `json:"installed,omitempty"`
	Removed   []string `json:"removed,omitempty"`
	Skipped   []string `json:"skipped,omitempty"`
}

// InstallMeshSkills installs localmcp-mesh into detected agent skill directories.
func InstallMeshSkills(homeDir string) MeshInstallResult {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	res := MeshInstallResult{Action: "install"}
	for _, entry := range ToolCatalog {
		if !entry.MeshTarget && !entry.IsPrimaryDefault {
			continue
		}
		parentDir := ResolveCatalogParentDir(entry, homeDir)
		if _, err := os.Stat(parentDir); err != nil && !entry.IsPrimaryDefault {
			res.Skipped = append(res.Skipped, entry.ID)
			continue
		}
		skillDir := filepath.Join(ResolveCatalogSkillDir(entry, homeDir), "localmcp-mesh")
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			res.Skipped = append(res.Skipped, entry.ID)
			continue
		}
		if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(meshSkillContent), 0o644); err != nil {
			res.Skipped = append(res.Skipped, entry.ID)
			continue
		}
		res.Installed = append(res.Installed, entry.ID)
	}
	return res
}

// UninstallMeshSkills removes localmcp-mesh from all catalog skill directories.
func UninstallMeshSkills(homeDir string) MeshInstallResult {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	res := MeshInstallResult{Action: "uninstall"}
	for _, entry := range ToolCatalog {
		skillDir := filepath.Join(ResolveCatalogSkillDir(entry, homeDir), "localmcp-mesh")
		if _, err := os.Stat(skillDir); err == nil {
			if os.RemoveAll(skillDir) == nil {
				res.Removed = append(res.Removed, entry.ID)
			}
		}
	}
	return res
}

// InstallCalendarSkillPack installs the localmcp-calendar skill pack into ~/.agents/skills.
func InstallCalendarSkillPack(homeDir string) (string, error) {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	dir := filepath.Join(homeDir, ".agents", "skills", "localmcp-calendar")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, "SKILL.md")
	return p, os.WriteFile(p, []byte(calendarSkillContent), 0o644)
}

// UpdateStatus describes the latest release check status.
type UpdateStatus struct {
	CurrentVersion  string `json:"currentVersion"`
	LatestVersion   string `json:"latestVersion"`
	UpdateAvailable bool   `json:"updateAvailable"`
	ReleaseURL      string `json:"releaseUrl,omitempty"`
	CheckedAt       string `json:"checkedAt"`
	Error           string `json:"error,omitempty"`
}

// CheckLatestRelease queries GitHub Releases via the unified self-updater.
func CheckLatestRelease() UpdateStatus {
	s := CheckSelfUpdate(context.Background())
	return UpdateStatus{
		CurrentVersion:  s.CurrentVersion,
		LatestVersion:   s.LatestVersion,
		UpdateAvailable: s.HasUpdate,
		ReleaseURL:      s.ReleaseURL,
		CheckedAt:       s.CheckedAt,
		Error:           s.Error,
	}
}
