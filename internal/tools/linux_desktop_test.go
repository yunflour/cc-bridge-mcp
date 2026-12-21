package tools

import "testing"

func TestDetectLinuxDesktopBackend(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"explicit hyprland", map[string]string{"LOCALMCP_LINUX_DESKTOP": "hyprland"}, "hyprland"},
		{"explicit x11", map[string]string{"LOCALMCP_LINUX_DESKTOP": "x11", "HYPRLAND_INSTANCE_SIGNATURE": "abc"}, "x11"},
		{"legacy hyprland flag", map[string]string{"LOCALMCP_HYPRLAND_TOOLS": "1"}, "hyprland"},
		{"hyprland signature", map[string]string{"HYPRLAND_INSTANCE_SIGNATURE": "sig123"}, "hyprland"},
		{"kde wayland", map[string]string{"XDG_CURRENT_DESKTOP": "KDE", "XDG_SESSION_TYPE": "wayland"}, "kde"},
		{"kde x11", map[string]string{"XDG_CURRENT_DESKTOP": "KDE", "XDG_SESSION_TYPE": "x11"}, "x11"},
		{"gnome wayland", map[string]string{"XDG_CURRENT_DESKTOP": "ubuntu:GNOME", "XDG_SESSION_TYPE": "wayland"}, "gnome"},
		{"default x11", map[string]string{"XDG_CURRENT_DESKTOP": "XFCE"}, "x11"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := detectLinuxDesktopBackend(tc.env); got != tc.want {
				t.Fatalf("detectLinuxDesktopBackend(%v) = %q, want %q", tc.env, got, tc.want)
			}
		})
	}
}
