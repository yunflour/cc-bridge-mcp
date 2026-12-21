package agents

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/sessions"
)

// RegisteredAgent represents an explicitly registered external or local agent.
type RegisteredAgent struct {
	AgentID      string   `json:"agentId"`
	Aliases      []string `json:"aliases"`
	Engine       string   `json:"engine"`
	Role         string   `json:"role"`
	Workspace    string   `json:"workspace"`
	DeliveryMode string   `json:"deliveryMode"`
	TargetID     string   `json:"targetId"`
	Status       string   `json:"status"`
	RegisteredAt string   `json:"registeredAt"`
	LastSeenAt   string   `json:"lastSeenAt"`
	ExpiresAt    string   `json:"expiresAt"`
}

// DispatchedTask tracks a background or synchronous task dispatched to an engine.
type DispatchedTask struct {
	TaskID     string `json:"taskId"`
	Engine     string `json:"engine"`
	Target     string `json:"target,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	Title     string `json:"title,omitempty"`
	Cwd        string `json:"cwd"`
	Prompt     string `json:"prompt"`
	Status     string `json:"status"` // "queued", "running", "completed", "failed", "cancelled", "input_required"
	Output     string `json:"output"`
	Error      string `json:"error,omitempty"`
	CreatedAt  string `json:"createdAt"`
	UpdatedAt  string `json:"updatedAt"`
	cancelFn   context.CancelFunc
}

// InboxMessage represents a cross-agent notification message.
type InboxMessage struct {
	ID        string `json:"id"`
	FromAgent string `json:"fromAgent"`
	ToAgent   string `json:"toAgent"`
	TaskID    string `json:"taskId,omitempty"`
	Title     string `json:"title,omitempty"`
	Message   string `json:"message"`
	Read      bool   `json:"read"`
	CreatedAt string `json:"createdAt"`
}

// DispatchOptions defines inputs for Dispatch.
type DispatchOptions struct {
	Prompt      string
	Engine      string
	Target      string
	Cwd         string
	Model       string
	Title       string
	Preset      string
	FromAgent   string
	NewSession  bool
	Interrupt   bool
	WaitSeconds int
}

// Hub coordinates multi-engine discovery, project registry, task dispatch, and cross-agent inbox.
type Hub struct {
	config       *core.RuntimeConfig
	sessionIndex *sessions.Index

	mu                 sync.RWMutex
	registeredAgents   map[string]*RegisteredAgent
	registeredProjects []string
	tasks              map[string]*DispatchedTask
	inbox              []InboxMessage
}

// NewHub initializes an AgentHub backed by artifactDir.
func NewHub(config *core.RuntimeConfig, sessionIndex *sessions.Index) *Hub {
	h := &Hub{
		config:           config,
		sessionIndex:     sessionIndex,
		registeredAgents: make(map[string]*RegisteredAgent),
		tasks:            make(map[string]*DispatchedTask),
		inbox:            make([]InboxMessage, 0),
	}
	h.loadState()
	return h
}

func (h *Hub) stateFilePath() string {
	return filepath.Join(h.config.State().ArtifactDir, "agent-hub-state.json")
}

func (h *Hub) loadState() {
	b, err := os.ReadFile(h.stateFilePath())
	if err != nil {
		return
	}
	var saved struct {
		RegisteredAgents   map[string]*RegisteredAgent `json:"registeredAgents"`
		RegisteredProjects []string                    `json:"registeredProjects"`
		Inbox              []InboxMessage              `json:"inbox"`
	}
	if json.Unmarshal(b, &saved) == nil {
		if saved.RegisteredAgents != nil {
			h.registeredAgents = saved.RegisteredAgents
		}
		h.registeredProjects = saved.RegisteredProjects
		h.inbox = saved.Inbox
	}
}

func (h *Hub) saveStateLocked() {
	payload := map[string]any{
		"registeredAgents":   h.registeredAgents,
		"registeredProjects": h.registeredProjects,
		"inbox":              h.inbox,
	}
	if data, err := json.MarshalIndent(payload, "", "  "); err == nil {
		_ = os.MkdirAll(h.config.State().ArtifactDir, 0o700)
		_ = os.WriteFile(h.stateFilePath(), data, 0o600)
	}
}

func newID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}

// SessionIndex exposes the underlying session index.
func (h *Hub) SessionIndex() *sessions.Index {
	return h.sessionIndex
}

// ListOverview implements agent_list.
func (h *Hub) ListOverview(engineFilter, projectFilter string, limit int) map[string]any {
	if limit <= 0 || limit > 30 {
		limit = 20
	}
	s := h.config.State()
	disabledMap := make(map[string]struct{}, len(s.DisabledSessionEngines))
	for _, e := range s.DisabledSessionEngines {
		disabledMap[e] = struct{}{}
	}
	allSessions, totalSessions := h.sessionIndex.List(sessions.ListOptions{
		Engine:          engineFilter,
		Project:         projectFilter,
		DisabledEngines: disabledMap,
	})
	counts := make(map[string]int)
	for _, sess := range allSessions {
		counts[sess.Engine]++
	}
	engines := DetectEngines(counts)

	h.mu.RLock()
	regProjects := append([]string(nil), h.registeredProjects...)
	regAgents := make([]*RegisteredAgent, 0, len(h.registeredAgents))
	for _, a := range h.registeredAgents {
		cp := *a
		regAgents = append(regAgents, &cp)
	}
	recentTasks := make([]map[string]any, 0, len(h.tasks))
	for _, t := range h.tasks {
		recentTasks = append(recentTasks, map[string]any{
			"taskId":     t.TaskID,
			"engine":     t.Engine,
			"title":      t.Title,
			"cwd":        t.Cwd,
			"status":    t.Status,
			"updatedAt": t.UpdatedAt,
		})
	}
	h.mu.RUnlock()

	projects := DiscoverProjects(s.AllowedRoots, allSessions, regProjects)
	shownSessions := allSessions
	if len(shownSessions) > limit {
		shownSessions = shownSessions[:limit]
	}

	return map[string]any{
		"ok":                 true,
		"engines":            engines,
		"projects":           projects,
		"registered":         regAgents,
		"discoveredSessions": shownSessions,
		"totalSessions":      totalSessions,
		"sessionsTruncated":  totalSessions > len(shownSessions),
		"recentTasks":       recentTasks,
		"totalTasks":        len(recentTasks),
	}
}

// QuotaOverview returns engine availability & quota metrics for /__local_admin/quota and /admin.
func (h *Hub) QuotaOverview() map[string]any {
	h.mu.RLock()
	totalTasks := len(h.tasks)
	runningTasks := 0
	for _, t := range h.tasks {
		if t.Status == "running" || t.Status == "queued" {
			runningTasks++
		}
	}
	regAgents := len(h.registeredAgents)
	h.mu.RUnlock()
	return map[string]any{
		"updatedAt":        time.Now().UTC().Format(time.RFC3339),
		"engines":          DetectEngines(h.sessionIndex.CountsByEngine()),
		"totalTasks":       totalTasks,
		"runningTasks":     runningTasks,
		"registeredAgents": regAgents,
	}
}

// RegisterAgent registers or renews an agent entry.
func (h *Hub) RegisterAgent(id, engine, role, workspace, deliveryMode, targetID, status string, aliases []string, ttlSeconds int) *RegisteredAgent {
	if ttlSeconds <= 0 {
		ttlSeconds = 86400
	}
	if deliveryMode == "" {
		deliveryMode = "inbox"
	}
	if status == "" {
		status = "idle"
	}
	now := time.Now().UTC()
	ag := &RegisteredAgent{
		AgentID:      id,
		Aliases:      aliases,
		Engine:       engine,
		Role:         role,
		Workspace:    workspace,
		DeliveryMode: deliveryMode,
		TargetID:     targetID,
		Status:       status,
		RegisteredAt: now.Format(time.RFC3339),
		LastSeenAt:   now.Format(time.RFC3339),
		ExpiresAt:    now.Add(time.Duration(ttlSeconds) * time.Second).Format(time.RFC3339),
	}
	h.mu.Lock()
	h.registeredAgents[id] = ag
	h.saveStateLocked()
	h.mu.Unlock()
	return ag
}

// RegisterProject adds a project path to the persistent project registry.
func (h *Hub) RegisterProject(path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	clean := filepath.Clean(path)
	if !containsStr(h.registeredProjects, clean) {
		h.registeredProjects = append(h.registeredProjects, clean)
		h.saveStateLocked()
	}
}

// Dispatch launches a task against a local CLI coding engine (claude, codex, opencode, gemini, etc.).
func (h *Hub) Dispatch(opts DispatchOptions) (*DispatchedTask, error) {
	if strings.TrimSpace(opts.Prompt) == "" {
		return nil, fmt.Errorf("prompt is required")
	}
	engine := strings.ToLower(strings.TrimSpace(opts.Engine))
	sessionID := ""
	if opts.Target != "" && strings.Contains(opts.Target, ":") {
		parts := strings.SplitN(opts.Target, ":", 2)
		if engine == "" {
			engine = strings.ToLower(parts[0])
		}
		sessionID = parts[1]
	}
	if engine == "" {
		// Pick first available push-capable engine
		for _, eng := range DetectEngines(nil) {
			if eng.Available && eng.SupportsPush {
				engine = eng.Engine
				break
			}
		}
	}
	if engine == "" {
		return nil, fmt.Errorf("no available local coding agent engine found")
	}

	cwd := opts.Cwd
	if cwd == "" {
		roots := h.config.State().AllowedRoots
		if len(roots) > 0 {
			cwd = roots[0]
		} else {
			cwd = h.config.State().Cwd
		}
	}

	taskID := newID("task")
	if sessionID == "" {
		sessionID = taskID
	}
	now := time.Now().UTC().Format(time.RFC3339)
	title := opts.Title
	if title == "" {
		title = opts.Prompt
		if len([]rune(title)) > 64 {
			title = string([]rune(title)[:64]) + "..."
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	task := &DispatchedTask{
		TaskID:     taskID,
		Engine:     engine,
		Target:     opts.Target,
		SessionID: sessionID,
		Title:     title,
		Cwd:        cwd,
		Prompt:     opts.Prompt,
		Status:     "running",
		CreatedAt:  now,
		UpdatedAt:  now,
		cancelFn:   cancel,
	}

	h.mu.Lock()
	if len(h.tasks) >= 32 {
		var oldestID, oldestAt string
		for id, t := range h.tasks {
			if t.Status == "running" || t.Status == "queued" {
				continue
			}
			if oldestID == "" || t.UpdatedAt < oldestAt {
				oldestID = id
				oldestAt = t.UpdatedAt
			}
		}
		if oldestID != "" {
			delete(h.tasks, oldestID)
		}
	}
	h.tasks[taskID] = task
	h.mu.Unlock()

	const maxTaskOutputBytes = 256 * 1024
	hideTaskWindows := true
	if h.config != nil {
		hideTaskWindows = h.config.State().HideTaskWindows
	}
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		defer cancel()
		out, err := runEngineCommand(ctx, engine, cwd, opts.Prompt, sessionID, opts.Model, opts.NewSession, hideTaskWindows, func(chunk string) {
			if chunk == "" {
				return
			}
			h.mu.Lock()
			task.Output = core.TrimUTF8TailBytes(task.Output+chunk, maxTaskOutputBytes)
			task.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			h.mu.Unlock()
		})
		h.mu.Lock()
		if out != "" && task.Output == "" {
			task.Output = core.TrimUTF8TailBytes(out, maxTaskOutputBytes)
		}
		task.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		if ctx.Err() == context.Canceled {
			task.Status = "cancelled"
		} else if err != nil {
			task.Status = "failed"
			task.Error = err.Error()
		} else {
			task.Status = "completed"
		}
		h.mu.Unlock()
	}()

	if opts.WaitSeconds > 0 {
		if opts.WaitSeconds > 20 {
			opts.WaitSeconds = 20
		}
		select {
		case <-doneCh:
		case <-time.After(time.Duration(opts.WaitSeconds) * time.Second):
		}
	}

	h.mu.RLock()
	cp := *task
	h.mu.RUnlock()
	return &cp, nil
}

func extractStreamText(line string) string {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "{") {
		return line + "\n"
	}
	var obj map[string]any
	if json.Unmarshal([]byte(trimmed), &obj) != nil {
		return line + "\n"
	}
	// Unwrap nested DSH / ACP event envelopes: { "event": { "type": ..., "data": { ... } } }
	if ev, ok := obj["event"].(map[string]any); ok {
		if data, ok := ev["data"].(map[string]any); ok {
			obj = data
		} else {
			obj = ev
		}
	}
	// Claude / Gemini / Codex / OpenCode / Doubao / DSH / ACP JSONL event normalization
	if delta, ok := obj["delta"].(map[string]any); ok {
		if t, ok := delta["text"].(string); ok && t != "" {
			return t
		}
	}
	if t, ok := obj["text"].(string); ok && t != "" {
		return t + "\n"
	}
	if t, ok := obj["result"].(string); ok && t != "" {
		return t + "\n"
	}
	if msg, ok := obj["message"].(map[string]any); ok {
		if s, ok := msg["content"].(string); ok && s != "" {
			return s + "\n"
		}
		if arr, ok := msg["content"].([]any); ok {
			var sb strings.Builder
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok {
					if t, ok := m["text"].(string); ok {
						sb.WriteString(t)
					}
				}
			}
			if sb.Len() > 0 {
				return sb.String() + "\n"
			}
		}
	}
	if item, ok := obj["item"].(map[string]any); ok {
		if t, ok := item["text"].(string); ok && t != "" {
			return t + "\n"
		}
	}
	return ""
}

func runEngineCommand(ctx context.Context, engine, cwd, prompt, sessionID, model string, newSession, hideTaskWindows bool, onChunk func(string)) (string, error) {
	var bin string
	var args []string
	jsonStream := false
	switch engine {
	case "claude":
		bin = lookBinary("claude")
		args = []string{"-p", prompt, "--output-format", "stream-json", "--verbose"}
		jsonStream = true
		if !newSession && sessionID != "" && !strings.HasPrefix(sessionID, "task_") {
			args = append(args, "--resume", sessionID)
		}
		if model != "" {
			args = append(args, "--model", model)
		}
	case "codex":
		bin = lookBinary("codex")
		args = []string{"exec", "--json", prompt}
		jsonStream = true
		if model != "" {
			args = append(args, "--model", model)
		}
	case "opencode":
		bin = lookBinary("opencode")
		args = []string{"run", "--format", "json", prompt}
		jsonStream = true
		if model != "" {
			args = append(args, "-m", model)
		}
	case "gemini":
		bin = lookBinary("gemini")
		args = []string{"-p", prompt, "--output-format", "stream-json"}
		jsonStream = true
		if model != "" {
			args = append(args, "-m", model)
		}
	case "workbuddy", "codebuddy":
		bin = lookBinary("codebuddy", "workbuddy")
		args = []string{"-p", prompt}
		if model != "" {
			args = append(args, "--model", model)
		}
	case "zcode":
		bin = lookBinary("zcode")
		args = []string{"-p", prompt}
	case "kimi":
		bin = lookBinary("kimi")
		args = []string{"-p", prompt}
	case "pi":
		bin = lookBinary("pi")
		args = []string{"-p", prompt}
		if model != "" {
			args = append(args, "--model", model)
		}
	case "dsh":
		bin = lookBinary("dsh")
		args = []string{"-p", prompt}
	case "doubao":
		bin = lookBinary("doubao")
		safePrompt := prompt
		if strings.TrimSpace(safePrompt) == "-" {
			safePrompt = " -"
		}
		args = []string{"-p", safePrompt, "--output-format", "stream-json"}
		jsonStream = true
		if !newSession && sessionID != "" && !strings.HasPrefix(sessionID, "task_") {
			args = append(args, "--resume", sessionID)
		}
		if model != "" {
			args = append(args, "--model", model)
		}
	case "qoder":
		bin = lookBinary("qodercli", "qoder")
		args = []string{"-p", prompt}
	default:
		return "", fmt.Errorf("unsupported agent engine %q", engine)
	}
	if bin == "" {
		return "", fmt.Errorf("engine %q CLI binary not found in PATH", engine)
	}
	var (
		cmd    *exec.Cmd
		hidden *core.HiddenProcess
		stdout io.ReadCloser
		stderr io.ReadCloser
		err    error
	)
	if hideTaskWindows {
		if hp, used, herr := core.StartHiddenProcess(bin, args, cwd, core.BuildSilentCLIEnv(nil), false); used {
			if herr != nil {
				return "", herr
			}
			hidden = hp
			stdout = hp.Stdout
			stderr = hp.Stderr
		}
	}
	if hidden == nil {
		cmd = exec.CommandContext(ctx, bin, args...)
		if hideTaskWindows {
			core.HideWindow(cmd)
		}
		cmd.Dir = cwd
		cmd.Env = core.BuildSilentCLIEnv(nil)
		stdout, _ = cmd.StdoutPipe()
		stderr, _ = cmd.StderrPipe()
		if err = cmd.Start(); err != nil {
			return "", err
		}
	}
	var cancelStop chan struct{}
	if hidden != nil {
		cancelStop = make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				_ = hidden.Kill()
			case <-cancelStop:
			}
		}()
	}
	var all strings.Builder
	var outMu sync.Mutex
	readPipe := func(r io.Reader, isJSON bool) {
		if r == nil {
			return
		}
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 4*1024), 4*1024*1024)
		for sc.Scan() {
			line := sc.Text()
			chunk := line + "\n"
			if isJSON {
				chunk = extractStreamText(line)
			}
			if chunk == "" {
				continue
			}
			outMu.Lock()
			all.WriteString(chunk)
			outMu.Unlock()
			if onChunk != nil {
				onChunk(chunk)
			}
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); readPipe(stdout, jsonStream) }()
	go func() { defer wg.Done(); readPipe(stderr, false) }()
	if hidden != nil {
		_, err = hidden.Wait()
		close(cancelStop)
		wgDone := make(chan struct{})
		go func() {
			wg.Wait()
			close(wgDone)
		}()
		select {
		case <-wgDone:
		case <-time.After(250 * time.Millisecond):
		}
		_ = stdout.Close()
		_ = stderr.Close()
		<-wgDone
	} else {
		wg.Wait()
		err = cmd.Wait()
	}
	return all.String(), err
}

// GetOrUpdateTask implements agent_result (get, cancel, complete, fail, input_required).
func (h *Hub) GetOrUpdateTask(taskID, action, resultText, message string, outputCursor, maxChars int) (map[string]any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	task, ok := h.tasks[taskID]
	if !ok {
		return nil, fmt.Errorf("task not found: %s", taskID)
	}
	switch action {
	case "cancel":
		if task.cancelFn != nil {
			task.cancelFn()
		}
		task.Status = "cancelled"
		task.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	case "complete":
		task.Status = "completed"
		if resultText != "" {
			task.Output = resultText
		}
		task.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	case "fail":
		task.Status = "failed"
		task.Error = message
		task.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	case "input_required":
		task.Status = "input_required"
		if message != "" {
			task.Output += "\n" + message
		}
		task.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}

	out := task.Output
	if outputCursor > 0 && outputCursor < len(out) {
		for outputCursor < len(out) && !utf8.RuneStart(out[outputCursor]) {
			outputCursor++
		}
		out = out[outputCursor:]
	} else if outputCursor >= len(out) {
		out = ""
	}
	if maxChars > 0 {
		out, _ = core.TruncateUTF8Bytes(out, maxChars)
	}
	return map[string]any{
		"ok":           true,
		"taskId":       task.TaskID,
		"engine":       task.Engine,
		"status":       task.Status,
		"sessionId":    task.SessionID,
		"output":       out,
		"outputLength": len(task.Output),
		"error":        task.Error,
		"updatedAt":    task.UpdatedAt,
	}, nil
}

// NotifySend appends a message to the cross-agent inbox.
func (h *Hub) NotifySend(fromAgent, toAgent, taskID, title, message string) InboxMessage {
	msg := InboxMessage{
		ID:        newID("msg"),
		FromAgent: fromAgent,
		ToAgent:   toAgent,
		TaskID:    taskID,
		Title:     title,
		Message:   message,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	h.mu.Lock()
	h.inbox = append(h.inbox, msg)
	if len(h.inbox) > 500 {
		h.inbox = h.inbox[len(h.inbox)-500:]
	}
	h.saveStateLocked()
	h.mu.Unlock()
	return msg
}

// NotifyInbox reads messages for toAgent.
func (h *Hub) NotifyInbox(toAgent string, includeRead, markRead bool, limit int) []InboxMessage {
	if limit <= 0 {
		limit = 50
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]InboxMessage, 0)
	for i := range h.inbox {
		m := &h.inbox[i]
		if toAgent != "" && m.ToAgent != "" && m.ToAgent != toAgent {
			continue
		}
		if !includeRead && m.Read {
			continue
		}
		out = append(out, *m)
		if markRead {
			m.Read = true
		}
		if len(out) >= limit {
			break
		}
	}
	if markRead {
		h.saveStateLocked()
	}
	return out
}

// ReadSession resolves a session reference (deep link, <engine>:<id>, alias prefix, or bare ID)
// and returns clean paginated user/assistant turns without tool/thinking noise.
func (h *Hub) ReadSession(target, engine string, limit, before int) (sessions.SessionReadResult, error) {
	if h.sessionIndex == nil {
		return sessions.SessionReadResult{}, fmt.Errorf("session index is not initialized")
	}
	return h.sessionIndex.ResolveAndReadSession(target, engine, limit, before)
}
