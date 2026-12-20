package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// PersistedAuthState stores DCR clients and SHA-256 hashed tokens in BaseDir/auth.json.
type PersistedAuthState struct {
	Clients       map[string]OAuthClient  `json:"clients"`
	AccessTokens  map[string]StoredToken  `json:"access_tokens"`  // key = sha256(token)
	RefreshTokens map[string]StoredToken  `json:"refresh_tokens"` // key = sha256(token)
}

type OAuthClient struct {
	ClientID                string   `json:"client_id"`
	ClientSecretHash        string   `json:"client_secret_hash,omitempty"`
	ClientName              string   `json:"client_name,omitempty"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	CreatedAt               int64    `json:"created_at"`
}

type StoredToken struct {
	TokenHash string `json:"token_hash"`
	ClientID  string `json:"client_id"`
	Scope     string `json:"scope"`
	ExpiresAt int64  `json:"expires_at"` // 0 = non-expiring (refresh tokens)
	CreatedAt int64  `json:"created_at"`
}

type PendingAuthCode struct {
	Code                string
	ClientID            string
	RedirectURI         string
	CodeChallenge       string
	CodeChallengeMethod string
	Scope               string
	ExpiresAt           time.Time
}

type OAuthServer struct {
	mu         sync.Mutex
	paths      *AppPaths
	cfgMgr     *ConfigManager
	logger     *Logger
	state      PersistedAuthState
	authCodes  map[string]PendingAuthCode
	pairingPIN string

	failCount   int
	failResetAt time.Time
}

func NewOAuthServer(paths *AppPaths, cfgMgr *ConfigManager, logger *Logger) (*OAuthServer, error) {
	s := &OAuthServer{
		paths:     paths,
		cfgMgr:    cfgMgr,
		logger:    logger,
		authCodes: make(map[string]PendingAuthCode),
		state: PersistedAuthState{
			Clients:       make(map[string]OAuthClient),
			AccessTokens:  make(map[string]StoredToken),
			RefreshTokens: make(map[string]StoredToken),
		},
	}

	if raw, err := os.ReadFile(paths.AuthFile); err == nil {
		_ = json.Unmarshal(raw, &s.state)
		if s.state.Clients == nil {
			s.state.Clients = make(map[string]OAuthClient)
		}
		if s.state.AccessTokens == nil {
			s.state.AccessTokens = make(map[string]StoredToken)
		}
		if s.state.RefreshTokens == nil {
			s.state.RefreshTokens = make(map[string]StoredToken)
		}
	}

	cfg := cfgMgr.Get()
	if strings.TrimSpace(cfg.StaticPairingPIN) != "" {
		s.pairingPIN = strings.TrimSpace(cfg.StaticPairingPIN)
	} else {
		s.pairingPIN = generateSixDigitPIN()
	}
	return s, nil
}

func generateSixDigitPIN() string {
	n, err := rand.Int(rand.Reader, big.NewInt(900000))
	if err != nil {
		return "839204"
	}
	return fmt.Sprintf("%06d", n.Int64()+100000)
}

func randomTokenHex(numBytes int) string {
	b := make([]byte, numBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func (s *OAuthServer) PairingPIN() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pin := strings.TrimSpace(s.cfgMgr.Get().StaticPairingPIN); pin != "" {
		return pin
	}
	return s.pairingPIN
}

func (s *OAuthServer) RotatePIN() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pairingPIN = generateSixDigitPIN()
	return s.pairingPIN
}

func (s *OAuthServer) RevokeAllTokens() {
	s.mu.Lock()
	s.state.AccessTokens = make(map[string]StoredToken)
	s.state.RefreshTokens = make(map[string]StoredToken)
	_ = s.saveStateLocked()
	s.mu.Unlock()
	s.logger.Warn("已吊销所有已配对的 OAuth 访问令牌与刷新令牌")
}

func (s *OAuthServer) ActiveTokenCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.state.RefreshTokens)
}

func (s *OAuthServer) saveStateLocked() error {
	// Prune expired access tokens before writing
	now := time.Now().Unix()
	for k, v := range s.state.AccessTokens {
		if v.ExpiresAt > 0 && v.ExpiresAt < now {
			delete(s.state.AccessTokens, k)
		}
	}
	raw, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.paths.AuthFile + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, s.paths.AuthFile)
}

// PublicBaseURL determines the external HTTPS origin seen by Gemini Web.
func (s *OAuthServer) PublicBaseURL(r *http.Request) string {
	if configured := strings.TrimRight(strings.TrimSpace(s.cfgMgr.Get().PublicURL), "/"); configured != "" {
		return configured
	}
	proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])
	if proto == "" {
		if r.TLS != nil {
			proto = "https"
		} else {
			proto = "http"
		}
	}
	host := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0])
	if host == "" {
		host = r.Host
	}
	// Tunnels like cloudflared / ngrok / tailscale funnel terminate HTTPS externally
	if proto == "http" && !isLoopbackHost(host) {
		proto = "https"
	}
	return fmt.Sprintf("%s://%s", proto, host)
}

func isLoopbackHost(hostport string) bool {
	h := hostport
	if parsedHost, _, err := net.SplitHostPort(hostport); err == nil {
		h = parsedHost
	}
	h = strings.ToLower(strings.Trim(h, "[]"))
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// IsDirectLoopbackRequest rejects any request forwarded through a public tunnel so /admin stays strictly local.
func IsDirectLoopbackRequest(r *http.Request) bool {
	if r.Header.Get("X-Forwarded-For") != "" ||
		r.Header.Get("X-Forwarded-Host") != "" ||
		r.Header.Get("Cf-Connecting-Ip") != "" ||
		r.Header.Get("Tailscale-User-Login") != "" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// ValidateBearer checks the Authorization header for /mcp requests.
func (s *OAuthServer) ValidateBearer(r *http.Request) bool {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return false
	}
	rawToken := strings.TrimSpace(auth[7:])
	if rawToken == "" {
		return false
	}
	hash := sha256Hex(rawToken)
	now := time.Now().Unix()

	s.mu.Lock()
	defer s.mu.Unlock()
	tok, ok := s.state.AccessTokens[hash]
	if !ok {
		return false
	}
	if tok.ExpiresAt > 0 && tok.ExpiresAt < now {
		delete(s.state.AccessTokens, hash)
		return false
	}
	return true
}

func (s *OAuthServer) WriteUnauthorized(w http.ResponseWriter, r *http.Request) {
	base := s.PublicBaseURL(r)
	metaURL := base + "/.well-known/oauth-protected-resource/mcp"
	w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s"`, metaURL))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":"unauthorized","error_description":"OAuth 2.1 Bearer token required"}`))
}

// HandleProtectedResourceMetadata serves RFC 9728 metadata for Gemini Custom Connectors.
func (s *OAuthServer) HandleProtectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	base := s.PublicBaseURL(r)
	resp := map[string]any{
		"resource":                 base + "/mcp",
		"authorization_servers":    []string{base},
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         []string{"mcp:tools"},
	}
	writeJSON(w, http.StatusOK, resp)
}

// HandleAuthServerMetadata serves RFC 8414 & OIDC discovery metadata.
func (s *OAuthServer) HandleAuthServerMetadata(w http.ResponseWriter, r *http.Request) {
	base := s.PublicBaseURL(r)
	resp := map[string]any{
		"issuer":                                base,
		"authorization_endpoint":                base + "/authorize",
		"token_endpoint":                        base + "/token",
		"registration_endpoint":                 base + "/register",
		"revocation_endpoint":                   base + "/revoke",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported": []string{"none", "client_secret_post", "client_secret_basic"},
		"code_challenge_methods_supported":      []string{"S256"},
		"scopes_supported":                      []string{"mcp:tools", "offline_access"},
	}
	writeJSON(w, http.StatusOK, resp)
}

// HandleRegister implements RFC 7591 Dynamic Client Registration so Gemini needs zero manual Client ID/Secret.
func (s *OAuthServer) HandleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	var req struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata"})
		return
	}
	if len(req.RedirectURIs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri", "error_description": "redirect_uris required"})
		return
	}
	for _, u := range req.RedirectURIs {
		parsed, err := url.Parse(u)
		if err != nil || (parsed.Scheme != "https" && !isLoopbackHost(parsed.Host)) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri"})
			return
		}
	}

	clientID := "dcr_" + randomTokenHex(12)
	authMethod := req.TokenEndpointAuthMethod
	if authMethod == "" {
		authMethod = "none"
	}
	grantTypes := req.GrantTypes
	if len(grantTypes) == 0 {
		grantTypes = []string{"authorization_code", "refresh_token"}
	}
	respTypes := req.ResponseTypes
	if len(respTypes) == 0 {
		respTypes = []string{"code"}
	}

	var plainSecret string
	var secretHash string
	if authMethod != "none" {
		plainSecret = "sec_" + randomTokenHex(20)
		secretHash = sha256Hex(plainSecret)
	}

	now := time.Now().Unix()
	client := OAuthClient{
		ClientID:                clientID,
		ClientSecretHash:        secretHash,
		ClientName:              req.ClientName,
		RedirectURIs:            req.RedirectURIs,
		GrantTypes:              grantTypes,
		ResponseTypes:           respTypes,
		TokenEndpointAuthMethod: authMethod,
		CreatedAt:               now,
	}

	s.mu.Lock()
	s.state.Clients[clientID] = client
	_ = s.saveStateLocked()
	s.mu.Unlock()

	s.logger.Info("已完成动态客户端注册 (DCR): client_id=%s name=%q", clientID, req.ClientName)

	resp := map[string]any{
		"client_id":                  clientID,
		"client_id_issued_at":        now,
		"client_name":                req.ClientName,
		"redirect_uris":              req.RedirectURIs,
		"grant_types":                grantTypes,
		"response_types":             respTypes,
		"token_endpoint_auth_method": authMethod,
	}
	if plainSecret != "" {
		resp["client_secret"] = plainSecret
		resp["client_secret_expires_at"] = 0
	}
	writeJSON(w, http.StatusCreated, resp)
}

var pairingPageTmpl = template.Must(template.New("pair").Parse(`<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>配对本地 Claude-Bridge MCP</title>
<style>
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; background: #0f172a; color: #f8fafc; display: flex; align-items: center; justify-content: center; min-height: 100vh; margin: 0; padding: 16px; box-sizing: border-box; }
  .card { background: #1e293b; border: 1px solid #334155; border-radius: 14px; max-width: 420px; width: 100%; padding: 28px; box-shadow: 0 20px 40px rgba(0,0,0,0.4); }
  h1 { font-size: 20px; margin: 0 0 8px; color: #38bdf8; }
  p.sub { font-size: 14px; color: #94a3b8; line-height: 1.5; margin: 0 0 20px; }
  .ws-box { background: #0f172a; border-radius: 8px; padding: 10px 12px; font-size: 12px; color: #cbd5e1; margin-bottom: 18px; word-break: break-all; border-left: 3px solid #38bdf8; }
  label { display: block; font-size: 13px; color: #cbd5e1; margin-bottom: 6px; font-weight: 600; }
  input[type="password"], input[type="text"] { width: 100%; box-sizing: border-box; font-size: 22px; letter-spacing: 6px; text-align: center; padding: 12px; border-radius: 8px; border: 1px solid #475569; background: #0f172a; color: #f8fafc; outline: none; margin-bottom: 16px; }
  input:focus { border-color: #38bdf8; }
  .err { background: #7f1d1d; color: #fecaca; padding: 10px 12px; border-radius: 8px; font-size: 13px; margin-bottom: 16px; }
  button { width: 100%; padding: 12px; font-size: 15px; font-weight: 600; border: none; border-radius: 8px; background: #0284c7; color: white; cursor: pointer; }
  button:hover { background: #0369a1; }
</style>
</head>
<body>
  <div class="card">
    <h1>Claude-Bridge MCP 安全配对</h1>
    <p class="sub">Gemini 正在请求连接您的本机开发环境。请查看电脑上运行的 <b>claude-bridge-mcp.exe</b> 控制台窗口，输入显示的 6 位配对码完成绑定。</p>
    <div class="ws-box"><b>当前免确认工作区：</b><br>{{.Workspace}}<br><span style="color:#64748b">（工作区内自动放行；工作区外任何操作均需本机弹窗审批）</span></div>
    {{if .Error}}<div class="err">{{.Error}}</div>{{end}}
    <form method="POST" action="/authorize">
      <input type="hidden" name="client_id" value="{{.ClientID}}">
      <input type="hidden" name="redirect_uri" value="{{.RedirectURI}}">
      <input type="hidden" name="state" value="{{.State}}">
      <input type="hidden" name="code_challenge" value="{{.CodeChallenge}}">
      <input type="hidden" name="code_challenge_method" value="{{.CodeChallengeMethod}}">
      <input type="hidden" name="scope" value="{{.Scope}}">
      <label for="pin">本机 6 位配对码 (Pairing PIN)</label>
      <input id="pin" name="pin" type="text" inputmode="numeric" autocomplete="off" placeholder="000000" required autofocus>
      <button type="submit">确认配对并授权连接</button>
    </form>
  </div>
</body>
</html>`))

// HandleAuthorize renders the PIN pairing form (GET) and validates PIN to issue an auth code (POST).
func (s *OAuthServer) HandleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if r.Method == http.MethodPost {
		_ = r.ParseForm()
		q = r.Form
	}

	clientID := strings.TrimSpace(q.Get("client_id"))
	redirectURI := strings.TrimSpace(q.Get("redirect_uri"))
	stateParam := q.Get("state")
	codeChallenge := strings.TrimSpace(q.Get("code_challenge"))
	codeChallengeMethod := strings.TrimSpace(q.Get("code_challenge_method"))
	if codeChallengeMethod == "" && codeChallenge != "" {
		codeChallengeMethod = "S256"
	}
	scope := strings.TrimSpace(q.Get("scope"))
	if scope == "" {
		scope = "mcp:tools"
	}

	if clientID == "" || redirectURI == "" {
		http.Error(w, "Missing client_id or redirect_uri", http.StatusBadRequest)
		return
	}

	// Validate redirectURI if client was registered via DCR; if unknown static clientId, still enforce HTTPS/loopback
	s.mu.Lock()
	regClient, knownClient := s.state.Clients[clientID]
	s.mu.Unlock()
	if knownClient {
		matched := false
		for _, allowed := range regClient.RedirectURIs {
			if allowed == redirectURI {
				matched = true
				break
			}
		}
		if !matched {
			http.Error(w, "redirect_uri mismatch for registered client", http.StatusBadRequest)
			return
		}
	} else {
		u, err := url.Parse(redirectURI)
		if err != nil || (u.Scheme != "https" && !isLoopbackHost(u.Host)) {
			http.Error(w, "Invalid redirect_uri", http.StatusBadRequest)
			return
		}
	}

	renderForm := func(status int, errMsg string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_ = pairingPageTmpl.Execute(w, map[string]string{
			"Workspace":           s.cfgMgr.Get().WorkspaceDir,
			"Error":               errMsg,
			"ClientID":            clientID,
			"RedirectURI":         redirectURI,
			"State":               stateParam,
			"CodeChallenge":       codeChallenge,
			"CodeChallengeMethod": codeChallengeMethod,
			"Scope":               scope,
		})
	}

	if r.Method == http.MethodGet {
		renderForm(http.StatusOK, "")
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	submittedPIN := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(r.FormValue("pin")), "-", ""), " ", "")
	expectedPIN := strings.ReplaceAll(strings.TrimSpace(s.PairingPIN()), "-", "")

	s.mu.Lock()
	now := time.Now()
	if now.After(s.failResetAt) {
		s.failCount = 0
		s.failResetAt = now.Add(1 * time.Minute)
	}
	if s.failCount >= 5 {
		s.mu.Unlock()
		renderForm(http.StatusTooManyRequests, "配对码尝试次数过多，请等待 1 分钟后再试。")
		return
	}
	pinOK := len(submittedPIN) > 0 && subtle.ConstantTimeCompare([]byte(submittedPIN), []byte(expectedPIN)) == 1
	if !pinOK {
		s.failCount++
		s.mu.Unlock()
		s.logger.Warn("配对失败：输入的配对码错误 (remote=%s)", r.RemoteAddr)
		renderForm(http.StatusForbidden, "配对码不正确，请核对本机控制台窗口显示的 6 位数字。")
		return
	}
	s.failCount = 0

	code := "code_" + randomTokenHex(24)
	s.authCodes[code] = PendingAuthCode{
		Code:                code,
		ClientID:            clientID,
		RedirectURI:         redirectURI,
		CodeChallenge:       codeChallenge,
		CodeChallengeMethod: codeChallengeMethod,
		Scope:               scope,
		ExpiresAt:           now.Add(5 * time.Minute),
	}
	s.mu.Unlock()

	s.logger.Info("配对码验证通过，正在向 Gemini 颁发授权码 (client_id=%s)", clientID)

	dest, err := url.Parse(redirectURI)
	if err != nil {
		http.Error(w, "Invalid redirect_uri", http.StatusBadRequest)
		return
	}
	dq := dest.Query()
	dq.Set("code", code)
	if stateParam != "" {
		dq.Set("state", stateParam)
	}
	dest.RawQuery = dq.Encode()
	http.Redirect(w, r, dest.String(), http.StatusFound)
}

// HandleToken exchanges authorization_code (with PKCE S256) or refresh_token for Bearer tokens.
// IMPORTANT: Returns the SAME refresh_token on refresh so Gemini Web/Mobile never drops the connection.
func (s *OAuthServer) HandleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "invalid_request"})
		return
	}
	if err := r.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	grantType := strings.TrimSpace(r.FormValue("grant_type"))
	switch grantType {
	case "authorization_code":
		code := strings.TrimSpace(r.FormValue("code"))
		verifier := strings.TrimSpace(r.FormValue("code_verifier"))
		redirectURI := strings.TrimSpace(r.FormValue("redirect_uri"))

		s.mu.Lock()
		ac, ok := s.authCodes[code]
		delete(s.authCodes, code)
		s.mu.Unlock()

		if !ok || time.Now().After(ac.ExpiresAt) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "expired or unknown code"})
			return
		}
		if redirectURI != "" && ac.RedirectURI != "" && redirectURI != ac.RedirectURI {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "redirect_uri mismatch"})
			return
		}
		// Enforce PKCE S256 whenever challenge was supplied
		if ac.CodeChallenge != "" {
			if verifier == "" {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "code_verifier required"})
				return
			}
			sum := sha256.Sum256([]byte(verifier))
			computed := base64.RawURLEncoding.EncodeToString(sum[:])
			if subtle.ConstantTimeCompare([]byte(computed), []byte(ac.CodeChallenge)) != 1 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "PKCE verification failed"})
				return
			}
		}

		accessToken := "at_" + randomTokenHex(32)
		refreshToken := "rt_" + randomTokenHex(32)
		now := time.Now().Unix()
		expiresIn := int64(3600)

		s.mu.Lock()
		s.state.AccessTokens[sha256Hex(accessToken)] = StoredToken{
			TokenHash: sha256Hex(accessToken),
			ClientID:  ac.ClientID,
			Scope:     ac.Scope,
			ExpiresAt: now + expiresIn,
			CreatedAt: now,
		}
		s.state.RefreshTokens[sha256Hex(refreshToken)] = StoredToken{
			TokenHash: sha256Hex(refreshToken),
			ClientID:  ac.ClientID,
			Scope:     ac.Scope,
			ExpiresAt: 0,
			CreatedAt: now,
		}
		_ = s.saveStateLocked()
		s.mu.Unlock()

		s.logger.Info("Gemini OAuth 配对完成！已签发访问令牌与持久化刷新令牌 (client_id=%s)", ac.ClientID)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token":  accessToken,
			"token_type":    "Bearer",
			"expires_in":    expiresIn,
			"refresh_token": refreshToken,
			"scope":         ac.Scope,
		})

	case "refresh_token":
		rt := strings.TrimSpace(r.FormValue("refresh_token"))
		if rt == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		rtHash := sha256Hex(rt)

		s.mu.Lock()
		storedRT, ok := s.state.RefreshTokens[rtHash]
		if !ok {
			s.mu.Unlock()
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
			return
		}
		accessToken := "at_" + randomTokenHex(32)
		now := time.Now().Unix()
		expiresIn := int64(3600)
		s.state.AccessTokens[sha256Hex(accessToken)] = StoredToken{
			TokenHash: sha256Hex(accessToken),
			ClientID:  storedRT.ClientID,
			Scope:     storedRT.Scope,
			ExpiresAt: now + expiresIn,
			CreatedAt: now,
		}
		_ = s.saveStateLocked()
		s.mu.Unlock()

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token":  accessToken,
			"token_type":    "Bearer",
			"expires_in":    expiresIn,
			"refresh_token": rt, // Echo exact refresh_token so Gemini never disconnects
			"scope":         storedRT.Scope,
		})

	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
	}
}

func (s *OAuthServer) HandleRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	_ = r.ParseForm()
	tok := strings.TrimSpace(r.FormValue("token"))
	if tok != "" {
		h := sha256Hex(tok)
		s.mu.Lock()
		delete(s.state.AccessTokens, h)
		delete(s.state.RefreshTokens, h)
		_ = s.saveStateLocked()
		s.mu.Unlock()
	}
	w.WriteHeader(http.StatusOK)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
