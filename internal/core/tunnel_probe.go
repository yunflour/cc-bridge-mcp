package core

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// IsFakeIPAddress reports whether ip falls inside the RFC 2544 benchmark range
// 198.18.0.0/15 commonly used by TUN/FakeIP proxy engines (Clash, mihomo, sing-box).
func IsFakeIPAddress(ip string) bool {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		return false
	}
	v4 := parsed.To4()
	if v4 == nil {
		return false
	}
	return v4[0] == 198 && (v4[1] == 18 || v4[1] == 19)
}

func isPublicIPv4(ip string) bool {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		return false
	}
	v4 := parsed.To4()
	if v4 == nil {
		return false
	}
	if IsFakeIPAddress(ip) || v4.IsLoopback() || v4.IsPrivate() || v4.IsLinkLocalUnicast() || v4.IsLinkLocalMulticast() || v4.IsUnspecified() {
		return false
	}
	// CGNAT 100.64.0.0/10
	if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return false
	}
	return true
}

// ResolvePublicIPv4ViaDoH queries public DNS-over-HTTPS JSON resolvers and
// returns non-FakeIP, globally routable IPv4 addresses for host.
func ResolvePublicIPv4ViaDoH(ctx context.Context, host string) ([]string, error) {
	host = strings.TrimSpace(strings.TrimSuffix(host, "."))
	if host == "" {
		return nil, fmt.Errorf("empty host")
	}
	endpoints := []string{
		"https://1.1.1.1/dns-query?name=" + url.QueryEscape(host) + "&type=A",
		"https://223.5.5.5/resolve?name=" + url.QueryEscape(host) + "&type=A",
	}
	client := tunnelHTTPClient(6 * time.Second)
	var lastErr error
	for _, ep := range endpoints {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Accept", "application/dns-json")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		resp.Body.Close()
		if readErr != nil || resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("DoH %s status=%d err=%v", ep, resp.StatusCode, readErr)
			continue
		}
		var payload struct {
			Answer []struct {
				Type int    `json:"type"`
				Data string `json:"data"`
			} `json:"Answer"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			lastErr = err
			continue
		}
		var ips []string
		for _, ans := range payload.Answer {
			if ans.Type == 1 && isPublicIPv4(ans.Data) {
				ips = append(ips, strings.TrimSpace(ans.Data))
			}
		}
		if len(ips) > 0 {
			return ips, nil
		}
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("no public IPv4 found via DoH for %s", host)
}

// ProbePublicHTTPS verifies that publicURL/health is reachable over HTTPS.
// If system DNS resolves the host to a FakeIP (198.18.0.0/15), it falls back
// to resolving the real public IPv4 via DoH and dialing it directly with SNI.
func ProbePublicHTTPS(ctx context.Context, publicURL string) error {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(publicURL), "/"))
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid public URL: %q", publicURL)
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		if u.Scheme == "http" {
			port = "80"
		} else {
			port = "443"
		}
	}
	probeURL := u.String() + "/health"

	addrs, lookupErr := net.DefaultResolver.LookupHost(ctx, host)
	hasFakeIP := false
	if lookupErr == nil {
		for _, a := range addrs {
			if IsFakeIPAddress(a) {
				hasFakeIP = true
				break
			}
		}
	}

	if hasFakeIP {
		if ips, dohErr := ResolvePublicIPv4ViaDoH(ctx, host); dohErr == nil && len(ips) > 0 {
			return probeHTTPSViaDirectIP(ctx, probeURL, host, ips[0], port)
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return err
	}
	resp, err := tunnelHTTPClient(8 * time.Second).Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 500 {
		return nil
	}
	return fmt.Errorf("probe %s returned HTTP %d", probeURL, resp.StatusCode)
}

func probeHTTPSViaDirectIP(ctx context.Context, probeURL, sniHost, ip, port string) error {
	dialer := &net.Dialer{Timeout: 6 * time.Second}
	tr := &http.Transport{
		DialContext: func(dctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(dctx, network, net.JoinHostPort(ip, port))
		},
		TLSClientConfig: &tls.Config{ServerName: sniHost, MinVersion: tls.VersionTLS12},
	}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return err
	}
	req.Host = sniHost
	resp, err := (&http.Client{Timeout: 8 * time.Second, Transport: tr}).Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 500 {
		return nil
	}
	return fmt.Errorf("direct SNI probe %s (%s) returned HTTP %d", probeURL, ip, resp.StatusCode)
}

// HealthProbeResult describes the outcome of probing publicURL/health.
type HealthProbeResult struct {
	StatusCode int
	Healthy    bool
}

// ProbePublicHealth verifies that publicURL/health returns HTTP 200 with a JSON
// body containing `"ok": true` (matching LocalMCP's /health endpoint).
// If system DNS resolves the host to a FakeIP (198.18.0.0/15), it falls back
// to resolving the real public IPv4 via DoH and dialing it directly with SNI.
func ProbePublicHealth(ctx context.Context, publicURL string) (*HealthProbeResult, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(publicURL), "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid public URL: %q", publicURL)
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		if u.Scheme == "http" {
			port = "80"
		} else {
			port = "443"
		}
	}
	probeURL := u.String() + "/health"

	addrs, lookupErr := net.DefaultResolver.LookupHost(ctx, host)
	hasFakeIP := false
	if lookupErr == nil {
		for _, a := range addrs {
			if IsFakeIPAddress(a) {
				hasFakeIP = true
				break
			}
		}
	}

	clientTimeout := 8 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 && rem < clientTimeout {
			clientTimeout = rem
		}
	}

	var resp *http.Response
	if hasFakeIP {
		if ips, dohErr := ResolvePublicIPv4ViaDoH(ctx, host); dohErr == nil && len(ips) > 0 {
			dialer := &net.Dialer{Timeout: clientTimeout}
			tr := &http.Transport{
				DialContext: func(dctx context.Context, network, _ string) (net.Conn, error) {
					return dialer.DialContext(dctx, network, net.JoinHostPort(ips[0], port))
				},
				TLSClientConfig: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12},
			}
			defer tr.CloseIdleConnections()
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
			if reqErr != nil {
				return nil, reqErr
			}
			req.Host = host
			resp, err = (&http.Client{Timeout: clientTimeout, Transport: tr}).Do(req)
		}
	}
	if resp == nil && err == nil {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		resp, err = tunnelHTTPClient(clientTimeout).Do(req)
	}
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	res := &HealthProbeResult{StatusCode: resp.StatusCode}
	if resp.StatusCode != http.StatusOK {
		return res, nil
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	if readErr != nil {
		return res, readErr
	}
	var payload struct {
		OK bool `json:"ok"`
	}
	if json.Unmarshal(body, &payload) == nil && payload.OK {
		res.Healthy = true
	}
	return res, nil
}

// isTsfunnelCertReadyEvent detects `{"event":"cert_ready",...}` lines emitted by tsfunnel.
func isTsfunnelCertReadyEvent(line string) bool {
	if !strings.Contains(line, `"cert_ready"`) {
		return false
	}
	var ev struct {
		Event string `json:"event"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &ev); err != nil {
		return false
	}
	return ev.Event == "cert_ready"
}

// ProbeLocalHealth verifies that the local LocalMCP HTTP server on 127.0.0.1:<port>/health
// is responsive and returns HTTP 200 with {"ok": true}. It bypasses system proxies.
func ProbeLocalHealth(ctx context.Context, port int) (*HealthProbeResult, error) {
	if port <= 0 {
		return nil, fmt.Errorf("invalid local port: %d", port)
	}
	timeout := 3 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 && rem < timeout {
			timeout = rem
		}
	}
	tr := &http.Transport{
		Proxy:       nil,
		DialContext: (&net.Dialer{Timeout: timeout}).DialContext,
	}
	defer tr.CloseIdleConnections()

	probeURL := fmt.Sprintf("http://127.0.0.1:%d/health", port)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: timeout, Transport: tr}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	res := &HealthProbeResult{StatusCode: resp.StatusCode}
	if resp.StatusCode != http.StatusOK {
		return res, nil
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	if readErr != nil {
		return res, readErr
	}
	var payload struct {
		OK bool `json:"ok"`
	}
	if json.Unmarshal(body, &payload) == nil && payload.OK {
		res.Healthy = true
	}
	return res, nil
}

// ProbeNetworkReachability performs a fast parallel TCP reachability probe to
// public DNS endpoints (1.1.1.1:443 and 223.5.5.5:443) to distinguish full
// local network outage from a tunnel-specific failure.
func ProbeNetworkReachability(ctx context.Context) bool {
	probeCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	targets := []string{"1.1.1.1:443", "223.5.5.5:443"}
	resCh := make(chan bool, len(targets))
	for _, target := range targets {
		go func(addr string) {
			d := &net.Dialer{Timeout: 2500 * time.Millisecond}
			conn, err := d.DialContext(probeCtx, "tcp", addr)
			if err == nil {
				_ = conn.Close()
				resCh <- true
				return
			}
			resCh <- false
		}(target)
	}
	for i := 0; i < len(targets); i++ {
		select {
		case ok := <-resCh:
			if ok {
				cancel()
				return true
			}
		case <-probeCtx.Done():
			return false
		}
	}
	return false
}

// ClassifyProbeFailure maps a public health probe outcome into a machine-readable failureReason.
func ClassifyProbeFailure(res *HealthProbeResult, err error) string {
	if res != nil {
		switch {
		case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
			return "public_auth_rejected"
		case res.StatusCode == http.StatusNotFound:
			return "public_route_not_found"
		case res.StatusCode >= 500:
			return "public_health_http_5xx"
		case !res.Healthy:
			return "public_health_unhealthy"
		}
	}
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "public_health_timeout"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "public_health_timeout"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "public_dns_error"
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "network is unreachable"),
		strings.Contains(low, "no route to host"),
		strings.Contains(low, "network is down"),
		strings.Contains(low, "host is unreachable"),
		strings.Contains(low, "socket operation was attempted to an unreachable network"):
		return "network_unavailable"
	case strings.Contains(low, "no such host"),
		strings.Contains(low, "lookup "):
		return "public_dns_error"
	case strings.Contains(low, "timeout"),
		strings.Contains(low, "deadline exceeded"):
		return "public_health_timeout"
	default:
		return "public_health_error"
	}
}

