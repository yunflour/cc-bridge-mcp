package core

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeDNSAddr(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"8.8.8.8", "8.8.8.8:53"},
		{"8.8.8.8:5353", "8.8.8.8:5353"},
		{"2001:4860:4860::8888", "[2001:4860:4860::8888]:53"},
		{"[2001:4860:4860::8888]:53", "[2001:4860:4860::8888]:53"},
		{"  ", ""},
	}
	for _, tc := range cases {
		if got := normalizeDNSAddr(tc.in); got != tc.want {
			t.Errorf("normalizeDNSAddr(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseResolvConfNameservers(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "resolv.conf")
	content := "# Termux resolv.conf\nnameserver 1.1.1.1\nnameserver 8.8.8.8\nnameserver 1.1.1.1\nnameserver 2606:4700:4700::1111\n"
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got := parseResolvConfNameservers(p)
	want := []string{"1.1.1.1:53", "8.8.8.8:53", "[2606:4700:4700::1111]:53"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestResolveAndroidDNSServersPrefersEnvAndTermuxPrefix(t *testing.T) {
	dir := t.TempDir()
	etcDir := filepath.Join(dir, "etc")
	if err := os.MkdirAll(etcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(etcDir, "resolv.conf"), []byte("nameserver 9.9.9.9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOCALMCP_DNS_SERVERS", "114.114.114.114, 1.0.0.1:53")
	t.Setenv("PREFIX", dir)

	got := resolveAndroidDNSServers()
	if len(got) < 3 {
		t.Fatalf("expected at least 3 DNS servers, got %v", got)
	}
	if got[0] != "114.114.114.114:53" || got[1] != "1.0.0.1:53" || got[2] != "9.9.9.9:53" {
		t.Fatalf("unexpected priority order: %v", got)
	}
}
