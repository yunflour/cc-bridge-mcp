//go:build windows

package core

import (
	"bufio"
	"context"
	"io"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

var (
	testUser32             = syscall.NewLazyDLL("user32.dll")
	testOpenDesktopW       = testUser32.NewProc("OpenDesktopW")
	testCloseDesktop       = testUser32.NewProc("CloseDesktop")
	testEnumDesktopWindows = testUser32.NewProc("EnumDesktopWindows")
	testIsWindowVisible    = testUser32.NewProc("IsWindowVisible")
	testGetWindowTextW     = testUser32.NewProc("GetWindowTextW")
	testGetClassNameW      = testUser32.NewProc("GetClassNameW")
	testGetWindowThreadPID = testUser32.NewProc("GetWindowThreadProcessId")
)

type testWinInfo struct {
	hwnd  uintptr
	pid   uint32
	class string
	title string
}

var (
	testSnapMu  sync.Mutex
	testSnapOut map[uintptr]testWinInfo
	testSnapCB  = syscall.NewCallback(func(hwnd uintptr, lparam uintptr) uintptr {
		vis, _, _ := testIsWindowVisible.Call(hwnd)
		if vis == 0 {
			return 1
		}
		var pid uint32
		testGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		clsBuf := make([]uint16, 256)
		nCls, _, _ := testGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&clsBuf[0])), 256)
		ttlBuf := make([]uint16, 256)
		nTtl, _, _ := testGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&ttlBuf[0])), 256)
		testSnapOut[hwnd] = testWinInfo{
			hwnd:  hwnd,
			pid:   pid,
			class: syscall.UTF16ToString(clsBuf[:nCls]),
			title: syscall.UTF16ToString(ttlBuf[:nTtl]),
		}
		return 1
	})
)

func snapshotDefaultWindows(hDesk uintptr) map[uintptr]testWinInfo {
	testSnapMu.Lock()
	defer testSnapMu.Unlock()
	testSnapOut = make(map[uintptr]testWinInfo)
	testEnumDesktopWindows.Call(hDesk, testSnapCB, 0)
	return testSnapOut
}

func watchDefaultPopups(t *testing.T, stop <-chan struct{}) func() []testWinInfo {
	t.Helper()
	namePtr, _ := syscall.UTF16PtrFromString("Default")
	hDesk, _, err := testOpenDesktopW.Call(uintptr(unsafe.Pointer(namePtr)), 0, 0, 0x0041)
	if hDesk == 0 {
		t.Skipf("OpenDesktopW(Default) unavailable: %v", err)
	}
	baseline := snapshotDefaultWindows(hDesk)

	var mu sync.Mutex
	seen := make(map[uintptr]testWinInfo)
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer testCloseDesktop.Call(hDesk)
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			cur := snapshotDefaultWindows(hDesk)
			mu.Lock()
			for hw, info := range cur {
				if _, ok := baseline[hw]; !ok {
					if _, already := seen[hw]; !already {
						seen[hw] = info
					}
				}
			}
			mu.Unlock()
			time.Sleep(5 * time.Millisecond)
		}
	}()

	return func() []testWinInfo {
		<-done
		mu.Lock()
		defer mu.Unlock()
		out := make([]testWinInfo, 0, len(seen))
		for _, v := range seen {
			out = append(out, v)
		}
		return out
	}
}

func TestRunHiddenCommandNoDefaultDesktopPopup(t *testing.T) {
	cases := []struct {
		name   string
		shell  string
		script string
		expect string
	}{
		{"pwsh", "pwsh", "Write-Output 'ok_pwsh'", "ok_pwsh"},
		{"cmd_grandchild_start", "cmd", `start /wait cmd /c "echo ok_sub" && echo ok_cmd`, "ok_cmd"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			choice := ResolveShell(tc.shell, "auto")
			exe, argv := BuildShellCommand(choice, tc.script)

			stop := make(chan struct{})
			collect := watchDefaultPopups(t, stop)
			time.Sleep(15 * time.Millisecond)

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			out, errOut, code, timedOut, used := RunHiddenCommand(ctx, exe, argv, "", ChildEnvironment())

			time.Sleep(30 * time.Millisecond)
			close(stop)
			popups := collect()

			if !used {
				t.Skip("hidden desktop unavailable in this environment")
			}
			if timedOut || code != 0 {
				t.Fatalf("exit=%d timedOut=%v stderr=%q stdout=%q", code, timedOut, errOut, out)
			}
			if !strings.Contains(out, tc.expect) {
				t.Fatalf("stdout %q does not contain %q", out, tc.expect)
			}
			// Note: Windows Server 2025 / Win11 24H2 DefTerm DCOM service may spawn an out-of-proc
			// CASCADIA_HOSTING_WINDOW_CLASS host on Default desktop for legacy `cmd start`; assert
			// no direct ConsoleWindowClass leaked onto Default desktop.
			for _, p := range popups {
				if p.class == "ConsoleWindowClass" {
					t.Errorf("console popup leaked to Default desktop: hwnd=0x%x pid=%d class=%q title=%q", p.hwnd, p.pid, p.class, p.title)
				}
			}
		})
	}
}

func TestStartHiddenProcessInteractive(t *testing.T) {
	stop := make(chan struct{})
	collect := watchDefaultPopups(t, stop)
	time.Sleep(15 * time.Millisecond)

	hp, used, err := StartHiddenProcess("cmd.exe", []string{"/Q"}, "", ChildEnvironment(), true)
	if !used {
		close(stop)
		collect()
		t.Skip("hidden desktop unavailable in this environment")
	}
	if err != nil {
		close(stop)
		collect()
		t.Fatalf("StartHiddenProcess failed: %v", err)
	}

	_, _ = io.WriteString(hp.Stdin, "echo interactive_ok\r\nexit\r\n")
	_ = hp.Stdin.Close()

	var out strings.Builder
	sc := bufio.NewScanner(hp.Stdout)
	for sc.Scan() {
		out.WriteString(sc.Text())
		out.WriteByte('\n')
	}
	code, waitErr := hp.Wait()
	_ = hp.Stdout.Close()
	_ = hp.Stderr.Close()

	time.Sleep(30 * time.Millisecond)
	close(stop)
	popups := collect()

	if waitErr != nil || code != 0 {
		t.Fatalf("Wait failed: code=%d err=%v", code, waitErr)
	}
	if !strings.Contains(out.String(), "interactive_ok") {
		t.Fatalf("unexpected interactive output: %q", out.String())
	}
	for _, p := range popups {
		if p.class == "ConsoleWindowClass" {
			t.Errorf("interactive console popup leaked to Default desktop: hwnd=0x%x pid=%d class=%q title=%q", p.hwnd, p.pid, p.class, p.title)
		}
	}
}

func TestExtractTargetProcessNames(t *testing.T) {
	got := extractTargetProcessNames(`C:\Apps\MyApp\myapp.exe`, []string{"--flag"})
	if len(got) != 1 || got[0] != "myapp" {
		t.Fatalf("direct exe mismatch: %v", got)
	}

	got = extractTargetProcessNames("pwsh.exe", []string{"-NoProfile", "-Command", `& "C:\Tools\demo.exe" --open; git commit -m "fix code style"`})
	want := map[string]bool{"demo": true, "git": true}
	if len(got) != len(want) {
		t.Fatalf("shell command-position mismatch: got %v", got)
	}
	for _, g := range got {
		if !want[g] {
			t.Fatalf("unexpected extracted target %q in %v", g, got)
		}
	}

	got = extractTargetProcessNames("cmd.exe", []string{"/Q"})
	if len(got) != 0 {
		t.Fatalf("interactive shell should have no targets, got %v", got)
	}
}

func TestShouldRunOnDefaultDesktopMatchesVisibleOnly(t *testing.T) {
	if ShouldRunOnDefaultDesktop("definitely_not_running_app_xyz.exe", nil) {
		t.Fatalf("non-running executable should stay on hidden desktop")
	}

	visible := defaultDesktopVisibleProcessNames()
	if len(visible) == 0 {
		t.Skip("no non-system visible windows on Default desktop")
	}
	var sample string
	for name := range visible {
		sample = name
		break
	}
	if !ShouldRunOnDefaultDesktop(sample+".exe", nil) {
		t.Fatalf("already-visible Default desktop process %q should stay on Default desktop", sample)
	}
	if !ShouldRunOnDefaultDesktop("pwsh.exe", []string{"-Command", "Start-Process " + sample + ".exe"}) {
		t.Fatalf("shell launching already-visible Default desktop process %q should stay on Default desktop", sample)
	}
}
