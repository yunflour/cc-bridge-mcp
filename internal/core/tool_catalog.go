package core

import (
	"os"
	"path/filepath"
)

// ToolCatalogEntry maps a supported AI coding tool to its local skill directory.
type ToolCatalogEntry struct {
	ID               string
	Label            string
	Engine           string
	SkillRel         []string
	ParentRel        []string
	IsPrimaryDefault bool
	MeshTarget       bool
}

// ToolCatalog mirrors src/core/tool-catalog.js (28 agent ecosystems).
var ToolCatalog = []ToolCatalogEntry{
	{ID: "agents", Label: "Agents", SkillRel: []string{".agents", "skills"}, ParentRel: []string{".agents"}, IsPrimaryDefault: true, MeshTarget: false},
	{ID: "antigravity", Label: "Antigravity", Engine: "antigravity", SkillRel: []string{".gemini", "antigravity", "skills"}, ParentRel: []string{".gemini", "antigravity"}, MeshTarget: true},
	{ID: "codex", Label: "Codex", Engine: "codex", SkillRel: []string{".codex", "skills"}, ParentRel: []string{".codex"}, MeshTarget: true},
	{ID: "claude", Label: "Claude Code", Engine: "claude", SkillRel: []string{".claude", "skills"}, ParentRel: []string{".claude"}, MeshTarget: true},
	{ID: "cursor", Label: "Cursor", SkillRel: []string{".cursor", "skills"}, ParentRel: []string{".cursor"}, MeshTarget: true},
	{ID: "gemini-config", Label: "Gemini", Engine: "gemini", SkillRel: []string{".gemini", "config", "skills"}, ParentRel: []string{".gemini"}, MeshTarget: true},
	{ID: "dsh", Label: "DSH", Engine: "dsh", SkillRel: []string{".dsh", "skills"}, ParentRel: []string{".dsh"}, MeshTarget: true},
	{ID: "workbuddy", Label: "WorkBuddy", Engine: "workbuddy", SkillRel: []string{".workbuddy", "skills"}, ParentRel: []string{".workbuddy"}, MeshTarget: true},
	{ID: "zcode", Label: "ZCode", Engine: "zcode", SkillRel: []string{".zcode", "skills"}, ParentRel: []string{".zcode"}, MeshTarget: true},
	{ID: "windsurf", Label: "Windsurf", SkillRel: []string{".codeium", "windsurf", "skills"}, ParentRel: []string{".codeium", "windsurf"}, MeshTarget: true},
	{ID: "opencode", Label: "OpenCode", Engine: "opencode", SkillRel: []string{".config", "opencode", "skills"}, ParentRel: []string{".config", "opencode"}, MeshTarget: true},
	{ID: "factory", Label: "Factory Droid", Engine: "factory-droid", SkillRel: []string{".factory", "skills"}, ParentRel: []string{".factory"}, MeshTarget: true},
	{ID: "openclaw", Label: "OpenClaw", Engine: "openclaw", SkillRel: []string{".openclaw", "skills"}, ParentRel: []string{".openclaw"}, MeshTarget: true},
	{ID: "moltbot", Label: "Moltbot", Engine: "openclaw", SkillRel: []string{".moltbot", "skills"}, ParentRel: []string{".moltbot"}, MeshTarget: true},
	{ID: "hermes", Label: "Hermes", Engine: "hermes", SkillRel: []string{".hermes", "skills"}, ParentRel: []string{".hermes"}, MeshTarget: true},
	{ID: "moonclaw", Label: "MoonClaw", Engine: "moonclaw", SkillRel: []string{".moonsuite", "products", "moonclaw", "skills"}, ParentRel: []string{".moonsuite", "products", "moonclaw"}, MeshTarget: true},
	{ID: "accio", Label: "Accio", Engine: "accio", SkillRel: []string{".accio", "skills"}, ParentRel: []string{".accio"}, MeshTarget: true},
	{ID: "qoder", Label: "Qoder", Engine: "qoder", SkillRel: []string{".qoder", "skills"}, ParentRel: []string{".qoder"}, MeshTarget: true},
	{ID: "copaw", Label: "CoPaw", Engine: "copaw", SkillRel: []string{".copaw", "skills"}, ParentRel: []string{".copaw"}, MeshTarget: true},
	{ID: "trae", Label: "TRAE", Engine: "traecli", SkillRel: []string{".trae", "skills"}, ParentRel: []string{".trae"}, MeshTarget: true},
	{ID: "kiro", Label: "Kiro", Engine: "kiro", SkillRel: []string{".kiro", "skills"}, ParentRel: []string{".kiro"}, MeshTarget: true},
	{ID: "cline", Label: "Cline", Engine: "cline", SkillRel: []string{".cline", "skills"}, ParentRel: []string{".cline"}, MeshTarget: true},
	{ID: "roo", Label: "Roo Code", Engine: "roo", SkillRel: []string{".roo", "skills"}, ParentRel: []string{".roo"}, MeshTarget: true},
	{ID: "kilocode", Label: "Kilo Code", Engine: "kilo", SkillRel: []string{".kilocode", "skills"}, ParentRel: []string{".kilocode"}, MeshTarget: true},
	{ID: "openhands", Label: "OpenHands", Engine: "openhands", SkillRel: []string{".openhands", "skills"}, ParentRel: []string{".openhands"}, MeshTarget: true},
	{ID: "continue", Label: "Continue", SkillRel: []string{".continue", "skills"}, ParentRel: []string{".continue"}, MeshTarget: true},
	{ID: "copilot", Label: "GitHub Copilot", Engine: "github-copilot-cli", SkillRel: []string{".copilot", "skills"}, ParentRel: []string{".copilot"}, MeshTarget: true},
	{ID: "junie", Label: "Junie", Engine: "junie", SkillRel: []string{".junie", "skills"}, ParentRel: []string{".junie"}, MeshTarget: true},
}

// ResolveCatalogSkillDir returns the absolute skill directory for a catalog entry.
func ResolveCatalogSkillDir(entry ToolCatalogEntry, homeDir string) string {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	parts := append([]string{homeDir}, entry.SkillRel...)
	return filepath.Join(parts...)
}

// ResolveCatalogParentDir returns the absolute parent directory for a catalog entry.
func ResolveCatalogParentDir(entry ToolCatalogEntry, homeDir string) string {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	parts := append([]string{homeDir}, entry.ParentRel...)
	return filepath.Join(parts...)
}

// GetMeshTargetMap returns all mesh-enabled tool IDs mapped to their skill directory.
func GetMeshTargetMap(homeDir string) map[string]string {
	out := make(map[string]string, len(ToolCatalog))
	for _, entry := range ToolCatalog {
		if entry.MeshTarget {
			out[entry.ID] = ResolveCatalogSkillDir(entry, homeDir)
		}
	}
	return out
}
