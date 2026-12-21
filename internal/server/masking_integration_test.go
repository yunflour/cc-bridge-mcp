package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/x500x/local-mcp-go/internal/core"
)

func TestMaskingEndToEndPipeline(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOCAL_CONTROL_ROOTS", dir)
	t.Setenv("ALLOW_WRITES", "1")
	t.Setenv("SECRET_KEY", "test-secret-key-for-masking-e2e")
	t.Setenv("CONNECTION_MODE", "tunnel")

	cfg := core.NewRuntimeConfig(dir)
	srv := New(cfg)
	defer srv.Close()

	h := srv.Handler()
	secretKey := cfg.State().SecretKey

	// 1. Enable masking via Admin API
	reqBody := `{"redact":true,"redactPersonal":true,"redactWords":["SecretCodename"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/ui/masking/settings", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Secret-Key", secretKey)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on masking settings, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Write a file with sensitive content on disk
	apiKey := "sk-proj-EndToEndSecretKey1234567890AbCdEfGh"
	email := "dev.ops@northwind-labs.io"
	srcPath := filepath.Join(dir, "secrets.txt")
	rawContent := "OPENAI_API_KEY=" + apiKey + "\nOWNER=" + email + "\nPROJECT=SecretCodename\n"
	if err := os.WriteFile(srcPath, []byte(rawContent), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}

	// 3. Call read_file through MCP Registry -> outbound result MUST be masked
	res := srv.Registry.CallTool("read_file", map[string]any{"path": srcPath}, core.AuthContext{Kind: "secret-key"})
	if res.IsError {
		t.Fatalf("read_file failed: %+v", res)
	}
	maskedText := res.Content[0].Text
	if strings.Contains(maskedText, apiKey) || strings.Contains(maskedText, email) || strings.Contains(maskedText, "SecretCodename") {
		t.Fatalf("sensitive data leaked in read_file output: %s", maskedText)
	}

	// 4. Pass the masked text back into write_file -> inbound args MUST be restored on disk
	dstPath := filepath.Join(dir, "copied.txt")
	wres := srv.Registry.CallTool("write_file", map[string]any{
		"path":    dstPath,
		"content": maskedText,
	}, core.AuthContext{Kind: "secret-key"})
	if wres.IsError {
		t.Fatalf("write_file failed: %+v", wres)
	}
	diskBytes, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatalf("read copied file: %v", err)
	}
	if string(diskBytes) != rawContent {
		t.Fatalf("restored disk content mismatch:\ngot:  %q\nwant: %q", string(diskBytes), rawContent)
	}

	// 5. Verify Preview & Export endpoints
	prevReq := httptest.NewRequest(http.MethodPost, "/api/ui/masking/preview", bytes.NewBufferString(`{"text":"token=`+apiKey+`"}`))
	prevReq.Header.Set("Content-Type", "application/json")
	prevReq.Header.Set("X-Secret-Key", secretKey)
	prevRec := httptest.NewRecorder()
	h.ServeHTTP(prevRec, prevReq)
	if prevRec.Code != http.StatusOK {
		t.Fatalf("preview failed: %d %s", prevRec.Code, prevRec.Body.String())
	}
	var prevResp struct {
		OK   bool   `json:"ok"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(prevRec.Body.Bytes(), &prevResp); err != nil || !prevResp.OK || strings.Contains(prevResp.Text, apiKey) {
		t.Fatalf("unexpected preview response: %s", prevRec.Body.String())
	}
}
