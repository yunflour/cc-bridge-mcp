//go:build windows

package core

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

const (
	genericAllDesktop   = 0x10000000
	createUnicodeEnv    = 0x00000400
	startfUseShowWindow = 0x00000001
	startfUseStdHandles = 0x00000100
	swHide              = 0
	hiddenDesktopName   = "LocalMCPHidden"
	stillActiveExitCode = 259
)

const (
	desktopReadObjects      = 0x0001
	desktopEnumerate        = 0x0040
	processQueryLimitedInfo = 0x1000
)

var (
	hiddenUser32                   = syscall.NewLazyDLL("user32.dll")
	procCreateDesktopW             = hiddenUser32.NewProc("CreateDesktopW")
	hiddenOpenDesktopW               = hiddenUser32.NewProc("OpenDesktopW")
	hiddenCloseDesktop               = hiddenUser32.NewProc("CloseDesktop")
	hiddenEnumDesktopWindows         = hiddenUser32.NewProc("EnumDesktopWindows")
	hiddenIsWindowVisible            = hiddenUser32.NewProc("IsWindowVisible")
	hiddenGetWindowThreadPID         = hiddenUser32.NewProc("GetWindowThreadProcessId")
	hiddenKernel32                 = syscall.NewLazyDLL("kernel32.dll")
	hiddenOpenProcess                = hiddenKernel32.NewProc("OpenProcess")
	hiddenQueryFullProcessImageNameW = hiddenKernel32.NewProc("QueryFullProcessImageNameW")

	hiddenDesktopOnce    sync.Once
	hiddenDesktopHandle  uintptr
	hiddenDesktopNamePtr *uint16
	hiddenSpawnMu        sync.Mutex

	defaultDesktopEnumMu   sync.Mutex
	defaultDesktopEnumPIDs map[uint32]struct{}
	defaultDesktopEnumCB   = syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		vis, _, _ := hiddenIsWindowVisible.Call(hwnd)
		if vis == 0 {
			return 1
		}
		var pid uint32
		hiddenGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if pid != 0 {
			defaultDesktopEnumPIDs[pid] = struct{}{}
		}
		return 1
	})
)

func ensureHiddenDesktop() *uint16 {
	hiddenDesktopOnce.Do(func() {
		namePtr, err := syscall.UTF16PtrFromString(hiddenDesktopName)
		if err != nil {
			return
		}
		h, _, _ := procCreateDesktopW.Call(
			uintptr(unsafe.Pointer(namePtr)),
			0,
			0,
			0,
			genericAllDesktop,
			0,
		)
		if h != 0 {
			hiddenDesktopHandle = h
			hiddenDesktopNamePtr = namePtr
		}
	})
	return hiddenDesktopNamePtr
}

func buildCommandLine(exe string, argv []string) string {
	var b strings.Builder
	b.WriteString(syscall.EscapeArg(exe))
	for _, a := range argv {
		b.WriteByte(' ')
		b.WriteString(syscall.EscapeArg(a))
	}
	return b.String()
}

func buildEnvBlock(env []string) *uint16 {
	if len(env) == 0 {
		return nil
	}
	var block []uint16
	for _, kv := range env {
		if kv == "" {
			continue
		}
		block = append(block, utf16.Encode([]rune(kv))...)
		block = append(block, 0)
	}
	block = append(block, 0)
	return &block[0]
}

// HiddenProcess represents a running process launched on the dedicated hidden Windows desktop.
type HiddenProcess struct {
	Stdin  io.WriteCloser
	Stdout io.ReadCloser
	Stderr io.ReadCloser

	mu      sync.Mutex
	proc    syscall.Handle
	closed  bool
	waitCh  chan struct{}
	exitErr error
	code    int
}

// Wait blocks until the process exits and returns its exit code.
func (p *HiddenProcess) Wait() (int, error) {
	<-p.waitCh
	return p.code, p.exitErr
}

// Kill forcibly terminates the process.
func (p *HiddenProcess) Kill() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || p.proc == 0 {
		return nil
	}
	return syscall.TerminateProcess(p.proc, 1)
}

// StartHiddenProcess launches exe with argv on a dedicated hidden Windows desktop so neither
// the process nor any grandchild can show a window or flash on the user's desktop.
func StartHiddenProcess(exe string, argv []string, cwd string, env []string, withStdin bool) (*HiddenProcess, bool, error) {
	if ShouldRunOnDefaultDesktop(exe, argv) {
		return nil, false, nil
	}
	deskPtr := ensureHiddenDesktop()
	if deskPtr == nil {
		return nil, false, nil
	}

	lookupTarget := exe
	if cwd != "" && !filepath.IsAbs(exe) && strings.ContainsAny(exe, `/\`) {
		lookupTarget = filepath.Join(cwd, exe)
	}
	resolvedExe, err := exec.LookPath(lookupTarget)
	if err != nil {
		return nil, true, err
	}

	appPtr, err := syscall.UTF16PtrFromString(resolvedExe)
	if err != nil {
		return nil, true, err
	}
	cmdLinePtr, err := syscall.UTF16PtrFromString(buildCommandLine(resolvedExe, argv))
	if err != nil {
		return nil, true, err
	}
	var cwdPtr *uint16
	if cwd != "" {
		cwdPtr, err = syscall.UTF16PtrFromString(cwd)
		if err != nil {
			return nil, true, err
		}
	}

	var stdinChild *os.File
	var stdinParent *os.File
	if withStdin {
		stdinChild, stdinParent, err = os.Pipe()
		if err != nil {
			return nil, true, err
		}
	} else {
		stdinChild, err = os.Open(os.DevNull)
		if err != nil {
			return nil, true, err
		}
	}

	outR, outW, err := os.Pipe()
	if err != nil {
		_ = stdinChild.Close()
		if stdinParent != nil {
			_ = stdinParent.Close()
		}
		return nil, true, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = stdinChild.Close()
		if stdinParent != nil {
			_ = stdinParent.Close()
		}
		_ = outR.Close()
		_ = outW.Close()
		return nil, true, err
	}

	envBlock := buildEnvBlock(env)
	flags := uint32(createNoWindow | createUnicodeEnv)

	// Serialize inheritable pipe marking + CreateProcess so concurrent spawns
	// cannot inherit each other's stdout/stderr write handles and block pipe EOF.
	hiddenSpawnMu.Lock()
	_ = syscall.SetHandleInformation(syscall.Handle(stdinChild.Fd()), syscall.HANDLE_FLAG_INHERIT, syscall.HANDLE_FLAG_INHERIT)
	_ = syscall.SetHandleInformation(syscall.Handle(outW.Fd()), syscall.HANDLE_FLAG_INHERIT, syscall.HANDLE_FLAG_INHERIT)
	_ = syscall.SetHandleInformation(syscall.Handle(errW.Fd()), syscall.HANDLE_FLAG_INHERIT, syscall.HANDLE_FLAG_INHERIT)

	si := &syscall.StartupInfo{
		Cb:         uint32(unsafe.Sizeof(syscall.StartupInfo{})),
		Desktop:    deskPtr,
		Flags:      startfUseShowWindow | startfUseStdHandles,
		ShowWindow: swHide,
		StdInput:   syscall.Handle(stdinChild.Fd()),
		StdOutput:  syscall.Handle(outW.Fd()),
		StdErr:     syscall.Handle(errW.Fd()),
	}
	var pi syscall.ProcessInformation

	err = syscall.CreateProcess(
		appPtr,
		cmdLinePtr,
		nil,
		nil,
		true,
		flags,
		envBlock,
		cwdPtr,
		si,
		&pi,
	)

	// Close child-side handles in parent immediately so pipe EOF triggers when child exits.
	_ = stdinChild.Close()
	_ = outW.Close()
	_ = errW.Close()
	hiddenSpawnMu.Unlock()

	if err != nil {
		if stdinParent != nil {
			_ = stdinParent.Close()
		}
		_ = outR.Close()
		_ = errR.Close()
		return nil, true, err
	}

	_ = syscall.CloseHandle(pi.Thread)

	hp := &HiddenProcess{
		Stdin:  stdinParent,
		Stdout: outR,
		Stderr: errR,
		proc:   pi.Process,
		waitCh: make(chan struct{}),
	}
	go func() {
		_, _ = syscall.WaitForSingleObject(pi.Process, syscall.INFINITE)
		var code uint32
		if err := syscall.GetExitCodeProcess(pi.Process, &code); err == nil && code != stillActiveExitCode {
			hp.code = int(code)
			if hp.code != 0 {
				hp.exitErr = fmt.Errorf("exit status %d", hp.code)
			}
		}
		hp.mu.Lock()
		hp.closed = true
		_ = syscall.CloseHandle(hp.proc)
		hp.proc = 0
		hp.mu.Unlock()
		close(hp.waitCh)
	}()

	return hp, true, nil
}

// RunHiddenCommand executes exe with argv on a dedicated hidden Windows desktop so neither
// the process nor any grandchild (including Start-Process, cmd /c start, or Process.Start)
// can ever show a window or flash on the user's desktop.
func RunHiddenCommand(ctx context.Context, exe string, argv []string, cwd string, env []string) (stdout, stderr string, exitCode int, timedOut bool, used bool) {
	hp, ok, err := StartHiddenProcess(exe, argv, cwd, env, false)
	if !ok {
		return "", "", 0, false, false
	}
	if err != nil {
		return "", err.Error(), 1, false, true
	}

	var outBuf, errBuf bytes.Buffer
	ioDone := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(&outBuf, hp.Stdout)
		ioDone <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(&errBuf, hp.Stderr)
		ioDone <- struct{}{}
	}()

	select {
	case <-hp.waitCh:
	case <-ctx.Done():
		_ = hp.Kill()
		<-hp.waitCh
		if ctx.Err() == context.DeadlineExceeded {
			timedOut = true
		}
	}

	// Wait briefly for stdout/stderr pipes to drain; if a detached grandchild inherited them, close read ends.
	drained := 0
	drainTimer := time.NewTimer(250 * time.Millisecond)
	defer drainTimer.Stop()
	for drained < 2 {
		select {
		case <-ioDone:
			drained++
		case <-drainTimer.C:
			_ = hp.Stdout.Close()
			_ = hp.Stderr.Close()
			for drained < 2 {
				<-ioDone
				drained++
			}
		}
	}
	_ = hp.Stdout.Close()
	_ = hp.Stderr.Close()

	if timedOut {
		exitCode = 124
	} else {
		exitCode = hp.code
	}

	return outBuf.String(), errBuf.String(), exitCode, timedOut, true
}

var shellProcessNames = map[string]struct{}{
	"cmd": {}, "powershell": {}, "pwsh": {}, "bash": {}, "sh": {}, "wsl": {}, "wslg": {},
}

var ignoredDefaultDesktopNames = map[string]struct{}{
	"cmd": {}, "powershell": {}, "pwsh": {}, "bash": {}, "sh": {}, "wsl": {}, "wslg": {},
	"conhost": {}, "windowsterminal": {}, "openconsole": {},
	"explorer": {}, "localmcp": {}, "searchhost": {}, "shellexperiencehost": {},
	"startmenuexperiencehost": {}, "textinputhost": {}, "applicationframehost": {},
	"systemsettings": {}, "taskmgr": {}, "lockapp": {}, "dwm": {}, "csrss": {},
}

func normalizeExeStem(token string) string {
	t := strings.TrimSpace(token)
	t = strings.Trim(t, `"'`)
	if t == "" {
		return ""
	}
	t = strings.TrimLeft(t, "(&")
	t = strings.TrimRight(t, ");,")
	if t == "" || strings.HasPrefix(t, "-") || strings.HasPrefix(t, "/") {
		return ""
	}
	t = strings.ReplaceAll(t, "/", `\`)
	base := strings.ToLower(filepath.Base(t))
	base = strings.TrimSuffix(base, ".exe")
	base = strings.TrimSuffix(base, ".cmd")
	base = strings.TrimSuffix(base, ".bat")
	base = strings.TrimSuffix(base, ".com")
	if len(base) < 2 {
		return ""
	}
	return base
}

func tokenizeShellStatement(stmt string) []string {
	var tokens []string
	var cur strings.Builder
	var quote byte
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(stmt); i++ {
		c := stmt[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == ' ' || c == '\t' {
			flush()
			continue
		}
		cur.WriteByte(c)
	}
	flush()
	return tokens
}

func splitShellStatements(script string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	flush := func() {
		s := strings.TrimSpace(cur.String())
		if s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	for i := 0; i < len(script); i++ {
		c := script[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			cur.WriteByte(c)
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			cur.WriteByte(c)
			continue
		}
		if c == '\n' || c == '\r' || c == ';' || c == '|' {
			flush()
			continue
		}
		if c == '&' && i+1 < len(script) && script[i+1] == '&' {
			flush()
			i++
			continue
		}
		cur.WriteByte(c)
	}
	flush()
	return out
}

func isShellLauncherPrefix(lower string) bool {
	switch lower {
	case "&", ".", "call", "start", "start-process", "saps", "invoke-item", "ii", "nohup", "env", "exec", "cmd", "cmd.exe", "powershell", "powershell.exe", "pwsh", "pwsh.exe":
		return true
	}
	return false
}

// extractTargetProcessNames extracts normalized lowercase executable stems targeted by (exe, argv).
// For direct invocations, it inspects exe itself; for shell invocations, it inspects command-position
// tokens and explicit .exe path tokens in script arguments.
func extractTargetProcessNames(exe string, argv []string) []string {
	exeStem := normalizeExeStem(exe)
	if exeStem == "" {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	add := func(stem string) {
		if stem == "" {
			return
		}
		if _, ignored := ignoredDefaultDesktopNames[stem]; ignored {
			return
		}
		if _, ok := seen[stem]; ok {
			return
		}
		seen[stem] = struct{}{}
		out = append(out, stem)
	}

	if _, isShell := shellProcessNames[exeStem]; !isShell {
		add(exeStem)
		return out
	}

	for _, arg := range argv {
		trimmed := strings.TrimSpace(arg)
		if trimmed == "" || strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "/") {
			continue
		}
		for _, stmt := range splitShellStatements(trimmed) {
			tokens := tokenizeShellStatement(stmt)
			if len(tokens) == 0 {
				continue
			}
			foundCmd := false
			for i := 0; i < len(tokens); i++ {
				tok := strings.TrimSpace(tokens[i])
				if tok == "" {
					continue
				}
				lower := strings.ToLower(strings.Trim(tok, `"'`))
				if !foundCmd {
					if isShellLauncherPrefix(lower) || strings.HasPrefix(lower, "-") || strings.HasPrefix(lower, "/") {
						continue
					}
					if strings.Contains(tok, "=") && !strings.ContainsAny(tok, `\/`) {
						continue
					}
					foundCmd = true
					add(normalizeExeStem(tok))
					continue
				}
				if strings.HasSuffix(lower, ".exe") {
					add(normalizeExeStem(tok))
				}
			}
		}
	}
	return out
}

func queryProcessImageStem(pid uint32) string {
	h, _, _ := hiddenOpenProcess.Call(processQueryLimitedInfo, 0, uintptr(pid))
	if h == 0 {
		return ""
	}
	defer syscall.CloseHandle(syscall.Handle(h))
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	r, _, _ := hiddenQueryFullProcessImageNameW.Call(h, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r == 0 || size == 0 {
		return ""
	}
	path := syscall.UTF16ToString(buf[:size])
	return normalizeExeStem(path)
}

func defaultDesktopVisibleProcessNames() map[string]struct{} {
	namePtr, err := syscall.UTF16PtrFromString("Default")
	if err != nil {
		return nil
	}
	hDesk, _, _ := hiddenOpenDesktopW.Call(uintptr(unsafe.Pointer(namePtr)), 0, 0, desktopReadObjects|desktopEnumerate)
	if hDesk == 0 {
		return nil
	}
	defer hiddenCloseDesktop.Call(hDesk)

	defaultDesktopEnumMu.Lock()
	defaultDesktopEnumPIDs = make(map[uint32]struct{})
	hiddenEnumDesktopWindows.Call(hDesk, defaultDesktopEnumCB, 0)
	pids := make([]uint32, 0, len(defaultDesktopEnumPIDs))
	for pid := range defaultDesktopEnumPIDs {
		pids = append(pids, pid)
	}
	defaultDesktopEnumPIDs = nil
	defaultDesktopEnumMu.Unlock()

	names := make(map[string]struct{}, len(pids))
	for _, pid := range pids {
		if stem := queryProcessImageStem(pid); stem != "" {
			if _, ignored := ignoredDefaultDesktopNames[stem]; !ignored {
				names[stem] = struct{}{}
			}
		}
	}
	return names
}

// ShouldRunOnDefaultDesktop returns true when any target executable invoked by (exe, argv)
// already has a visible window on the interactive Default desktop (i.e. was not hidden before).
// Newly launched executables not currently visible on Default continue to use the hidden desktop.
func ShouldRunOnDefaultDesktop(exe string, argv []string) bool {
	targets := extractTargetProcessNames(exe, argv)
	if len(targets) == 0 {
		return false
	}
	visible := defaultDesktopVisibleProcessNames()
	if len(visible) == 0 {
		return false
	}
	for _, target := range targets {
		if _, ok := visible[target]; ok {
			return true
		}
	}
	return false
}
