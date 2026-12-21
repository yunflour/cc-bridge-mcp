package p2p

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// CandidateKind classifies a P2P UDP endpoint candidate.
type CandidateKind string

const (
	CandLAN    CandidateKind = "lan"
	CandUPnP   CandidateKind = "upnp"
	CandManual CandidateKind = "manual"
	CandSTUN   CandidateKind = "stun"
)

// Candidate represents a single reachable UDP address advertised by a peer.
type Candidate struct {
	Addr     string        `json:"addr"`
	Kind     CandidateKind `json:"kind"`
	Priority int           `json:"priority"`
}

// PeerDescriptor carries a peer's NAT profile, X25519 public key, and UDP candidates.
type PeerDescriptor struct {
	DeviceID   string      `json:"deviceId,omitempty"`
	NATType    NATType     `json:"natType"`
	PortStride int         `json:"portStride,omitempty"`
	PubKey     string      `json:"pubKey"` // base64url(32B X25519 public key)
	Candidates []Candidate `json:"candidates"`
}

// GatherCandidates collects LAN IPv4/IPv6, UPnP, manual WAN/DDNS, and STUN reflexive candidates
// for a bound UDP socket, ordered by Happy-Eyeballs priority (LAN -> Manual/UPnP -> STUN).
func GatherCandidates(
	ctx context.Context,
	localPort int,
	stunRes STUNProbeResult,
	upnpMap *PortMapping,
	externalHost string,
	externalPort int,
) []Candidate {
	var out []Candidate
	seen := make(map[string]struct{})
	add := func(addr string, kind CandidateKind, prio int) {
		addr = strings.TrimSpace(addr)
		if addr == "" {
			return
		}
		if _, ok := seen[addr]; ok {
			return
		}
		seen[addr] = struct{}{}
		out = append(out, Candidate{Addr: addr, Kind: kind, Priority: prio})
	}

	// 1. LAN & local interface addresses (Tier 0a: sub-5ms LAN direct)
	if localPort > 0 {
		for _, ip := range LocalInterfaceIPs() {
			hp := net.JoinHostPort(ip.String(), strconv.Itoa(localPort))
			if ip.To4() != nil && ip.IsPrivate() {
				add(hp, CandLAN, 100)
			} else if IsRoutableWANIP(ip) {
				// Global IPv6 or direct public IPv4 on host interface
				add(hp, CandLAN, 95)
			} else {
				add(hp, CandLAN, 85)
			}
		}
	}

	// 2. UPnP / NAT-PMP mapped WAN endpoint (Tier 0b)
	if upnpMap != nil && upnpMap.ExternalAddr() != "" {
		add(upnpMap.ExternalAddr(), CandUPnP, 90)
	}

	// 3. Manual external WAN IP or DDNS hostname (like kuku-remote's external_wan_host)
	extHost := strings.TrimSpace(externalHost)
	if extHost != "" {
		port := externalPort
		if port <= 0 {
			port = localPort
		}
		if port > 0 {
			if ip := net.ParseIP(extHost); ip != nil {
				add(net.JoinHostPort(ip.String(), strconv.Itoa(port)), CandManual, 92)
			} else {
				rctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
				ips, err := net.DefaultResolver.LookupIPAddr(rctx, extHost)
				cancel()
				if err == nil {
					for _, ipa := range ips {
						if !IsFakeIP(ipa.IP) {
							add(net.JoinHostPort(ipa.IP.String(), strconv.Itoa(port)), CandManual, 92)
						}
					}
				}
			}
		}
	} else if externalPort > 0 && stunRes.ExternalIP != "" {
		add(net.JoinHostPort(stunRes.ExternalIP, strconv.Itoa(externalPort)), CandManual, 91)
	}

	// 4. STUN reflexive WAN endpoints (Tier 0c)
	for _, r := range stunRes.Reflexive {
		if r != nil && r.Port > 0 && !IsFakeIP(r.IP) {
			add(r.String(), CandSTUN, 70)
		}
	}
	return out
}

// ExpandPunchTargets resolves peer candidates into UDP addresses and appends predicted
// symmetric-NAT port-stride / birthday-paradox spray targets when peer reports NATSymmetric.
func ExpandPunchTargets(peer PeerDescriptor) ([]*net.UDPAddr, map[string]CandidateKind) {
	var targets []*net.UDPAddr
	kinds := make(map[string]CandidateKind)
	seen := make(map[string]struct{})
	addAddr := func(a *net.UDPAddr, k CandidateKind) {
		if a == nil || a.IP == nil || a.Port <= 0 || a.Port > 65535 || IsFakeIP(a.IP) {
			return
		}
		key := a.String()
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		targets = append(targets, a)
		kinds[key] = k
	}

	var stunBases []*net.UDPAddr
	for _, c := range peer.Candidates {
		ua, err := net.ResolveUDPAddr("udp", c.Addr)
		if err != nil {
			continue
		}
		addAddr(ua, c.Kind)
		if c.Kind == CandSTUN {
			stunBases = append(stunBases, ua)
		}
	}

	// Symmetric NAT port-stride prediction & bounded window spray (inspired by kuku-remote)
	if peer.NATType == NATSymmetric && len(stunBases) > 0 {
		base := stunBases[len(stunBases)-1]
		stride := peer.PortStride
		if stride != 0 {
			for step := 1; step <= 8; step++ {
				p := base.Port + step*stride
				if p >= 1024 && p <= 65535 {
					addAddr(&net.UDPAddr{IP: base.IP, Port: p}, CandSTUN)
				}
			}
		}
		// Small bounded adjacent window around observed reflexive port
		for delta := -6; delta <= 12; delta++ {
			if delta == 0 {
				continue
			}
			p := base.Port + delta
			if p >= 1024 && p <= 65535 {
				addAddr(&net.UDPAddr{IP: base.IP, Port: p}, CandSTUN)
			}
		}
	}
	return targets, kinds
}

// ClassifyRoute returns "lan_direct", "wan_direct", or "wan_p2p" for a winning peer address.
func ClassifyRoute(addr *net.UDPAddr, kind CandidateKind) string {
	if addr == nil || addr.IP == nil {
		return "wan_p2p"
	}
	if addr.IP.IsLoopback() || addr.IP.IsPrivate() || kind == CandLAN {
		return "lan_direct"
	}
	if kind == CandUPnP || kind == CandManual {
		return "wan_direct"
	}
	return "wan_p2p"
}

// EncodePubKey encodes a 32-byte X25519 public key to base64url.
func EncodePubKey(pub [32]byte) string {
	return base64.RawURLEncoding.EncodeToString(pub[:])
}

// DecodePubKey decodes a base64url X25519 public key.
func DecodePubKey(raw string) ([32]byte, error) {
	var out [32]byte
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(raw))
	if err != nil || len(b) != 32 {
		return out, errors.New("invalid X25519 public key")
	}
	copy(out[:], b)
	return out, nil
}

// ConnectURI builds a shareable localmcp-p2p:// connection URI for CLI / UI copy-paste.
func ConnectURI(deviceID, signalURL, directAddr string) string {
	q := url.Values{}
	if strings.TrimSpace(signalURL) != "" {
		q.Set("signal", strings.TrimSpace(signalURL))
	}
	if strings.TrimSpace(directAddr) != "" {
		q.Set("direct", strings.TrimSpace(directAddr))
	}
	host := strings.TrimSpace(deviceID)
	if host == "" {
		host = "direct"
	}
	u := &url.URL{
		Scheme:   "localmcp-p2p",
		Host:     host,
		RawQuery: q.Encode(),
	}
	return u.String()
}

// ParseConnectURI parses a localmcp-p2p:// URI into (deviceID, signalURL, directAddr).
func ParseConnectURI(raw string) (deviceID, signalURL, directAddr string, ok bool) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "localmcp-p2p://") {
		return "", "", "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", "", false
	}
	deviceID = u.Host
	if deviceID == "direct" {
		deviceID = ""
	}
	q := u.Query()
	signalURL = strings.TrimSpace(q.Get("signal"))
	directAddr = strings.TrimSpace(q.Get("direct"))
	return deviceID, signalURL, directAddr, true
}

// FormatJSONCompact marshals v to compact JSON string (for diagnostics/logging).
func FormatJSONCompact(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}
