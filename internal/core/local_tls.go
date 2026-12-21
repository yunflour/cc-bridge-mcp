package core

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// LocalTLSStatus describes the current local HTTPS certificate state for UI/CLI inspection.
type LocalTLSStatus struct {
	Enabled           bool     `json:"enabled"`
	Ready             bool     `json:"ready"`
	Source            string   `json:"source"` // "auto" or "custom"
	CertPath          string   `json:"certPath,omitempty"`
	KeyPath           string   `json:"keyPath,omitempty"`
	CAPath            string   `json:"caPath,omitempty"`
	HasCA             bool     `json:"hasCa"`
	Hosts             []string `json:"hosts,omitempty"`
	NotAfter          string   `json:"notAfter,omitempty"`
	FingerprintSHA256 string   `json:"fingerprintSha256,omitempty"`
	Error             string   `json:"error,omitempty"`
}

// LocalTLSManager manages auto-generated or user-supplied TLS certificates for local HTTPS mode.
type LocalTLSManager struct {
	config *RuntimeConfig

	mu             sync.Mutex
	cachedCert     *tls.Certificate
	cachedLeaf     *x509.Certificate
	cachedSource   string
	cachedCertPath string
	cachedKeyPath  string
	cachedCAPath   string
	cachedCertMod  time.Time
	cachedKeyMod   time.Time
	cachedHostsKey string
	lastError      string
}

// NewLocalTLSManager constructs a LocalTLSManager bound to cfg.
func NewLocalTLSManager(cfg *RuntimeConfig) *LocalTLSManager {
	return &LocalTLSManager{config: cfg}
}

func (m *LocalTLSManager) tlsDir(st ConfigState) string {
	base := st.ArtifactDir
	if base == "" {
		base = filepath.Join(st.Cwd, ".mcp-artifacts")
	}
	return filepath.Join(base, "tls")
}

func normalizeTLSHosts(extra []string) (dnsNames []string, ipAddrs []net.IP, all []string) {
	dnsSeen := map[string]struct{}{"localhost": {}}
	ipSeen := map[string]struct{}{"127.0.0.1": {}, "::1": {}}
	dnsNames = []string{"localhost"}
	ipAddrs = []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}

	for _, raw := range extra {
		h := strings.TrimSpace(raw)
		if h == "" {
			continue
		}
		if hostOnly, _, err := net.SplitHostPort(h); err == nil {
			h = hostOnly
		}
		h = strings.Trim(h, "[]")
		if ip := net.ParseIP(h); ip != nil {
			s := ip.String()
			if _, ok := ipSeen[s]; !ok {
				ipSeen[s] = struct{}{}
				ipAddrs = append(ipAddrs, ip)
			}
			continue
		}
		lower := strings.ToLower(h)
		if _, ok := dnsSeen[lower]; !ok {
			dnsSeen[lower] = struct{}{}
			dnsNames = append(dnsNames, lower)
		}
	}

	sort.Strings(dnsNames)
	ipStrs := make([]string, 0, len(ipAddrs))
	for _, ip := range ipAddrs {
		ipStrs = append(ipStrs, ip.String())
	}
	sort.Strings(ipStrs)
	all = make([]string, 0, len(dnsNames)+len(ipStrs))
	all = append(all, dnsNames...)
	all = append(all, ipStrs...)
	return dnsNames, ipAddrs, all
}

func certMatchesHosts(leaf *x509.Certificate, wantDNS []string, wantIPs []net.IP) bool {
	if leaf == nil {
		return false
	}
	haveDNS := make(map[string]struct{}, len(leaf.DNSNames))
	for _, d := range leaf.DNSNames {
		haveDNS[strings.ToLower(d)] = struct{}{}
	}
	for _, d := range wantDNS {
		if _, ok := haveDNS[strings.ToLower(d)]; !ok {
			return false
		}
	}
	haveIP := make(map[string]struct{}, len(leaf.IPAddresses))
	for _, ip := range leaf.IPAddresses {
		haveIP[ip.String()] = struct{}{}
	}
	for _, ip := range wantIPs {
		if _, ok := haveIP[ip.String()]; !ok {
			return false
		}
	}
	return true
}

func formatCertFingerprint(leaf *x509.Certificate) string {
	if leaf == nil {
		return ""
	}
	sum := sha256.Sum256(leaf.Raw)
	raw := strings.ToUpper(hex.EncodeToString(sum[:]))
	var sb strings.Builder
	sb.Grow(len(raw) + len(raw)/2)
	for i := 0; i < len(raw); i += 2 {
		if i > 0 {
			sb.WriteByte(':')
		}
		sb.WriteString(raw[i : i+2])
	}
	return sb.String()
}

func extractCertHosts(leaf *x509.Certificate) []string {
	if leaf == nil {
		return nil
	}
	out := make([]string, 0, len(leaf.DNSNames)+len(leaf.IPAddresses))
	out = append(out, leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		out = append(out, ip.String())
	}
	sort.Strings(out)
	return out
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	return rand.Int(rand.Reader, limit)
}

func writePEMFile(path, blockType string, der []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data := pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der})
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return os.WriteFile(path, data, perm)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(path, data, perm)
	}
	return nil
}

func loadOrCreateCA(caCertPath, caKeyPath string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	if certPEM, err := os.ReadFile(caCertPath); err == nil {
		if keyPEM, kerr := os.ReadFile(caKeyPath); kerr == nil {
			cb, _ := pem.Decode(certPEM)
			kb, _ := pem.Decode(keyPEM)
			if cb != nil && kb != nil {
				caCert, err1 := x509.ParseCertificate(cb.Bytes)
				caKey, err2 := x509.ParseECPrivateKey(kb.Bytes)
				if err1 == nil && err2 == nil && caCert.IsCA && time.Now().Add(30*24*time.Hour).Before(caCert.NotAfter) {
					return caCert, caKey, nil
				}
			}
		}
	}

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "LocalMCP Local Root CA",
			Organization: []string{"LocalMCP"},
		},
		NotBefore:             now.Add(-1 * time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, nil, err
	}
	caCert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(caKey)
	if err != nil {
		return nil, nil, err
	}
	if err := writePEMFile(caCertPath, "CERTIFICATE", der, 0o644); err != nil {
		return nil, nil, err
	}
	if err := writePEMFile(caKeyPath, "EC PRIVATE KEY", keyDER, 0o600); err != nil {
		return nil, nil, err
	}
	return caCert, caKey, nil
}

func generateLeafCert(certPath, keyPath string, caCert *x509.Certificate, caKey *ecdsa.PrivateKey, dnsNames []string, ipAddrs []net.IP) error {
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, err := randomSerial()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "localhost",
			Organization: []string{"LocalMCP"},
		},
		NotBefore:             now.Add(-1 * time.Hour),
		NotAfter:              now.AddDate(0, 0, 397),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ipAddrs,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		return err
	}
	if err := writePEMFile(certPath, "CERTIFICATE", der, 0o644); err != nil {
		return err
	}
	return writePEMFile(keyPath, "EC PRIVATE KEY", keyDER, 0o600)
}

func (m *LocalTLSManager) loadLocked(st ConfigState) (*tls.Certificate, *x509.Certificate, error) {
	customCert := strings.TrimSpace(st.LocalTLSCert)
	customKey := strings.TrimSpace(st.LocalTLSKey)
	if customCert != "" || customKey != "" {
		if customCert == "" || customKey == "" {
			err := fmt.Errorf("both LOCAL_TLS_CERT and LOCAL_TLS_KEY must be specified together")
			m.lastError = err.Error()
			return nil, nil, err
		}
		ci, err1 := os.Stat(customCert)
		ki, err2 := os.Stat(customKey)
		if err1 != nil {
			m.lastError = fmt.Sprintf("read cert %q: %v", customCert, err1)
			return nil, nil, err1
		}
		if err2 != nil {
			m.lastError = fmt.Sprintf("read key %q: %v", customKey, err2)
			return nil, nil, err2
		}
		if m.cachedCert != nil && m.cachedSource == "custom" &&
			m.cachedCertPath == customCert && m.cachedKeyPath == customKey &&
			m.cachedCertMod.Equal(ci.ModTime()) && m.cachedKeyMod.Equal(ki.ModTime()) {
			return m.cachedCert, m.cachedLeaf, nil
		}
		pair, err := tls.LoadX509KeyPair(customCert, customKey)
		if err != nil {
			m.lastError = fmt.Sprintf("load TLS key pair: %v", err)
			return nil, nil, err
		}
		var leaf *x509.Certificate
		if len(pair.Certificate) > 0 {
			leaf, _ = x509.ParseCertificate(pair.Certificate[0])
			pair.Leaf = leaf
		}
		m.cachedCert = &pair
		m.cachedLeaf = leaf
		m.cachedSource = "custom"
		m.cachedCertPath = customCert
		m.cachedKeyPath = customKey
		m.cachedCAPath = ""
		m.cachedCertMod = ci.ModTime()
		m.cachedKeyMod = ki.ModTime()
		m.cachedHostsKey = ""
		m.lastError = ""
		return m.cachedCert, m.cachedLeaf, nil
	}

	// Auto-managed local CA + leaf cert under .mcp-artifacts/tls/
	dir := m.tlsDir(st)
	caCertPath := filepath.Join(dir, "ca.crt")
	caKeyPath := filepath.Join(dir, "ca.key")
	certPath := filepath.Join(dir, "server.crt")
	keyPath := filepath.Join(dir, "server.key")

	wantDNS, wantIPs, allHosts := normalizeTLSHosts(st.LocalTLSHosts)
	hostsKey := strings.Join(allHosts, ",")

	if m.cachedCert != nil && m.cachedSource == "auto" &&
		m.cachedCertPath == certPath && m.cachedKeyPath == keyPath &&
		m.cachedHostsKey == hostsKey && m.cachedLeaf != nil &&
		time.Now().Add(30*24*time.Hour).Before(m.cachedLeaf.NotAfter) {
		if ci, err := os.Stat(certPath); err == nil && ci.ModTime().Equal(m.cachedCertMod) {
			return m.cachedCert, m.cachedLeaf, nil
		}
	}

	caCert, caKey, err := loadOrCreateCA(caCertPath, caKeyPath)
	if err != nil {
		m.lastError = fmt.Sprintf("create local CA: %v", err)
		return nil, nil, err
	}

	needGen := true
	if pair, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil && len(pair.Certificate) > 0 {
		if leaf, perr := x509.ParseCertificate(pair.Certificate[0]); perr == nil {
			// Verify leaf is signed by current CA, not expiring soon, and covers all desired SANs.
			pool := x509.NewCertPool()
			pool.AddCert(caCert)
			_, verr := leaf.Verify(x509.VerifyOptions{
				Roots:     pool,
				KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			})
			if verr == nil && time.Now().Add(30*24*time.Hour).Before(leaf.NotAfter) && certMatchesHosts(leaf, wantDNS, wantIPs) {
				needGen = false
				pair.Leaf = leaf
				ci, _ := os.Stat(certPath)
				ki, _ := os.Stat(keyPath)
				m.cachedCert = &pair
				m.cachedLeaf = leaf
				m.cachedSource = "auto"
				m.cachedCertPath = certPath
				m.cachedKeyPath = keyPath
				m.cachedCAPath = caCertPath
				if ci != nil {
					m.cachedCertMod = ci.ModTime()
				}
				if ki != nil {
					m.cachedKeyMod = ki.ModTime()
				}
				m.cachedHostsKey = hostsKey
				m.lastError = ""
				return m.cachedCert, m.cachedLeaf, nil
			}
		}
	}

	if needGen {
		if err := generateLeafCert(certPath, keyPath, caCert, caKey, wantDNS, wantIPs); err != nil {
			m.lastError = fmt.Sprintf("generate local TLS cert: %v", err)
			return nil, nil, err
		}
	}

	pair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		m.lastError = fmt.Sprintf("load generated TLS cert: %v", err)
		return nil, nil, err
	}
	var leaf *x509.Certificate
	if len(pair.Certificate) > 0 {
		leaf, _ = x509.ParseCertificate(pair.Certificate[0])
		pair.Leaf = leaf
	}
	ci, _ := os.Stat(certPath)
	ki, _ := os.Stat(keyPath)
	m.cachedCert = &pair
	m.cachedLeaf = leaf
	m.cachedSource = "auto"
	m.cachedCertPath = certPath
	m.cachedKeyPath = keyPath
	m.cachedCAPath = caCertPath
	if ci != nil {
		m.cachedCertMod = ci.ModTime()
	}
	if ki != nil {
		m.cachedKeyMod = ki.ModTime()
	}
	m.cachedHostsKey = hostsKey
	m.lastError = ""
	return m.cachedCert, m.cachedLeaf, nil
}

// GetCertificate satisfies tls.Config.GetCertificate and hot-loads or auto-generates the local cert.
func (m *LocalTLSManager) GetCertificate(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
	st := m.config.State()
	m.mu.Lock()
	defer m.mu.Unlock()
	cert, _, err := m.loadLocked(st)
	return cert, err
}

// EnsureCert eagerly loads or generates the local TLS certificate and returns its status snapshot.
func (m *LocalTLSManager) EnsureCert() (LocalTLSStatus, error) {
	st := m.config.State()
	m.mu.Lock()
	defer m.mu.Unlock()
	_, _, err := m.loadLocked(st)
	return m.buildStatusLocked(st), err
}

// Regenerate deletes the auto-generated leaf certificate (and optionally the local CA) and creates fresh ones.
func (m *LocalTLSManager) Regenerate(resetCA bool) (LocalTLSStatus, error) {
	st := m.config.State()
	m.mu.Lock()
	defer m.mu.Unlock()

	if strings.TrimSpace(st.LocalTLSCert) != "" || strings.TrimSpace(st.LocalTLSKey) != "" {
		m.cachedCert = nil
		m.cachedLeaf = nil
		_, _, err := m.loadLocked(st)
		return m.buildStatusLocked(st), err
	}

	dir := m.tlsDir(st)
	_ = os.Remove(filepath.Join(dir, "server.crt"))
	_ = os.Remove(filepath.Join(dir, "server.key"))
	if resetCA {
		_ = os.Remove(filepath.Join(dir, "ca.crt"))
		_ = os.Remove(filepath.Join(dir, "ca.key"))
	}
	m.cachedCert = nil
	m.cachedLeaf = nil
	_, _, err := m.loadLocked(st)
	return m.buildStatusLocked(st), err
}

// CACertPEM returns the PEM-encoded auto-generated local root CA certificate.
func (m *LocalTLSManager) CACertPEM() ([]byte, error) {
	st := m.config.State()
	m.mu.Lock()
	defer m.mu.Unlock()
	dir := m.tlsDir(st)
	caCertPath := filepath.Join(dir, "ca.crt")
	if b, err := os.ReadFile(caCertPath); err == nil && len(b) > 0 {
		return b, nil
	}
	if _, _, err := m.loadLocked(st); err != nil {
		return nil, err
	}
	return os.ReadFile(caCertPath)
}

// Status returns the current local TLS metadata without forcing cert generation when disabled.
func (m *LocalTLSManager) Status() LocalTLSStatus {
	st := m.config.State()
	m.mu.Lock()
	defer m.mu.Unlock()
	if st.LocalHTTPS && m.cachedCert == nil {
		_, _, _ = m.loadLocked(st)
	}
	return m.buildStatusLocked(st)
}

func (m *LocalTLSManager) buildStatusLocked(st ConfigState) LocalTLSStatus {
	source := "auto"
	if strings.TrimSpace(st.LocalTLSCert) != "" || strings.TrimSpace(st.LocalTLSKey) != "" {
		source = "custom"
	}
	dir := m.tlsDir(st)
	caPath := filepath.Join(dir, "ca.crt")
	_, caErr := os.Stat(caPath)
	hasCA := source == "auto" && caErr == nil

	out := LocalTLSStatus{
		Enabled: st.LocalHTTPS,
		Ready:   m.cachedCert != nil && m.lastError == "",
		Source:  source,
		HasCA:   hasCA,
		Error:   m.lastError,
	}
	if source == "custom" {
		out.CertPath = st.LocalTLSCert
		out.KeyPath = st.LocalTLSKey
	} else {
		out.CertPath = filepath.Join(dir, "server.crt")
		out.KeyPath = filepath.Join(dir, "server.key")
		out.CAPath = caPath
	}
	if m.cachedLeaf != nil {
		out.Hosts = extractCertHosts(m.cachedLeaf)
		out.NotAfter = m.cachedLeaf.NotAfter.UTC().Format(time.RFC3339)
		out.FingerprintSHA256 = formatCertFingerprint(m.cachedLeaf)
	} else {
		_, _, all := normalizeTLSHosts(st.LocalTLSHosts)
		out.Hosts = all
	}
	return out
}
