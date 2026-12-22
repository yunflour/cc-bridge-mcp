// Copyright 2026 Tong Li (ssesweb) & cc-bridge-mcp contributors
// Licensed under the Apache License, Version 2.0.
// Upstream MCP OAuth 2.1 Client Engine: RFC 9728 Protected Resource Metadata, RFC 8414/OIDC Discovery,
// RFC 7591 Dynamic Client Registration, S256 PKCE browser sign-in, local callback exchange,
// portable <ArtifactDir>/mcp_oauth_tokens.json storage, and automatic refresh_token rotation.

package mcpclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
)

const (
	OAuthStoreFileName = "mcp_oauth_tokens.json"
	oauthFlowTTL       = 15 * time.Minute
	oauthRefreshSkewMs = 90_000 // Refresh tokens 90s before expiry
)

// ServerAuthInfo exposes live upstream HTTP/SSE authentication status for /admin.
type ServerAuthInfo struct {
	Status        string `json:"status"`                  // "oauth_authorized" | "oauth_expired" | "header_configured" | "claude_oauth_active" | "claude_oauth_expired" | "anonymous_limited" | "oauth_required" | "none"
	SupportsOAuth bool   `json:"supportsOAuth"`           // Whether /admin should offer OAuth authorize controls
	AutoRefresh   bool   `json:"autoRefresh,omitempty"`   // True when a refresh_token is stored locally
	Label         string `json:"label,omitempty"`         // Short badge text
	Detail        string `json:"detail,omitempty"`        // Hover / banner explanation
	ExpiresAt     string `json:"expiresAt,omitempty"`     // RFC3339 token expiration if known
	AuthorizedAt  string `json:"authorizedAt,omitempty"`  // RFC3339 last token update timestamp
}

// OAuthTokenRecord persists a server's OAuth 2.1 client registration and token pair inside <ArtifactDir>/mcp_oauth_tokens.json.
type OAuthTokenRecord struct {
	ServerName            string   `json:"serverName"`
	ServerBaseURL         string   `json:"serverBaseUrl"`
	Resource              string   `json:"resource,omitempty"`
	Issuer                string   `json:"issuer,omitempty"`
	AuthorizationEndpoint string   `json:"authorizationEndpoint"`
	TokenEndpoint         string   `json:"tokenEndpoint"`
	RegistrationEndpoint  string   `json:"registrationEndpoint,omitempty"`
	RevocationEndpoint    string   `json:"revocationEndpoint,omitempty"`
	ClientID              string   `json:"clientId"`
	ClientSecret          string   `json:"clientSecret,omitempty"`
	RedirectURI           string   `json:"redirectUri,omitempty"`
	Scopes                []string `json:"scopes,omitempty"`
	AccessToken           string   `json:"accessToken"`
	RefreshToken          string   `json:"refreshToken,omitempty"`
	TokenType             string   `json:"tokenType,omitempty"`
	ExpiresAtMs           int64    `json:"expiresAtMs,omitempty"`
	UpdatedAt             string   `json:"updatedAt"`
}

type oauthStoreFile struct {
	Version int                         `json:"version"`
	Tokens  map[string]OAuthTokenRecord `json:"tokens"`
}

// DiscoveredOAuthConfig holds discovered RFC 9728 + RFC 8414 endpoints for an MCP server.
type DiscoveredOAuthConfig struct {
	ServerBaseURL         string   `json:"serverBaseUrl"`
	Resource              string   `json:"resource"`
	Issuer                string   `json:"issuer,omitempty"`
	AuthorizationEndpoint string   `json:"authorizationEndpoint"`
	TokenEndpoint         string   `json:"tokenEndpoint"`
	RegistrationEndpoint  string   `json:"registrationEndpoint,omitempty"`
	RevocationEndpoint    string   `json:"revocationEndpoint,omitempty"`
	Scopes                []string `json:"scopes,omitempty"`
}

type pendingOAuthFlow struct {
	State        string
	ServerName   string
	ServerRawURL string
	Discovered   DiscoveredOAuthConfig
	ClientID     string
	ClientSecret string
	RedirectURI  string
	CodeVerifier string
	Scopes       []string
	CreatedAt    time.Time
}

// OAuthManager manages portable OAuth 2.1 discovery, PKCE flows, token storage, and runtime refresh.
type OAuthManager struct {
	storePath  string
	httpClient *http.Client

	mu        sync.RWMutex
	records   map[string]*OAuthTokenRecord // keyed by lower(serverName)
	pending   map[string]*pendingOAuthFlow // keyed by random state
	refreshMu map[string]*sync.Mutex       // per-server refresh lock
}

// NewOAuthManager loads <artifactDir>/mcp_oauth_tokens.json (if present) without touching outside directories.
func NewOAuthManager(artifactDir string) *OAuthManager {
	om := &OAuthManager{
		storePath:  filepath.Join(artifactDir, OAuthStoreFileName),
		httpClient: &http.Client{Timeout: 15 * time.Second},
		records:    make(map[string]*OAuthTokenRecord),
		pending:    make(map[string]*pendingOAuthFlow),
		refreshMu:  make(map[string]*sync.Mutex),
	}
	om.loadFromDisk()
	return om
}

// StorePath returns the path to mcp_oauth_tokens.json.
func (om *OAuthManager) StorePath() string {
	if om == nil {
		return ""
	}
	return om.storePath
}

func (om *OAuthManager) loadFromDisk() {
	if om == nil || om.storePath == "" {
		return
	}
	raw, err := os.ReadFile(om.storePath)
	if err != nil || len(raw) == 0 {
		return
	}
	var sf oauthStoreFile
	if json.Unmarshal(raw, &sf) != nil || len(sf.Tokens) == 0 {
		return
	}
	om.mu.Lock()
	defer om.mu.Unlock()
	for k, rec := range sf.Tokens {
		key := strings.ToLower(strings.TrimSpace(k))
		if key == "" && rec.ServerName != "" {
			key = strings.ToLower(strings.TrimSpace(rec.ServerName))
		}
		if key == "" {
			continue
		}
		cp := rec
		om.records[key] = &cp
	}
}

func (om *OAuthManager) saveLocked() error {
	if om == nil || om.storePath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(om.storePath), 0o700); err != nil {
		return err
	}
	sf := oauthStoreFile{
		Version: 1,
		Tokens:  make(map[string]OAuthTokenRecord, len(om.records)),
	}
	keys := make([]string, 0, len(om.records))
	for k := range om.records {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if rec := om.records[k]; rec != nil {
			sf.Tokens[k] = *rec
		}
	}
	b, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		return err
	}
	tmp := om.storePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, om.storePath)
}

func (om *OAuthManager) serverRefreshMutex(key string) *sync.Mutex {
	om.mu.Lock()
	defer om.mu.Unlock()
	mtx, ok := om.refreshMu[key]
	if !ok {
		mtx = &sync.Mutex{}
		om.refreshMu[key] = mtx
	}
	return mtx
}

func normalizeOAuthBaseURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return strings.TrimRight(strings.TrimSpace(rawURL), "/")
	}
	p := strings.TrimRight(u.Path, "/")
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + p
}

func (om *OAuthManager) findRecordKeyLocked(serverName, rawURL string) string {
	nameKey := strings.ToLower(strings.TrimSpace(serverName))
	if nameKey != "" {
		if _, ok := om.records[nameKey]; ok {
			return nameKey
		}
	}
	base := normalizeOAuthBaseURL(rawURL)
	if base != "" {
		for k, rec := range om.records {
			if rec != nil && strings.EqualFold(rec.ServerBaseURL, base) {
				return k
			}
		}
	}
	return ""
}

// LookupRecord returns a defensive copy of the stored OAuthTokenRecord for serverName / rawURL, if any.
func (om *OAuthManager) LookupRecord(serverName, rawURL string) (OAuthTokenRecord, bool) {
	if om == nil {
		return OAuthTokenRecord{}, false
	}
	om.mu.RLock()
	defer om.mu.RUnlock()
	key := om.findRecordKeyLocked(serverName, rawURL)
	if key == "" {
		return OAuthTokenRecord{}, false
	}
	rec := om.records[key]
	if rec == nil || strings.TrimSpace(rec.AccessToken) == "" {
		return OAuthTokenRecord{}, false
	}
	return *rec, true
}

// HasUsableCredentials reports whether serverName / rawURL has an active access token or a refresh token capable of renewing it.
func (om *OAuthManager) HasUsableCredentials(serverName, rawURL string) bool {
	rec, ok := om.LookupRecord(serverName, rawURL)
	if !ok {
		return false
	}
	if strings.TrimSpace(rec.RefreshToken) != "" {
		return true
	}
	if rec.ExpiresAtMs <= 0 {
		return true
	}
	return rec.ExpiresAtMs+30_000 >= time.Now().UnixMilli()
}

var (
	wwwAuthResourceMetaRe = regexp.MustCompile(`(?i)resource_metadata="([^"]+)"`)
	wwwAuthScopeRe        = regexp.MustCompile(`(?i)\bscope="([^"]+)"`)
)

type protectedResourceMetadataDoc struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

type authServerMetadataDoc struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	RegistrationEndpoint              string   `json:"registration_endpoint"`
	RevocationEndpoint                string   `json:"revocation_endpoint"`
	ScopesSupported                   []string `json:"scopes_supported"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
}

func (om *OAuthManager) fetchJSON(ctx context.Context, targetURL string, dst any) (int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := om.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("HTTP %d from %s", resp.StatusCode, targetURL)
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return resp.StatusCode, err
	}
	return resp.StatusCode, nil
}

func (om *OAuthManager) probeWWWAuthenticate(ctx context.Context, rawServerURL string) (prmURL string, scopes []string) {
	reqCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	payload := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"cc-bridge-mcp","version":"` + core.Version + `"}}}`)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, rawServerURL, bytes.NewReader(payload))
	if err != nil {
		return "", nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := om.httpClient.Do(req)
	if err != nil {
		return "", nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	for _, hdr := range resp.Header.Values("WWW-Authenticate") {
		if prmURL == "" {
			if m := wwwAuthResourceMetaRe.FindStringSubmatch(hdr); len(m) >= 2 {
				prmURL = strings.TrimSpace(m[1])
			}
		}
		if len(scopes) == 0 {
			if m := wwwAuthScopeRe.FindStringSubmatch(hdr); len(m) >= 2 {
				for _, s := range strings.Fields(m[1]) {
					if s != "" {
						scopes = append(scopes, s)
					}
				}
			}
		}
	}
	return prmURL, scopes
}

// DiscoverOAuthEndpoints discovers Protected Resource Metadata (RFC 9728) and Authorization Server Metadata (RFC 8414 / OIDC).
func (om *OAuthManager) DiscoverOAuthEndpoints(ctx context.Context, rawServerURL string) (*DiscoveredOAuthConfig, error) {
	u, err := url.Parse(strings.TrimSpace(rawServerURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("无效的 MCP URL：%s", rawServerURL)
	}
	origin := strings.ToLower(u.Scheme) + "://" + u.Host
	trimmedPath := strings.TrimRight(u.Path, "/")
	baseResource := origin + trimmedPath

	var prm protectedResourceMetadataDoc
	var wwwScopes []string
	foundPRM := false

	// 1. Try RFC 9728 path-inserted well-known PRM first (e.g. https://mcp.exa.ai/.well-known/oauth-protected-resource/mcp)
	var prmCandidates []string
	if trimmedPath != "" {
		prmCandidates = append(prmCandidates, origin+"/.well-known/oauth-protected-resource"+trimmedPath)
	}
	prmCandidates = append(prmCandidates, origin+"/.well-known/oauth-protected-resource")

	for _, cand := range prmCandidates {
		var doc protectedResourceMetadataDoc
		if _, err := om.fetchJSON(ctx, cand, &doc); err == nil && (len(doc.AuthorizationServers) > 0 || doc.Resource != "") {
			prm = doc
			foundPRM = true
			break
		}
	}

	// 2. If well-known PRM was not found, probe MCP endpoint for 401 WWW-Authenticate resource_metadata="..."
	if !foundPRM {
		hintURL, sc := om.probeWWWAuthenticate(ctx, rawServerURL)
		wwwScopes = sc
		if hintURL != "" {
			if resolved, rErr := resolveRelativeURL(origin, hintURL); rErr == nil {
				var doc protectedResourceMetadataDoc
				if _, err := om.fetchJSON(ctx, resolved, &doc); err == nil && (len(doc.AuthorizationServers) > 0 || doc.Resource != "") {
					prm = doc
					foundPRM = true
				}
			}
		}
	}

	resource := strings.TrimSpace(prm.Resource)
	if resource == "" {
		resource = baseResource
	}
	authServerURL := origin
	if len(prm.AuthorizationServers) > 0 && strings.TrimSpace(prm.AuthorizationServers[0]) != "" {
		authServerURL = strings.TrimRight(strings.TrimSpace(prm.AuthorizationServers[0]), "/")
	}

	// 3. Discover Authorization Server Metadata (RFC 8414 + OIDC Discovery)
	au, err := url.Parse(authServerURL)
	if err != nil || au.Scheme == "" || au.Host == "" {
		return nil, fmt.Errorf("无效的授权服务器地址：%s", authServerURL)
	}
	authOrigin := strings.ToLower(au.Scheme) + "://" + au.Host
	authPath := strings.TrimRight(au.Path, "/")

	var asCandidates []string
	if authPath != "" {
		asCandidates = append(asCandidates,
			authOrigin+"/.well-known/oauth-authorization-server"+authPath,
			authOrigin+"/.well-known/openid-configuration"+authPath,
			authOrigin+authPath+"/.well-known/openid-configuration",
		)
	}
	asCandidates = append(asCandidates,
		authOrigin+"/.well-known/oauth-authorization-server",
		authOrigin+"/.well-known/openid-configuration",
	)

	var asMeta authServerMetadataDoc
	foundAS := false
	for _, cand := range asCandidates {
		var doc authServerMetadataDoc
		if _, err := om.fetchJSON(ctx, cand, &doc); err == nil && doc.AuthorizationEndpoint != "" && doc.TokenEndpoint != "" {
			asMeta = doc
			foundAS = true
			break
		}
	}

	if !foundAS {
		if !foundPRM {
			return nil, fmt.Errorf("目标 MCP 服务未公开 OAuth 2.1 授权端点（/.well-known/oauth-protected-resource 与 /.well-known/oauth-authorization-server 均不可用）")
		}
		// MCP 2025-03-26 default endpoint fallback when PRM exists
		asMeta = authServerMetadataDoc{
			Issuer:                authOrigin,
			AuthorizationEndpoint: authOrigin + "/authorize",
			TokenEndpoint:         authOrigin + "/token",
			RegistrationEndpoint:  authOrigin + "/register",
		}
	}

	// 4. Select valid OAuth scopes without sending unsupported scopes
	supportedSet := make(map[string]bool, len(asMeta.ScopesSupported))
	for _, s := range asMeta.ScopesSupported {
		supportedSet[s] = true
	}
	var scopes []string
	if len(wwwScopes) > 0 {
		scopes = append(scopes, wwwScopes...)
	} else if len(prm.ScopesSupported) > 0 {
		for _, s := range prm.ScopesSupported {
			if len(supportedSet) == 0 || supportedSet[s] {
				scopes = append(scopes, s)
			}
		}
	} else if supportedSet["mcp:tools"] {
		scopes = append(scopes, "mcp:tools")
	}
	if supportedSet["offline_access"] && !containsStr(scopes, "offline_access") {
		scopes = append(scopes, "offline_access")
	}

	return &DiscoveredOAuthConfig{
		ServerBaseURL:         normalizeOAuthBaseURL(rawServerURL),
		Resource:              resource,
		Issuer:                asMeta.Issuer,
		AuthorizationEndpoint: asMeta.AuthorizationEndpoint,
		TokenEndpoint:         asMeta.TokenEndpoint,
		RegistrationEndpoint:  asMeta.RegistrationEndpoint,
		RevocationEndpoint:    asMeta.RevocationEndpoint,
		Scopes:                scopes,
	}, nil
}

func containsStr(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func (om *OAuthManager) registerDynamicClient(ctx context.Context, regEndpoint string, redirectURI string) (clientID string, clientSecret string, usedRedirectURI string, err error) {
	candidates := []string{redirectURI}
	if strings.HasPrefix(redirectURI, "http://127.0.0.1:") {
		candidates = append(candidates, strings.Replace(redirectURI, "http://127.0.0.1:", "http://localhost:", 1))
	} else if strings.HasPrefix(redirectURI, "http://localhost:") {
		candidates = append(candidates, strings.Replace(redirectURI, "http://localhost:", "http://127.0.0.1:", 1))
	}

	var lastErr error
	for _, candURI := range candidates {
		reqBody, _ := json.Marshal(map[string]any{
			"client_name":                "cc-bridge-mcp",
			"redirect_uris":              []string{candURI},
			"grant_types":                []string{"authorization_code", "refresh_token"},
			"response_types":             []string{"code"},
			"token_endpoint_auth_method": "none",
		})
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		req, rErr := http.NewRequestWithContext(reqCtx, http.MethodPost, regEndpoint, bytes.NewReader(reqBody))
		if rErr != nil {
			cancel()
			return "", "", "", rErr
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		resp, doErr := om.httpClient.Do(req)
		if doErr != nil {
			cancel()
			lastErr = doErr
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
		_ = resp.Body.Close()
		cancel()

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			msg, _ := core.TruncateUTF8Bytes(strings.TrimSpace(string(body)), 240)
			lastErr = fmt.Errorf("动态客户端注册失败 (HTTP %d): %s", resp.StatusCode, msg)
			continue
		}
		var regResp struct {
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
		}
		if uErr := json.Unmarshal(body, &regResp); uErr != nil || strings.TrimSpace(regResp.ClientID) == "" {
			lastErr = fmt.Errorf("动态客户端注册响应缺少 client_id")
			continue
		}
		return strings.TrimSpace(regResp.ClientID), strings.TrimSpace(regResp.ClientSecret), candURI, nil
	}
	if lastErr != nil {
		if strings.HasPrefix(redirectURI, "https://") && !isLoopbackHTTPURL(redirectURI) && strings.Contains(strings.ToLower(lastErr.Error()), "redirect") {
			return "", "", "", fmt.Errorf("%w（若该服务仅允许本机回环地址注册，请在本机浏览器通过 http://127.0.0.1:<端口>/admin 打开管理台发起授权）", lastErr)
		}
		return "", "", "", lastErr
	}
	return "", "", "", fmt.Errorf("动态客户端注册失败")
}

func generatePKCEPair() (verifier string, challenge string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	verifier = base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

func randomOAuthState() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// StartAuthFlow discovers OAuth endpoints, reuses or dynamically registers an OAuth client for callbackURI,
// creates a PKCE S256 pending session, and returns the browser authorization URL.
func (om *OAuthManager) StartAuthFlow(ctx context.Context, serverName, rawServerURL, callbackURI, manualClientID, manualClientSecret string) (authURL string, state string, err error) {
	if om == nil {
		return "", "", fmt.Errorf("OAuth manager not initialized")
	}
	disc, err := om.DiscoverOAuthEndpoints(ctx, rawServerURL)
	if err != nil {
		return "", "", err
	}

	clientID := strings.TrimSpace(manualClientID)
	clientSecret := strings.TrimSpace(manualClientSecret)
	usedRedirectURI := strings.TrimSpace(callbackURI)

	// Reuse existing registered client_id when authorization endpoint and redirect_uri match
	if clientID == "" {
		if rec, ok := om.LookupRecord(serverName, rawServerURL); ok {
			if rec.ClientID != "" && rec.AuthorizationEndpoint == disc.AuthorizationEndpoint && rec.RedirectURI == usedRedirectURI {
				clientID = rec.ClientID
				clientSecret = rec.ClientSecret
			}
		}
	}

	if clientID == "" {
		if disc.RegistrationEndpoint == "" {
			return "", "", fmt.Errorf("该 MCP 授权服务不支持动态客户端注册（RFC 7591），请提供手动 Client ID")
		}
		cid, csec, finalURI, regErr := om.registerDynamicClient(ctx, disc.RegistrationEndpoint, usedRedirectURI)
		if regErr != nil {
			return "", "", regErr
		}
		clientID = cid
		clientSecret = csec
		usedRedirectURI = finalURI
	}

	verifier, challenge, err := generatePKCEPair()
	if err != nil {
		return "", "", err
	}
	state, err = randomOAuthState()
	if err != nil {
		return "", "", err
	}

	authParsed, err := url.Parse(disc.AuthorizationEndpoint)
	if err != nil {
		return "", "", fmt.Errorf("无效的授权端点 URL：%w", err)
	}
	q := authParsed.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", usedRedirectURI)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	if disc.Resource != "" {
		q.Set("resource", disc.Resource)
	}
	if len(disc.Scopes) > 0 {
		q.Set("scope", strings.Join(disc.Scopes, " "))
	}
	authParsed.RawQuery = q.Encode()

	now := time.Now()
	om.mu.Lock()
	for k, p := range om.pending {
		if now.Sub(p.CreatedAt) > oauthFlowTTL {
			delete(om.pending, k)
		}
	}
	om.pending[state] = &pendingOAuthFlow{
		State:        state,
		ServerName:   serverName,
		ServerRawURL: rawServerURL,
		Discovered:   *disc,
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURI:  usedRedirectURI,
		CodeVerifier: verifier,
		Scopes:       disc.Scopes,
		CreatedAt:    now,
	}
	om.mu.Unlock()

	return authParsed.String(), state, nil
}

type oauthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    any    `json:"expires_in"`
	Scope        string `json:"scope"`
}

func parseExpiresInSeconds(v any) int64 {
	switch val := v.(type) {
	case float64:
		return int64(val)
	case int64:
		return val
	case int:
		return int64(val)
	case json.Number:
		if n, err := val.Int64(); err == nil {
			return n
		}
		if f, err := val.Float64(); err == nil {
			return int64(f)
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(val), 10, 64); err == nil {
			return n
		}
	}
	return 0
}

func (om *OAuthManager) postTokenForm(ctx context.Context, tokenEndpoint string, form url.Values) (*oauthTokenResponse, int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := om.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := core.TruncateUTF8Bytes(strings.TrimSpace(string(body)), 260)
		return nil, resp.StatusCode, fmt.Errorf("令牌交换失败 (HTTP %d): %s", resp.StatusCode, msg)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var tok oauthTokenResponse
	if err := dec.Decode(&tok); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("解析令牌响应失败: %w", err)
	}
	if strings.TrimSpace(tok.AccessToken) == "" {
		return nil, resp.StatusCode, fmt.Errorf("授权服务返回的 access_token 为空")
	}
	return &tok, resp.StatusCode, nil
}

// CompleteAuthCallback validates the single-use OAuth state, exchanges the authorization code + PKCE verifier
// for access/refresh tokens, and persists the record to <ArtifactDir>/mcp_oauth_tokens.json.
func (om *OAuthManager) CompleteAuthCallback(ctx context.Context, query url.Values) (serverName string, err error) {
	if om == nil {
		return "", fmt.Errorf("OAuth manager not initialized")
	}
	state := strings.TrimSpace(query.Get("state"))
	if state == "" {
		return "", fmt.Errorf("回调缺少 state 参数")
	}

	om.mu.Lock()
	flow, ok := om.pending[state]
	if ok {
		delete(om.pending, state)
	}
	om.mu.Unlock()

	if !ok || flow == nil {
		return "", fmt.Errorf("授权会话不存在或已过期，请返回管理控制台重新点击「OAuth 授权」")
	}
	if time.Since(flow.CreatedAt) > oauthFlowTTL {
		return flow.ServerName, fmt.Errorf("授权会话已超时（超过 15 分钟），请重新发起授权")
	}

	if errCode := strings.TrimSpace(query.Get("error")); errCode != "" {
		desc := strings.TrimSpace(query.Get("error_description"))
		if desc != "" {
			return flow.ServerName, fmt.Errorf("授权被拒绝 (%s): %s", errCode, desc)
		}
		return flow.ServerName, fmt.Errorf("授权被拒绝: %s", errCode)
	}

	code := strings.TrimSpace(query.Get("code"))
	if code == "" {
		return flow.ServerName, fmt.Errorf("回调缺少授权码 (code)")
	}

	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", flow.RedirectURI)
	form.Set("client_id", flow.ClientID)
	form.Set("code_verifier", flow.CodeVerifier)
	if flow.ClientSecret != "" {
		form.Set("client_secret", flow.ClientSecret)
	}
	if flow.Discovered.Resource != "" {
		form.Set("resource", flow.Discovered.Resource)
	}

	tok, status, err := om.postTokenForm(ctx, flow.Discovered.TokenEndpoint, form)
	if err != nil && status == http.StatusBadRequest && flow.Discovered.Resource != "" {
		// Defensive fallback if an OAuth server rejects resource parameter on token endpoint
		form.Del("resource")
		tok, _, err = om.postTokenForm(ctx, flow.Discovered.TokenEndpoint, form)
	}
	if err != nil {
		return flow.ServerName, err
	}

	expSec := parseExpiresInSeconds(tok.ExpiresIn)
	var expMs int64
	if expSec > 0 {
		expMs = time.Now().UnixMilli() + expSec*1000
	}
	scopes := flow.Scopes
	if tok.Scope != "" {
		scopes = strings.Fields(tok.Scope)
	}

	rec := &OAuthTokenRecord{
		ServerName:            flow.ServerName,
		ServerBaseURL:         flow.Discovered.ServerBaseURL,
		Resource:              flow.Discovered.Resource,
		Issuer:                flow.Discovered.Issuer,
		AuthorizationEndpoint: flow.Discovered.AuthorizationEndpoint,
		TokenEndpoint:         flow.Discovered.TokenEndpoint,
		RegistrationEndpoint:  flow.Discovered.RegistrationEndpoint,
		RevocationEndpoint:    flow.Discovered.RevocationEndpoint,
		ClientID:              flow.ClientID,
		ClientSecret:          flow.ClientSecret,
		RedirectURI:           flow.RedirectURI,
		Scopes:                scopes,
		AccessToken:           strings.TrimSpace(tok.AccessToken),
		RefreshToken:          strings.TrimSpace(tok.RefreshToken),
		TokenType:             firstNonEmpty(tok.TokenType, "Bearer"),
		ExpiresAtMs:           expMs,
		UpdatedAt:             time.Now().UTC().Format(time.RFC3339),
	}

	key := strings.ToLower(strings.TrimSpace(flow.ServerName))
	om.mu.Lock()
	// Preserve previous refresh_token only if same client_id and new response omitted refresh_token
	if prev := om.records[key]; prev != nil && rec.RefreshToken == "" && prev.ClientID == rec.ClientID {
		rec.RefreshToken = prev.RefreshToken
	}
	om.records[key] = rec
	saveErr := om.saveLocked()
	om.mu.Unlock()
	if saveErr != nil {
		return flow.ServerName, saveErr
	}
	return flow.ServerName, nil
}

// GetValidBearer returns an active Bearer token for serverName / rawURL, automatically refreshing via refresh_token
// when forceRefresh is true or the stored token is within 90s of expiration.
func (om *OAuthManager) GetValidBearer(ctx context.Context, serverName, rawURL string, forceRefresh bool) (string, error) {
	if om == nil {
		return "", nil
	}
	om.mu.RLock()
	key := om.findRecordKeyLocked(serverName, rawURL)
	var snap OAuthTokenRecord
	if key != "" && om.records[key] != nil {
		snap = *om.records[key]
	}
	om.mu.RUnlock()

	if key == "" || strings.TrimSpace(snap.AccessToken) == "" {
		return "", nil
	}

	nowMs := time.Now().UnixMilli()
	needsRefresh := forceRefresh || (snap.ExpiresAtMs > 0 && nowMs+oauthRefreshSkewMs >= snap.ExpiresAtMs)
	if !needsRefresh {
		return snap.AccessToken, nil
	}
	if strings.TrimSpace(snap.RefreshToken) == "" || strings.TrimSpace(snap.TokenEndpoint) == "" {
		if snap.ExpiresAtMs > 0 && nowMs >= snap.ExpiresAtMs {
			return "", fmt.Errorf("OAuth access_token expired and no refresh_token available")
		}
		return snap.AccessToken, nil
	}

	// Serialize concurrent refresh attempts per server so OAuth 2.1 Refresh Token Rotation never races!
	srvMu := om.serverRefreshMutex(key)
	srvMu.Lock()
	defer srvMu.Unlock()

	om.mu.RLock()
	curPtr := om.records[key]
	if curPtr == nil {
		om.mu.RUnlock()
		return "", nil
	}
	cur := *curPtr
	om.mu.RUnlock()

	// Double-check if another goroutine already refreshed the token while we waited on srvMu
	if !forceRefresh && (cur.ExpiresAtMs <= 0 || time.Now().UnixMilli()+oauthRefreshSkewMs < cur.ExpiresAtMs) {
		return cur.AccessToken, nil
	}
	if forceRefresh && cur.AccessToken != snap.AccessToken && cur.AccessToken != "" {
		return cur.AccessToken, nil
	}

	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", cur.RefreshToken)
	if cur.ClientID != "" {
		form.Set("client_id", cur.ClientID)
	}
	if cur.ClientSecret != "" {
		form.Set("client_secret", cur.ClientSecret)
	}
	if cur.Resource != "" {
		form.Set("resource", cur.Resource)
	}

	tok, status, err := om.postTokenForm(ctx, cur.TokenEndpoint, form)
	if err != nil && status == http.StatusBadRequest && cur.Resource != "" {
		form.Del("resource")
		tok, _, err = om.postTokenForm(ctx, cur.TokenEndpoint, form)
	}
	if err != nil {
		// If token hasn't hard-expired yet, still return current token as best-effort fallback
		if !forceRefresh && cur.ExpiresAtMs > time.Now().UnixMilli() {
			return cur.AccessToken, nil
		}
		return "", err
	}

	expSec := parseExpiresInSeconds(tok.ExpiresIn)
	var expMs int64
	if expSec > 0 {
		expMs = time.Now().UnixMilli() + expSec*1000
	}

	om.mu.Lock()
	if rec := om.records[key]; rec != nil {
		rec.AccessToken = strings.TrimSpace(tok.AccessToken)
		if strings.TrimSpace(tok.RefreshToken) != "" {
			rec.RefreshToken = strings.TrimSpace(tok.RefreshToken)
		}
		if tok.TokenType != "" {
			rec.TokenType = tok.TokenType
		}
		rec.ExpiresAtMs = expMs
		rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		_ = om.saveLocked()
		newAccess := rec.AccessToken
		om.mu.Unlock()
		return newAccess, nil
	}
	om.mu.Unlock()
	return strings.TrimSpace(tok.AccessToken), nil
}

// Disconnect revokes (best-effort) and deletes stored OAuth credentials for serverName / rawURL.
func (om *OAuthManager) Disconnect(ctx context.Context, serverName, rawURL string) (bool, error) {
	if om == nil {
		return false, nil
	}
	om.mu.Lock()
	key := om.findRecordKeyLocked(serverName, rawURL)
	if key == "" {
		om.mu.Unlock()
		return false, nil
	}
	rec := om.records[key]
	delete(om.records, key)
	saveErr := om.saveLocked()
	om.mu.Unlock()

	if rec != nil && rec.RevocationEndpoint != "" {
		revTok := rec.RefreshToken
		if revTok == "" {
			revTok = rec.AccessToken
		}
		if revTok != "" {
			revCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			form := url.Values{}
			form.Set("token", revTok)
			if rec.ClientID != "" {
				form.Set("client_id", rec.ClientID)
			}
			if req, err := http.NewRequestWithContext(revCtx, http.MethodPost, rec.RevocationEndpoint, strings.NewReader(form.Encode())); err == nil {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				if resp, doErr := om.httpClient.Do(req); doErr == nil {
					_ = resp.Body.Close()
				}
			}
			cancel()
		}
	}
	return true, saveErr
}

func isLoopbackHTTPURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Hostname() == "" {
		return false
	}
	h := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func isExaMCPURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	return err == nil && strings.EqualFold(u.Hostname(), "mcp.exa.ai")
}

func hasLoginQueryFlag(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	_, ok := u.Query()["login"]
	return ok
}

// ComputeServerAuthInfo evaluates the live authentication status of an upstream MCP server for /admin.
func (om *OAuthManager) ComputeServerAuthInfo(sc ServerConfig, status, lastError string, workspaceRoots []string) *ServerAuthInfo {
	if sc.Transport != "http" && sc.Transport != "sse" {
		return nil
	}
	rawURL := sc.EffectiveRawURL()
	if rawURL == "" {
		return nil
	}
	nowMs := time.Now().UnixMilli()

	// 1. Check dedicated cc-bridge-mcp OAuth store (<ArtifactDir>/mcp_oauth_tokens.json)
	if rec, ok := om.LookupRecord(sc.Name, rawURL); ok {
		hasRefresh := strings.TrimSpace(rec.RefreshToken) != ""
		isExpired := rec.ExpiresAtMs > 0 && rec.ExpiresAtMs+30_000 < nowMs
		expStr := ""
		if rec.ExpiresAtMs > 0 {
			expStr = time.UnixMilli(rec.ExpiresAtMs).UTC().Format(time.RFC3339)
		}
		if !isExpired || hasRefresh {
			lbl := "已授权 · OAuth"
			detail := "已通过本机独立 OAuth 2.1 授权连接"
			if hasRefresh {
				lbl = "已授权 · 自动续期"
				detail = "已绑定本机独立 OAuth 凭证（支持自动刷新令牌，不占用 Claude Code 会话）"
			}
			return &ServerAuthInfo{
				Status:        "oauth_authorized",
				SupportsOAuth: true,
				AutoRefresh:   hasRefresh,
				Label:         lbl,
				Detail:        detail,
				ExpiresAt:     expStr,
				AuthorizedAt:  rec.UpdatedAt,
			}
		}
		return &ServerAuthInfo{
			Status:        "oauth_expired",
			SupportsOAuth: true,
			Label:         "OAuth 已过期 · 需重登",
			Detail:        "OAuth 访问令牌已过期且服务端未签发 refresh_token，请点击「OAuth 授权」重新登录",
			ExpiresAt:     expStr,
			AuthorizedAt:  rec.UpdatedAt,
		}
	}

	// 2. Check manual headers / env keys (e.g. Authorization, x-api-key, EXA_API_KEY)
	if hasCustomManualCredentials(sc) {
		return &ServerAuthInfo{
			Status:        "header_configured",
			SupportsOAuth: !isLoopbackHTTPURL(rawURL),
			Label:         "已配置密钥",
			Detail:        "已配置自定义认证请求头或 API 密钥",
		}
	}
	if u, err := url.Parse(rawURL); err == nil {
		if u.Query().Get("exaApiKey") != "" {
			return &ServerAuthInfo{
				Status:        "header_configured",
				SupportsOAuth: true,
				Label:         "已配置密钥",
				Detail:        "URL 已携带 exaApiKey 参数",
			}
		}
		if strings.EqualFold(u.Hostname(), "mcp.exa.ai") {
			claudeSettings := core.LoadClaudeSettings(workspaceRoots)
			if os.Getenv("EXA_API_KEY") != "" || os.Getenv("EXA_MCP_API_KEY") != "" ||
				claudeSettings.Env["EXA_API_KEY"] != "" || claudeSettings.Env["EXA_MCP_API_KEY"] != "" ||
				sc.Env["EXA_API_KEY"] != "" || sc.Env["EXA_MCP_API_KEY"] != "" {
				return &ServerAuthInfo{
					Status:        "header_configured",
					SupportsOAuth: true,
					Label:         "已配置密钥",
					Detail:        "已检测到 EXA_API_KEY 环境变量密钥",
				}
			}
		}
	}

	// 3. Check Claude Code ~/.claude/.credentials.json (active vs expired)
	claudeBearer, claudeExpired, claudeExpMs, claudeFound := core.InspectClaudeMCPOAuthStatus(sc.Name, rawURL)
	if !claudeFound && sc.URL != "" && sc.URL != rawURL {
		claudeBearer, claudeExpired, claudeExpMs, claudeFound = core.InspectClaudeMCPOAuthStatus(sc.Name, sc.URL)
	}
	if claudeFound && !claudeExpired && claudeBearer != "" {
		expStr := ""
		if claudeExpMs > 0 {
			expStr = time.UnixMilli(claudeExpMs).UTC().Format(time.RFC3339)
		}
		return &ServerAuthInfo{
			Status:        "claude_oauth_active",
			SupportsOAuth: true,
			Label:         "复用 Claude 授权",
			Detail:        "当前临时复用 Claude Code 的短期令牌；建议点击右侧「OAuth 授权」绑定持久自动续期凭证",
			ExpiresAt:     expStr,
		}
	}
	if claudeFound && claudeExpired {
		expStr := ""
		if claudeExpMs > 0 {
			expStr = time.UnixMilli(claudeExpMs).UTC().Format(time.RFC3339)
		}
		if isExaMCPURL(rawURL) {
			return &ServerAuthInfo{
				Status:        "claude_oauth_expired",
				SupportsOAuth: true,
				Label:         "Claude 令牌已过期 · 匿名限流",
				Detail:        "Claude Code 的短期 OAuth 令牌已过期，当前已自动降级为 Exa 公共匿名模式（易触发免费额度限制且不含 agent_run），请点击右侧「OAuth 授权」完成持久登录",
				ExpiresAt:     expStr,
			}
		}
		return &ServerAuthInfo{
			Status:        "claude_oauth_expired",
			SupportsOAuth: true,
			Label:         "Claude 令牌已过期",
			Detail:        "Claude Code 中的 OAuth 令牌已过期，请点击右侧「OAuth 授权」完成独立登录与自动续期",
			ExpiresAt:     expStr,
		}
	}

	// 4. Check 401/403 auth error or Exa / ?login anonymous fallback
	errCombined := strings.ToLower(lastError + " " + sc.AutoPauseHint)
	if strings.Contains(errCombined, "http 401") || strings.Contains(errCombined, "http 403") ||
		strings.Contains(errCombined, "401 unauthorized") || strings.Contains(errCombined, "authentication required") ||
		strings.Contains(sc.AutoPauseHint, "需登录认证") {
		return &ServerAuthInfo{
			Status:        "oauth_required",
			SupportsOAuth: true,
			Label:         "需 OAuth 授权",
			Detail:        "服务端要求身份认证，请点击右侧「OAuth 授权」登录账号",
		}
	}
	if isExaMCPURL(rawURL) || hasLoginQueryFlag(rawURL) {
		return &ServerAuthInfo{
			Status:        "anonymous_limited",
			SupportsOAuth: true,
			Label:         "匿名免费模式",
			Detail:        "当前未登录，使用公共免费额度（易触发限流），建议点击右侧「OAuth 授权」绑定账号",
		}
	}
	if !isLoopbackHTTPURL(rawURL) {
		return &ServerAuthInfo{
			Status:        "none",
			SupportsOAuth: true,
		}
	}
	return &ServerAuthInfo{
		Status:        "none",
		SupportsOAuth: false,
	}
}
