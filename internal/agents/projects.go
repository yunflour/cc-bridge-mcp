package agents

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/sessions"
)

// ProjectInfo describes a discovered or registered workspace project.
type ProjectInfo struct {
	Name           string   `json:"name"`
	Path           string   `json:"path"`
	Engines        []string `json:"engines"`
	Sources        []string `json:"sources"`
	SessionCount   int      `json:"sessionCount"`
	InAllowedRoots bool     `json:"inAllowedRoots"`
	Branch         string   `json:"branch,omitempty"`
	GitRoot        string   `json:"gitRoot,omitempty"`
	LastActiveAt   string   `json:"lastActiveAt,omitempty"`
}

func normPathKey(p string) string {
	c := filepath.Clean(p)
	if runtime.GOOS == "windows" {
		return strings.ToLower(c)
	}
	return c
}

func readGitBranch(dir string) string {
	headPath := filepath.Join(dir, ".git", "HEAD")
	b, err := os.ReadFile(headPath)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(b))
	if strings.HasPrefix(line, "ref: refs/heads/") {
		return strings.TrimPrefix(line, "ref: refs/heads/")
	}
	return ""
}

// DiscoverProjects aggregates projects from sessions, ~/.claude.json, ~/.codex/state_5.sqlite, and registered paths.
func DiscoverProjects(allowedRoots []string, sessList []sessions.SessionSummary, registered []string) []ProjectInfo {
	home, _ := os.UserHomeDir()
	byPath := make(map[string]*ProjectInfo)

	addProject := func(p, engine, source, lastActive string, countDelta int) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if st, err := os.Stat(p); err != nil || !st.IsDir() {
			return
		}
		key := normPathKey(p)
		entry, ok := byPath[key]
		if !ok {
			inAllowed := false
			for _, r := range allowedRoots {
				if core.IsPathInside(r, p) {
					inAllowed = true
					break
				}
			}
			branch := readGitBranch(p)
			gitRoot := ""
			if branch != "" {
				gitRoot = p
			}
			entry = &ProjectInfo{
				Name:           filepath.Base(p),
				Path:           filepath.Clean(p),
				Engines:        []string{},
				Sources:        []string{},
				InAllowedRoots: inAllowed,
				Branch:         branch,
				GitRoot:        gitRoot,
			}
			byPath[key] = entry
		}
		if engine != "" && !containsStr(entry.Engines, engine) {
			entry.Engines = append(entry.Engines, engine)
		}
		if source != "" && !containsStr(entry.Sources, source) {
			entry.Sources = append(entry.Sources, source)
		}
		entry.SessionCount += countDelta
		if lastActive != "" && (entry.LastActiveAt == "" || lastActive > entry.LastActiveAt) {
			entry.LastActiveAt = lastActive
		}
	}

	// 1. From discovered sessions
	for _, s := range sessList {
		if s.Cwd != "" {
			addProject(s.Cwd, s.Engine, s.Engine+"_session", s.UpdatedAt, 1)
		}
	}

	// 2. From ~/.claude.json
	if b, err := os.ReadFile(filepath.Join(home, ".claude.json")); err == nil {
		var doc struct {
			Projects map[string]any `json:"projects"`
		}
		if json.Unmarshal(b, &doc) == nil {
			for p := range doc.Projects {
				addProject(p, "claude", "claude_json", "", 0)
			}
		}
	}

	// 3. From ~/.codex/state_5.sqlite
	codexDB := filepath.Join(home, ".codex", "state_5.sqlite")
	if _, err := os.Stat(codexDB); err == nil {
		seenCwds := make(map[string]struct{}, 64)
		_ = core.QuerySQLiteTable(codexDB, "threads", []string{"cwd"}, func(vals []string) bool {
			cwd := strings.TrimSpace(vals[0])
			if cwd == "" {
				return true
			}
			if _, dup := seenCwds[cwd]; dup {
				return true
			}
			seenCwds[cwd] = struct{}{}
			addProject(cwd, "codex", "codex_state", "", 0)
			return len(seenCwds) < 200
		})
	}

	// 4. Registered custom projects
	for _, p := range registered {
		addProject(p, "", "registered", "", 0)
	}

	out := make([]ProjectInfo, 0, len(byPath))
	for _, v := range byPath {
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SessionCount != out[j].SessionCount {
			return out[i].SessionCount > out[j].SessionCount
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

// CreateProjectDirectory creates a new directory and optionally runs `git init`.
func CreateProjectDirectory(targetPath string, gitInit bool) (ProjectInfo, error) {
	if err := os.MkdirAll(targetPath, 0o755); err != nil {
		return ProjectInfo{}, err
	}
	branch := ""
	gitRoot := ""
	if gitInit {
		cmd := core.HideWindow(exec.Command("git", "init"))
		cmd.Dir = targetPath
		if cmd.Run() == nil {
			branch = readGitBranch(targetPath)
			gitRoot = targetPath
		}
	}
	return ProjectInfo{
		Name:           filepath.Base(targetPath),
		Path:           filepath.Clean(targetPath),
		Engines:        []string{},
		Sources:        []string{"created"},
		InAllowedRoots: true,
		Branch:         branch,
		GitRoot:        gitRoot,
	}, nil
}

func containsStr(slice []string, target string) bool {
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}
