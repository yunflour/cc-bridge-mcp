//go:build darwin

package main

import "testing"

func TestShouldShowDockIcon(t *testing.T) {
	cases := []struct {
		name       string
		args0      string
		exePath    string
		hideWindow bool
		stdinIsTTY bool
		want       bool
	}{
		{
			name:       "Finder or Spotlight launch of LocalMCP.app",
			args0:      "/Applications/LocalMCP.app/Contents/MacOS/localmcp",
			exePath:    "/Applications/LocalMCP.app/Contents/MacOS/localmcp",
			hideWindow: false,
			stdinIsTTY: false,
			want:       true,
		},
		{
			name:       "Direct terminal execution of bundle binary",
			args0:      "/Applications/LocalMCP.app/Contents/MacOS/localmcp",
			exePath:    "/Applications/LocalMCP.app/Contents/MacOS/localmcp",
			hideWindow: false,
			stdinIsTTY: true,
			want:       true,
		},
		{
			name:       "Symlinked CLI invocation from interactive Terminal",
			args0:      "localmcp",
			exePath:    "/Applications/LocalMCP.app/Contents/MacOS/localmcp",
			hideWindow: false,
			stdinIsTTY: true,
			want:       false,
		},
		{
			name:       "LaunchAgent / non-TTY invocation via symlink to app bundle",
			args0:      "/usr/local/bin/localmcp",
			exePath:    "/Applications/LocalMCP.app/Contents/MacOS/localmcp",
			hideWindow: false,
			stdinIsTTY: false,
			want:       true,
		},
		{
			name:       "Daemon mode passes hideWindow",
			args0:      "/Applications/LocalMCP.app/Contents/MacOS/localmcp",
			exePath:    "/Applications/LocalMCP.app/Contents/MacOS/localmcp",
			hideWindow: true,
			stdinIsTTY: false,
			want:       false,
		},
		{
			name:       "Standalone CLI binary in Terminal",
			args0:      "/usr/local/bin/localmcp",
			exePath:    "/usr/local/bin/localmcp",
			hideWindow: false,
			stdinIsTTY: true,
			want:       false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := shouldShowDockIcon(tc.args0, tc.exePath, tc.hideWindow, tc.stdinIsTTY)
			if got != tc.want {
				t.Fatalf("shouldShowDockIcon(%q, %q, hide=%v, tty=%v) = %v, want %v",
					tc.args0, tc.exePath, tc.hideWindow, tc.stdinIsTTY, got, tc.want)
			}
		})
	}
}
