package tools

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/x500x/local-mcp-go/internal/core"
)

func TestCaptureAudioToolAndVisibility(t *testing.T) {
	// Without android bridge on desktop, capture_audio is hidden, desktop tools are visible.
	t.Setenv("LOCALMCP_ANDROID_BRIDGE", "")
	if isToolVisible("capture_audio", "win32", true) {
		t.Fatalf("capture_audio should be hidden on desktop without android bridge")
	}
	if !isToolVisible("code_diagnostics", "win32", true) || !isToolVisible("agent_list", "win32", true) {
		t.Fatalf("desktop tools should be visible on win32")
	}
	if !isToolVisible("capture_audio", "android", true) {
		t.Fatalf("capture_audio should be visible on android")
	}
	for _, hidden := range []string{"code_diagnostics", "local_skills", "agent_list", "agent_dispatch"} {
		if isToolVisible(hidden, "android", true) {
			t.Fatalf("%s should be hidden on android", hidden)
		}
	}

	fakeWav := append([]byte("RIFF\x24\x00\x00\x00WAVEfmt "), bytes.Repeat([]byte{0x00}, 32)...)
	var gotSource string
	var gotDur int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Bridge-Token") != "secret-tok" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/audio/capture" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Source          string `json:"source"`
			DurationSeconds int    `json:"durationSeconds"`
			SampleRate      int    `json:"sampleRate"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotSource = req.Source
		gotDur = req.DurationSeconds
		w.Header().Set("Content-Type", "audio/wav")
		w.Header().Set("X-Audio-Source", "playback")
		w.Header().Set("X-Audio-Sample-Rate", "16000")
		w.Header().Set("X-Audio-Duration-Ms", "3000")
		w.Header().Set("X-Audio-Peak-Db", "-12.4")
		_, _ = w.Write(fakeWav)
	}))
	defer srv.Close()

	t.Setenv("LOCALMCP_ANDROID_BRIDGE", srv.URL)
	t.Setenv("LOCALMCP_ANDROID_BRIDGE_TOKEN", "secret-tok")

	tmp := t.TempDir()
	cfg := core.NewRuntimeConfig(tmp)
	cfg.UpdateState(func(st *core.ConfigState) {
		st.AllowedRoots = []string{tmp}
		st.AllowWrites = true
	})
	reg := NewRegistry(cfg, nil, nil, nil, nil, nil, nil)

	savePath := filepath.Join(tmp, "clip.wav")
	tool, ok := reg.byName["capture_audio"]
	if !ok {
		t.Fatalf("capture_audio not registered")
	}
	res := tool.Handler(map[string]any{
		"source":          "playback",
		"durationSeconds": 3,
		"sampleRate":      16000,
		"includeBase64":   true,
		"savePath":        savePath,
	}, core.AuthContext{Kind: "local"})

	if res.IsError {
		t.Fatalf("capture_audio returned error: %+v", res.Content)
	}
	if gotSource != "playback" || gotDur != 3 {
		t.Fatalf("bridge request = (%q, %d), want (playback, 3)", gotSource, gotDur)
	}
	if len(res.Content) < 2 || res.Content[0].Type != "audio" || res.Content[0].MimeType != "audio/wav" {
		t.Fatalf("unexpected MCP audio result: %+v", res.Content)
	}
	decoded, err := base64.StdEncoding.DecodeString(res.Content[0].Data)
	if err != nil || !bytes.Equal(decoded, fakeWav) {
		t.Fatalf("decoded wav mismatch: err=%v len=%d", err, len(decoded))
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(res.Content[1].Text), &meta); err != nil {
		t.Fatalf("audio text block is not valid JSON: %v (%s)", err, res.Content[1].Text)
	}
	if meta["url"] != nil || meta["localUrl"] != nil {
		t.Fatalf("capture_audio must not generate temporary download links: %v", meta)
	}
	if b64Text, _ := meta["dataBase64"].(string); b64Text != base64.StdEncoding.EncodeToString(fakeWav) {
		t.Fatalf("dataBase64 mismatch in JSON metadata")
	}
	saved, err := os.ReadFile(savePath)
	if err != nil || !bytes.Equal(saved, fakeWav) {
		t.Fatalf("saved wav file mismatch: err=%v len=%d", err, len(saved))
	}
}

func TestAndroidTakeScreenshotRawAndFallback(t *testing.T) {
	fakePng := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}
	b64Png := base64.StdEncoding.EncodeToString(fakePng)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/screenshot/analyze" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":            true,
				"captureMethod": "accessibility",
				"width":         1272,
				"height":        2772,
				"package":       "cn.unipus.cloud",
				"windowTitle":   "U校园",
				"mimeType":      "image/png",
				"imageBytes":    len(fakePng),
				"imageBase64":   b64Png,
				"ui": map[string]any{
					"ok":    true,
					"count": 1,
					"elements": []map[string]any{
						{
							"name":        "提交",
							"controlType": "Button",
							"clickable":   true,
							"bounds":      map[string]int{"x": 400, "y": 2400, "width": 472, "height": 120},
							"center":      map[string]int{"x": 636, "y": 2460},
						},
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	t.Setenv("LOCALMCP_ANDROID_BRIDGE", srv.URL)
	tmp := t.TempDir()
	cfg := core.NewRuntimeConfig(tmp)
	cfg.UpdateState(func(st *core.ConfigState) {
		st.AllowedRoots = []string{tmp}
		st.AllowWrites = true
		st.AllowScreenshot = true
	})
	reg := NewRegistry(cfg, nil, nil, nil, nil, nil, nil)
	tool := reg.byName["take_screenshot"]

	savePath := filepath.Join(tmp, "screen.png")
	res := tool.Handler(map[string]any{"savePath": savePath}, core.AuthContext{Kind: "local"})
	if res.IsError {
		t.Fatalf("take_screenshot returned error: %+v", res.Content)
	}
	if len(res.Content) != 2 || res.Content[0].Type != "image" || res.Content[1].Type != "text" {
		t.Fatalf("unexpected content blocks: %+v", res.Content)
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(res.Content[1].Text), &meta); err != nil {
		t.Fatalf("screenshot text block is not valid JSON: %v", err)
	}
	if meta["url"] != nil || meta["localUrl"] != nil {
		t.Fatalf("take_screenshot must not generate temporary download links: %v", meta)
	}
	if !strings.Contains(res.Content[1].Text, "提交") || !strings.Contains(res.Content[1].Text, `"x":636`) {
		t.Fatalf("text summary missing UI button coords: %s", res.Content[1].Text)
	}
	saved, err := os.ReadFile(savePath)
	if err != nil || !bytes.Equal(saved, fakePng) {
		t.Fatalf("saved png mismatch: err=%v len=%d", err, len(saved))
	}

	// Text-only mode with includeBase64=true returns raw PNG base64 directly without links.
	resTextOnly := tool.Handler(map[string]any{"includeImage": false, "includeBase64": true}, core.AuthContext{Kind: "local"})
	if resTextOnly.IsError || len(resTextOnly.Content) != 1 || resTextOnly.Content[0].Type != "text" || !strings.Contains(resTextOnly.Content[0].Text, b64Png) {
		t.Fatalf("expected raw dataBase64 in text block when includeBase64=true, got %+v", resTextOnly.Content)
	}

	// Legacy bridge fallback (404 on /screenshot/analyze -> GET /screenshot)
	legacySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/screenshot" {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(fakePng)
			return
		}
		http.NotFound(w, r)
	}))
	defer legacySrv.Close()
	t.Setenv("LOCALMCP_ANDROID_BRIDGE", legacySrv.URL)

	resLegacy := tool.Handler(map[string]any{}, core.AuthContext{Kind: "local"})
	if resLegacy.IsError || len(resLegacy.Content) != 2 || resLegacy.Content[0].Type != "image" {
		t.Fatalf("legacy fallback failed: %+v", resLegacy.Content)
	}
}

func TestAndroidDesktopActBatchSteps(t *testing.T) {
	var gotPayload map[string]any
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/act" {
			http.NotFound(w, r)
			return
		}
		callCount++
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":             true,
			"batch":          true,
			"total":          3,
			"executed":       3,
			"succeeded":      3,
			"failed":         0,
			"stoppedOnError": false,
			"results": []map[string]any{
				{"index": 0, "ok": true, "action": "click", "x": 100, "y": 200},
				{"index": 1, "ok": true, "action": "wait", "durationMs": 100},
				{"index": 2, "ok": true, "action": "set_value"},
			},
		})
	}))
	defer srv.Close()

	t.Setenv("LOCALMCP_ANDROID_BRIDGE", srv.URL)
	tmp := t.TempDir()
	cfg := core.NewRuntimeConfig(tmp)
	cfg.UpdateState(func(st *core.ConfigState) {
		st.AllowGui = true
	})
	auth := core.NewAuthService(cfg)
	reg := NewRegistry(cfg, auth, nil, nil, nil, nil, nil)
	tool := reg.byName["desktop_act"]

	res := tool.Handler(map[string]any{
		"stopOnError": false,
		"delay_ms":    50,
		"steps": []any{
			map[string]any{"action": "click", "x": 100, "y": 200},
			map[string]any{"action": "wait", "durationMs": 100},
			map[string]any{"action": "set_value", "name": "搜索", "value": "hello", "delay_ms": 20},
		},
	}, core.AuthContext{Kind: "local"})
	if res.IsError {
		t.Fatalf("batch desktop_act returned error: %+v", res.Content)
	}
	if callCount != 1 {
		t.Fatalf("expected single /act round-trip for batch, got %d", callCount)
	}
	steps, ok := gotPayload["steps"].([]any)
	if !ok || len(steps) != 3 {
		t.Fatalf("expected 3 steps in /act payload, got %#v", gotPayload)
	}
	if gotPayload["stopOnError"] != false {
		t.Fatalf("expected stopOnError=false, got %#v", gotPayload["stopOnError"])
	}
	if gotPayload["delay_ms"] != float64(50) {
		t.Fatalf("expected delay_ms=50, got %#v", gotPayload["delay_ms"])
	}

	// Missing both action and steps returns error.
	resEmpty := tool.Handler(map[string]any{}, core.AuthContext{Kind: "local"})
	if !resEmpty.IsError {
		t.Fatalf("expected error when neither action nor steps is provided")
	}

	// Empty steps array returns error.
	resEmptySteps := tool.Handler(map[string]any{"steps": []any{}}, core.AuthContext{Kind: "local"})
	if !resEmptySteps.IsError {
		t.Fatalf("expected error when steps is empty")
	}
}
