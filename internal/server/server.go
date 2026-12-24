package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/x500x/local-mcp-go/internal/agents"
	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/i18n"
	"github.com/x500x/local-mcp-go/internal/masking"
	"github.com/x500x/local-mcp-go/internal/mcpclient"
	"github.com/x500x/local-mcp-go/internal/sessions"
	"github.com/x500x/local-mcp-go/internal/tools"
	"github.com/x500x/local-mcp-go/internal/ui"
)

type sseClient struct {
	sessionID string
	ch        chan string
}

// Server is the unified LocalMCP Go HTTP/MCP/UI/Admin/Proxy server.
type Server struct {
	Config    *core.RuntimeConfig
	Audit     *core.AuditLogger
	Auth      *core.AuthService
	Sessions  *sessions.Index
	Hub       *agents.Hub
	Proxy     *core.PortProxy
	Shares    *core.FileShareManager
	Tunnel    *core.TunnelManager
	LocalTLS  *core.LocalTLSManager
	Masking   *masking.Manager
	Upstreams *mcpclient.Manager
	Registry  *tools.Registry
	UIRouter  *ui.Router

	httpServer *http.Server
	sseMu      sync.Mutex
	sseClients map[*sseClient]struct{}
}

// New constructs a fully wired LocalMCP Server from cfg.
func New(cfg *core.RuntimeConfig) *Server {
	s := &Server{
		Config:     cfg,
		Audit:      core.NewAuditLogger(cfg.State().AuditDir),
		Auth:       core.NewAuthService(cfg),
		Sessions:   sessions.NewIndex(cfg.State().ArtifactDir),
		Proxy:      core.NewPortProxy(cfg),
		Shares:     core.NewFileShareManager(cfg),
		Tunnel:     core.NewTunnelManager(cfg),
		LocalTLS:   core.NewLocalTLSManager(cfg),
		Masking:    masking.NewManager(cfg.State().ArtifactDir),
		sseClients: make(map[*sseClient]struct{}),
	}
	s.Hub = agents.NewHub(cfg, s.Sessions)
	s.Upstreams = mcpclient.NewManager(cfg, func() {
		s.BroadcastToolsListChanged()
	})
	s.Registry = tools.NewRegistry(cfg, s.Auth, s.Audit, s.Hub, s.Proxy, s.Upstreams, func() {
		s.BroadcastToolsListChanged()
	})
	s.Registry.SetMasking(s.Masking)
	s.UIRouter = ui.NewRouter(cfg, s.Auth, s.Audit, s.Hub, s.Tunnel, s.Shares, s.Upstreams, func() {
		s.BroadcastToolsListChanged()
	})
	s.UIRouter.SetMasking(s.Masking)
	s.UIRouter.SetLocalTLS(s.LocalTLS)
	s.UIRouter.SetPlanGate(s.Registry.PlanGate())
	s.Upstreams.StartAll()
	time.AfterFunc(2500*time.Millisecond, core.ReclaimOSMemory)
	return s
}

// Close releases background upstream MCP child processes, shell sessions, and resources.
func (s *Server) Close() {
	if s.Registry != nil {
		s.Registry.Close()
	}
	if s.UIRouter != nil {
		s.UIRouter.Close()
	}
	if s.Upstreams != nil {
		s.Upstreams.Close()
	}
}

// BroadcastToolsListChanged notifies all connected MCP SSE clients that tool definitions changed.
func (s *Server) BroadcastToolsListChanged() int {
	payload := `{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`
	s.sseMu.Lock()
	defer s.sseMu.Unlock()
	sent := 0
	for c := range s.sseClients {
		select {
		case c.ch <- payload:
			sent++
		default:
		}
	}
	return sent
}

// ServeStdio runs LocalMCP as a standard local stdio MCP server over r/w until EOF or ctx cancellation.
func (s *Server) ServeStdio(ctx context.Context, r io.Reader, w io.Writer) error {
	client := &sseClient{sessionID: "stdio", ch: make(chan string, 16)}
	s.sseMu.Lock()
	s.sseClients[client] = struct{}{}
	s.sseMu.Unlock()
	defer func() {
		s.sseMu.Lock()
		delete(s.sseClients, client)
		s.sseMu.Unlock()
		close(client.ch)
	}()
	authCtx := core.AuthContext{Kind: "stdio"}
	return core.ServeStdio(ctx, r, w, s.Registry, s.Auth, authCtx, client.ch)
}

// Handler returns the root http.Handler for testing or serving.
func (s *Server) Handler() http.Handler {
	return withGzip(http.HandlerFunc(s.route))
}

// Start listens and serves HTTP on host:port until ctx is canceled.
func (s *Server) Start(ctx context.Context) error {
	return s.StartWithReady(ctx, nil)
}

// StartWithReady binds the TCP listener first, invokes onReady as soon as the
// server is accepting connections, and then serves HTTP until ctx is canceled.
func (s *Server) StartWithReady(ctx context.Context, onReady func(addr string)) error {
	st := s.Config.State()
	addr := fmt.Sprintf("%s:%d", st.Host, st.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		s.Close()
		return err
	}
	if st.LocalHTTPS {
		if _, tlsErr := s.LocalTLS.EnsureCert(); tlsErr != nil {
			fmt.Fprintf(os.Stderr, "[local-mcp-go] Local HTTPS cert warning: %v\n", tlsErr)
		}
	}
	mux := newProtocolMux(ln, func() bool {
		return s.Config.State().LocalHTTPS
	})
	tlsCfg := &tls.Config{
		MinVersion:     tls.VersionTLS12,
		NextProtos:     []string{"h2", "http/1.1"},
		GetCertificate: s.LocalTLS.GetCertificate,
	}
	tlsLn := tls.NewListener(mux.TLSListener(), tlsCfg)

	s.httpServer = &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errCh := make(chan error, 2)
	go func() {
		if err := s.httpServer.Serve(mux.HTTPListener()); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()
	go func() {
		if err := s.httpServer.Serve(tlsLn); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()
	if onReady != nil {
		onReady(ln.Addr().String())
	}

	select {
	case <-ctx.Done():
		_ = mux.Close()
		s.Close()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return s.httpServer.Shutdown(shutCtx)
	case err := <-errCh:
		_ = mux.Close()
		s.Close()
		return err
	}
}

func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	s.Config.Reload(false)
	st := s.Config.State()
	p := r.URL.Path

	// Standard security headers
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")

	// Strict loopback enforcement in local-only mode (allowing top-level browser 302 redirects to GET /api/oauth/mcp/callback protected by cryptographic state)
	if st.ConnectionMode == "local" {
		baseP := st.PublicBasePath()
		isMCPOAuthCallback := r.Method == http.MethodGet && (p == "/api/oauth/mcp/callback" || (baseP != "" && p == baseP+"/api/oauth/mcp/callback"))
		if !s.Auth.IsDirectLoopback(r) || !s.Auth.IsLoopbackHostHeader(r) || (!isMCPOAuthCallback && s.Auth.HasCrossSiteWebOrigin(r)) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if strings.HasPrefix(p, "/oauth/") || (strings.HasPrefix(p, "/.well-known/") && p != core.AssetLinksPath) {
			core.SendJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "Not Found"}, nil)
			return
		}
	}

	// Path-prefix mount support (e.g. shared FRP domain mcp.example.com/a)
	if basePath := st.PublicBasePath(); basePath != "" {
		// RFC 9728 / RFC 8414 root-level path-inserted discovery endpoints:
		//   /.well-known/oauth-protected-resource/<basePath>[/mcp]
		//   /.well-known/oauth-authorization-server/<basePath>
		//   /.well-known/openid-configuration/<basePath>
		isPRMDiscovery := p == "/.well-known/oauth-protected-resource"+basePath || p == "/.well-known/oauth-protected-resource"+basePath+st.McpPath
		isASDiscovery := p == "/.well-known/oauth-authorization-server"+basePath || p == "/.well-known/openid-configuration"+basePath
		if isPRMDiscovery || isASDiscovery {
			if r.Method == http.MethodOptions {
				for k, v := range core.CORSHeaders() {
					w.Header().Set(k, v)
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if r.Method == http.MethodGet {
				r = core.WithRequestBasePath(r, basePath)
				if isPRMDiscovery {
					core.SendJSON(w, http.StatusOK, s.Auth.ProtectedResourceMetadata(r), core.CORSHeaders())
				} else {
					core.SendJSON(w, http.StatusOK, s.Auth.OAuthMetadata(r), core.CORSHeaders())
				}
				return
			}
		}

		if p == basePath || strings.HasPrefix(p, basePath+"/") {
			stripped := strings.TrimPrefix(p, basePath)
			if stripped == "" {
				stripped = "/"
			}
			r2 := r.Clone(r.Context())
			r2.URL.Path = stripped
			if r2.URL.RawPath != "" {
				if rp := strings.TrimPrefix(r2.URL.RawPath, basePath); rp != r2.URL.RawPath {
					if rp == "" {
						rp = "/"
					}
					r2.URL.RawPath = rp
				} else {
					r2.URL.RawPath = ""
				}
			}
			r = core.WithRequestBasePath(r2, basePath)
			p = stripped
		}
	}
	// Local Admin endpoints (/__local_admin/*)
	if strings.HasPrefix(p, "/__local_admin/") {
		s.handleLocalAdmin(w, r)
		return
	}

	// Exposed port proxy (/p/ and /r/)
	if strings.HasPrefix(p, "/p/") || strings.HasPrefix(p, "/r/") {
		if s.Proxy.HandleHTTP(w, r) {
			return
		}
	}

	// Temporary shared file download links (/f/<token>/<filename>)
	if strings.HasPrefix(p, "/f/") {
		if s.Shares.HandleHTTP(w, r) {
			return
		}
	}

	// Android App Links
	if core.HandleAssetLinks(w, r) {
		return
	}

	// /admin console, /assets/*, /api/ui/*, and root browser portal
	if s.UIRouter.Handle(w, r) {
		return
	}

	// CORS preflight for MCP & OAuth
	if r.Method == http.MethodOptions && (strings.HasPrefix(p, st.McpPath) || strings.HasPrefix(p, "/oauth/") || strings.HasPrefix(p, "/.well-known/")) {
		for k, v := range core.CORSHeaders() {
			w.Header().Set(k, v)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// Health check (unauthenticated)
	if r.Method == http.MethodGet && p == "/health" {
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":                   true,
			"name":                 st.ServerName,
			"deviceId":             st.DeviceID,
			"version":              st.Version,
			"runtime":              "go",
			"mcpPath":              st.McpPath,
			"localHttps":           st.LocalHTTPS,
			"quickTunnelProtected": st.QuickTunnel,
			"oauth":                st.ConnectionMode != "local",
		}, nil)
		return
	}

	// Root JSON status
	if r.Method == http.MethodGet && p == "/" {
		if s.Auth.AuthenticateRequest(r).Kind == "anonymous" {
			core.SendJSON(w, http.StatusUnauthorized, map[string]any{"error": "Authorization required"}, nil)
			return
		}
		core.SendJSON(w, http.StatusOK, map[string]any{
			"name":         st.ServerName,
			"deviceId":     st.DeviceID,
			"version":      st.Version,
			"ok":           true,
			"mcp":          st.McpPath,
			"allowedRoots": st.AllowedRoots,
			"capabilities": s.Config.Capabilities(),
		}, nil)
		return
	}

	// OAuth 2.1 Discovery & Endpoints (protected by SECRET_KEY verification on /oauth/authorize)
	if r.Method == http.MethodGet && (p == "/.well-known/oauth-protected-resource" || p == "/.well-known/oauth-protected-resource"+st.McpPath) {
		core.SendJSON(w, http.StatusOK, s.Auth.ProtectedResourceMetadata(r), core.CORSHeaders())
		return
	}
	if r.Method == http.MethodGet && (p == "/.well-known/oauth-authorization-server" || p == "/.well-known/openid-configuration") {
		core.SendJSON(w, http.StatusOK, s.Auth.OAuthMetadata(r), core.CORSHeaders())
		return
	}
	if r.Method == http.MethodPost && p == "/oauth/register" {
		s.Auth.HandleRegister(w, r)
		return
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodPost) && p == "/oauth/authorize" {
		s.Auth.HandleAuthorize(w, r)
		return
	}
	if r.Method == http.MethodPost && p == "/oauth/token" {
		s.Auth.HandleToken(w, r)
		return
	}

	// Streamable HTTP MCP endpoint (/mcp)
	if p == st.McpPath && (r.Method == http.MethodGet || r.Method == http.MethodPost || r.Method == http.MethodDelete) {
		s.handleMCP(w, r)
		return
	}

	if core.IsBrowserHTMLRequest(r) {
		lang := i18n.ResolveRequest(st.UILanguage, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(core.RenderNotFoundPage(st.ServerName, p, lang)))
		return
	}
	core.SendJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "Not Found"}, nil)
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	st := s.Config.State()
	authCtx := s.Auth.AuthenticateRequest(r)
	if authCtx.Kind == "anonymous" {
		extra := core.CORSHeaders()
		if st.ConnectionMode != "local" {
			extra["WWW-Authenticate"] = fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource%s%s"`, s.Auth.PublicOrigin(r), st.PublicBasePath(), st.McpPath)
		}
		core.SendJSON(w, http.StatusUnauthorized, map[string]any{"error": "Authorization required (valid secret-key or OAuth Bearer token)."}, extra)
		return
	}

	switch r.Method {
	case http.MethodPost:
		ct := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
		if ct != "application/json" {
			core.SendJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": "Expected application/json"}, core.CORSHeaders())
			return
		}
		core.HandleMCPRPC(w, r, s.Registry, s.Auth, authCtx)

	case http.MethodGet:
		sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
		accept := strings.ToLower(r.Header.Get("Accept"))
		if _, ok := s.Auth.LookupMCPSession(sid); ok && strings.Contains(accept, "text/event-stream") {
			flusher, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
				return
			}
			for k, v := range core.CORSHeaders() {
				w.Header().Set(k, v)
			}
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Connection", "keep-alive")
			w.Header().Set("Mcp-Session-Id", sid)
			_, _ = fmt.Fprint(w, ": connected\n\n")
			flusher.Flush()

			client := &sseClient{sessionID: sid, ch: make(chan string, 16)}
			s.sseMu.Lock()
			s.sseClients[client] = struct{}{}
			s.sseMu.Unlock()
			defer func() {
				s.sseMu.Lock()
				delete(s.sseClients, client)
				s.sseMu.Unlock()
			}()

			ticker := time.NewTicker(25 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-r.Context().Done():
					return
				case msg := <-client.ch:
					_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg)
					flusher.Flush()
				case <-ticker.C:
					_, _ = fmt.Fprint(w, ": ping\n\n")
					flusher.Flush()
				}
			}
		}
		extra := core.CORSHeaders()
		extra["Allow"] = "POST, DELETE, OPTIONS"
		core.SendJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"jsonrpc": "2.0",
			"error": map[string]any{
				"code":    -32000,
				"message": "Method Not Allowed: provide a valid Mcp-Session-Id with Accept: text/event-stream for SSE notifications, or use stateless POST.",
			},
			"id": nil,
		}, extra)

	case http.MethodDelete:
		sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
		if sid != "" {
			s.Auth.DeleteMCPSession(sid)
			s.sseMu.Lock()
			for c := range s.sseClients {
				if c.sessionID == sid {
					delete(s.sseClients, c)
				}
			}
			s.sseMu.Unlock()
		}
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true}, core.CORSHeaders())
	}
}

func (s *Server) handleLocalAdmin(w http.ResponseWriter, r *http.Request) {
	if !s.Auth.IsDirectLoopback(r) {
		core.SendJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "Not Found"}, nil)
		return
	}
	if !s.Auth.HasValidSecretKey(r) {
		s.Config.Reload(true)
	}
	if !s.Auth.HasValidSecretKey(r) {
		core.SendJSON(w, http.StatusUnauthorized, map[string]any{"error": "Local admin requires a valid secret key."}, nil)
		return
	}
	p := r.URL.Path
	st := s.Config.State()

	switch {
	case r.Method == http.MethodPost && p == "/__local_admin/reload":
		prevHash := s.Registry.ComputeToolsHash(core.AuthContext{Kind: "secret-key"})
		reloaded := s.Config.Reload(true)
		if s.Upstreams != nil {
			_ = s.Upstreams.ReloadFromDisk()
		}
		nextHash := s.Registry.ComputeToolsHash(core.AuthContext{Kind: "secret-key"})
		notified := 0
		if nextHash != prevHash || r.URL.Query().Get("notify") == "1" {
			notified = s.BroadcastToolsListChanged()
		}
		st = s.Config.State()
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":                   true,
			"reloaded":             reloaded,
			"notifiedToolsChanged": notified,
			"name":                 st.ServerName,
			"port":                 st.Port,
			"allowedRoots":         st.AllowedRoots,
			"publicMcpUrl":         st.PublicMcpURL,
			"quickTunnel":          st.QuickTunnel,
			"capabilities":         s.Config.Capabilities(),
		}, nil)

	case r.Method == http.MethodPost && p == "/__local_admin/notify-tools-changed":
		core.SendJSON(w, http.StatusOK, map[string]any{"ok": true, "notifiedToolsChanged": s.BroadcastToolsListChanged()}, nil)

	case r.Method == http.MethodGet && p == "/__local_admin/state":
		core.SendJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"pid":           os.Getpid(),
			"name":          st.ServerName,
			"deviceId":      st.DeviceID,
			"version":       st.Version,
			"port":          st.Port,
			"host":          st.Host,
			"mcpPath":       st.McpPath,
			"startedAt":     st.StartedAt.Format(time.RFC3339),
			"uptimeSeconds": int(time.Since(st.StartedAt).Seconds()),
			"allowedRoots":  st.AllowedRoots,
			"publicMcpUrl":  st.PublicMcpURL,
			"quickTunnel":   st.QuickTunnel,
			"capabilities":  s.Config.Capabilities(),
			"recentEvents":  s.Audit.Recent(100),
		}, nil)

	case r.Method == http.MethodGet && p == "/__local_admin/quota":
		ov := s.Hub.QuotaOverview()
		ov["ok"] = true
		core.SendJSON(w, http.StatusOK, ov, nil)

	case r.Method == http.MethodGet && p == "/__local_admin/events":
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		initMsg, _ := json.Marshal(map[string]any{"type": "connected", "time": time.Now().UTC().Format(time.RFC3339)})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", initMsg)
		flusher.Flush()
		ch := s.Audit.Subscribe()
		defer s.Audit.Unsubscribe(ch)
		for {
			select {
			case <-r.Context().Done():
				return
			case line := <-ch:
				_, _ = fmt.Fprintf(w, "data: %s\n\n", line)
				flusher.Flush()
			}
		}

	default:
		core.SendJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "Not Found"}, nil)
	}
}
