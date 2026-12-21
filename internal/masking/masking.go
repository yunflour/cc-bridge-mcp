// Package masking integrates yetone/magpie's privacy redaction engine
// (internal/redact and internal/imgmask) into LocalMCP's tool pipeline.
// Outbound tool results (text, JSON, images, embedded resources) have secrets,
// personal data, and user-defined words/rules replaced with deterministic
// placeholders, while inbound tool arguments have placeholders transparently
// restored to their real local values.
package masking

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/imgmask"
	"github.com/x500x/local-mcp-go/internal/redact"
	"github.com/x500x/local-mcp-go/internal/steady"
)

const (
	ConfigFileName = "masking.json"
	maxAllow       = 200
	maxAllowLen    = 256
	maxRecords     = 200
	UnreadAction   = "unread"
)

// Settings mirrors yetone/magpie's privacy masking configuration and switches.
type Settings struct {
	Redact             bool              `json:"redact"`
	RedactShape        bool              `json:"redactShape"`
	RedactPersonal     bool              `json:"redactPersonal"`
	RedactKinds        map[string]bool   `json:"redactKinds,omitempty"`
	RedactWords        []string          `json:"redactWords,omitempty"`
	RedactWordsAnyCase bool              `json:"redactWordsAnyCase"`
	RedactWordsWhole   bool              `json:"redactWordsWhole"`
	RedactRules        []redact.Rule     `json:"redactRules,omitempty"`
	RedactActions      map[string]string `json:"redactActions,omitempty"`
	RedactAllow        []string          `json:"redactAllow,omitempty"`
	RedactImagesOff    bool              `json:"redactImagesOff"`
	RedactImagesStrict bool              `json:"redactImagesStrict"`
}

// Wanted reports whether any masking rule or word list is enabled.
func (s Settings) Wanted() bool {
	return s.Redact || s.RedactPersonal || len(s.RedactWords) > 0
}

// Clone returns a deep copy of Settings.
func (s Settings) Clone() Settings {
	out := s
	if s.RedactKinds != nil {
		out.RedactKinds = maps.Clone(s.RedactKinds)
	}
	if s.RedactWords != nil {
		out.RedactWords = slices.Clone(s.RedactWords)
	}
	if s.RedactRules != nil {
		out.RedactRules = slices.Clone(s.RedactRules)
	}
	if s.RedactActions != nil {
		out.RedactActions = maps.Clone(s.RedactActions)
	}
	if s.RedactAllow != nil {
		out.RedactAllow = slices.Clone(s.RedactAllow)
	}
	return out
}

// Hit describes one masked, warned, blocked, or unread value.
type Hit struct {
	Kind        string `json:"kind"`
	By          string `json:"by,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
	Action      string `json:"action,omitempty"`
	Head        string `json:"head,omitempty"`
	Len         int    `json:"len,omitempty"`
	Image       bool   `json:"image,omitempty"`
}

// Record stores one tool call's masking hits in memory (never written to disk).
type Record struct {
	ID        int64     `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Tool      string    `json:"tool"`
	Blocked   bool      `json:"blocked,omitempty"`
	Hits      []Hit     `json:"hits"`
}

// KindCount aggregates hits per kind for the summary view.
type KindCount struct {
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

// Summary aggregates recent masking activity in memory.
type Summary struct {
	TotalRecords int         `json:"totalRecords"`
	TotalHits    int         `json:"totalHits"`
	BlockedCount int         `json:"blockedCount"`
	Kinds        []KindCount `json:"kinds"`
}

// Manager holds live masking settings and in-memory hit records.
type Manager struct {
	mu       sync.RWMutex
	path     string
	settings Settings
	nextID   int64
	records  []Record
}

// NewManager loads masking settings from artifactDir/masking.json (falling back
// to REDACT_* environment variables when masking.json does not yet exist).
func NewManager(artifactDir string) *Manager {
	m := &Manager{}
	if strings.TrimSpace(artifactDir) != "" {
		m.path = filepath.Join(artifactDir, ConfigFileName)
		if data, err := steady.ReadFile(m.path); err == nil && len(data) > 0 {
			var st Settings
			if json.Unmarshal(data, &st) == nil {
				if normalized, nerr := normalizeSettings(st); nerr == nil {
					m.settings = normalized
					return m
				}
			}
		}
	}
	m.settings = loadFromEnv()
	return m
}

func envBool(key string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func envCSV(key string) []string {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func loadFromEnv() Settings {
	st := Settings{
		Redact:             envBool("REDACT"),
		RedactShape:        envBool("REDACT_SHAPE"),
		RedactPersonal:     envBool("REDACT_PERSONAL"),
		RedactWords:        envCSV("REDACT_WORDS"),
		RedactWordsAnyCase: envBool("REDACT_WORDS_ANY_CASE"),
		RedactWordsWhole:   envBool("REDACT_WORDS_WHOLE"),
		RedactAllow:        envCSV("REDACT_ALLOW"),
		RedactImagesOff:    envBool("REDACT_IMAGES_OFF"),
		RedactImagesStrict: envBool("REDACT_IMAGES_STRICT"),
	}
	if normalized, err := normalizeSettings(st); err == nil {
		return normalized
	}
	return st
}

// Settings returns a copy of the active masking settings.
func (m *Manager) Settings() Settings {
	if m == nil {
		return Settings{}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.settings.Clone()
}

// Wanted reports whether any masking is currently enabled.
func (m *Manager) Wanted() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.settings.Wanted()
}

// Update atomically validates, applies, and persists changes to masking settings.
func (m *Manager) Update(fn func(*Settings) error) (Settings, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.settings.Clone()
	if err := fn(&next); err != nil {
		return m.settings.Clone(), err
	}
	normalized, err := normalizeSettings(next)
	if err != nil {
		return m.settings.Clone(), err
	}
	if m.path != "" {
		if err := os.MkdirAll(filepath.Dir(m.path), 0o700); err != nil {
			return m.settings.Clone(), err
		}
		b, err := json.MarshalIndent(normalized, "", "  ")
		if err != nil {
			return m.settings.Clone(), err
		}
		if err := steady.WriteFile(m.path, append(b, '\n'), 0o600); err != nil {
			return m.settings.Clone(), err
		}
	}
	m.settings = normalized
	return m.settings.Clone(), nil
}

// Options builds redact.Options from the current settings.
func (m *Manager) Options() redact.Options {
	st := m.Settings()
	return redact.Options{
		Secrets:      st.Redact,
		Personal:     st.RedactPersonal,
		Kinds:        st.RedactKinds,
		Words:        st.RedactWords,
		WordsAnyCase: st.RedactWordsAnyCase,
		WordsWhole:   st.RedactWordsWhole,
		Rules:        st.RedactRules,
		Actions:      st.RedactActions,
		Allow:        st.RedactAllow,
		Shape:        st.RedactShape,
	}
}

// RestoreArgs recursively restores masked placeholders in incoming MCP tool arguments.
func (m *Manager) RestoreArgs(args map[string]any) map[string]any {
	if m == nil || len(args) == 0 || !m.Wanted() {
		return args
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		out[k] = restoreValue(v)
	}
	return out
}

func restoreValue(v any) any {
	switch x := v.(type) {
	case string:
		if x == "" {
			return x
		}
		return redact.Restore(x, false)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = restoreValue(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = restoreValue(val)
		}
		return out
	default:
		return v
	}
}

// MaskToolResult masks outbound MCP tool result content (text, images, embedded resources,
// structuredContent) according to current settings. If any hit triggers the "block" action
// (or an unreadable image under RedactImagesStrict), the result is replaced with an error.
func (m *Manager) MaskToolResult(toolName string, res core.ToolResult) (core.ToolResult, []Hit, bool) {
	if m == nil {
		return res, nil, false
	}
	st := m.Settings()
	if !st.Wanted() {
		return res, nil, false
	}
	o := redact.Options{
		Secrets:      st.Redact,
		Personal:     st.RedactPersonal,
		Kinds:        st.RedactKinds,
		Words:        st.RedactWords,
		WordsAnyCase: st.RedactWordsAnyCase,
		WordsWhole:   st.RedactWordsWhole,
		Rules:        st.RedactRules,
		Actions:      st.RedactActions,
		Allow:        st.RedactAllow,
		Shape:        st.RedactShape,
	}
	var hits []Hit
	o.Seen = func(h redact.Hit) {
		hits = append(hits, Hit{
			Kind:        h.Kind,
			By:          h.By,
			Placeholder: h.Placeholder,
			Action:      h.Action,
			Head:        h.Head,
			Len:         h.Len,
		})
	}

	out := res
	if len(res.Content) > 0 {
		out.Content = make([]core.ContentItem, len(res.Content))
		for i, item := range res.Content {
			cp := item
			switch cp.Type {
			case "text":
				if cp.Text != "" {
					cp.Text, _ = redact.Mask(cp.Text, o)
				}
			case "image":
				if !st.RedactImagesOff && cp.Data != "" {
					imgRes := imgmask.Mask(cp.MimeType, cp.Data, o)
					if imgRes.Unread != nil {
						hits = append(hits, Hit{Kind: "IMAGE", Action: UnreadAction, Image: true})
						if st.RedactImagesStrict {
							m.record(toolName, hits, true)
							return core.ErrorResult(fmt.Errorf("privacy masking blocked %s: image text could not be read (%v) while strict image masking is enabled", toolName, imgRes.Unread)), hits, true
						}
					} else {
						for _, h := range imgRes.Hits {
							hits = append(hits, Hit{
								Kind:        h.Kind,
								By:          h.By,
								Placeholder: h.Placeholder,
								Action:      h.Action,
								Head:        h.Head,
								Len:         h.Len,
								Image:       true,
							})
						}
						cp.MimeType = imgRes.Type
						cp.Data = imgRes.Data
					}
				}
			case "resource":
				if cp.Resource != nil && cp.Resource.Text != "" {
					rc := *cp.Resource
					rc.Text, _ = redact.Mask(rc.Text, o)
					cp.Resource = &rc
				}
			}
			out.Content[i] = cp
		}
	}
	if res.StructuredContent != nil {
		if masked, ok := maskStructured(res.StructuredContent, o).(map[string]any); ok {
			out.StructuredContent = masked
		}
	}

	var blockedKinds []string
	seenBlocked := map[string]bool{}
	for _, h := range hits {
		if h.Action == redact.Block && !seenBlocked[h.Kind] {
			seenBlocked[h.Kind] = true
			blockedKinds = append(blockedKinds, h.Kind)
		}
	}
	if len(blockedKinds) > 0 {
		m.record(toolName, hits, true)
		return core.ErrorResult(fmt.Errorf("privacy masking blocked %s output (%s)", toolName, strings.Join(blockedKinds, ", "))), hits, true
	}
	if len(hits) > 0 {
		m.record(toolName, hits, false)
	}
	return out, hits, false
}

func maskStructured(v any, o redact.Options) any {
	switch x := v.(type) {
	case string:
		if x == "" {
			return x
		}
		s, _ := redact.Mask(x, o)
		return s
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = maskStructured(item, o)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = maskStructured(val, o)
		}
		return out
	default:
		return v
	}
}

// Preview masks text under the current settings without remembering any placeholders.
// When masking is off, it previews with Secrets and Personal enabled (off=true).
func (m *Manager) Preview(text string) (out string, hits []Hit, off bool) {
	o := m.Options()
	if !o.Secrets && !o.Personal && len(o.Words) == 0 {
		o.Secrets, o.Personal, off = true, true, true
	}
	o.Seen = func(h redact.Hit) {
		hits = append(hits, Hit{
			Kind:        h.Kind,
			By:          h.By,
			Placeholder: h.Placeholder,
			Action:      h.Action,
			Head:        h.Head,
			Len:         h.Len,
		})
	}
	out = redact.Preview(text, o)
	return out, hits, off
}

// Value returns the original value for a placeholder still held in memory.
func (m *Manager) Value(placeholder string) (string, bool) {
	return redact.Value(placeholder)
}

// AllowPlaceholder looks up the original value of a placeholder in memory and adds it to RedactAllow.
func (m *Manager) AllowPlaceholder(placeholder string) (Settings, error) {
	val, ok := redact.Value(strings.TrimSpace(placeholder))
	if !ok {
		return m.Settings(), errors.New("placeholder value is no longer in memory")
	}
	return m.Update(func(st *Settings) error {
		st.RedactAllow = append(st.RedactAllow, val)
		return nil
	})
}

// ImageEngine returns the active system OCR engine name, or "" if unavailable.
func (m *Manager) ImageEngine() string {
	return imgmask.Available()
}

func (m *Manager) record(tool string, hits []Hit, blocked bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	rec := Record{
		ID:        m.nextID,
		Timestamp: time.Now(),
		Tool:      tool,
		Blocked:   blocked,
		Hits:      slices.Clone(hits),
	}
	m.records = append(m.records, rec)
	if len(m.records) > maxRecords {
		m.records = m.records[len(m.records)-maxRecords:]
	}
}

// Records returns up to limit recent masking records, newest first.
func (m *Manager) Records(limit int) []Record {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	n := len(m.records)
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]Record, 0, n)
	for i := len(m.records) - 1; i >= len(m.records)-n; i-- {
		out = append(out, m.records[i])
	}
	return out
}

// Summary aggregates hit counts across in-memory records.
func (m *Manager) Summary() Summary {
	if m == nil {
		return Summary{Kinds: []KindCount{}}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	counts := map[string]int{}
	s := Summary{TotalRecords: len(m.records), Kinds: []KindCount{}}
	for _, r := range m.records {
		if r.Blocked {
			s.BlockedCount++
		}
		for _, h := range r.Hits {
			s.TotalHits++
			counts[h.Kind]++
		}
	}
	for k, c := range counts {
		s.Kinds = append(s.Kinds, KindCount{Kind: k, Count: c})
	}
	slices.SortFunc(s.Kinds, func(a, b KindCount) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	return s
}

// ClearRecords deletes all in-memory masking records.
func (m *Manager) ClearRecords() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.records = nil
	m.mu.Unlock()
}

func normalizeSettings(st Settings) (Settings, error) {
	rules, err := redact.CheckRules(st.RedactRules)
	if err != nil {
		return Settings{}, err
	}
	st.RedactRules = rules

	actions, err := validateActions(st.RedactActions)
	if err != nil {
		return Settings{}, err
	}
	st.RedactActions = actions

	allow, err := validateAllow(st.RedactAllow)
	if err != nil {
		return Settings{}, err
	}
	st.RedactAllow = allow

	st.RedactWords = cleanWords(st.RedactWords)
	if len(st.RedactKinds) == 0 {
		st.RedactKinds = nil
	} else {
		validCat := map[string]bool{}
		for _, c := range redact.Categories {
			validCat[c.ID] = true
		}
		cleaned := map[string]bool{}
		for k, v := range st.RedactKinds {
			if validCat[k] {
				cleaned[k] = v
			}
		}
		if len(cleaned) == 0 {
			st.RedactKinds = nil
		} else {
			st.RedactKinds = cleaned
		}
	}
	return st, nil
}

func cleanWords(ws []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, w := range ws {
		w = strings.TrimSpace(w)
		if w == "" || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}

func validateActions(m map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for k, a := range m {
		k, a = strings.TrimSpace(k), strings.ToLower(strings.TrimSpace(a))
		switch a {
		case "", "mask":
			continue
		case redact.Warn, redact.Block:
		default:
			return nil, fmt.Errorf("masking action must be mask, %s or %s, not %q", redact.Warn, redact.Block, a)
		}
		if !redact.KindName(k) {
			return nil, fmt.Errorf("%q is not a valid masking kind", k)
		}
		out[k] = a
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func validateAllow(vs []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, v := range vs {
		v = strings.TrimSpace(v)
		if v == "" || seen[strings.ToLower(v)] {
			continue
		}
		if len(v) > maxAllowLen {
			return nil, fmt.Errorf("allowlist value is at most %d characters", maxAllowLen)
		}
		seen[strings.ToLower(v)] = true
		out = append(out, v)
	}
	if len(out) > maxAllow {
		return nil, fmt.Errorf("allowlist holds at most %d values", maxAllow)
	}
	return out, nil
}
