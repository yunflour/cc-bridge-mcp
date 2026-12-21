package sessions

import (
	"fmt"
	"net/url"
	"strings"
)

const (
	defaultSessionReadLimit = 12
	maxSessionReadLimit     = 100
	defaultMaxTotalChars    = 14000
	defaultMaxMessageChars  = 2400
)

var sessionEngineAliases = map[string]string{
	"ag":            "antigravity",
	"antigravity":   "antigravity",
	"cc":            "claude",
	"claude":        "claude",
	"claude-code":   "claude",
	"cx":            "codex",
	"codex":         "codex",
	"oc":            "opencode",
	"opencode":      "opencode",
	"db":            "doubao",
	"doubao":        "doubao",
	"zb":            "zcode",
	"zcode":         "zcode",
	"wb":            "workbuddy",
	"workbuddy":     "workbuddy",
	"cb":            "codebuddy",
	"codebuddy":     "codebuddy",
	"fd":            "factory",
	"factory":       "factory",
	"factory-droid": "factory",
	"droid":         "factory",
	"gm":            "gemini",
	"gemini":        "gemini",
	"dsh":           "dsh",
	"pi":            "pi",
	"cursor":        "cursor",
	"accio":         "accio",
	"hermes":        "hermes",
	"openclaw":      "openclaw",
	"kimi":          "kimi",
	"qoder":         "qoder",
}

// NormalizeSessionReadEngine maps short prefixes/aliases to canonical engine names.
func NormalizeSessionReadEngine(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "" {
		return ""
	}
	if canonical, ok := sessionEngineAliases[clean]; ok {
		return canonical
	}
	return clean
}

// SessionReadRef represents a parsed session reference from deep link, qualified key, or bare ID.
type SessionReadRef struct {
	Raw        string `json:"raw"`
	Kind       string `json:"kind"` // "empty", "deep_link", "qualified", "bare"
	DeviceID   string `json:"deviceId,omitempty"`
	Engine     string `json:"engine,omitempty"`
	SessionID  string `json:"sessionId,omitempty"`
	SessionKey string `json:"sessionKey,omitempty"`
}

func safeQueryUnescape(s string) string {
	if dec, err := url.PathUnescape(s); err == nil {
		return dec
	}
	return s
}

func parseRemoteChatPath(pathname string) (deviceID, engine, sessionID string, ok bool) {
	cleanPath := strings.TrimRight(strings.TrimSpace(pathname), "/")
	idx := strings.Index(strings.ToLower(cleanPath), "/remote/chat/")
	if idx < 0 {
		return "", "", "", false
	}
	rest := cleanPath[idx+len("/remote/chat/"):]
	parts := strings.Split(rest, "/")
	// Format 1: /remote/chat/<deviceId>/<engine>/session/<sessionId>
	if len(parts) == 4 && strings.EqualFold(parts[2], "session") {
		dev := strings.TrimSpace(safeQueryUnescape(parts[0]))
		eng := NormalizeSessionReadEngine(safeQueryUnescape(parts[1]))
		sid := strings.TrimSpace(safeQueryUnescape(parts[3]))
		if eng != "" && sid != "" {
			return dev, eng, sid, true
		}
	}
	// Format 2: /remote/chat/<engine>/session/<sessionId>
	if len(parts) == 3 && strings.EqualFold(parts[1], "session") {
		eng := NormalizeSessionReadEngine(safeQueryUnescape(parts[0]))
		sid := strings.TrimSpace(safeQueryUnescape(parts[2]))
		if eng != "" && sid != "" {
			return "", eng, sid, true
		}
	}
	return "", "", "", false
}

// ParseSessionReadRef parses deep links (localmcp://, /remote/chat/...), <engine>:<sid> aliases, or bare session IDs.
func ParseSessionReadRef(rawRef, fallbackEngine string) SessionReadRef {
	fallbackEng := NormalizeSessionReadEngine(fallbackEngine)
	raw := strings.TrimSpace(rawRef)
	if raw == "" {
		return SessionReadRef{
			Raw:    "",
			Kind:   "empty",
			Engine: fallbackEng,
		}
	}

	urlCand := raw
	if strings.HasPrefix(strings.ToLower(urlCand), "localmcp://") {
		if outer, err := url.Parse(urlCand); err == nil {
			if inner := strings.TrimSpace(outer.Query().Get("url")); inner != "" {
				urlCand = inner
			} else if dev, eng, sid, ok := parseRemoteChatPath(outer.Path); ok {
				if eng == "" {
					eng = fallbackEng
				}
				return SessionReadRef{
					Raw:        raw,
					Kind:       "deep_link",
					DeviceID:   dev,
					Engine:     eng,
					SessionID:  sid,
					SessionKey: eng + ":" + sid,
				}
			}
		}
	}

	if strings.HasPrefix(strings.ToLower(urlCand), "http://") || strings.HasPrefix(strings.ToLower(urlCand), "https://") {
		if u, err := url.Parse(urlCand); err == nil {
			if dev, eng, sid, ok := parseRemoteChatPath(u.Path); ok {
				if eng == "" {
					eng = fallbackEng
				}
				return SessionReadRef{
					Raw:        raw,
					Kind:       "deep_link",
					DeviceID:   dev,
					Engine:     eng,
					SessionID:  sid,
					SessionKey: eng + ":" + sid,
				}
			}
		}
	}

	if dev, eng, sid, ok := parseRemoteChatPath(urlCand); ok {
		if eng == "" {
			eng = fallbackEng
		}
		return SessionReadRef{
			Raw:        raw,
			Kind:       "deep_link",
			DeviceID:   dev,
			Engine:     eng,
			SessionID:  sid,
			SessionKey: eng + ":" + sid,
		}
	}

	if colon := strings.IndexByte(raw, ':'); colon > 0 && colon < len(raw)-1 {
		prefix := strings.TrimSpace(raw[:colon])
		rest := strings.TrimSpace(raw[colon+1:])
		if eng, known := sessionEngineAliases[strings.ToLower(prefix)]; known && rest != "" {
			return SessionReadRef{
				Raw:        raw,
				Kind:       "qualified",
				Engine:     eng,
				SessionID:  rest,
				SessionKey: eng + ":" + rest,
			}
		}
	}

	key := raw
	if fallbackEng != "" {
		key = fallbackEng + ":" + raw
	}
	return SessionReadRef{
		Raw:        raw,
		Kind:       "bare",
		Engine:     fallbackEng,
		SessionID:  raw,
		SessionKey: key,
	}
}

// CleanSessionMessage is a noise-free user or assistant turn returned by session_read.
type CleanSessionMessage struct {
	Seq       int    `json:"seq"`
	Role      string `json:"role"`
	Text      string `json:"text"`
	Timestamp string `json:"timestamp,omitempty"`
	Model     string `json:"model,omitempty"`
}

// SessionReadResult is the structured payload returned by agent_notify action=session_read.
type SessionReadResult struct {
	OK            bool                  `json:"ok"`
	SessionID     string                `json:"sessionId"`
	SessionKey    string                `json:"sessionKey"`
	Engine        string                `json:"engine"`
	Title         string                `json:"title,omitempty"`
	Cwd           string                `json:"cwd,omitempty"`
	UpdatedAt     string                `json:"updatedAt,omitempty"`
	TotalMessages int                   `json:"totalMessages"`
	ReturnedCount int                   `json:"returnedCount"`
	HasOlder      bool                  `json:"hasOlder"`
	NextBefore    int                   `json:"nextBefore,omitempty"`
	Truncated     bool                  `json:"truncated,omitempty"`
	Messages      []CleanSessionMessage `json:"messages"`
}

func truncateRunes(s string, maxRunes int) (string, bool) {
	if maxRunes <= 0 {
		return s, false
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s, false
	}
	return string(runes[:maxRunes]) + "…", true
}

// ExtractCleanSessionMessages filters tool/thinking noise, enforces limit and ~14,000-char budget, and supports pagination.
func ExtractCleanSessionMessages(detail SessionDetail, limit, before int) SessionReadResult {
	if limit <= 0 {
		limit = defaultSessionReadLimit
	}
	if limit > maxSessionReadLimit {
		limit = maxSessionReadLimit
	}

	clean := make([]CleanSessionMessage, 0, len(detail.Messages))
	seq := 0
	for _, m := range detail.Messages {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		if role != "user" && role != "assistant" {
			continue
		}
		text := strings.TrimSpace(m.Text)
		if text == "" {
			continue
		}
		seq++
		clean = append(clean, CleanSessionMessage{
			Seq:       seq,
			Role:      role,
			Text:      text,
			Timestamp: m.Timestamp,
			Model:     m.Model,
		})
	}

	total := len(clean)
	filtered := clean
	if before > 0 {
		end := 0
		for end < len(clean) && clean[end].Seq < before {
			end++
		}
		filtered = clean[:end]
	}

	start := 0
	if len(filtered) > limit {
		start = len(filtered) - limit
	}
	window := filtered[start:]

	// Enforce per-message cap and total ~14,000-char budget from newest backwards.
	truncated := false
	selectedRev := make([]CleanSessionMessage, 0, len(window))
	totalChars := 0
	for i := len(window) - 1; i >= 0; i-- {
		msg := window[i]
		txt, wasCut := truncateRunes(msg.Text, defaultMaxMessageChars)
		if wasCut {
			truncated = true
		}
		msg.Text = txt
		msgLen := len([]rune(msg.Text))
		if len(selectedRev) > 0 && totalChars+msgLen > defaultMaxTotalChars {
			truncated = true
			break
		}
		if totalChars+msgLen > defaultMaxTotalChars {
			rem := defaultMaxTotalChars - totalChars
			if rem < 200 {
				rem = 200
			}
			msg.Text, _ = truncateRunes(msg.Text, rem)
			truncated = true
		}
		totalChars += len([]rune(msg.Text))
		selectedRev = append(selectedRev, msg)
	}

	// Reverse back into chronological order.
	selected := make([]CleanSessionMessage, len(selectedRev))
	for i := range selectedRev {
		selected[i] = selectedRev[len(selectedRev)-1-i]
	}

	hasOlder := false
	nextBefore := 0
	if len(selected) > 0 && selected[0].Seq > 1 {
		hasOlder = true
		nextBefore = selected[0].Seq
	}

	return SessionReadResult{
		OK:            true,
		SessionID:     detail.Session.SessionID,
		SessionKey:    detail.Session.ID,
		Engine:        detail.Session.Engine,
		Title:         detail.Session.Title,
		Cwd:           detail.Session.Cwd,
		UpdatedAt:     detail.Session.UpdatedAt,
		TotalMessages: total,
		ReturnedCount: len(selected),
		HasOlder:      hasOlder,
		NextBefore:    nextBefore,
		Truncated:     truncated,
		Messages:      selected,
	}
}

// ResolveAndReadSession resolves a session reference (deep link, <engine>:<id>, alias prefix, or bare ID)
// against the local session index and returns clean paginated conversation turns.
func (idx *Index) ResolveAndReadSession(target, engine string, limit, before int) (SessionReadResult, error) {
	ref := ParseSessionReadRef(target, engine)
	if ref.Kind == "empty" || ref.SessionID == "" {
		return SessionReadResult{}, fmt.Errorf("to_agent (session reference) is required for session_read")
	}

	all, _ := idx.List(ListOptions{Engine: ref.Engine, Limit: maxTotalSessions})
	var exactMatches []SessionSummary
	var prefixMatches []SessionSummary
	wantLower := strings.ToLower(ref.SessionID)
	wantKeyLower := strings.ToLower(ref.SessionKey)

	for _, s := range all {
		sidLower := strings.ToLower(s.SessionID)
		idLower := strings.ToLower(s.ID)
		agentLower := strings.ToLower(s.AgentID)
		if idLower == wantKeyLower || sidLower == wantLower || agentLower == wantKeyLower {
			exactMatches = append(exactMatches, s)
			continue
		}
		if strings.HasPrefix(sidLower, wantLower) || strings.HasSuffix(sidLower, wantLower) {
			prefixMatches = append(prefixMatches, s)
		}
	}

	matches := exactMatches
	if len(matches) == 0 {
		matches = prefixMatches
	}
	if len(matches) == 0 {
		return SessionReadResult{}, fmt.Errorf("session not found: %s", target)
	}
	if len(matches) > 1 {
		var keys []string
		for i, m := range matches {
			if i >= 5 {
				break
			}
			keys = append(keys, m.ID)
		}
		return SessionReadResult{}, fmt.Errorf("ambiguous session reference %q; specify one of: %s", target, strings.Join(keys, ", "))
	}

	detail := ReadSessionDetail(matches[0], 500)
	return ExtractCleanSessionMessages(detail, limit, before), nil
}
