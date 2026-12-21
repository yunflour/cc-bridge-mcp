package core

import (
	"bufio"
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var defaultExcludedDirs = map[string]struct{}{
	"node_modules": {}, ".git": {}, ".hg": {}, ".svn": {},
	"dist": {}, "build": {}, "out": {}, "target": {},
	".next": {}, ".nuxt": {}, ".cache": {}, ".parcel-cache": {},
	"__pycache__": {}, ".venv": {}, "venv": {}, ".tox": {},
	"vendor": {}, ".worktrees": {}, "worktrees": {},
	"$recycle.bin": {}, "system volume information": {},
}

// DefaultContentTextExtensions restricts explicit content searches to common
// text and source code formats unless extensions are specified (or ["*"]).
var DefaultContentTextExtensions = map[string]struct{}{
	".txt": {}, ".md": {}, ".markdown": {}, ".rst": {}, ".adoc": {},
	".json": {}, ".jsonc": {}, ".jsonl": {}, ".yaml": {}, ".yml": {}, ".toml": {}, ".ini": {}, ".cfg": {}, ".conf": {}, ".xml": {}, ".csv": {}, ".tsv": {},
	".go": {}, ".mod": {}, ".sum": {}, ".rs": {}, ".c": {}, ".h": {}, ".cc": {}, ".cpp": {}, ".cxx": {}, ".hpp": {},
	".js": {}, ".mjs": {}, ".cjs": {}, ".jsx": {}, ".ts": {}, ".tsx": {}, ".vue": {}, ".svelte": {},
	".py": {}, ".pyi": {}, ".rb": {}, ".php": {}, ".java": {}, ".kt": {}, ".kts": {}, ".scala": {}, ".cs": {}, ".swift": {},
	".sh": {}, ".bash": {}, ".zsh": {}, ".ps1": {}, ".psm1": {}, ".bat": {}, ".cmd": {},
	".html": {}, ".htm": {}, ".css": {}, ".scss": {}, ".less": {}, ".sql": {}, ".graphql": {}, ".proto": {},
	".dockerfile": {}, ".makefile": {}, ".mk": {}, ".gradle": {}, ".properties": {}, ".log": {},
}

const contentSearchBudget = 10 * time.Second

// SearchOptions configures indexed file and optional content search.
type SearchOptions struct {
	RootDir               string
	ExtraRoots            []string
	Query                 string
	Content               string
	Pattern               string
	Keywords              []string
	IsRegex               bool
	CaseSensitive         bool
	FileType              string // "file", "dir", "any"
	Extensions            []string
	IncludeHidden         bool
	ExplicitIncludeHidden bool
	SensitiveGuard        bool
	FilterDirs            bool
	ExcludeDirs           []string
	MaxDepth              int
	MaxResults            int
	Offset                int
	SortBy                string // "relevance", "mtime", "ctime", "size", "name"
	SortOrder             string // "asc", "desc"
	ModifiedAfter         time.Time
	ModifiedBefore        time.Time
}

// SearchHit represents one matched file or directory.
type SearchHit struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Type    string `json:"type"`
	Size    int64  `json:"size"`
	Mtime   string `json:"mtime"`
	Snippet string `json:"snippet,omitempty"`
	Line    int    `json:"line,omitempty"`
	Score   int    `json:"-"`
	modTs   int64
}

// SearchResult is the paginated response of SearchFiles.
type SearchResult struct {
	Root        string      `json:"root"`
	Roots       []string    `json:"roots,omitempty"`
	Engine      string      `json:"engine"`
	Count       int         `json:"count"`
	Total       int         `json:"total"`
	Offset      int         `json:"offset"`
	Truncated   bool        `json:"truncated"`
	TimedOut    bool        `json:"timedOut,omitempty"`
	DurationMs  int64       `json:"durationMs"`
	Entries     []SearchHit `json:"entries"`
	FileMatches []SearchHit `json:"fileMatches,omitempty"`
}

// filePatternSpec holds parsed multi-word AND / pipe OR filename matching clauses.
// Each branch in Branches is a slice of AND terms; a file matches if ANY branch matches all its terms.
type filePatternSpec struct {
	raw      string
	branches [][]string
	re       *regexp.Regexp
	isMulti  bool
}

func parseFilePatternSpec(pattern string, keywords []string, isRegex, caseSensitive bool) filePatternSpec {
	raw := strings.TrimSpace(pattern)
	if isRegex && raw != "" {
		pat := raw
		if !caseSensitive {
			pat = "(?i)" + pat
		}
		re, _ := regexp.Compile(pat)
		return filePatternSpec{raw: raw, re: re}
	}

	var extraTerms []string
	for _, kw := range keywords {
		for _, tok := range strings.Fields(kw) {
			if tok != "" {
				extraTerms = append(extraTerms, tok)
			}
		}
	}

	var branches [][]string
	if raw != "" {
		for _, part := range strings.Split(raw, "|") {
			terms := strings.Fields(strings.TrimSpace(part))
			if len(terms) > 0 {
				combined := append([]string(nil), terms...)
				combined = append(combined, extraTerms...)
				branches = append(branches, combined)
			}
		}
	} else if len(extraTerms) > 0 {
		branches = append(branches, extraTerms)
	}

	isMulti := len(branches) > 1 || (len(branches) == 1 && len(branches[0]) > 1)
	return filePatternSpec{raw: raw, branches: branches, isMulti: isMulti}
}

func (sp filePatternSpec) isEmpty() bool {
	return sp.re == nil && len(sp.branches) == 0
}

// toEverythingQuery converts a non-regex filePatternSpec into Everything path-pushdown syntax.
func (sp filePatternSpec) toEverythingQuery() string {
	if sp.re != nil || len(sp.branches) == 0 {
		return ""
	}
	quoteTerm := func(t string) string {
		clean := strings.ReplaceAll(t, `"`, "")
		if clean == "" {
			return ""
		}
		return `path:"` + clean + `"`
	}
	if len(sp.branches) == 1 {
		parts := make([]string, 0, len(sp.branches[0]))
		for _, term := range sp.branches[0] {
			if q := quoteTerm(term); q != "" {
				parts = append(parts, q)
			}
		}
		return strings.Join(parts, " ")
	}
	orParts := make([]string, 0, len(sp.branches))
	for _, br := range sp.branches {
		andParts := make([]string, 0, len(br))
		for _, term := range br {
			if q := quoteTerm(term); q != "" {
				andParts = append(andParts, q)
			}
		}
		if len(andParts) == 1 {
			orParts = append(orParts, andParts[0])
		} else if len(andParts) > 1 {
			orParts = append(orParts, "<"+strings.Join(andParts, " ")+">")
		}
	}
	if len(orParts) == 0 {
		return ""
	}
	return "<" + strings.Join(orParts, "|") + ">"
}

func isNoiseCachePath(fullPath string) bool {
	low := strings.ToLower(strings.ReplaceAll(fullPath, `\`, "/"))
	return strings.Contains(low, "/appdata/") ||
		strings.Contains(low, "/library/caches/") ||
		strings.Contains(low, "/.cache/") ||
		strings.Contains(low, "/temp/") ||
		strings.Contains(low, "/tmp/")
}

func (sp filePatternSpec) match(name, relPath, fullPath string, caseSensitive bool) (bool, int) {
	if sp.isEmpty() {
		return true, 1
	}
	if sp.re != nil {
		if sp.re.MatchString(name) {
			return true, 40
		}
		if sp.re.MatchString(relPath) {
			return true, 20
		}
		return false, 0
	}

	n, r := name, relPath
	if !caseSensitive {
		n = strings.ToLower(n)
		r = strings.ToLower(r)
	}

	bestScore := 0
	matchedAny := false
	for _, branch := range sp.branches {
		allMatch := true
		score := 0
		nameHits := 0
		for _, rawTerm := range branch {
			t := rawTerm
			if !caseSensitive {
				t = strings.ToLower(t)
			}
			switch {
			case n == t:
				score += 100
				nameHits++
			case strings.HasPrefix(n, t):
				score += 60
				nameHits++
			case strings.Contains(n, t):
				score += 35
				nameHits++
			case strings.Contains(r, t):
				score += 12
			default:
				if ok, _ := filepath.Match(t, n); ok {
					score += 25
					nameHits++
				} else {
					allMatch = false
				}
			}
			if !allMatch {
				break
			}
		}
		if allMatch {
			matchedAny = true
			if nameHits == len(branch) && len(branch) > 1 {
				score += 40 // strong bonus when all multi-word tokens hit the filename itself
			}
			if score > bestScore {
				bestScore = score
			}
		}
	}
	if !matchedAny {
		return false, 0
	}
	if isNoiseCachePath(fullPath) {
		bestScore -= 30
		if bestScore < 1 {
			bestScore = 1
		}
	}
	return true, bestScore
}

func buildSearchRoots(primary string, extra []string) []string {
	seen := make(map[string]struct{}, 1+len(extra))
	out := make([]string, 0, 1+len(extra))
	add := func(r string) {
		r = strings.TrimSpace(StripWindowsVerbatimPrefix(r))
		if r == "" {
			return
		}
		clean := filepath.Clean(r)
		key := strings.ToLower(clean)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, clean)
	}
	add(primary)
	for _, r := range extra {
		add(r)
	}
	return out
}

func relToAnyRoot(roots []string, p string) (string, bool) {
	for _, r := range roots {
		if IsPathInside(r, p) {
			if rel, err := filepath.Rel(r, p); err == nil && rel != "." {
				return rel, true
			}
		}
	}
	return "", false
}

// SearchFiles executes a fast multi-word/multi-root file search using Everything/Spotlight
// when possible, falling back to Go walk, and supports explicit text content search with
// extension guards and a 10s deadline budget.
func SearchFiles(ctx context.Context, opts SearchOptions) SearchResult {
	started := time.Now()
	if opts.MaxResults <= 0 || opts.MaxResults > 500 {
		opts.MaxResults = 100
	}
	if opts.FileType == "" {
		opts.FileType = "any"
	}

	roots := buildSearchRoots(opts.RootDir, opts.ExtraRoots)
	if len(roots) == 0 {
		roots = []string{"."}
	}

	needle := strings.TrimSpace(opts.Pattern)
	if needle == "" && opts.Content == "" {
		needle = strings.TrimSpace(opts.Query)
	}
	spec := parseFilePatternSpec(needle, opts.Keywords, opts.IsRegex, opts.CaseSensitive)

	wildcardExt := false
	extSet := make(map[string]struct{}, len(opts.Extensions))
	for _, e := range opts.Extensions {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "*" || e == ".*" {
			wildcardExt = true
			continue
		}
		e = strings.TrimPrefix(e, ".")
		if e != "" {
			extSet["."+e] = struct{}{}
		}
	}

	excludeSet := make(map[string]struct{})
	if opts.FilterDirs {
		for k := range defaultExcludedDirs {
			excludeSet[k] = struct{}{}
		}
	}
	for _, d := range opts.ExcludeDirs {
		d = strings.ToLower(strings.TrimSpace(d))
		if d != "" {
			excludeSet[d] = struct{}{}
		}
	}

	// Explicit content search mode
	if strings.TrimSpace(opts.Content) != "" {
		return searchFileContents(ctx, started, roots, opts, spec, extSet, wildcardExt, excludeSet)
	}

	runPass := func(allowHidden bool) ([]SearchHit, string, bool) {
		hits := make([]SearchHit, 0, 64)
		engine := "go-walk"
		nativeAuthoritative := false

		// Try native Everything / Spotlight first for non-regex queries with no maxDepth
		if !opts.IsRegex && !spec.isEmpty() && opts.MaxDepth == 0 {
			evQuery := spec.toEverythingQuery()
			if evQuery != "" {
				var nativePaths []string
				var ok bool
				if len(roots) > 1 {
					nativePaths, ok = QueryEverythingMultiRoot(ctx, roots, evQuery, opts.MaxResults*6)
				} else {
					nativePaths, ok = QueryEverything(ctx, roots[0], evQuery, opts.MaxResults*6)
				}
				if ok {
					engine = "native-index"
					nativeAuthoritative = true
					for _, p := range nativePaths {
						if opts.SensitiveGuard && IsSensitivePath(p) {
							continue
						}
						rel, inside := relToAnyRoot(roots, p)
						if !inside {
							continue
						}
						st, err := os.Stat(p)
						if err != nil {
							continue
						}
						isDir := st.IsDir()
						skipSeg := false
						segs := strings.Split(rel, string(filepath.Separator))
						for i, seg := range segs {
							if seg == "" || seg == "." {
								continue
							}
							if IsPrivateRuntimeSegment(seg) || (!allowHidden && strings.HasPrefix(seg, ".")) {
								skipSeg = true
								break
							}
							if i < len(segs)-1 || isDir {
								if _, ex := excludeSet[strings.ToLower(seg)]; ex {
									skipSeg = true
									break
								}
							}
						}
						if skipSeg {
							continue
						}
						if opts.FileType == "file" && isDir {
							continue
						}
						if opts.FileType == "dir" && !isDir {
							continue
						}
						if len(extSet) > 0 && !isDir {
							if _, ok := extSet[strings.ToLower(filepath.Ext(p))]; !ok {
								continue
							}
						}
						if !opts.ModifiedAfter.IsZero() && st.ModTime().Before(opts.ModifiedAfter) {
							continue
						}
						if !opts.ModifiedBefore.IsZero() && st.ModTime().After(opts.ModifiedBefore) {
							continue
						}
						matched, score := spec.match(st.Name(), rel, p, opts.CaseSensitive)
						if !matched {
							continue
						}
						typ := "file"
						if isDir {
							typ = "dir"
						}
						hits = append(hits, SearchHit{
							Name:  st.Name(),
							Path:  p,
							Type:  typ,
							Size:  st.Size(),
							Mtime: st.ModTime().UTC().Format(time.RFC3339),
							Score: score,
							modTs: st.ModTime().UnixNano(),
						})
					}
				}
			}
		}

		// Only fall back to go-walk when native index was unavailable (never override authoritativeZero).
		if !nativeAuthoritative {
			engine = "go-walk"
			for _, rootClean := range roots {
				rootDepth := strings.Count(rootClean, string(filepath.Separator))
				_ = filepath.WalkDir(rootClean, func(p string, d fs.DirEntry, err error) error {
					if err != nil {
						return nil
					}
					if ctx.Err() != nil {
						return filepath.SkipAll
					}
					if p == rootClean {
						return nil
					}
					name := d.Name()
					if IsPrivateRuntimeSegment(name) || (opts.SensitiveGuard && IsSensitivePath(p)) {
						if d.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					if !allowHidden && strings.HasPrefix(name, ".") {
						if d.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					if d.IsDir() {
						if _, skip := excludeSet[strings.ToLower(name)]; skip {
							return filepath.SkipDir
						}
						if opts.MaxDepth > 0 {
							depth := strings.Count(filepath.Clean(p), string(filepath.Separator)) - rootDepth
							if depth > opts.MaxDepth {
								return filepath.SkipDir
							}
						}
					}
					if opts.FileType == "file" && d.IsDir() {
						return nil
					}
					if opts.FileType == "dir" && !d.IsDir() {
						return nil
					}
					if len(extSet) > 0 && !d.IsDir() {
						if _, ok := extSet[strings.ToLower(filepath.Ext(name))]; !ok {
							return nil
						}
					}
					rel, _ := filepath.Rel(rootClean, p)
					matched, score := spec.match(name, rel, p, opts.CaseSensitive)
					if !matched {
						return nil
					}
					info, err := d.Info()
					if err != nil {
						return nil
					}
					if !opts.ModifiedAfter.IsZero() && info.ModTime().Before(opts.ModifiedAfter) {
						return nil
					}
					if !opts.ModifiedBefore.IsZero() && info.ModTime().After(opts.ModifiedBefore) {
						return nil
					}
					typ := "file"
					if d.IsDir() {
						typ = "dir"
					}
					hits = append(hits, SearchHit{
						Name:  name,
						Path:  p,
						Type:  typ,
						Size:  info.Size(),
						Mtime: info.ModTime().UTC().Format(time.RFC3339),
						Score: score,
						modTs: info.ModTime().UnixNano(),
					})
					if len(hits) >= 2000 {
						return filepath.SkipAll
					}
					return nil
				})
				if len(hits) >= 2000 || ctx.Err() != nil {
					break
				}
			}
		}
		return hits, engine, nativeAuthoritative
	}

	hits, engine, _ := runPass(opts.IncludeHidden)
	// Safe hidden fallback: if includeHidden was not explicitly false and 0 hits came back,
	// retry allowing safe hidden directories (e.g. .codex, .github) while keeping .git/.ssh/.env excluded.
	if len(hits) == 0 && !opts.IncludeHidden && !opts.ExplicitIncludeHidden && !spec.isEmpty() {
		if hiddenHits, hiddenEngine, _ := runPass(true); len(hiddenHits) > 0 {
			hits = hiddenHits
			engine = hiddenEngine
		}
	}

	sortSearchHits(hits, opts.SortBy, opts.SortOrder, spec.isMulti)

	total := len(hits)
	start := opts.Offset
	if start < 0 {
		start = 0
	}
	if start > total {
		start = total
	}
	end := start + opts.MaxResults
	if end > total {
		end = total
	}
	page := hits[start:end]
	res := SearchResult{
		Root:       roots[0],
		Engine:     engine,
		Count:      len(page),
		Total:      total,
		Offset:     start,
		Truncated:  end < total,
		DurationMs: time.Since(started).Milliseconds(),
		Entries:    page,
	}
	if len(roots) > 1 {
		res.Roots = roots
	}
	return res
}

func searchFileContents(
	ctx context.Context,
	started time.Time,
	roots []string,
	opts SearchOptions,
	spec filePatternSpec,
	extSet map[string]struct{},
	wildcardExt bool,
	excludeSet map[string]struct{},
) SearchResult {
	budgetCtx, cancel := context.WithTimeout(ctx, contentSearchBudget)
	defer cancel()

	contentNeedle := strings.TrimSpace(opts.Content)
	var contentRe *regexp.Regexp
	if opts.IsRegex {
		pat := contentNeedle
		if !opts.CaseSensitive {
			pat = "(?i)" + pat
		}
		contentRe, _ = regexp.Compile(pat)
	}
	lowerNeedle := strings.ToLower(contentNeedle)

	useDefaultExtGuard := len(extSet) == 0 && !wildcardExt && !strings.Contains(opts.Pattern, ".")
	hits := make([]SearchHit, 0, 64)
	timedOut := false

	for _, rootClean := range roots {
		rootDepth := strings.Count(rootClean, string(filepath.Separator))
		_ = filepath.WalkDir(rootClean, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if budgetCtx.Err() != nil {
				timedOut = true
				return filepath.SkipAll
			}
			if p == rootClean {
				return nil
			}
			name := d.Name()
			if IsPrivateRuntimeSegment(name) || (opts.SensitiveGuard && IsSensitivePath(p)) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !opts.IncludeHidden && strings.HasPrefix(name, ".") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if _, skip := excludeSet[strings.ToLower(name)]; skip {
					return filepath.SkipDir
				}
				if opts.MaxDepth > 0 {
					depth := strings.Count(filepath.Clean(p), string(filepath.Separator)) - rootDepth
					if depth > opts.MaxDepth {
						return filepath.SkipDir
					}
				}
				return nil
			}
			ext := strings.ToLower(filepath.Ext(name))
			if len(extSet) > 0 {
				if _, ok := extSet[ext]; !ok {
					return nil
				}
			} else if useDefaultExtGuard {
				if _, ok := DefaultContentTextExtensions[ext]; !ok {
					return nil
				}
			}
			rel, _ := filepath.Rel(rootClean, p)
			if !spec.isEmpty() {
				if ok, _ := spec.match(name, rel, p, opts.CaseSensitive); !ok {
					return nil
				}
			}
			info, err := d.Info()
			if err != nil || info.Size() > 2*1024*1024 {
				return nil
			}
			if !opts.ModifiedAfter.IsZero() && info.ModTime().Before(opts.ModifiedAfter) {
				return nil
			}
			if !opts.ModifiedBefore.IsZero() && info.ModTime().After(opts.ModifiedBefore) {
				return nil
			}
			lineNo, snippet, ok := scanFileForContent(p, contentNeedle, lowerNeedle, contentRe, opts.CaseSensitive)
			if !ok {
				return nil
			}
			hits = append(hits, SearchHit{
				Name:    name,
				Path:    p,
				Type:    "file",
				Size:    info.Size(),
				Mtime:   info.ModTime().UTC().Format(time.RFC3339),
				Snippet: snippet,
				Line:    lineNo,
				Score:   50,
				modTs:   info.ModTime().UnixNano(),
			})
			if len(hits) >= opts.MaxResults+opts.Offset+50 {
				return filepath.SkipAll
			}
			return nil
		})
		if timedOut || len(hits) >= opts.MaxResults+opts.Offset+50 {
			break
		}
	}

	sortSearchHits(hits, opts.SortBy, opts.SortOrder, false)
	total := len(hits)
	start := opts.Offset
	if start < 0 {
		start = 0
	}
	if start > total {
		start = total
	}
	end := start + opts.MaxResults
	if end > total {
		end = total
	}
	page := hits[start:end]
	res := SearchResult{
		Root:       roots[0],
		Engine:     "content-scan",
		Count:      len(page),
		Total:      total,
		Offset:     start,
		Truncated:  end < total || timedOut,
		TimedOut:   timedOut,
		DurationMs: time.Since(started).Milliseconds(),
		Entries:    page,
	}
	if len(roots) > 1 {
		res.Roots = roots
	}
	return res
}

func scanFileForContent(path, needle, lowerNeedle string, re *regexp.Regexp, caseSensitive bool) (int, string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", false
	}
	defer f.Close()

	// Quick binary check on first 512 bytes
	head := make([]byte, 512)
	n, _ := f.Read(head)
	if bytes.IndexByte(head[:n], 0) >= 0 {
		return 0, "", false
	}
	if _, err := f.Seek(0, 0); err != nil {
		return 0, "", false
	}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 8*1024), 512*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := sc.Text()
		matched := false
		if re != nil {
			matched = re.MatchString(line)
		} else if caseSensitive {
			matched = strings.Contains(line, needle)
		} else {
			matched = strings.Contains(strings.ToLower(line), lowerNeedle)
		}
		if matched {
			snip := strings.TrimSpace(line)
			if len(snip) > 200 {
				snip, _ = TruncateUTF8Bytes(snip, 200)
			}
			return lineNo, snip, true
		}
	}
	return 0, "", false
}

func sortSearchHits(hits []SearchHit, sortBy, sortOrder string, defaultRelevance bool) {
	desc := strings.ToLower(sortOrder) == "desc"
	if sortBy == "" && defaultRelevance {
		sortBy = "relevance"
	}
	switch strings.ToLower(sortBy) {
	case "mtime", "ctime":
		sort.Slice(hits, func(i, j int) bool {
			if desc {
				return hits[i].modTs > hits[j].modTs
			}
			return hits[i].modTs < hits[j].modTs
		})
	case "size":
		sort.Slice(hits, func(i, j int) bool {
			if desc {
				return hits[i].Size > hits[j].Size
			}
			return hits[i].Size < hits[j].Size
		})
	case "name":
		sort.Slice(hits, func(i, j int) bool {
			if desc {
				return strings.ToLower(hits[i].Name) > strings.ToLower(hits[j].Name)
			}
			return strings.ToLower(hits[i].Name) < strings.ToLower(hits[j].Name)
		})
	default: // relevance
		sort.Slice(hits, func(i, j int) bool {
			if hits[i].Score != hits[j].Score {
				return hits[i].Score > hits[j].Score
			}
			return hits[i].modTs > hits[j].modTs
		})
	}
}
