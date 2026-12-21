package core

import (
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalTLSAutoGenerateAndVerify(t *testing.T) {
	tmp := t.TempDir()
	cfg := NewRuntimeConfigWithOverrides(tmp, map[string]string{
		"CONNECTION_MODE": "local",
		"LOCAL_HTTPS":     "1",
		"LOCAL_TLS_HOSTS": "mcp.local, 192.168.1.50",
	})
	mgr := NewLocalTLSManager(cfg)

	st, err := mgr.EnsureCert()
	if err != nil {
		t.Fatalf("EnsureCert failed: %v", err)
	}
	if !st.Ready || st.Source != "auto" || !st.HasCA {
		t.Fatalf("unexpected status: %+v", st)
	}
	if st.FingerprintSHA256 == "" || st.NotAfter == "" {
		t.Fatalf("expected fingerprint and notAfter, got %+v", st)
	}

	caPEM, err := mgr.CACertPEM()
	if err != nil {
		t.Fatalf("CACertPEM failed: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatalf("failed to parse CA PEM")
	}

	pair, err := mgr.GetCertificate(nil)
	if err != nil {
		t.Fatalf("GetCertificate failed: %v", err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatalf("parse leaf: %v", err)
	}

	for _, host := range []string{"localhost", "127.0.0.1", "::1", "mcp.local", "192.168.1.50"} {
		if _, err := leaf.Verify(x509.VerifyOptions{
			DNSName:   host,
			Roots:     pool,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}); err != nil {
			t.Fatalf("leaf cert failed verify for %s: %v", host, err)
		}
	}

	// Updating LOCAL_TLS_HOSTS should automatically reissue leaf cert with new SAN.
	cfg.UpdateState(func(s *ConfigState) {
		s.LocalTLSHosts = []string{"dev.local"}
	})
	pair2, err := mgr.GetCertificate(nil)
	if err != nil {
		t.Fatalf("GetCertificate after hosts update failed: %v", err)
	}
	leaf2, _ := x509.ParseCertificate(pair2.Certificate[0])
	if _, err := leaf2.Verify(x509.VerifyOptions{
		DNSName:   "dev.local",
		Roots:     pool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		t.Fatalf("updated leaf cert failed verify for dev.local: %v", err)
	}
}

func TestLocalTLSCustomCert(t *testing.T) {
	tmp := t.TempDir()
	// First generate a valid pair using auto mode, then copy it as a custom cert/key.
	seedCfg := NewRuntimeConfigWithOverrides(tmp, map[string]string{"LOCAL_HTTPS": "1"})
	seedMgr := NewLocalTLSManager(seedCfg)
	seedSt, err := seedMgr.EnsureCert()
	if err != nil {
		t.Fatalf("seed EnsureCert: %v", err)
	}
	customCert := filepath.Join(tmp, "custom.crt")
	customKey := filepath.Join(tmp, "custom.key")
	cb, _ := os.ReadFile(seedSt.CertPath)
	kb, _ := os.ReadFile(seedSt.KeyPath)
	if block, _ := pem.Decode(cb); block == nil {
		t.Fatalf("invalid seed cert PEM")
	}
	_ = os.WriteFile(customCert, cb, 0o600)
	_ = os.WriteFile(customKey, kb, 0o600)

	cfg := NewRuntimeConfigWithOverrides(tmp, map[string]string{
		"LOCAL_HTTPS":    "1",
		"LOCAL_TLS_CERT": customCert,
		"LOCAL_TLS_KEY":  customKey,
	})
	mgr := NewLocalTLSManager(cfg)
	st, err := mgr.EnsureCert()
	if err != nil {
		t.Fatalf("custom EnsureCert failed: %v", err)
	}
	if !st.Ready || st.Source != "custom" || st.CertPath != customCert || st.KeyPath != customKey {
		t.Fatalf("unexpected custom status: %+v", st)
	}

	// Missing key should fail cleanly.
	cfgBad := NewRuntimeConfigWithOverrides(tmp, map[string]string{
		"LOCAL_HTTPS":    "1",
		"LOCAL_TLS_CERT": customCert,
	})
	mgrBad := NewLocalTLSManager(cfgBad)
	if _, err := mgrBad.EnsureCert(); err == nil {
		t.Fatalf("expected error when only LOCAL_TLS_CERT is set")
	}
}
