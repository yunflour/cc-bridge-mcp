package tools

import "testing"

func TestNormalizeInspectMode(t *testing.T) {
	cases := map[string]string{
		"":                  "windows",
		"windows":           "windows",
		"desktop_state":     "windows",
		"get_desktop_state": "windows",
		"list_windows":      "windows",
		"tree":              "tree",
		"window_state":      "tree",
		"get_window_state":  "tree",
		"find":              "find",
	}
	for in, want := range cases {
		if got := normalizeInspectMode(in); got != want {
			t.Fatalf("normalizeInspectMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDetectWindowProfile(t *testing.T) {
	// Qt app by process name
	p := detectWindowProfile("WeChat.exe", "WeChatMainWndForPC", nil)
	if p == nil || p.Framework != "qt_or_custom" || !p.QtOrCustomScroll || !p.LargeWindow {
		t.Fatalf("expected qt_or_custom + largeWindow for WeChat, got %+v", p)
	}
	// Qt app by UIA tree marker
	p = detectWindowProfile("customapp", "MainWin", []any{
		map[string]any{"className": "qt_scrollarea_viewport", "automationId": "scroll"},
	})
	if p == nil || p.Framework != "qt_or_custom" || !p.QtOrCustomScroll {
		t.Fatalf("expected qt_or_custom via tree marker, got %+v", p)
	}
	// Chromium / Electron large window
	p = detectWindowProfile("Code.exe", "Chrome_WidgetWin_1", nil)
	if p == nil || p.Framework != "chromium_or_electron" || !p.LargeWindow {
		t.Fatalf("expected chromium_or_electron + largeWindow for Code.exe, got %+v", p)
	}
	// Small native app returns nil
	if p := detectWindowProfile("notepad.exe", "Notepad", []any{map[string]any{"className": "Edit"}}); p != nil {
		t.Fatalf("expected nil compat profile for small native window, got %+v", p)
	}
}

func TestClampCuaDelayMs(t *testing.T) {
	if got := clampCuaDelayMs(-10); got != 0 {
		t.Fatalf("negative delay = %d, want 0", got)
	}
	if got := clampCuaDelayMs(250); got != 250 {
		t.Fatalf("normal delay = %d, want 250", got)
	}
	if got := clampCuaDelayMs(99999); got != maxCuaDelayMs {
		t.Fatalf("clamped delay = %d, want %d", got, maxCuaDelayMs)
	}
}

func TestGeminiDesktopCompatAndRestoreFocus(t *testing.T) {
	if !isGeminiDesktopWindow("Gemini.exe") || !isGeminiDesktopWindow("Google Gemini.app") {
		t.Fatalf("expected Gemini desktop app names to match")
	}
	if isGeminiDesktopWindow("chrome.exe") {
		t.Fatalf("did not expect chrome.exe to match Gemini desktop")
	}

	prof := detectWindowProfile("Gemini.exe", "Chrome_WidgetWin_1", nil)
	if prof == nil || !prof.GeminiDesktop || prof.GeminiCuaHint == "" || prof.Framework != "chromium_or_electron" {
		t.Fatalf("expected Gemini desktop compat profile, got %+v", prof)
	}

	// Empty Chromium shell snapshot triggers awaken retry
	shellSnap := map[string]any{
		"nodes": []any{
			map[string]any{"controlType": "Button", "name": "Minimize"},
			map[string]any{"controlType": "Button", "name": "Maximize"},
			map[string]any{"controlType": "Button", "name": "Close"},
		},
	}
	if !isUninitializedChromiumShellSnapshot(shellSnap, prof, 4) {
		t.Fatalf("expected 3-button Chromium shell snapshot to be detected as uninitialized")
	}
	// Once web content is present, do not treat as uninitialized
	awakeSnap := map[string]any{
		"nodes": []any{
			map[string]any{"controlType": "Document", "name": "Gemini"},
			map[string]any{"controlType": "Edit", "name": "Ask Gemini"},
		},
	}
	if isUninitializedChromiumShellSnapshot(awakeSnap, prof, 4) {
		t.Fatalf("expected awakened web content snapshot not to trigger retry")
	}

	// Restore focus defaults and overrides
	if !shouldAutoRestoreCuaFocus(nil, "") || !shouldAutoRestoreCuaFocus(nil, "1") {
		t.Fatalf("expected auto restore focus to default true")
	}
	if shouldAutoRestoreCuaFocus(nil, "0") || shouldAutoRestoreCuaFocus(nil, "false") || shouldAutoRestoreCuaFocus(nil, "off") {
		t.Fatalf("expected LOCAL_MCP_CUA_RESTORE_FOCUS=0/false/off to disable auto restore")
	}
	f := false
	if shouldAutoRestoreCuaFocus(&f, "1") {
		t.Fatalf("expected explicit restoreFocus=false to override env")
	}

	// Windows list compat hint
	winList := attachWindowsListCompat(map[string]any{
		"windows": []any{
			map[string]any{"process": "Gemini", "title": "Google Gemini"},
		},
	}).(map[string]any)
	if _, ok := winList["_localmcpCompat"]; !ok {
		t.Fatalf("expected _localmcpCompat on windows list when Gemini desktop is present")
	}
}
