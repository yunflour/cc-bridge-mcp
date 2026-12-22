package tools

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
)

const (
	maxShellSessions       = 24
	maxSessionBufferBytes  = 512 * 1024
	maxSessionIdleDuration = 2 * time.Hour
)

// ShellSessionSummary describes one persistent interactive shell or background task.
type ShellSessionSummary struct {
	SessionID   string `json:"sessionId"`
	Kind        string `json:"kind"` // "interactive" or "background"
	Shell       string `json:"shell"`
	External    bool   `json:"external,omitempty"`
	PID         int    `json:"pid,omitempty"`
	Cwd         string `json:"cwd"`
	Running     bool   `json:"running"`
	Busy        bool   `json:"busy,omitempty"`
	ExitCode    *int   `json:"exitCode,omitempty"`
	OutputBytes int64  `json:"outputBytes"`
	StartedAt   string `json:"startedAt"`
	IdleSeconds int    `json:"idleSeconds"`
}

type shellSession struct {
	id         string
	kind       string // "interactive" or "background"
	shell      string
	external   bool
	startedAt  time.Time
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	releaseJob func()
	pid        int

	mu           sync.Mutex
	buf          []byte
	baseOffset   int64
	readCursor   int64
	cwd          string
	exited       bool
	exitCode     int
	pendingNonce string
	lastActive   time.Time
	notifyCh     chan struct{}
}

func (ss *shellSession) totalBytesLocked() int64 {
	return ss.baseOffset + int64(len(ss.buf))
}

func (ss *shellSession) sliceFromLocked(offset int64) string {
	if offset < ss.baseOffset {
		offset = ss.baseOffset
	}
	total := ss.totalBytesLocked()
	if offset >= total {
		return ""
	}
	rel := int(offset - ss.baseOffset)
	return string(ss.buf[rel:])
}

func (ss *shellSession) appendOutput(p []byte) {
	if len(p) == 0 {
		return
	}
	ss.mu.Lock()
	ss.buf = append(ss.buf, p...)
	if len(ss.buf) > maxSessionBufferBytes {
		drop := len(ss.buf) - maxSessionBufferBytes
		ss.buf = append([]byte(nil), ss.buf[drop:]...)
		ss.baseOffset += int64(drop)
		if ss.readCursor < ss.baseOffset {
			ss.readCursor = ss.baseOffset
		}
	}
	ss.lastActive = time.Now()
	ch := ss.notifyCh
	ss.notifyCh = make(chan struct{})
	ss.mu.Unlock()
	close(ch)
}

func (ss *shellSession) markExited(code int) {
	ss.mu.Lock()
	ss.exited = true
	ss.exitCode = code
	ss.pendingNonce = ""
	ss.lastActive = time.Now()
	ch := ss.notifyCh
	ss.notifyCh = make(chan struct{})
	ss.mu.Unlock()
	close(ch)
}

func (ss *shellSession) terminate() {
	if ss.stdin != nil {
		_ = ss.stdin.Close()
	}
	if ss.cmd != nil && ss.cmd.Process != nil {
		_ = ss.cmd.Process.Kill()
	}
	if ss.releaseJob != nil {
		ss.releaseJob()
	}
	deadline := time.Now().Add(800 * time.Millisecond)
	for time.Now().Before(deadline) {
		ss.mu.Lock()
		done := ss.exited
		ss.mu.Unlock()
		if done {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
}

type sessionStreamWriter struct {
	ss *shellSession
}

func (w sessionStreamWriter) Write(p []byte) (int, error) {
	w.ss.appendOutput(p)
	return len(p), nil
}

// ShellSessionManager manages stateful interactive shells and detached background shell tasks.
type ShellSessionManager struct {
	mu       sync.Mutex
	sessions map[string]*shellSession
	bgSeq    atomic.Int64
}

// NewShellSessionManager creates an empty ShellSessionManager.
func NewShellSessionManager() *ShellSessionManager {
	return &ShellSessionManager{
		sessions: make(map[string]*shellSession),
	}
}

// Close terminates all active persistent shells and background jobs.
func (m *ShellSessionManager) Close() {
	m.mu.Lock()
	list := make([]*shellSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		list = append(list, s)
	}
	m.sessions = make(map[string]*shellSession)
	m.mu.Unlock()
	for _, s := range list {
		s.terminate()
	}
}

func (m *ShellSessionManager) gcLocked() {
	now := time.Now()
	for id, ss := range m.sessions {
		ss.mu.Lock()
		idle := now.Sub(ss.lastActive)
		exited := ss.exited
		ss.mu.Unlock()
		if idle > maxSessionIdleDuration {
			if !exited {
				go ss.terminate()
			}
			delete(m.sessions, id)
		}
	}
	if len(m.sessions) < maxShellSessions {
		return
	}
	// Evict oldest exited session first
	var oldestID string
	var oldestTime time.Time
	for id, ss := range m.sessions {
		ss.mu.Lock()
		ex := ss.exited
		la := ss.lastActive
		ss.mu.Unlock()
		if ex && (oldestID == "" || la.Before(oldestTime)) {
			oldestID = id
			oldestTime = la
		}
	}
	if oldestID != "" {
		delete(m.sessions, oldestID)
	}
}

func randomNonceHex() string {
	var b [5]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func buildInteractiveProcess(choice core.ShellChoice) (*exec.Cmd, string) {
	switch choice.Name {
	case "pwsh", "powershell":
		preamble := "[Console]::InputEncoding = [System.Text.UTF8Encoding]::new($false); [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false); $OutputEncoding = [System.Text.UTF8Encoding]::new($false)\n"
		if runtime.GOOS == "windows" {
			return exec.Command(choice.Executable, "-NoLogo", "-NoProfile", "-WindowStyle", "Hidden", "-Command", "-"), preamble
		}
		return exec.Command(choice.Executable, "-NoLogo", "-NoProfile", "-Command", "-"), preamble
	case "cmd":
		return exec.Command(choice.Executable, "/q", "/d"), "@chcp 65001 >nul\r\n"
	case "gitbash", "bash":
		return exec.Command(choice.Executable, "--norc", "--noprofile"), ""
	case "zsh":
		return exec.Command(choice.Executable, "-f"), ""
	default:
		return exec.Command(choice.Executable), ""
	}
}

func buildInteractiveWrappedScript(shellName, userCmd, nonce string) string {
	trimmed := strings.TrimRight(userCmd, "\r\n")
	switch shellName {
	case "pwsh", "powershell":
		return fmt.Sprintf(
			"$global:LASTEXITCODE = 0\n%s\nif (-not $?) { if ($LASTEXITCODE -ne $null -and $LASTEXITCODE -ne 0) { $__cc_ec = $LASTEXITCODE } else { $__cc_ec = 1 } } elseif ($LASTEXITCODE -ne $null) { $__cc_ec = $LASTEXITCODE } else { $__cc_ec = 0 }\n[Console]::Out.WriteLine(\"`n__CC_PWD_%s__\" + (Get-Location).Path + \"__CC_ENDPWD__`n__CC_DONE_%s__\" + $__cc_ec + \"__\")\n[Console]::Out.Flush()\n",
			trimmed, nonce, nonce,
		)
	case "cmd":
		return fmt.Sprintf(
			"%s\r\necho.__CC_PWD_%s__%%CD%%__CC_ENDPWD__& call echo.__CC_DONE_%s__%%%%ERRORLEVEL%%%%__\r\n",
			trimmed, nonce, nonce,
		)
	case "gitbash":
		return fmt.Sprintf(
			"%s\n__cc_ec=$?\n__cc_pwd=$(pwd -W 2>/dev/null || pwd)\nprintf '\\n__CC_PWD_%s__%%s__CC_ENDPWD__\\n__CC_DONE_%s__%%d__\\n' \"$__cc_pwd\" \"$__cc_ec\"\n",
			trimmed, nonce, nonce,
		)
	default:
		return fmt.Sprintf(
			"%s\n__cc_ec=$?\nprintf '\\n__CC_PWD_%s__%%s__CC_ENDPWD__\\n__CC_DONE_%s__%%d__\\n' \"$(pwd)\" \"$__cc_ec\"\n",
			trimmed, nonce, nonce,
		)
	}
}

func extractInteractiveSentinel(raw, nonce string) (cleanOut, newPwd string, exitCode int, found bool) {
	donePrefix := "__CC_DONE_" + nonce + "__"
	idx := strings.Index(raw, donePrefix)
	if idx < 0 {
		return raw, "", 0, false
	}
	rest := raw[idx+len(donePrefix):]
	endDone := strings.Index(rest, "__")
	if endDone < 0 {
		return raw, "", 0, false
	}
	codeStr := strings.TrimSpace(rest[:endDone])
	exitCode, _ = strconv.Atoi(codeStr)

	before := raw[:idx]
	pwdPrefix := "__CC_PWD_" + nonce + "__"
	pwdSuffix := "__CC_ENDPWD__"
	if pIdx := strings.LastIndex(before, pwdPrefix); pIdx >= 0 {
		pRest := before[pIdx+len(pwdPrefix):]
		if sIdx := strings.Index(pRest, pwdSuffix); sIdx >= 0 {
			newPwd = normalizeInteractivePwd(pRest[:sIdx])
			before = before[:pIdx]
		}
	}
	cleanOut = strings.TrimRight(before, "\r\n")
	return cleanOut, newPwd, exitCode, true
}

func normalizeInteractivePwd(p string) string {
	p = strings.TrimSpace(p)
	if runtime.GOOS == "windows" && len(p) >= 2 && p[0] == '/' && ((p[1] >= 'a' && p[1] <= 'z') || (p[1] >= 'A' && p[1] <= 'Z')) {
		if len(p) == 2 {
			return strings.ToUpper(p[1:2]) + `:\`
		}
		if p[2] == '/' {
			return filepath.FromSlash(strings.ToUpper(p[1:2]) + ":" + p[2:])
		}
	}
	return p
}

func (m *ShellSessionManager) spawnInteractiveLocked(id string, choice core.ShellChoice, cwd string, hideWindow, external bool) (*shellSession, error) {
	cmd, initScript := buildInteractiveProcess(choice)
	if hideWindow || runtime.GOOS == "windows" {
		core.HideWindow(cmd)
	}
	cmd.Dir = cwd
	cmd.Env = core.ChildEnvironment()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	ss := &shellSession{
		id:         id,
		kind:       "interactive",
		shell:      choice.Name,
		external:   external,
		startedAt:  time.Now().UTC(),
		lastActive: time.Now(),
		cmd:        cmd,
		stdin:      stdin,
		cwd:        cwd,
		notifyCh:   make(chan struct{}),
	}
	w := sessionStreamWriter{ss: ss}
	cmd.Stdout = w
	cmd.Stderr = w
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if cmd.Process != nil {
		ss.pid = cmd.Process.Pid
	}
	release, _ := core.BindChildLifetime(cmd)
	ss.releaseJob = release
	if initScript != "" {
		_, _ = io.WriteString(stdin, initScript)
	}
	go func() {
		werr := cmd.Wait()
		code := 0
		if werr != nil {
			if ee, ok := werr.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				code = 1
			}
		}
		if release != nil {
			release()
		}
		ss.markExited(code)
	}()
	m.sessions[id] = ss
	return ss, nil
}

func (m *ShellSessionManager) spawnBackgroundLocked(id string, choice core.ShellChoice, command, cwd string, hideWindow, external bool) (*shellSession, error) {
	exe, argv := core.BuildShellCommand(choice, command)
	cmd := exec.Command(exe, argv...)
	if hideWindow || runtime.GOOS == "windows" {
		core.HideWindow(cmd)
	}
	cmd.Dir = cwd
	cmd.Env = core.ChildEnvironment()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	ss := &shellSession{
		id:         id,
		kind:       "background",
		shell:      choice.Name,
		external:   external,
		startedAt:  time.Now().UTC(),
		lastActive: time.Now(),
		cmd:        cmd,
		stdin:      stdin,
		cwd:        cwd,
		notifyCh:   make(chan struct{}),
	}
	w := sessionStreamWriter{ss: ss}
	cmd.Stdout = w
	cmd.Stderr = w
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if cmd.Process != nil {
		ss.pid = cmd.Process.Pid
	}
	release, _ := core.BindChildLifetime(cmd)
	ss.releaseJob = release
	go func() {
		werr := cmd.Wait()
		code := 0
		if werr != nil {
			if ee, ok := werr.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				code = 1
			}
		}
		if release != nil {
			release()
		}
		ss.markExited(code)
	}()
	m.sessions[id] = ss
	return ss, nil
}

var sessionIDSanitizeRe = regexp.MustCompile(`[^a-zA-Z0-9_.:-]+`)

func normalizeSessionID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = sessionIDSanitizeRe.ReplaceAllString(s, "_")
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

// HandleShellSessionDispatch handles stateful session_id execution, background=true jobs,
// and action="poll" | "send_input" | "kill" | "list_sessions" for run_shell and external_shell.
func (m *ShellSessionManager) HandleShellSessionDispatch(
	cfg *core.RuntimeConfig,
	args map[string]any,
	external bool,
	resolvedCwd string,
	choice core.ShellChoice,
) (core.ToolResult, bool) {
	action := strings.ToLower(strings.TrimSpace(strArg(args, "action")))
	sessID := normalizeSessionID(strArg(args, "session_id"))
	if sessID == "" {
		sessID = normalizeSessionID(strArg(args, "sessionId"))
	}
	isBg := boolArg(args, "background", false) || action == "start_bg"

	// Standard stateless one-shot execution when no session/background/action parameters are used
	if (action == "" || action == "exec") && sessID == "" && !isBg {
		return core.ToolResult{}, false
	}

	s := cfg.State()
	maxOut := s.MaxCommandOutputChars
	if maxOut <= 0 {
		maxOut = 20000
	}

	switch action {
	case "list_sessions", "list":
		m.mu.Lock()
		m.gcLocked()
		var list []ShellSessionSummary
		now := time.Now()
		for _, ss := range m.sessions {
			if ss.external && !external {
				continue
			}
			ss.mu.Lock()
			var ecPtr *int
			if ss.exited {
				ec := ss.exitCode
				ecPtr = &ec
			}
			list = append(list, ShellSessionSummary{
				SessionID:   ss.id,
				Kind:        ss.kind,
				Shell:       ss.shell,
				External:    ss.external,
				PID:         ss.pid,
				Cwd:         ss.cwd,
				Running:     !ss.exited,
				Busy:        !ss.exited && (ss.kind == "background" || ss.pendingNonce != ""),
				ExitCode:    ecPtr,
				OutputBytes: ss.totalBytesLocked(),
				StartedAt:   ss.startedAt.Format(time.RFC3339),
				IdleSeconds: int(now.Sub(ss.lastActive).Seconds()),
			})
			ss.mu.Unlock()
		}
		m.mu.Unlock()
		sort.Slice(list, func(i, j int) bool { return list[i].SessionID < list[j].SessionID })
		return core.JSONResult(map[string]any{
			"ok":       true,
			"count":    len(list),
			"sessions": list,
		}), true

	case "kill", "stop":
		if sessID == "" {
			return core.ErrorResult(fmt.Errorf("session_id is required for action='kill'")), true
		}
		m.mu.Lock()
		ss, ok := m.sessions[sessID]
		if ok && ss.external && !external {
			m.mu.Unlock()
			return core.ErrorResult(fmt.Errorf("session %q belongs to external_shell; call external_shell to manage it", sessID)), true
		}
		if ok {
			delete(m.sessions, sessID)
		}
		m.mu.Unlock()
		if !ok {
			return core.ErrorResult(fmt.Errorf("session not found: %s", sessID)), true
		}
		ss.terminate()
		return core.JSONResult(map[string]any{
			"ok":        true,
			"sessionId": sessID,
			"killed":    true,
			"pid":       ss.pid,
		}), true

	case "poll", "status":
		if sessID == "" {
			return core.ErrorResult(fmt.Errorf("session_id is required for action='poll'")), true
		}
		m.mu.Lock()
		ss, ok := m.sessions[sessID]
		m.mu.Unlock()
		if !ok {
			return core.ErrorResult(fmt.Errorf("session not found: %s", sessID)), true
		}
		if ss.external && !external {
			return core.ErrorResult(fmt.Errorf("session %q belongs to external_shell; call external_shell to poll it", sessID)), true
		}
		waitMs := intArg(args, "waitMs", intArg(args, "wait_ms", 0))
		if waitMs > 30000 {
			waitMs = 30000
		}
		return m.pollSession(cfg, ss, args, waitMs, maxOut), true

	case "send_input", "stdin":
		if sessID == "" {
			return core.ErrorResult(fmt.Errorf("session_id is required for action='send_input'")), true
		}
		inputStr := strArg(args, "input")
		if !external {
			if err := cfg.CheckShellInsideWorkspace(inputStr); err != nil {
				return core.ErrorResult(err), true
			}
		}
		m.mu.Lock()
		ss, ok := m.sessions[sessID]
		m.mu.Unlock()
		if !ok {
			return core.ErrorResult(fmt.Errorf("session not found: %s", sessID)), true
		}
		if ss.external && !external {
			return core.ErrorResult(fmt.Errorf("session %q belongs to external_shell; call external_shell to send input", sessID)), true
		}
		ss.mu.Lock()
		exited := ss.exited
		ss.mu.Unlock()
		if exited {
			return core.ErrorResult(fmt.Errorf("session %q has already exited", sessID)), true
		}
		if !boolArg(args, "raw_input", false) && !strings.HasSuffix(inputStr, "\n") {
			if ss.shell == "cmd" {
				inputStr += "\r\n"
			} else {
				inputStr += "\n"
			}
		}
		if _, err := io.WriteString(ss.stdin, inputStr); err != nil {
			return core.ErrorResult(fmt.Errorf("failed writing stdin to session %q: %w", sessID, err)), true
		}
		waitMs := intArg(args, "waitMs", intArg(args, "wait_ms", 1500))
		if waitMs < 50 {
			waitMs = 50
		} else if waitMs > 30000 {
			waitMs = 30000
		}
		return m.pollSession(cfg, ss, args, waitMs, maxOut), true

	case "", "exec", "start_bg":
		cmdText := strArg(args, "command")
		if strings.TrimSpace(cmdText) == "" {
			return core.ErrorResult(fmt.Errorf("command is required")), true
		}
		if !external {
			if err := cfg.CheckShellInsideWorkspace(cmdText); err != nil {
				return core.ErrorResult(err), true
			}
		}
		if isBg {
			return m.startBackgroundJob(s, sessID, choice, cmdText, resolvedCwd, external, args, maxOut), true
		}
		return m.execInInteractiveSession(cfg, s, sessID, choice, cmdText, resolvedCwd, external, args, maxOut), true

	default:
		return core.ErrorResult(fmt.Errorf("unsupported shell session action %q (expected exec, start_bg, poll, send_input, kill, or list_sessions)", action)), true
	}
}

func (m *ShellSessionManager) startBackgroundJob(
	s core.ConfigState,
	sessID string,
	choice core.ShellChoice,
	command, cwd string,
	external bool,
	args map[string]any,
	maxOut int,
) core.ToolResult {
	m.mu.Lock()
	m.gcLocked()
	if sessID == "" {
		seq := m.bgSeq.Add(1)
		sessID = fmt.Sprintf("bg_%d", seq)
	} else if existing, ok := m.sessions[sessID]; ok {
		if existing.external && !external {
			m.mu.Unlock()
			return core.ErrorResult(fmt.Errorf("session_id %q is already owned by external_shell", sessID))
		}
		existing.mu.Lock()
		stillRunning := !existing.exited
		existing.mu.Unlock()
		if stillRunning {
			m.mu.Unlock()
			return core.ErrorResult(fmt.Errorf("session_id %q is still running (poll or kill it first, or omit session_id)", sessID))
		}
		delete(m.sessions, sessID)
	}
	ss, err := m.spawnBackgroundLocked(sessID, choice, command, cwd, s.HideTaskWindows, external)
	m.mu.Unlock()
	if err != nil {
		return core.ErrorResult(err)
	}

	waitMs := intArg(args, "waitMs", intArg(args, "wait_ms", 1200))
	if waitMs < 0 {
		waitMs = 0
	} else if waitMs > 30000 {
		waitMs = 30000
	}
	if waitMs > 0 {
		deadline := time.Now().Add(time.Duration(waitMs) * time.Millisecond)
		for time.Now().Before(deadline) {
			ss.mu.Lock()
			done := ss.exited
			ch := ss.notifyCh
			ss.mu.Unlock()
			if done {
				break
			}
			select {
			case <-ch:
			case <-time.After(time.Until(deadline)):
			}
		}
	}

	ss.mu.Lock()
	out := ss.sliceFromLocked(0)
	nextOff := ss.totalBytesLocked()
	ss.readCursor = nextOff
	running := !ss.exited
	code := ss.exitCode
	pid := ss.pid
	ss.mu.Unlock()

	resp := map[string]any{
		"ok":         !(!running && code != 0),
		"sessionId":  sessID,
		"kind":       "background",
		"shell":      choice.Name,
		"pid":        pid,
		"cwd":        cwd,
		"running":    running,
		"nextOffset": nextOff,
		"stdout":     truncateOutput(out, maxOut),
	}
	if !running {
		resp["exitCode"] = code
	} else {
		resp["hint"] = "Background task is running. Poll new logs with action='poll' & session_id='" + sessID + "', send stdin with action='send_input', or stop with action='kill'."
	}
	return core.JSONResult(resp)
}

func (m *ShellSessionManager) execInInteractiveSession(
	cfg *core.RuntimeConfig,
	s core.ConfigState,
	sessID string,
	choice core.ShellChoice,
	command, requestedCwd string,
	external bool,
	args map[string]any,
	maxOut int,
) core.ToolResult {
	m.mu.Lock()
	m.gcLocked()
	ss, exists := m.sessions[sessID]
	if exists {
		if ss.external && !external {
			m.mu.Unlock()
			return core.ErrorResult(fmt.Errorf("session %q belongs to external_shell; call external_shell to use it", sessID))
		}
		ss.mu.Lock()
		dead := ss.exited || ss.kind != "interactive"
		ss.mu.Unlock()
		if dead {
			delete(m.sessions, sessID)
			exists = false
		}
	}
	if !exists {
		var err error
		ss, err = m.spawnInteractiveLocked(sessID, choice, requestedCwd, s.HideTaskWindows, external)
		if err != nil {
			m.mu.Unlock()
			return core.ErrorResult(err)
		}
	}
	m.mu.Unlock()

	// Check if a previously timed-out interactive command is still running
	ss.mu.Lock()
	if ss.pendingNonce != "" {
		rawPending := ss.sliceFromLocked(ss.readCursor)
		if _, newPwd, _, found := extractInteractiveSentinel(rawPending, ss.pendingNonce); found {
			if newPwd != "" {
				ss.cwd = newPwd
			}
			ss.pendingNonce = ""
			ss.readCursor = ss.totalBytesLocked()
		} else if !ss.exited {
			partial := ss.sliceFromLocked(ss.readCursor)
			curCwd := ss.cwd
			ss.mu.Unlock()
			return core.JSONResult(map[string]any{
				"ok":        false,
				"sessionId": sessID,
				"kind":      "interactive",
				"shell":     ss.shell,
				"cwd":       curCwd,
				"running":   true,
				"busy":      true,
				"stdout":    truncateOutput(partial, maxOut),
				"error":     "Previous command in session '" + sessID + "' is still running; use action='poll', action='send_input', or action='kill' before sending a new command.",
			})
		}
	}
	startOffset := ss.totalBytesLocked()
	ss.readCursor = startOffset
	nonce := randomNonceHex()
	wrapped := buildInteractiveWrappedScript(ss.shell, command, nonce)
	ss.mu.Unlock()

	if _, err := io.WriteString(ss.stdin, wrapped); err != nil {
		return core.ErrorResult(fmt.Errorf("failed writing to persistent shell %q: %w", sessID, err))
	}

	timeoutMs := intArg(args, "waitMs", intArg(args, "timeoutMs", s.CommandTimeoutMs))
	if timeoutMs < 200 {
		timeoutMs = 200
	} else if timeoutMs > 120000 {
		timeoutMs = 120000
	}
	deadline := time.Now().Add(time.Duration(timeoutMs) * time.Millisecond)

	for {
		ss.mu.Lock()
		chunk := ss.sliceFromLocked(startOffset)
		exited := ss.exited
		exitCode := ss.exitCode
		ch := ss.notifyCh
		ss.mu.Unlock()

		if cleanOut, newPwd, cmdExit, found := extractInteractiveSentinel(chunk, nonce); found {
			var boundaryNote string
			if newPwd != "" {
				if !external {
					if _, perr := cfg.ResolveAllowedPath(newPwd, true, "read"); perr != nil {
						// Revert unauthorized cd outside workspaceRoots in auto-approved session
						safeRoot := requestedCwd
						if ss.shell == "cmd" {
							_, _ = io.WriteString(ss.stdin, fmt.Sprintf("cd /d \"%s\"\r\n", safeRoot))
						} else if ss.shell == "gitbash" {
							_, _ = io.WriteString(ss.stdin, fmt.Sprintf("cd %q\n", filepath.ToSlash(safeRoot)))
						} else {
							_, _ = io.WriteString(ss.stdin, fmt.Sprintf("cd %q\n", safeRoot))
						}
						newPwd = safeRoot
						boundaryNote = "Directory change outside workspaceRoots was reverted; use workspace_switch or external_shell for external directories."
					}
				}
			}
			ss.mu.Lock()
			if newPwd != "" {
				ss.cwd = newPwd
			}
			curCwd := ss.cwd
			ss.readCursor = ss.totalBytesLocked()
			ss.pendingNonce = ""
			ss.mu.Unlock()

			resp := map[string]any{
				"ok":        cmdExit == 0,
				"sessionId": sessID,
				"kind":      "interactive",
				"shell":     ss.shell,
				"pid":       ss.pid,
				"cwd":       curCwd,
				"running":   true,
				"busy":      false,
				"exitCode":  cmdExit,
				"timedOut":  false,
				"stdout":    truncateOutput(cleanOut, maxOut),
				"stderr":    truncateOutput("", maxOut),
			}
			if boundaryNote != "" {
				resp["boundaryNotice"] = boundaryNote
			}
			return core.JSONResult(resp)
		}

		if exited {
			ss.mu.Lock()
			ss.readCursor = ss.totalBytesLocked()
			curCwd := ss.cwd
			ss.mu.Unlock()
			return core.JSONResult(map[string]any{
				"ok":        exitCode == 0,
				"sessionId": sessID,
				"kind":      "interactive",
				"shell":     ss.shell,
				"cwd":       curCwd,
				"running":   false,
				"busy":      false,
				"exitCode":  exitCode,
				"timedOut":  false,
				"stdout":    truncateOutput(strings.TrimRight(chunk, "\r\n"), maxOut),
				"stderr":    truncateOutput("", maxOut),
			})
		}

		rem := time.Until(deadline)
		if rem <= 0 {
			ss.mu.Lock()
			ss.pendingNonce = nonce
			partial := ss.sliceFromLocked(startOffset)
			ss.readCursor = ss.totalBytesLocked()
			curCwd := ss.cwd
			ss.mu.Unlock()
			return core.JSONResult(map[string]any{
				"ok":        true,
				"sessionId": sessID,
				"kind":      "interactive",
				"shell":     ss.shell,
				"pid":       ss.pid,
				"cwd":       curCwd,
				"running":   true,
				"busy":      true,
				"timedOut":  true,
				"stdout":    truncateOutput(partial, maxOut),
				"stderr":    truncateOutput("", maxOut),
				"hint":      "Command is still running inside persistent session '" + sessID + "'. Poll progress with action='poll', send interactive input with action='send_input', or cancel with action='kill'.",
			})
		}

		select {
		case <-ch:
		case <-time.After(rem):
		}
	}
}

func (m *ShellSessionManager) pollSession(
	cfg *core.RuntimeConfig,
	ss *shellSession,
	args map[string]any,
	waitMs int,
	maxOut int,
) core.ToolResult {
	ss.mu.Lock()
	fromOffset := ss.readCursor
	if rawOff, hasOff := args["offset"]; hasOff {
		if offInt, ok := rawOff.(float64); ok {
			fromOffset = int64(offInt)
		} else if offInt64, ok := rawOff.(int64); ok {
			fromOffset = offInt64
		} else if offI, ok := rawOff.(int); ok {
			fromOffset = int64(offI)
		}
	}
	ss.mu.Unlock()

	if waitMs > 0 {
		deadline := time.Now().Add(time.Duration(waitMs) * time.Millisecond)
		for time.Now().Before(deadline) {
			ss.mu.Lock()
			hasNew := ss.totalBytesLocked() > fromOffset
			done := ss.exited
			pNonce := ss.pendingNonce
			chunk := ss.sliceFromLocked(fromOffset)
			ch := ss.notifyCh
			ss.mu.Unlock()
			if done || (pNonce != "" && strings.Contains(chunk, "__CC_DONE_"+pNonce+"__")) || (pNonce == "" && hasNew) {
				break
			}
			select {
			case <-ch:
			case <-time.After(time.Until(deadline)):
			}
		}
	}

	ss.mu.Lock()
	delta := ss.sliceFromLocked(fromOffset)
	nextOff := ss.totalBytesLocked()
	ss.readCursor = nextOff
	running := !ss.exited
	exitCode := ss.exitCode
	pNonce := ss.pendingNonce
	var cmdExitPtr *int
	if pNonce != "" {
		if cleanDelta, newPwd, cmdEc, found := extractInteractiveSentinel(delta, pNonce); found {
			delta = cleanDelta
			if newPwd != "" {
				if ss.external {
					ss.cwd = newPwd
				} else if _, err := cfg.ResolveAllowedPath(newPwd, true, "read"); err == nil {
					ss.cwd = newPwd
				}
			}
			ss.pendingNonce = ""
			pNonce = ""
			cmdExitPtr = &cmdEc
		}
	}
	curCwd := ss.cwd
	busy := running && (ss.kind == "background" || pNonce != "")
	ss.mu.Unlock()

	resp := map[string]any{
		"ok":         true,
		"sessionId":  ss.id,
		"kind":       ss.kind,
		"shell":      ss.shell,
		"pid":        ss.pid,
		"cwd":        curCwd,
		"running":    running,
		"busy":       busy,
		"fromOffset": fromOffset,
		"nextOffset": nextOff,
		"stdout":     truncateOutput(delta, maxOut),
	}
	if !running {
		resp["exitCode"] = exitCode
	} else if cmdExitPtr != nil {
		resp["exitCode"] = *cmdExitPtr
	}
	return core.JSONResult(resp)
}
