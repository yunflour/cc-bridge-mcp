package p2p

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// PortMapping describes an active router port mapping acquired via UPnP-IGD or NAT-PMP.
type PortMapping struct {
	Protocol     string `json:"protocol"` // "upnp" or "nat-pmp"
	ExternalIP   string `json:"externalIp"`
	ExternalPort int    `json:"externalPort"`
	InternalPort int    `json:"internalPort"`
	LeaseSeconds int    `json:"leaseSeconds"`
	controlURL   string
	serviceType  string
}

// ExternalAddr returns "ip:port".
func (m *PortMapping) ExternalAddr() string {
	if m == nil || m.ExternalIP == "" || m.ExternalPort <= 0 {
		return ""
	}
	return net.JoinHostPort(m.ExternalIP, fmt.Sprintf("%d", m.ExternalPort))
}

// Delete removes the port mapping on the router if it was created via UPnP-IGD.
func (m *PortMapping) Delete(ctx context.Context) error {
	if m == nil || m.Protocol != "upnp" || m.controlURL == "" {
		return nil
	}
	body := fmt.Sprintf(`<?xml version="1.0"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">
  <s:Body>
    <u:DeletePortMapping xmlns:u="%s">
      <NewRemoteHost></NewRemoteHost>
      <NewExternalPort>%d</NewExternalPort>
      <NewProtocol>UDP</NewProtocol>
    </u:DeletePortMapping>
  </s:Body>
</s:Envelope>`, m.serviceType, m.ExternalPort)
	_, err := soapRequest(ctx, m.controlURL, m.serviceType+"#DeletePortMapping", body)
	return err
}

// TryAutoPortMap attempts UPnP-IGD first and falls back to NAT-PMP (RFC 6886) to expose
// internalUDPPort on the local router.
func TryAutoPortMap(ctx context.Context, internalUDPPort int, leaseSeconds int) (*PortMapping, error) {
	if internalUDPPort <= 0 || internalUDPPort > 65535 {
		return nil, errors.New("invalid internal port")
	}
	if leaseSeconds <= 0 {
		leaseSeconds = 3600
	}
	pctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	if m, err := mapUPnP(pctx, internalUDPPort, leaseSeconds); err == nil && m != nil {
		return m, nil
	}
	if m, err := mapNATPMP(pctx, internalUDPPort, leaseSeconds); err == nil && m != nil {
		return m, nil
	}
	return nil, errors.New("no UPnP-IGD or NAT-PMP gateway responded")
}

func mapUPnP(ctx context.Context, port int, lease int) (*PortMapping, error) {
	localIP := pickPrimaryLANIPv4()
	if localIP == "" {
		return nil, errors.New("no local IPv4 address")
	}
	loc, err := discoverUPnPLocation(ctx)
	if err != nil {
		return nil, err
	}
	ctrlURL, svcType, err := fetchUPnPControlURL(ctx, loc)
	if err != nil {
		return nil, err
	}
	extIP, err := upnpGetExternalIP(ctx, ctrlURL, svcType)
	if err != nil || extIP == "" {
		return nil, fmt.Errorf("upnp get external ip: %w", err)
	}
	addBody := fmt.Sprintf(`<?xml version="1.0"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">
  <s:Body>
    <u:AddPortMapping xmlns:u="%s">
      <NewRemoteHost></NewRemoteHost>
      <NewExternalPort>%d</NewExternalPort>
      <NewProtocol>UDP</NewProtocol>
      <NewInternalPort>%d</NewInternalPort>
      <NewInternalClient>%s</NewInternalClient>
      <NewEnabled>1</NewEnabled>
      <NewPortMappingDescription>LocalMCP-P2P</NewPortMappingDescription>
      <NewLeaseDuration>%d</NewLeaseDuration>
    </u:AddPortMapping>
  </s:Body>
</s:Envelope>`, svcType, port, port, localIP, lease)
	if _, err := soapRequest(ctx, ctrlURL, svcType+"#AddPortMapping", addBody); err != nil {
		return nil, err
	}
	return &PortMapping{
		Protocol:     "upnp",
		ExternalIP:   extIP,
		ExternalPort: port,
		InternalPort: port,
		LeaseSeconds: lease,
		controlURL:   ctrlURL,
		serviceType:  svcType,
	}, nil
}

func discoverUPnPLocation(ctx context.Context) (string, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return "", err
	}
	defer conn.Close()

	mcast := &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}
	targets := []string{
		"urn:schemas-upnp-org:device:InternetGatewayDevice:1",
		"urn:schemas-upnp-org:device:InternetGatewayDevice:2",
		"urn:schemas-upnp-org:service:WANIPConnection:1",
	}
	for _, st := range targets {
		msg := fmt.Sprintf("M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 2\r\nST: %s\r\n\r\n", st)
		_, _ = conn.WriteToUDP([]byte(msg), mcast)
	}

	deadline := time.Now().Add(1800 * time.Millisecond)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetReadDeadline(deadline)
	buf := make([]byte, 2048)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			return "", err
		}
		lines := strings.Split(string(buf[:n]), "\n")
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if len(trimmed) > 9 && strings.EqualFold(trimmed[:9], "LOCATION:") {
				loc := strings.TrimSpace(trimmed[9:])
				if strings.HasPrefix(loc, "http://") || strings.HasPrefix(loc, "https://") {
					return loc, nil
				}
			}
		}
	}
}

func fetchUPnPControlURL(ctx context.Context, loc string) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, loc, nil)
	if err != nil {
		return "", "", err
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return "", "", err
	}

	// Walk XML tokens to find WANIPConnection or WANPPPConnection service
	dec := xml.NewDecoder(bytes.NewReader(data))
	var inService bool
	var curTag, svcType, ctrlURL string
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if name == "service" {
				inService = true
				svcType = ""
				ctrlURL = ""
			} else if inService {
				curTag = name
			}
		case xml.CharData:
			if inService {
				val := strings.TrimSpace(string(t))
				switch curTag {
				case "servicetype":
					svcType = val
				case "controlurl":
					ctrlURL = val
				}
			}
		case xml.EndElement:
			name := strings.ToLower(t.Name.Local)
			if name == "service" && inService {
				inService = false
				if strings.Contains(svcType, "WANIPConnection") || strings.Contains(svcType, "WANPPPConnection") {
					if ctrlURL != "" {
						base, err := url.Parse(loc)
						if err == nil {
							rel, err := url.Parse(ctrlURL)
							if err == nil {
								return base.ResolveReference(rel).String(), svcType, nil
							}
						}
					}
				}
			}
			curTag = ""
		}
	}
	return "", "", errors.New("no WANIPConnection/WANPPPConnection service found in UPnP description")
}

func upnpGetExternalIP(ctx context.Context, ctrlURL, svcType string) (string, error) {
	body := fmt.Sprintf(`<?xml version="1.0"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/">
  <s:Body>
    <u:GetExternalIPAddress xmlns:u="%s"></u:GetExternalIPAddress>
  </s:Body>
</s:Envelope>`, svcType)
	respData, err := soapRequest(ctx, ctrlURL, svcType+"#GetExternalIPAddress", body)
	if err != nil {
		return "", err
	}
	dec := xml.NewDecoder(bytes.NewReader(respData))
	var inTag bool
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			inTag = strings.EqualFold(t.Name.Local, "NewExternalIPAddress")
		case xml.CharData:
			if inTag {
				ip := strings.TrimSpace(string(t))
				if net.ParseIP(ip) != nil {
					return ip, nil
				}
			}
		case xml.EndElement:
			inTag = false
		}
	}
	return "", errors.New("external IP not found in UPnP response")
}

func soapRequest(ctx context.Context, ctrlURL, soapAction, body string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ctrlURL, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header.Set("SOAPAction", `"`+soapAction+`"`)
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("soap %s status %d", soapAction, resp.StatusCode)
	}
	return data, nil
}

// mapNATPMP implements RFC 6886 NAT-PMP UDP mapping against common /24 gateway (.1).
func mapNATPMP(ctx context.Context, port int, lease int) (*PortMapping, error) {
	localIPStr := pickPrimaryLANIPv4()
	ip := net.ParseIP(localIPStr).To4()
	if ip == nil {
		return nil, errors.New("no LAN IPv4")
	}
	gw := &net.UDPAddr{IP: net.IPv4(ip[0], ip[1], ip[2], 1), Port: 5351}
	conn, err := net.DialUDP("udp4", nil, gw)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	deadline := time.Now().Add(1200 * time.Millisecond)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)

	// Step 1: Request external IPv4 (version=0, opcode=0)
	if _, err := conn.Write([]byte{0, 0}); err != nil {
		return nil, err
	}
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil || n < 12 || buf[0] != 0 || buf[1] != 128 || binary.BigEndian.Uint16(buf[2:4]) != 0 {
		return nil, errors.New("nat-pmp external ip failed")
	}
	extIP := net.IPv4(buf[8], buf[9], buf[10], buf[11]).String()

	// Step 2: Request UDP mapping (version=0, opcode=1)
	req := make([]byte, 12)
	req[0] = 0
	req[1] = 1 // UDP
	binary.BigEndian.PutUint16(req[4:6], uint16(port))
	binary.BigEndian.PutUint16(req[6:8], uint16(port))
	binary.BigEndian.PutUint32(req[8:12], uint32(lease))
	if _, err := conn.Write(req); err != nil {
		return nil, err
	}
	n, err = conn.Read(buf)
	if err != nil || n < 16 || buf[0] != 0 || buf[1] != 129 || binary.BigEndian.Uint16(buf[2:4]) != 0 {
		return nil, errors.New("nat-pmp map udp failed")
	}
	extPort := int(binary.BigEndian.Uint16(buf[10:12]))
	gotLease := int(binary.BigEndian.Uint32(buf[12:16]))
	return &PortMapping{
		Protocol:     "nat-pmp",
		ExternalIP:   extIP,
		ExternalPort: extPort,
		InternalPort: port,
		LeaseSeconds: gotLease,
	}, nil
}

func pickPrimaryLANIPv4() string {
	for _, ip := range LocalInterfaceIPs() {
		if v4 := ip.To4(); v4 != nil && v4.IsPrivate() {
			return v4.String()
		}
	}
	return ""
}
