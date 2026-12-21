package core

import (
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"
)

// PortExposure describes an active local port or reverse relay exposure.
type PortExposure struct {
	Token      string    `json:"token"`
	Mode       string    `json:"mode"` // "local" or "reverse"
	Port       int       `json:"port,omitempty"`
	Label      string    `json:"label,omitempty"`
	PathPrefix string    `json:"pathPrefix"`
	URL        string    `json:"url"`
	CreatedAt  time.Time `json:"createdAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

// PortProxy exposes localhost HTTP/WS services over /p/<token>/ and /r/<token>/.
type PortProxy struct {
	config *RuntimeConfig

	mu        sync.RWMutex
	exposures map[string]*PortExposure
}

// NewPortProxy initializes a PortProxy.
func NewPortProxy(config *RuntimeConfig) *PortProxy {
	return &PortProxy{
		config:    config,
		exposures: make(map[string]*PortExposure),
	}
}

func (p *PortProxy) pruneLocked() {
	now := time.Now()
	for k, v := range p.exposures {
		if now.After(v.ExpiresAt) {
			delete(p.exposures, k)
		}
	}
}

func (p *PortProxy) baseURL() string {
	s := p.config.State()
	if s.PublicMcpURL != "" {
		if u, err := url.Parse(s.PublicMcpURL); err == nil && u.Scheme != "" && u.Host != "" {
			return u.Scheme + "://" + u.Host + s.PublicBasePath()
		}
	}
	return fmt.Sprintf("http://127.0.0.1:%d", s.Port)
}

// Open creates a new local or reverse port exposure.
func (p *PortProxy) Open(mode string, port int, label string, ttlMinutes int) (*PortExposure, error) {
	if mode == "" {
		mode = "local"
	}
	if mode != "local" && mode != "reverse" {
		return nil, fmt.Errorf("unsupported expose_port mode %q (must be 'local' or 'reverse')", mode)
	}
	if mode == "local" {
		if port < 1 || port > 65535 {
			return nil, fmt.Errorf("valid port (1-65535) is required for mode=local")
		}
		if port == p.config.State().Port {
			return nil, fmt.Errorf("cannot expose LocalMCP's own server port (%d)", port)
		}
	}
	if ttlMinutes <= 0 {
		ttlMinutes = 30
	}
	if ttlMinutes > 120 {
		ttlMinutes = 120
	}
	tok := randomHex(16)
	prefix := "/p/" + tok
	if mode == "reverse" {
		prefix = "/r/" + tok
	}
	now := time.Now().UTC()
	exp := &PortExposure{
		Token:      tok,
		Mode:       mode,
		Port:       port,
		Label:      label,
		PathPrefix: prefix,
		URL:        p.baseURL() + prefix + "/",
		CreatedAt:  now,
		ExpiresAt:  now.Add(time.Duration(ttlMinutes) * time.Minute),
	}
	p.mu.Lock()
	p.pruneLocked()
	p.exposures[tok] = exp
	p.mu.Unlock()
	return exp, nil
}

// List returns all active non-expired exposures.
func (p *PortProxy) List() []*PortExposure {
	p.mu.Lock()
	p.pruneLocked()
	out := make([]*PortExposure, 0, len(p.exposures))
	for _, v := range p.exposures {
		cp := *v
		out = append(out, &cp)
	}
	p.mu.Unlock()
	return out
}

// Close removes an exposure by token.
func (p *PortProxy) Close(token string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.exposures[token]
	delete(p.exposures, token)
	return ok
}

// HandleHTTP handles /p/<token>/... and /r/<token>/... proxy traffic.
func (p *PortProxy) HandleHTTP(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if !strings.HasPrefix(path, "/p/") && !strings.HasPrefix(path, "/r/") {
		return false
	}
	trimmed := path[3:]
	tok := trimmed
	rest := "/"
	if idx := strings.IndexByte(trimmed, '/'); idx >= 0 {
		tok = trimmed[:idx]
		rest = trimmed[idx:]
	}
	rawRest := ""
	if r.URL.RawPath != "" {
		escTrimmed := strings.TrimPrefix(strings.TrimPrefix(r.URL.EscapedPath(), "/p/"), "/r/")
		if idx := strings.IndexByte(escTrimmed, '/'); idx >= 0 {
			rawRest = escTrimmed[idx:]
		} else {
			rawRest = "/"
		}
	}

	p.mu.RLock()
	exp, ok := p.exposures[tok]
	p.mu.RUnlock()
	if !ok || time.Now().After(exp.ExpiresAt) {
		SendJSON(w, http.StatusNotFound, map[string]any{"error": "Exposed port not found or expired"}, nil)
		return true
	}
	if exp.Mode != "local" || exp.Port <= 0 {
		SendJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "Reverse relay target not connected"}, nil)
		return true
	}

	target, err := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", exp.Port))
	if err != nil {
		SendJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()}, nil)
		return true
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	origDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		origDirector(req)
		req.URL.Path = rest
		req.URL.RawPath = rawRest
		req.Host = target.Host
	}
	proxy.ErrorHandler = func(rw http.ResponseWriter, _ *http.Request, err error) {
		SendJSON(rw, http.StatusBadGateway, map[string]any{"error": fmt.Sprintf("Upstream port %d unreachable: %v", exp.Port, err)}, nil)
	}
	proxy.ServeHTTP(w, r)
	return true
}
