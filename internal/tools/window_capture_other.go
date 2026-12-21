//go:build !windows

package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// WindowCaptureMeta holds metadata for a single-window screenshot capture.
type WindowCaptureMeta struct {
	WindowID int64  `json:"window_id"`
	Title    string `json:"title,omitempty"`
	AppName  string `json:"app_name,omitempty"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	Method   string `json:"captureMethod,omitempty"`
}

func captureSingleWindow(ctx context.Context, windowID int64, appQuery string) ([]byte, WindowCaptureMeta, error) {
	switch runtime.GOOS {
	case "darwin":
		return captureSingleWindowDarwin(ctx, windowID, appQuery)
	case "linux":
		return captureSingleWindowLinux(ctx, windowID, appQuery)
	default:
		return nil, WindowCaptureMeta{}, fmt.Errorf("single-window screenshot is not supported on %s", runtime.GOOS)
	}
}

func captureSingleWindowDarwin(ctx context.Context, windowID int64, appQuery string) ([]byte, WindowCaptureMeta, error) {
	meta := WindowCaptureMeta{WindowID: windowID, AppName: appQuery, Method: "screencapture"}
	if windowID <= 0 {
		jxa := `ObjC.import("CoreGraphics");
const list = ObjC.deepUnwrap($.CGWindowListCopyWindowInfo($.kCGWindowListOptionOnScreenOnly | $.kCGWindowListExcludeDesktopElements, 0));
const q = ($.NSProcessInfo.processInfo.environment.objectForKey("LMCP_APP_QUERY").js || "").toLowerCase();
let best = null;
for (const w of list || []) {
  if (w.kCGWindowLayer !== 0) continue;
  const owner = String(w.kCGWindowOwnerName || "");
  const name = String(w.kCGWindowName || "");
  const ol = owner.toLowerCase(), nl = name.toLowerCase();
  let score = 0;
  if (ol === q) score = 100;
  else if (ol.includes(q)) score = 70;
  else if (nl.includes(q)) score = 50;
  if (!score) continue;
  const b = w.kCGWindowBounds || {};
  const area = (b.Width || 0) * (b.Height || 0);
  if (!best || score > best.score || (score === best.score && area > best.area)) {
    best = { id: w.kCGWindowNumber, title: name, app: owner, score, area };
  }
}
JSON.stringify(best || {});`
		cmd := exec.CommandContext(ctx, "osascript", "-l", "JavaScript", "-e", jxa)
		cmd.Env = append(os.Environ(), "LMCP_APP_QUERY="+appQuery)
		out, err := cmd.Output()
		if err != nil {
			return nil, meta, fmt.Errorf("failed to resolve macOS window for app %q: %w", appQuery, err)
		}
		var found struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
			App   string `json:"app"`
		}
		if json.Unmarshal(bytes.TrimSpace(out), &found) != nil || found.ID <= 0 {
			return nil, meta, fmt.Errorf("no macOS window matched app %q", appQuery)
		}
		windowID = found.ID
		meta.WindowID = found.ID
		meta.Title = found.Title
		meta.AppName = found.App
	}

	tmp := filepath.Join(os.TempDir(), fmt.Sprintf("localmcp-win-%d.png", time.Now().UnixNano()))
	defer os.Remove(tmp)
	cmd := exec.CommandContext(ctx, "screencapture", "-x", "-o", "-l", strconv.FormatInt(windowID, 10), tmp)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, meta, fmt.Errorf("screencapture -l %d failed: %v (%s)", windowID, err, strings.TrimSpace(string(out)))
	}
	data, err := os.ReadFile(tmp)
	if err != nil {
		return nil, meta, err
	}
	if cfg, err := png.DecodeConfig(bytes.NewReader(data)); err == nil {
		meta.Width = cfg.Width
		meta.Height = cfg.Height
	}
	return data, meta, nil
}

func captureSingleWindowLinux(ctx context.Context, windowID int64, appQuery string) ([]byte, WindowCaptureMeta, error) {
	meta := WindowCaptureMeta{WindowID: windowID, AppName: appQuery}
	if os.Getenv("WAYLAND_DISPLAY") != "" && os.Getenv("DISPLAY") == "" {
		return nil, meta, fmt.Errorf("single-window screenshot requires an X11 session (Wayland does not allow background window capture without portal)")
	}
	widStr := ""
	if windowID > 0 {
		widStr = strconv.FormatInt(windowID, 10)
	} else {
		q := strings.ToLower(strings.TrimSpace(appQuery))
		if xdotool, err := exec.LookPath("xdotool"); err == nil {
			if out, err := exec.CommandContext(ctx, xdotool, "search", "--name", q).Output(); err == nil {
				for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
					if id := strings.TrimSpace(line); id != "" {
						widStr = id
						if n, nerr := strconv.ParseInt(id, 10, 64); nerr == nil {
							meta.WindowID = n
						}
						break
					}
				}
			}
		}
		if widStr == "" {
			if wmctrl, err := exec.LookPath("wmctrl"); err == nil {
				if out, err := exec.CommandContext(ctx, wmctrl, "-lp").Output(); err == nil {
					for _, line := range strings.Split(string(out), "\n") {
						if strings.Contains(strings.ToLower(line), q) {
							fields := strings.Fields(line)
							if len(fields) > 0 {
								widStr = fields[0]
								if n, nerr := strconv.ParseInt(widStr, 0, 64); nerr == nil {
									meta.WindowID = n
								}
								break
							}
						}
					}
				}
			}
		}
		if widStr == "" {
			return nil, meta, fmt.Errorf("no X11 window matched app %q (ensure xdotool or wmctrl is installed)", appQuery)
		}
	}

	tmp := filepath.Join(os.TempDir(), fmt.Sprintf("localmcp-win-%d.png", time.Now().UnixNano()))
	defer os.Remove(tmp)
	if imp, err := exec.LookPath("import"); err == nil {
		meta.Method = "import"
		if out, err := exec.CommandContext(ctx, imp, "-window", widStr, tmp).CombinedOutput(); err != nil {
			return nil, meta, fmt.Errorf("import -window %s failed: %v (%s)", widStr, err, strings.TrimSpace(string(out)))
		}
	} else if maim, err := exec.LookPath("maim"); err == nil {
		meta.Method = "maim"
		if out, err := exec.CommandContext(ctx, maim, "-i", widStr, tmp).CombinedOutput(); err != nil {
			return nil, meta, fmt.Errorf("maim -i %s failed: %v (%s)", widStr, err, strings.TrimSpace(string(out)))
		}
	} else {
		return nil, meta, fmt.Errorf("single-window X11 capture requires ImageMagick 'import' or 'maim'")
	}

	data, err := os.ReadFile(tmp)
	if err != nil {
		return nil, meta, err
	}
	if cfg, err := png.DecodeConfig(bytes.NewReader(data)); err == nil {
		meta.Width = cfg.Width
		meta.Height = cfg.Height
	}
	return data, meta, nil
}

func openTargetBackground(target string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", "-g", target).Start()
	}
	return OpenInOS(target)
}
