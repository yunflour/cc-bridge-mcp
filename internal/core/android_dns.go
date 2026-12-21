package core

import (
	"bufio"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var defaultAndroidFallbackDNS = []string{
	"223.6.6.6:53",
	"114.114.114.114:53",
	"119.29.29.29:53",
	"8.8.8.8:53",
	"1.1.1.1:53",
	"223.5.5.5:53",
}

// Minimal DNS query packet: ID=0x1234, RD=1, QDCOUNT=1, QNAME=".", QTYPE=NS(2), QCLASS=IN(1).
var dnsRootProbePacket = []byte{
	0x12, 0x34, 0x01, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x02, 0x00, 0x01,
}

// IsAndroidRuntime reports whether the process is running on Android (native APK or Termux).
func IsAndroidRuntime() bool {
	if runtime.GOOS == "android" {
		return true
	}
	return os.Getenv("ANDROID_ROOT") != "" ||
		os.Getenv("TERMUX_VERSION") != "" ||
		os.Getenv("LOCALMCP_ANDROID_BRIDGE") != ""
}

// normalizeDNSAddr normalizes an IP or host:port DNS address to host:port (default port 53).
func normalizeDNSAddr(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(s); err == nil {
		return s
	}
	if ip := net.ParseIP(s); ip != nil {
		return net.JoinHostPort(ip.String(), "53")
	}
	return net.JoinHostPort(s, "53")
}

// parseResolvConfNameservers extracts normalized nameserver addresses from a resolv.conf file.
func parseResolvConfNameservers(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var out []string
	seen := make(map[string]struct{})
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "nameserver" {
			addr := normalizeDNSAddr(fields[1])
			if addr != "" {
				if _, ok := seen[addr]; !ok {
					seen[addr] = struct{}{}
					out = append(out, addr)
				}
			}
		}
	}
	return out
}

// resolveAndroidDNSServers collects usable DNS servers for Android/Termux environments
// where /etc/resolv.conf is absent (preventing Go's pure resolver from falling back to [::1]:53).
func resolveAndroidDNSServers() []string {
	var servers []string
	seen := make(map[string]struct{})
	add := func(raw string) {
		addr := normalizeDNSAddr(raw)
		if addr == "" {
			return
		}
		if _, ok := seen[addr]; ok {
			return
		}
		seen[addr] = struct{}{}
		servers = append(servers, addr)
	}

	// 1. Explicit env override (e.g., passed from Android ConnectivityManager.getLinkProperties().dnsServers)
	if envDNS := strings.TrimSpace(os.Getenv("LOCALMCP_DNS_SERVERS")); envDNS != "" {
		for _, part := range strings.FieldsFunc(envDNS, func(r rune) bool {
			return r == ',' || r == ';' || r == ' ' || r == '\t'
		}) {
			add(part)
		}
	}

	// 2. Termux resolv.conf ($PREFIX/etc/resolv.conf and standard Termux prefix)
	if prefix := strings.TrimSpace(os.Getenv("PREFIX")); prefix != "" {
		for _, s := range parseResolvConfNameservers(filepath.Join(prefix, "etc", "resolv.conf")) {
			add(s)
		}
	}
	for _, s := range parseResolvConfNameservers("/data/data/com.termux/files/usr/etc/resolv.conf") {
		add(s)
	}

	// 3. Android system properties (getprop net.dns1..net.dns4)
	if getprop, err := exec.LookPath("getprop"); err == nil {
		for _, prop := range []string{"net.dns1", "net.dns2", "net.dns3", "net.dns4"} {
			ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
			out, err := exec.CommandContext(ctx, getprop, prop).Output()
			cancel()
			if err == nil {
				add(string(out))
			}
		}
	}

	// 4. Local router gateway from ip route (useful on Wi-Fi where router intercepts/serves DNS)
	if ipBin, err := exec.LookPath("ip"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		out, err := exec.CommandContext(ctx, ipBin, "route", "show", "table", "all").Output()
		cancel()
		if err == nil {
			for _, line := range strings.Split(string(out), "\n") {
				fields := strings.Fields(line)
				if len(fields) >= 3 && fields[0] == "default" && fields[1] == "via" {
					if ip := net.ParseIP(fields[2]); ip != nil && ip.To4() != nil {
						add(ip.String())
					}
				}
			}
		}
	}

	// 5. Public DNS fallback so Go never falls back to broken [::1]:53
	for _, fb := range defaultAndroidFallbackDNS {
		add(fb)
	}
	return servers
}

// probeWorkingDNS races a minimal UDP root DNS query against candidate servers and returns
// the first address that responds with a valid DNS header (preventing dead/blocked UDP servers).
func probeWorkingDNS(ctx context.Context, servers []string) string {
	if len(servers) == 0 {
		return ""
	}
	probeCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()

	ch := make(chan string, len(servers))
	var wg sync.WaitGroup
	for _, srv := range servers {
		wg.Add(1)
		go func(addr string) {
			defer wg.Done()
			d := net.Dialer{Timeout: 1200 * time.Millisecond}
			conn, err := d.DialContext(probeCtx, "udp", addr)
			if err != nil {
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(1200 * time.Millisecond))
			if _, err := conn.Write(dnsRootProbePacket); err != nil {
				return
			}
			buf := make([]byte, 512)
			n, err := conn.Read(buf)
			if err == nil && n >= 12 && buf[0] == 0x12 && buf[1] == 0x34 {
				select {
				case ch <- addr:
				default:
				}
			}
		}(srv)
	}
	go func() {
		wg.Wait()
		close(ch)
	}()

	select {
	case winner, ok := <-ch:
		if ok && winner != "" {
			return winner
		}
	case <-probeCtx.Done():
	}
	return ""
}

// ConfigureAndroidDNS configures net.DefaultResolver when running on Android/Termux
// or any Linux environment lacking /etc/resolv.conf (fixes Go pure-resolver [::1]:53 failure).
func ConfigureAndroidDNS() {
	if runtime.GOOS != "android" && runtime.GOOS != "linux" {
		return
	}
	explicit := strings.TrimSpace(os.Getenv("LOCALMCP_DNS_SERVERS")) != ""
	if !explicit && runtime.GOOS != "android" {
		if len(parseResolvConfNameservers("/etc/resolv.conf")) > 0 {
			return
		}
	}

	servers := resolveAndroidDNSServers()
	if len(servers) == 0 {
		return
	}

	var (
		mu          sync.Mutex
		cachedAddr  string
		cachedUntil time.Time
		rrCounter   atomic.Uint64
	)

	pickServer := func(ctx context.Context) string {
		now := time.Now()
		mu.Lock()
		if cachedAddr != "" && now.Before(cachedUntil) {
			addr := cachedAddr
			mu.Unlock()
			return addr
		}
		mu.Unlock()

		winner := probeWorkingDNS(ctx, servers)
		if winner != "" {
			mu.Lock()
			cachedAddr = winner
			cachedUntil = time.Now().Add(60 * time.Second)
			mu.Unlock()
			return winner
		}
		return servers[int(rrCounter.Add(1)-1)%len(servers)]
	}

	dialer := &net.Dialer{Timeout: 3 * time.Second}
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			srv := pickServer(ctx)
			return dialer.DialContext(ctx, network, srv)
		},
	}
}
