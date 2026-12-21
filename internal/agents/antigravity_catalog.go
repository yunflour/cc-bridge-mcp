package agents

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
)

const (
	agyCatalogCacheTTL     = 60 * time.Second
	agyCLIFailCooldown     = 30 * time.Second
	agyCLIColdStartTimeout = 12 * time.Second
)

var (
	agyCatalogMu         sync.Mutex
	agyCatalogCache      []ModelInfo
	agyCatalogCachedAt   time.Time
	agyCLIFailedAt       time.Time
)

// ParseAntigravityHubCatalogPayload parses a GetCascadeModelConfigData or
// GetUserStatus JSON response from the local Antigravity desktop Hub.
func ParseAntigravityHubCatalogPayload(raw []byte) []ModelInfo {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil
	}
	container := root
	if nested, ok := root["cascadeModelConfigData"].(map[string]any); ok {
		container = nested
	}
	rawConfigs, _ := container["clientModelConfigs"].([]any)
	if len(rawConfigs) == 0 {
		return nil
	}

	sortRank := map[string]int{}
	if sorts, ok := container["clientModelSorts"].([]any); ok {
		rank := 0
		for _, s := range sorts {
			sm, _ := s.(map[string]any)
			groups, _ := sm["groups"].([]any)
			for _, g := range groups {
				gm, _ := g.(map[string]any)
				labels, _ := gm["modelLabels"].([]any)
				for _, l := range labels {
					if ls, ok := l.(string); ok && strings.TrimSpace(ls) != "" {
						key := strings.ToLower(strings.TrimSpace(ls))
						if _, exists := sortRank[key]; !exists {
							sortRank[key] = rank
							rank++
						}
					}
				}
			}
		}
	}

	seen := map[string]bool{}
	type rankedModel struct {
		info ModelInfo
		rank int
		seq  int
	}
	var items []rankedModel
	for idx, entry := range rawConfigs {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if disabled, _ := m["disabled"].(bool); disabled {
			continue
		}
		label, _ := m["label"].(string)
		label = strings.TrimSpace(label)
		id := ""
		if v, _ := m["modelId"].(string); strings.TrimSpace(v) != "" {
			id = strings.TrimSpace(v)
		} else if moa, ok := m["modelOrAlias"].(map[string]any); ok {
			if v, _ := moa["model"].(string); strings.TrimSpace(v) != "" {
				id = strings.TrimSpace(v)
			} else if v, _ := moa["alias"].(string); strings.TrimSpace(v) != "" {
				id = strings.TrimSpace(v)
			}
		}
		if id == "" {
			continue
		}
		placeholderID := ""
		if strings.HasPrefix(id, "MODEL_PLACEHOLDER_") {
			placeholderID = id
		}
		if label == "" {
			label = inferAntigravityPlaceholderLabel(id)
		}
		tag, _ := m["tagTitle"].(string)
		tag = strings.TrimSpace(tag)
		desc, _ := m["description"].(string)
		desc = strings.TrimSpace(desc)
		key := strings.ToLower(id)
		if seen[key] {
			continue
		}
		seen[key] = true
		r := 100000 + idx
		if sr, ok := sortRank[strings.ToLower(label)]; ok {
			r = sr
		}
		items = append(items, rankedModel{
			info: ModelInfo{
				ID:            id,
				Label:         label,
				Tag:           tag,
				Description:   desc,
				PlaceholderID: placeholderID,
			},
			rank: r,
			seq:  idx,
		})
	}
	if len(items) == 0 {
		return nil
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].rank != items[j].rank {
			return items[i].rank < items[j].rank
		}
		return items[i].seq < items[j].seq
	})
	out := make([]ModelInfo, len(items))
	for i, it := range items {
		out[i] = it.info
	}
	out[0].Default = true
	return out
}

func inferAntigravityPlaceholderLabel(id string) string {
	switch id {
	case "MODEL_PLACEHOLDER_M556":
		return "Gemini Helium (Low)"
	case "MODEL_PLACEHOLDER_M557":
		return "Gemini Helium (Medium)"
	case "MODEL_PLACEHOLDER_M558":
		return "Gemini Helium (High)"
	case "MODEL_PLACEHOLDER_M559":
		return "Gemini Helium (Max)"
	default:
		return id
	}
}

func fetchAntigravityHubModels(ctx context.Context, homeDir string) []ModelInfo {
	daemonDir := filepath.Join(homeDir, ".gemini", "antigravity", "daemon")
	entries, err := os.ReadDir(daemonDir)
	if err != nil {
		return nil
	}
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // local loopback daemon self-signed cert
		},
	}
	defer client.CloseIdleConnections()

	methods := []string{
		"exa.language_server_pb.LanguageServerService/GetCascadeModelConfigData",
		"exa.language_server_pb.LanguageServerService/GetUserStatus",
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(daemonDir, e.Name()))
		if err != nil {
			continue
		}
		var meta struct {
			HTTPSPort int    `json:"httpsPort"`
			HTTPPort  int    `json:"httpPort"`
			Port      int    `json:"port"`
			CSRFToken string `json:"csrfToken"`
		}
		if json.Unmarshal(raw, &meta) != nil {
			continue
		}
		scheme, port := "https", meta.HTTPSPort
		if port <= 0 {
			scheme, port = "http", meta.HTTPPort
		}
		if port <= 0 {
			port = meta.Port
		}
		if port <= 0 {
			continue
		}
		for _, method := range methods {
			u := fmt.Sprintf("%s://127.0.0.1:%d/%s", scheme, port, method)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader([]byte(`{}`)))
			if err != nil {
				continue
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Connect-Protocol-Version", "1")
			if meta.CSRFToken != "" {
				req.Header.Set("X-Codeium-Csrf-Token", meta.CSRFToken)
			}
			resp, err := client.Do(req)
			if err != nil {
				continue
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				if models := ParseAntigravityHubCatalogPayload(body); len(models) > 0 {
					return models
				}
			}
		}
	}
	return nil
}

// DiscoverAntigravityModels fetches the Antigravity model catalog, preferring
// the local online Hub over the blocking `agy models` CLI, with a 30s cooldown
// on CLI failures.
func DiscoverAntigravityModels(ctx context.Context, homeDir string, force bool) []ModelInfo {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	agyCatalogMu.Lock()
	if !force && len(agyCatalogCache) > 0 && time.Since(agyCatalogCachedAt) < agyCatalogCacheTTL {
		out := make([]ModelInfo, len(agyCatalogCache))
		copy(out, agyCatalogCache)
		agyCatalogMu.Unlock()
		return out
	}
	cliInCooldown := !force && !agyCLIFailedAt.IsZero() && time.Since(agyCLIFailedAt) < agyCLIFailCooldown
	agyCatalogMu.Unlock()

	// 1. Prefer online desktop Hub (fast, non-blocking)
	if models := fetchAntigravityHubModels(ctx, homeDir); len(models) > 0 {
		agyCatalogMu.Lock()
		agyCatalogCache = models
		agyCatalogCachedAt = time.Now()
		agyCatalogMu.Unlock()
		return models
	}

	// 2. Fallback to `agy models` CLI only when not in failure cooldown
	if cliInCooldown {
		return nil
	}
	bin := lookBinary("agy")
	if bin == "" {
		agyCatalogMu.Lock()
		agyCLIFailedAt = time.Now()
		agyCatalogMu.Unlock()
		return nil
	}
	cliCtx, cancel := context.WithTimeout(ctx, agyCLIColdStartTimeout)
	defer cancel()
	cmd := core.HideWindow(exec.CommandContext(cliCtx, bin, "models", "--json"))
	cmd.Env = core.BuildSilentCLIEnv(nil)
	out, err := cmd.Output()
	if err != nil {
		agyCatalogMu.Lock()
		agyCLIFailedAt = time.Now()
		agyCatalogMu.Unlock()
		return nil
	}
	var parsed []ModelInfo
	if json.Unmarshal(out, &parsed) == nil && len(parsed) > 0 {
		parsed[0].Default = true
		agyCatalogMu.Lock()
		agyCatalogCache = parsed
		agyCatalogCachedAt = time.Now()
		agyCatalogMu.Unlock()
		return parsed
	}
	agyCatalogMu.Lock()
	agyCLIFailedAt = time.Now()
	agyCatalogMu.Unlock()
	return nil
}
