package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// detectLinuxDesktopBackend determines the active Linux desktop backend:
// "hyprland", "kde", "gnome", or "x11".
// Respects LOCALMCP_LINUX_DESKTOP (hyprland/x11/auto) and LOCALMCP_HYPRLAND_TOOLS=1.
func detectLinuxDesktopBackend(env map[string]string) string {
	lookup := func(k string) string {
		if env != nil {
			if v, ok := env[k]; ok {
				return strings.TrimSpace(v)
			}
		}
		return strings.TrimSpace(os.Getenv(k))
	}
	explicit := strings.ToLower(lookup("LOCALMCP_LINUX_DESKTOP"))
	switch explicit {
	case "hyprland":
		return "hyprland"
	case "x11":
		return "x11"
	}
	if lookup("LOCALMCP_HYPRLAND_TOOLS") == "1" || strings.EqualFold(lookup("LOCALMCP_HYPRLAND_TOOLS"), "true") {
		return "hyprland"
	}
	if lookup("HYPRLAND_INSTANCE_SIGNATURE") != "" {
		return "hyprland"
	}
	desk := strings.ToLower(lookup("XDG_CURRENT_DESKTOP"))
	sessionType := strings.ToLower(lookup("XDG_SESSION_TYPE"))
	if strings.Contains(desk, "hyprland") {
		return "hyprland"
	}
	if strings.Contains(desk, "kde") || strings.Contains(desk, "plasma") {
		if sessionType == "x11" {
			return "x11"
		}
		return "kde"
	}
	if strings.Contains(desk, "gnome") {
		if sessionType == "x11" {
			return "x11"
		}
		return "gnome"
	}
	return "x11"
}

// resolveLinuxDisplayEnv fills missing graphical session environment variables
// (DISPLAY, WAYLAND_DISPLAY, HYPRLAND_INSTANCE_SIGNATURE, XDG_CURRENT_DESKTOP,
// XDG_SESSION_TYPE, XDG_RUNTIME_DIR, DBUS_SESSION_BUS_ADDRESS) from
// `systemctl --user show-environment` when running under a headless/service context.
func resolveLinuxDisplayEnv(ctx context.Context) []string {
	want := []string{
		"DISPLAY",
		"WAYLAND_DISPLAY",
		"HYPRLAND_INSTANCE_SIGNATURE",
		"XDG_CURRENT_DESKTOP",
		"XDG_SESSION_TYPE",
		"XDG_RUNTIME_DIR",
		"DBUS_SESSION_BUS_ADDRESS",
	}
	present := map[string]bool{}
	env := os.Environ()
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.TrimSpace(v) != "" {
			present[k] = true
		}
	}
	missing := false
	for _, k := range want {
		if !present[k] {
			missing = true
			break
		}
	}
	if !missing {
		return env
	}
	out, err := exec.CommandContext(ctx, "systemctl", "--user", "show-environment").Output()
	if err != nil {
		return env
	}
	wantSet := map[string]bool{}
	for _, k := range want {
		wantSet[k] = true
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		k, v, ok := strings.Cut(line, "=")
		if !ok || !wantSet[k] || present[k] || strings.TrimSpace(v) == "" {
			continue
		}
		env = append(env, k+"="+v)
		present[k] = true
	}
	return env
}

func envSliceToMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

func runLinuxEnvCmd(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	return cmd.CombinedOutput()
}

// takeLinuxScreenshot captures the desktop to destPath using the best available
// tool for the active Linux desktop environment (Hyprland grim, KDE spectacle,
// GNOME gnome-screenshot, X11 scrot/maim/import).
func takeLinuxScreenshot(ctx context.Context, destPath string) error {
	env := resolveLinuxDisplayEnv(ctx)
	backend := detectLinuxDesktopBackend(envSliceToMap(env))

	type candidate struct {
		bin  string
		args []string
	}
	var order []candidate
	switch backend {
	case "hyprland":
		order = []candidate{
			{"grim", []string{destPath}},
			{"scrot", []string{destPath}},
		}
	case "kde":
		order = []candidate{
			{"spectacle", []string{"-b", "-n", "-o", destPath}},
			{"grim", []string{destPath}},
			{"scrot", []string{destPath}},
		}
	case "gnome":
		order = []candidate{
			{"gnome-screenshot", []string{"-f", destPath}},
			{"grim", []string{destPath}},
			{"scrot", []string{destPath}},
		}
	default:
		order = []candidate{
			{"scrot", []string{destPath}},
			{"maim", []string{destPath}},
			{"import", []string{"-window", "root", destPath}},
			{"grim", []string{destPath}},
		}
	}

	var tried []string
	var lastErr error
	for _, c := range order {
		if _, err := exec.LookPath(c.bin); err != nil {
			continue
		}
		tried = append(tried, c.bin)
		out, err := runLinuxEnvCmd(ctx, env, c.bin, c.args...)
		if err == nil {
			return nil
		}
		lastErr = fmt.Errorf("%s failed: %v (%s)", c.bin, err, strings.TrimSpace(string(out)))
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("no Linux screenshot tool found for backend %s (install grim, spectacle, gnome-screenshot, scrot, maim, or imagemagick)", backend)
}

func hyprlandDesktopInspect(ctx context.Context, env []string, mode, appFilter, titleFilter string, hwnd int) (any, error) {
	out, err := runLinuxEnvCmd(ctx, env, "hyprctl", "clients", "-j")
	if err != nil {
		return nil, fmt.Errorf("hyprctl clients failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	var clients []struct {
		Address string `json:"address"`
		PID     int    `json:"pid"`
		Class   string `json:"class"`
		Title   string `json:"title"`
		At      []int  `json:"at"`
		Size    []int  `json:"size"`
		Hidden  bool   `json:"hidden"`
	}
	if err := json.Unmarshal(out, &clients); err != nil {
		return nil, fmt.Errorf("hyprctl clients JSON parse failed: %w", err)
	}
	appL := strings.ToLower(appFilter)
	titleL := strings.ToLower(titleFilter)
	var windows []map[string]any
	for _, c := range clients {
		addrNorm := strings.ToLower(strings.TrimSpace(c.Address))
		wid, _ := strconv.ParseInt(strings.TrimPrefix(addrNorm, "0x"), 16, 64)
		if hwnd > 0 && int(wid) != hwnd {
			continue
		}
		if appL != "" && !strings.Contains(strings.ToLower(c.Class), appL) && !strings.Contains(strings.ToLower(c.Title), appL) {
			continue
		}
		if titleL != "" && !strings.Contains(strings.ToLower(c.Title), titleL) {
			continue
		}
		bounds := map[string]int{"x": 0, "y": 0, "width": 0, "height": 0}
		if len(c.At) >= 2 {
			bounds["x"] = c.At[0]
			bounds["y"] = c.At[1]
		}
		if len(c.Size) >= 2 {
			bounds["width"] = c.Size[0]
			bounds["height"] = c.Size[1]
		}
		windows = append(windows, map[string]any{
			"hwnd":      wid,
			"address":   addrNorm,
			"pid":       c.PID,
			"process":   c.Class,
			"title":     c.Title,
			"isEnabled": !c.Hidden,
			"bounds":    bounds,
		})
	}
	return map[string]any{"ok": true, "backend": "hyprland", "mode": mode, "count": len(windows), "windows": windows}, nil
}

func hyprlandResolveAddress(ctx context.Context, env []string, hwnd int, appFilter, titleFilter string) (string, error) {
	if hwnd > 0 {
		return fmt.Sprintf("0x%x", hwnd), nil
	}
	res, err := hyprlandDesktopInspect(ctx, env, "windows", appFilter, titleFilter, 0)
	if err != nil {
		return "", err
	}
	m, _ := res.(map[string]any)
	wins, _ := m["windows"].([]map[string]any)
	if len(wins) == 0 {
		return "", fmt.Errorf("no matching Hyprland window for app=%q title=%q", appFilter, titleFilter)
	}
	addr, _ := wins[0]["address"].(string)
	if addr == "" {
		return "", fmt.Errorf("matched Hyprland window has empty address")
	}
	return addr, nil
}

func hyprlandDesktopAct(ctx context.Context, env []string, action string, hwnd int, appFilter, titleFilter, value string) (any, error) {
	addr, err := hyprlandResolveAddress(ctx, env, hwnd, appFilter, titleFilter)
	if err != nil {
		return nil, err
	}
	switch action {
	case "focus":
		out, err := runLinuxEnvCmd(ctx, env, "hyprctl", "dispatch", "focuswindow", "address:"+addr)
		if err != nil {
			return nil, fmt.Errorf("hyprctl focuswindow failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	case "close":
		out, err := runLinuxEnvCmd(ctx, env, "hyprctl", "dispatch", "closewindow", "address:"+addr)
		if err != nil {
			return nil, fmt.Errorf("hyprctl closewindow failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	case "set_value":
		if value == "" {
			return nil, fmt.Errorf("set_value requires non-empty value")
		}
		if out, err := runLinuxEnvCmd(ctx, env, "hyprctl", "dispatch", "focuswindow", "address:"+addr); err != nil {
			return nil, fmt.Errorf("hyprctl focuswindow failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		// Verify foreground focus before typing via wtype, using `--` to block flag injection.
		activeOut, err := runLinuxEnvCmd(ctx, env, "hyprctl", "activewindow", "-j")
		if err == nil {
			var active struct {
				Address string `json:"address"`
			}
			if json.Unmarshal(activeOut, &active) == nil && active.Address != "" && !strings.EqualFold(active.Address, addr) {
				return nil, fmt.Errorf("focus verification failed: active window %s != target %s", active.Address, addr)
			}
		}
		out, err := runLinuxEnvCmd(ctx, env, "wtype", "--", value)
		if err != nil {
			return nil, fmt.Errorf("wtype failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	default:
		return nil, fmt.Errorf("unsupported Hyprland desktop_act action: %s", action)
	}
	return map[string]any{"ok": true, "backend": "hyprland", "action": action, "address": addr}, nil
}
