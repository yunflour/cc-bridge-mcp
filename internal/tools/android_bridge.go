package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type androidBridgeHealth struct {
	OK                         bool `json:"ok"`
	Accessibility              bool `json:"accessibility"`
	FloatingWindow             bool `json:"floatingWindow"`
	BatteryOptimizationIgnored bool `json:"batteryOptimizationIgnored"`
	Shizuku                    bool `json:"shizuku"`
	ShizukuGranted             bool `json:"shizukuGranted"`
	ShizukuUID                 int  `json:"shizukuUid"`
	MicGranted                 bool `json:"micGranted"`
	PlaybackCaptureSupported   bool `json:"playbackCaptureSupported"`
	PlaybackCaptureReady       bool `json:"playbackCaptureReady"`
}

type androidScreenshotAnalyzeResult struct {
	OK            bool           `json:"ok"`
	CaptureMethod string         `json:"captureMethod,omitempty"`
	Width         int            `json:"width,omitempty"`
	Height        int            `json:"height,omitempty"`
	Package       string         `json:"package,omitempty"`
	WindowTitle   string         `json:"windowTitle,omitempty"`
	MimeType      string         `json:"mimeType,omitempty"`
	ImageBytes    int            `json:"imageBytes,omitempty"`
	ImageBase64   string         `json:"imageBase64,omitempty"`
	UI            map[string]any `json:"ui,omitempty"`
	Error         string         `json:"error,omitempty"`
}

type androidAudioCaptureResult struct {
	WavBytes   []byte
	Source     string
	SampleRate string
	DurationMs string
	PeakDb     string
}

type shizukuExecResult struct {
	OK       bool   `json:"ok"`
	UID      int    `json:"uid"`
	ExitCode int    `json:"exitCode"`
	TimedOut bool   `json:"timedOut"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
	Error    string `json:"error,omitempty"`
}

func androidBridgeURL() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("LOCALMCP_ANDROID_BRIDGE")), "/")
}

func callAndroidBridgeHealth(ctx context.Context) (androidBridgeHealth, error) {
	base := androidBridgeURL()
	if base == "" {
		return androidBridgeHealth{}, fmt.Errorf("Android bridge is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health", nil)
	if err != nil {
		return androidBridgeHealth{}, err
	}
	if tok := strings.TrimSpace(os.Getenv("LOCALMCP_ANDROID_BRIDGE_TOKEN")); tok != "" {
		req.Header.Set("X-Bridge-Token", tok)
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return androidBridgeHealth{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return androidBridgeHealth{}, err
	}
	if resp.StatusCode >= 400 {
		return androidBridgeHealth{}, fmt.Errorf("android bridge HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out androidBridgeHealth
	if err := json.Unmarshal(raw, &out); err != nil {
		return androidBridgeHealth{}, err
	}
	return out, nil
}

func callAndroidBridgeShizukuExec(ctx context.Context, argv []string, cwd string, timeoutMs int) (shizukuExecResult, error) {
	base := androidBridgeURL()
	if base == "" {
		return shizukuExecResult{}, fmt.Errorf("Android bridge is not configured (LOCALMCP_ANDROID_BRIDGE)")
	}
	body, err := json.Marshal(map[string]any{
		"command":   argv,
		"cwd":       cwd,
		"timeoutMs": timeoutMs,
	})
	if err != nil {
		return shizukuExecResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/shizuku/exec", bytes.NewReader(body))
	if err != nil {
		return shizukuExecResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(os.Getenv("LOCALMCP_ANDROID_BRIDGE_TOKEN")); tok != "" {
		req.Header.Set("X-Bridge-Token", tok)
	}
	clientTimeout := time.Duration(timeoutMs)*time.Millisecond + 10*time.Second
	if clientTimeout < 15*time.Second {
		clientTimeout = 15 * time.Second
	}
	resp, err := (&http.Client{Timeout: clientTimeout}).Do(req)
	if err != nil {
		return shizukuExecResult{}, fmt.Errorf("android shizuku bridge request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return shizukuExecResult{}, err
	}
	var res shizukuExecResult
	_ = json.Unmarshal(raw, &res)
	if resp.StatusCode >= 400 {
		if res.Error != "" {
			return res, fmt.Errorf("%s", res.Error)
		}
		return res, fmt.Errorf("android shizuku bridge HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return res, nil
}

func callAndroidBridgeJSON(ctx context.Context, path string, payload any) (any, error) {
	base := androidBridgeURL()
	if base == "" {
		return nil, fmt.Errorf("Android bridge is not configured (LOCALMCP_ANDROID_BRIDGE)")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(os.Getenv("LOCALMCP_ANDROID_BRIDGE_TOKEN")); tok != "" {
		req.Header.Set("X-Bridge-Token", tok)
	}
	var timeout time.Duration
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		timeout = 15 * time.Second
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("android bridge request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("android bridge HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("android bridge invalid JSON: %w", err)
	}
	return parsed, nil
}

func callAndroidBridgeBytes(ctx context.Context, path string) ([]byte, error) {
	base := androidBridgeURL()
	if base == "" {
		return nil, fmt.Errorf("Android bridge is not configured (LOCALMCP_ANDROID_BRIDGE)")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return nil, err
	}
	if tok := strings.TrimSpace(os.Getenv("LOCALMCP_ANDROID_BRIDGE_TOKEN")); tok != "" {
		req.Header.Set("X-Bridge-Token", tok)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("android bridge request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("android bridge HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func callAndroidBridgeAudioCapture(ctx context.Context, source string, durationSec, sampleRate int) (androidAudioCaptureResult, error) {
	base := androidBridgeURL()
	if base == "" {
		return androidAudioCaptureResult{}, fmt.Errorf("Android bridge is not configured (LOCALMCP_ANDROID_BRIDGE)")
	}
	body, err := json.Marshal(map[string]any{
		"source":          source,
		"durationSeconds": durationSec,
		"sampleRate":      sampleRate,
	})
	if err != nil {
		return androidAudioCaptureResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/audio/capture", bytes.NewReader(body))
	if err != nil {
		return androidAudioCaptureResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(os.Getenv("LOCALMCP_ANDROID_BRIDGE_TOKEN")); tok != "" {
		req.Header.Set("X-Bridge-Token", tok)
	}
	timeout := time.Duration(durationSec)*time.Second + 15*time.Second
	if timeout < 20*time.Second {
		timeout = 20 * time.Second
	}
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return androidAudioCaptureResult{}, fmt.Errorf("android audio capture request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 12*1024*1024))
	if err != nil {
		return androidAudioCaptureResult{}, err
	}
	if resp.StatusCode >= 400 {
		var errObj struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errObj) == nil && errObj.Error != "" {
			return androidAudioCaptureResult{}, fmt.Errorf("%s", errObj.Error)
		}
		return androidAudioCaptureResult{}, fmt.Errorf("android audio bridge HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return androidAudioCaptureResult{
		WavBytes:   raw,
		Source:     resp.Header.Get("X-Audio-Source"),
		SampleRate: resp.Header.Get("X-Audio-Sample-Rate"),
		DurationMs: resp.Header.Get("X-Audio-Duration-Ms"),
		PeakDb:     resp.Header.Get("X-Audio-Peak-Db"),
	}, nil
}

func callAndroidBridgeScreenshotAnalyze(ctx context.Context, includeImage, includeUiTree bool, maxWidth int) (androidScreenshotAnalyzeResult, int, error) {
	base := androidBridgeURL()
	if base == "" {
		return androidScreenshotAnalyzeResult{}, 0, fmt.Errorf("Android bridge is not configured (LOCALMCP_ANDROID_BRIDGE)")
	}
	payload := map[string]any{
		"includeImage":  includeImage,
		"includeUiTree": includeUiTree,
	}
	if maxWidth > 0 {
		payload["maxWidth"] = maxWidth
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return androidScreenshotAnalyzeResult{}, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/screenshot/analyze", bytes.NewReader(body))
	if err != nil {
		return androidScreenshotAnalyzeResult{}, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(os.Getenv("LOCALMCP_ANDROID_BRIDGE_TOKEN")); tok != "" {
		req.Header.Set("X-Bridge-Token", tok)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return androidScreenshotAnalyzeResult{}, 0, fmt.Errorf("android screenshot analyze request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 24*1024*1024))
	if err != nil {
		return androidScreenshotAnalyzeResult{}, resp.StatusCode, err
	}
	var out androidScreenshotAnalyzeResult
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode >= 400 {
		if out.Error != "" {
			return out, resp.StatusCode, fmt.Errorf("%s", out.Error)
		}
		return out, resp.StatusCode, fmt.Errorf("android bridge HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if !out.OK {
		return out, resp.StatusCode, fmt.Errorf("android bridge invalid screenshot analyze response")
	}
	return out, resp.StatusCode, nil
}
