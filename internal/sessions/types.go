package sessions

// SessionSummary represents one discovered local AI coding session across any engine.
type SessionSummary struct {
	ID              string `json:"id"`
	AgentID         string `json:"agentId"`
	SessionID       string `json:"sessionId"`
	Engine          string `json:"engine"`
	Title           string `json:"title"`
	Cwd             string `json:"cwd"`
	Project         string `json:"project,omitempty"`
	Status          string `json:"status"` // "idle", "running", "waiting", "error"
	SupportsPush    bool   `json:"supportsPush"`
	ForegroundPush  bool   `json:"foregroundPush"`
	QueueSupported  bool   `json:"queueSupported"`
	Transport       string `json:"transport"`
	UpdatedAt       string `json:"updatedAt"`
	Preview         string `json:"preview"`
	Model           string `json:"model,omitempty"`
	FilePath        string `json:"-"`
	UpdatedAtUnixMs int64  `json:"-"`
}

// ToolCallStep describes one normalized tool invocation inside a turn.
type ToolCallStep struct {
	ID       string `json:"id,omitempty"`
	Kind     string `json:"kind"` // "thinking", "tool", "error"
	Name     string `json:"name,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Input    any    `json:"input,omitempty"`
	Output   string `json:"output,omitempty"`
	Status   string `json:"status,omitempty"` // "ok", "error", "running"
	Duration int64  `json:"durationMs,omitempty"`
}

// MessageTurn is a normalized conversation message/turn.
type MessageTurn struct {
	ID        string         `json:"id"`
	Role      string         `json:"role"` // "user", "assistant", "system"
	Text      string         `json:"text"`
	Timestamp string         `json:"timestamp,omitempty"`
	Model     string         `json:"model,omitempty"`
	Steps     []ToolCallStep `json:"steps,omitempty"`
}

// SessionDetail holds the full normalized message stream for one session.
type SessionDetail struct {
	Session  SessionSummary `json:"session"`
	Messages []MessageTurn  `json:"messages"`
	Total    int            `json:"total"`
}

// ListOptions filters discovered sessions.
type ListOptions struct {
	Engine          string
	Project         string
	Query           string
	Limit           int
	DisabledEngines map[string]struct{}
}
