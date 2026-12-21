package core

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// FileShare represents a time-limited token link for downloading a local file.
type FileShare struct {
	Token        string    `json:"token"`
	Path         string    `json:"path"`
	FileName     string    `json:"fileName"`
	Size         int64     `json:"size"`
	Downloads    int       `json:"downloads"`
	MaxDownloads int       `json:"maxDownloads"`
	CreatedAt    time.Time `json:"createdAt"`
	ExpiresAt    time.Time `json:"expiresAt"`
	URL          string    `json:"url"`
	LocalURL     string    `json:"localUrl"`
}

// FileShareManager manages temporary /f/<token>/<filename> download links.
type FileShareManager struct {
	cfg    *RuntimeConfig
	mu     sync.Mutex
	shares map[string]*FileShare
}

// NewFileShareManager constructs a FileShareManager.
func NewFileShareManager(cfg *RuntimeConfig) *FileShareManager {
	return &FileShareManager{
		cfg:    cfg,
		shares: make(map[string]*FileShare),
	}
}

// CreateDownloadLink creates a temporary token download link for an authorized local file.
func (m *FileShareManager) CreateDownloadLink(rawPath string, ttlMinutes, maxDownloads int) (FileShare, error) {
	resolved, err := m.cfg.ResolveAllowedPath(rawPath, false, "read")
	if err != nil {
		return FileShare{}, err
	}
	st, err := os.Stat(resolved)
	if err != nil {
		return FileShare{}, err
	}
	if st.IsDir() {
		return FileShare{}, fmt.Errorf("cannot share a directory directly: %s", resolved)
	}
	if ttlMinutes <= 0 {
		ttlMinutes = 30
	}
	if ttlMinutes > 24*60 {
		ttlMinutes = 24 * 60
	}
	if maxDownloads < 0 {
		maxDownloads = 0
	}

	b := make([]byte, 16)
	_, _ = rand.Read(b)
	token := hex.EncodeToString(b)
	fileName := filepath.Base(resolved)
	now := time.Now().UTC()

	share := &FileShare{
		Token:        token,
		Path:         resolved,
		FileName:     fileName,
		Size:         st.Size(),
		MaxDownloads: maxDownloads,
		CreatedAt:    now,
		ExpiresAt:    now.Add(time.Duration(ttlMinutes) * time.Minute),
	}
	m.attachURLs(share)

	m.mu.Lock()
	m.pruneLocked(now)
	m.shares[token] = share
	out := *share
	m.mu.Unlock()
	return out, nil
}

// List returns all active, non-expired file shares.
func (m *FileShareManager) List() []FileShare {
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(now)
	out := make([]FileShare, 0, len(m.shares))
	for _, s := range m.shares {
		cp := *s
		m.attachURLs(&cp)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

// Revoke removes a share link immediately.
func (m *FileShareManager) Revoke(token string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.shares[token]; !ok {
		return false
	}
	delete(m.shares, token)
	return true
}

// HandleHTTP serves GET /f/<token>[/<filename>] with Range/resume support.
func (m *FileShareManager) HandleHTTP(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/f/") {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return true
	}
	rest := strings.TrimPrefix(r.URL.Path, "/f/")
	parts := strings.SplitN(rest, "/", 2)
	token := strings.TrimSpace(parts[0])
	if token == "" {
		http.NotFound(w, r)
		return true
	}

	now := time.Now().UTC()
	m.mu.Lock()
	m.pruneLocked(now)
	s, ok := m.shares[token]
	if !ok {
		m.mu.Unlock()
		http.NotFound(w, r)
		return true
	}
	if s.MaxDownloads > 0 && s.Downloads >= s.MaxDownloads {
		delete(m.shares, token)
		m.mu.Unlock()
		http.NotFound(w, r)
		return true
	}
	filePath := s.Path
	fileName := s.FileName
	if r.Method == http.MethodGet && r.Header.Get("Range") == "" {
		s.Downloads++
	}
	m.mu.Unlock()

	f, err := os.Open(filePath)
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return true
	}

	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`,
		strings.ReplaceAll(fileName, `"`, `_`), url.PathEscape(fileName)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, fileName, info.ModTime(), f)
	return true
}

func (m *FileShareManager) pruneLocked(now time.Time) {
	for tok, s := range m.shares {
		if now.After(s.ExpiresAt) || (s.MaxDownloads > 0 && s.Downloads >= s.MaxDownloads) {
			delete(m.shares, tok)
		}
	}
}

func (m *FileShareManager) attachURLs(s *FileShare) {
	st := m.cfg.State()
	suffix := "/f/" + s.Token + "/" + url.PathEscape(s.FileName)
	localBase := fmt.Sprintf("http://127.0.0.1:%d", st.Port)
	s.LocalURL = localBase + suffix
	s.URL = s.LocalURL
	if st.PublicMcpURL != "" {
		if u, err := url.Parse(st.PublicMcpURL); err == nil && u.Scheme != "" && u.Host != "" {
			s.URL = u.Scheme + "://" + u.Host + st.PublicBasePath() + suffix
		}
	}
}
