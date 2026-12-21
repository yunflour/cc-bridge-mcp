package p2p

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"
)

const (
	stunBindingRequest      = 0x0001
	stunBindingResponse     = 0x0101
	stunMagicCookie         = 0x2112A442
	stunAttrMappedAddress   = 0x0001
	stunAttrXorMappedAddr   = 0x0020
	stunHeaderLen           = 20
	defaultSTUNProbeTimeout = 2500 * time.Millisecond
)

// DefaultSTUNServers lists reliable public STUN servers (CN-friendly + global) used for NAT discovery.
var DefaultSTUNServers = []string{
	"stun.miwifi.com:3478",
	"stun.qq.com:3478",
	"stun.cloudflare.com:3478",
	"stun.l.google.com:19302",
}

// NATType classifies the observed NAT mapping behavior.
type NATType string

const (
	NATUnknown   NATType = "unknown"
	NATOpen      NATType = "open"
	NATCone      NATType = "cone"
	NATSymmetric NATType = "symmetric"
)

// STUNProbeResult summarizes the reflexive endpoint, NAT type, and port stride discovered via STUN.
type STUNProbeResult struct {
	NATType      NATType        `json:"natType"`
	ExternalIP   string         `json:"externalIp,omitempty"`
	ExternalPort int            `json:"externalPort,omitempty"`
	ExternalAddr string         `json:"externalAddr,omitempty"`
	PortStride   int            `json:"portStride,omitempty"`
	Samples      []string       `json:"samples,omitempty"`
	ServersUsed  []string       `json:"serversUsed,omitempty"`
	Error        string         `json:"error,omitempty"`
	LocalAddr    *net.UDPAddr   `json:"-"`
	Reflexive    []*net.UDPAddr `json:"-"`
}

// BuildSTUNBindingRequest encodes a 20-byte RFC 5389 STUN Binding Request.
func BuildSTUNBindingRequest(txID [12]byte) []byte {
	buf := make([]byte, stunHeaderLen)
	binary.BigEndian.PutUint16(buf[0:2], stunBindingRequest)
	binary.BigEndian.PutUint16(buf[2:4], 0)
	binary.BigEndian.PutUint32(buf[4:8], stunMagicCookie)
	copy(buf[8:20], txID[:])
	return buf
}

// BuildSTUNBindingResponse encodes an RFC 5389 STUN Binding Response with XOR-MAPPED-ADDRESS.
func BuildSTUNBindingResponse(txID [12]byte, clientAddr *net.UDPAddr) ([]byte, error) {
	if clientAddr == nil || clientAddr.IP == nil {
		return nil, errors.New("nil client address")
	}
	var attr []byte
	if v4 := clientAddr.IP.To4(); v4 != nil {
		attr = make([]byte, 12)
		binary.BigEndian.PutUint16(attr[0:2], stunAttrXorMappedAddr)
		binary.BigEndian.PutUint16(attr[2:4], 8)
		attr[4] = 0
		attr[5] = 0x01 // IPv4
		xPort := uint16(clientAddr.Port) ^ uint16(stunMagicCookie>>16)
		binary.BigEndian.PutUint16(attr[6:8], xPort)
		cookieBytes := make([]byte, 4)
		binary.BigEndian.PutUint32(cookieBytes, stunMagicCookie)
		for i := 0; i < 4; i++ {
			attr[8+i] = v4[i] ^ cookieBytes[i]
		}
	} else if v6 := clientAddr.IP.To16(); v6 != nil {
		attr = make([]byte, 24)
		binary.BigEndian.PutUint16(attr[0:2], stunAttrXorMappedAddr)
		binary.BigEndian.PutUint16(attr[2:4], 20)
		attr[4] = 0
		attr[5] = 0x02 // IPv6
		xPort := uint16(clientAddr.Port) ^ uint16(stunMagicCookie>>16)
		binary.BigEndian.PutUint16(attr[6:8], xPort)
		mask := make([]byte, 16)
		binary.BigEndian.PutUint32(mask[0:4], stunMagicCookie)
		copy(mask[4:16], txID[:])
		for i := 0; i < 16; i++ {
			attr[8+i] = v6[i] ^ mask[i]
		}
	} else {
		return nil, errors.New("unsupported IP family")
	}

	resp := make([]byte, stunHeaderLen+len(attr))
	binary.BigEndian.PutUint16(resp[0:2], stunBindingResponse)
	binary.BigEndian.PutUint16(resp[2:4], uint16(len(attr)))
	binary.BigEndian.PutUint32(resp[4:8], stunMagicCookie)
	copy(resp[8:20], txID[:])
	copy(resp[20:], attr)
	return resp, nil
}

// IsSTUNBindingRequest checks if pkt is a valid RFC 5389 STUN Binding Request and extracts its transaction ID.
func IsSTUNBindingRequest(pkt []byte) ([12]byte, bool) {
	var txID [12]byte
	if len(pkt) < stunHeaderLen {
		return txID, false
	}
	if binary.BigEndian.Uint16(pkt[0:2]) != stunBindingRequest {
		return txID, false
	}
	if binary.BigEndian.Uint32(pkt[4:8]) != stunMagicCookie {
		return txID, false
	}
	copy(txID[:], pkt[8:20])
	return txID, true
}

// ParseSTUNBindingResponse extracts the mapped UDPAddr from an RFC 5389 STUN Binding Response.
func ParseSTUNBindingResponse(pkt []byte, expectedTxID [12]byte) (*net.UDPAddr, error) {
	if len(pkt) < stunHeaderLen {
		return nil, errors.New("stun response too short")
	}
	if binary.BigEndian.Uint16(pkt[0:2]) != stunBindingResponse {
		return nil, errors.New("not a stun binding response")
	}
	if binary.BigEndian.Uint32(pkt[4:8]) != stunMagicCookie {
		return nil, errors.New("invalid stun magic cookie")
	}
	for i := 0; i < 12; i++ {
		if pkt[8+i] != expectedTxID[i] {
			return nil, errors.New("stun transaction ID mismatch")
		}
	}
	msgLen := int(binary.BigEndian.Uint16(pkt[2:4]))
	end := stunHeaderLen + msgLen
	if end > len(pkt) {
		end = len(pkt)
	}

	var fallback *net.UDPAddr
	offset := stunHeaderLen
	for offset+4 <= end {
		attrType := binary.BigEndian.Uint16(pkt[offset : offset+2])
		attrLen := int(binary.BigEndian.Uint16(pkt[offset+2 : offset+4]))
		offset += 4
		if offset+attrLen > end {
			break
		}
		val := pkt[offset : offset+attrLen]
		switch attrType {
		case stunAttrXorMappedAddr:
			if addr, err := decodeSTUNAddr(val, true, expectedTxID); err == nil {
				return addr, nil
			}
		case stunAttrMappedAddress:
			if addr, err := decodeSTUNAddr(val, false, expectedTxID); err == nil {
				fallback = addr
			}
		}
		// Attributes are padded to 4-byte boundaries
		padded := (attrLen + 3) &^ 3
		offset += padded
	}
	if fallback != nil {
		return fallback, nil
	}
	return nil, errors.New("no mapped address in stun response")
}

func decodeSTUNAddr(val []byte, xor bool, txID [12]byte) (*net.UDPAddr, error) {
	if len(val) < 8 {
		return nil, errors.New("address attribute too short")
	}
	family := val[1]
	port := binary.BigEndian.Uint16(val[2:4])
	if xor {
		port ^= uint16(stunMagicCookie >> 16)
	}
	switch family {
	case 0x01: // IPv4
		ip := make(net.IP, 4)
		copy(ip, val[4:8])
		if xor {
			var cookie [4]byte
			binary.BigEndian.PutUint32(cookie[:], stunMagicCookie)
			for i := 0; i < 4; i++ {
				ip[i] ^= cookie[i]
			}
		}
		return &net.UDPAddr{IP: ip, Port: int(port)}, nil
	case 0x02: // IPv6
		if len(val) < 20 {
			return nil, errors.New("ipv6 attribute too short")
		}
		ip := make(net.IP, 16)
		copy(ip, val[4:20])
		if xor {
			var mask [16]byte
			binary.BigEndian.PutUint32(mask[0:4], stunMagicCookie)
			copy(mask[4:16], txID[:])
			for i := 0; i < 16; i++ {
				ip[i] ^= mask[i]
			}
		}
		return &net.UDPAddr{IP: ip, Port: int(port)}, nil
	default:
		return nil, fmt.Errorf("unknown stun address family %d", family)
	}
}

// IsFakeIP reports whether ip falls in 198.18.0.0/15 (Clash/mihomo/sing-box TUN FakeIP).
func IsFakeIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	return v4 != nil && v4[0] == 198 && (v4[1] == 18 || v4[1] == 19)
}

// IsRoutableWANIP reports whether ip is a globally routable public IPv4 or IPv6 address.
func IsRoutableWANIP(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		if IsFakeIP(v4) {
			return false
		}
		// CGNAT 100.64.0.0/10
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return false
		}
		return true
	}
	return ip.IsGlobalUnicast()
}

// ProbeSTUNOnConn probes one or more STUN servers using the given UDPConn (preserving its NAT mapping)
// and classifies the NAT type (open / cone / symmetric) and port stride.
func ProbeSTUNOnConn(ctx context.Context, conn *net.UDPConn, servers []string) STUNProbeResult {
	res := STUNProbeResult{NATType: NATUnknown}
	if conn == nil {
		res.Error = "nil udp socket"
		return res
	}
	if la, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		res.LocalAddr = la
	}
	if len(servers) == 0 {
		servers = DefaultSTUNServers
	}

	var samples []*net.UDPAddr
	var used []string
	buf := make([]byte, 1500)

	for _, srv := range servers {
		srv = strings.TrimSpace(srv)
		if srv == "" {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		raddr, err := resolveUDPAddrNoFakeIP(ctx, srv)
		if err != nil {
			continue
		}
		mapped, err := probeSingleSTUN(ctx, conn, raddr, buf)
		if err != nil || mapped == nil || mapped.Port <= 0 {
			continue
		}
		samples = append(samples, mapped)
		used = append(used, srv)
		res.Samples = append(res.Samples, mapped.String())
		// 2 distinct STUN responses are sufficient to classify Cone vs Symmetric NAT
		if len(samples) >= 2 {
			break
		}
	}

	_ = conn.SetReadDeadline(time.Time{})

	if len(samples) == 0 {
		res.Error = "all STUN servers timed out or unreachable"
		return res
	}

	res.ServersUsed = used
	res.Reflexive = samples
	last := samples[len(samples)-1]
	res.ExternalIP = last.IP.String()
	res.ExternalPort = last.Port
	res.ExternalAddr = last.String()

	// Check if any local interface matches external IP directly (Open / Direct)
	localIPs := LocalInterfaceIPs()
	isLocalIP := false
	for _, lip := range localIPs {
		if lip.Equal(last.IP) {
			isLocalIP = true
			break
		}
	}
	if isLocalIP && res.LocalAddr != nil && res.LocalAddr.Port == last.Port {
		res.NATType = NATOpen
		return res
	}

	if len(samples) == 1 {
		res.NATType = NATCone
		return res
	}

	// Compare mapped ports across 2+ STUN servers
	first := samples[0]
	second := samples[1]
	if first.IP.Equal(second.IP) && first.Port == second.Port {
		res.NATType = NATCone
		res.PortStride = 0
	} else {
		res.NATType = NATSymmetric
		delta := second.Port - first.Port
		if delta >= -64 && delta <= 64 && delta != 0 {
			res.PortStride = delta
		}
	}
	return res
}

func resolveUDPAddrNoFakeIP(ctx context.Context, hostPort string) (*net.UDPAddr, error) {
	host, portStr, err := net.SplitHostPort(hostPort)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); ip != nil {
		return net.ResolveUDPAddr("udp", hostPort)
	}
	rctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIPAddr(rctx, host)
	if err != nil {
		return nil, err
	}
	for _, ipa := range ips {
		if v4 := ipa.IP.To4(); v4 != nil && !IsFakeIP(v4) {
			return net.ResolveUDPAddr("udp4", net.JoinHostPort(v4.String(), portStr))
		}
	}
	for _, ipa := range ips {
		if !IsFakeIP(ipa.IP) {
			return net.ResolveUDPAddr("udp", net.JoinHostPort(ipa.IP.String(), portStr))
		}
	}
	return nil, fmt.Errorf("no non-fake IP for %s", hostPort)
}

func probeSingleSTUN(ctx context.Context, conn *net.UDPConn, raddr *net.UDPAddr, buf []byte) (*net.UDPAddr, error) {
	var txID [12]byte
	if _, err := rand.Read(txID[:]); err != nil {
		return nil, err
	}
	req := BuildSTUNBindingRequest(txID)
	deadline := time.Now().Add(defaultSTUNProbeTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}

	// Send up to 2 probes (initial + 1 retry after 600ms) to handle UDP packet loss
	for attempt := 0; attempt < 2; attempt++ {
		if _, err := conn.WriteToUDP(req, raddr); err != nil {
			return nil, err
		}
		stepDeadline := time.Now().Add(900 * time.Millisecond)
		if stepDeadline.After(deadline) {
			stepDeadline = deadline
		}
		_ = conn.SetReadDeadline(stepDeadline)
		for {
			n, _, err := conn.ReadFromUDP(buf)
			if err != nil {
				break
			}
			if mapped, perr := ParseSTUNBindingResponse(buf[:n], txID); perr == nil {
				return mapped, nil
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
	}
	return nil, errors.New("stun probe timeout")
}

func isVirtualInterfaceName(name string) bool {
	n := strings.ToLower(name)
	for _, kw := range []string{"vmware", "vmnet", "vbox", "virtual", "vethernet", "hyper-v", "wsl", "docker", "br-", "virbr", "tailscale", "zerotier", "clash", "mihomo", "sing-box", "tun", "tap", "utun", "wg", "hamachi"} {
		if strings.Contains(n, kw) {
			return true
		}
	}
	return false
}

// LocalInterfaceIPs returns non-loopback, non-link-local, non-FakeIP unicast IPv4 and IPv6 addresses,
// ordering physical LAN interfaces ahead of virtual adapters (VMware/VirtualBox/Hyper-V/WSL/Docker/VPN).
func LocalInterfaceIPs() []net.IP {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var physical, virtual []net.IP
	seen := make(map[string]struct{})
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		isVirt := isVirtualInterfaceName(iface.Name)
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || IsFakeIP(ip) {
				continue
			}
			if v4 := ip.To4(); v4 != nil {
				ip = v4
			}
			key := ip.String()
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			if isVirt {
				virtual = append(virtual, ip)
			} else {
				physical = append(physical, ip)
			}
		}
	}
	sortIPv4First := func(ips []net.IP) {
		sort.SliceStable(ips, func(i, j int) bool {
			return (ips[i].To4() != nil) && (ips[j].To4() == nil)
		})
	}
	sortIPv4First(physical)
	sortIPv4First(virtual)
	return append(physical, virtual...)
}
