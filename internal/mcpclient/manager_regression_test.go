package mcpclient_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/x500x/local-mcp-go/internal/core"
	"github.com/x500x/local-mcp-go/internal/mcpclient"
)

func isolatedConfig(t *testing.T) (*core.RuntimeConfig, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, ".claude"))
	t.Setenv("USERPROFILE", root)
	t.Setenv("HOME", root)
	t.Setenv("DOTENV_CONFIG_PATH", "")
	return core.NewRuntimeConfigWithOverrides(root, map[string]string{
		"LOCALMCP_RUNTIME_DIR": root, "LOCAL_CONTROL_ROOTS": root, "AUTO_SYNC_CLAUDE_MCP": "1",
	}), filepath.Join(root, ".mcp.json")
}

type mockUpstream struct {
	url string
	started chan struct{}
	release func()
	inits atomic.Int32
}

func newUpstream(t *testing.T, tag string, slow bool, names ...string) *mockUpstream {
	t.Helper()
	gate := make(chan struct{})
	u := &mockUpstream{started: make(chan struct{}), release: sync.OnceFunc(func() { close(gate) })}
	if !slow {
		u.release()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID json.RawMessage
			Method string
			Params struct{ Name string }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad JSON", 400)
			return
		}
		var result any
		switch req.Method {
		case "initialize":
			if u.inits.Add(1) == 1 {
				close(u.started)
			}
			<-gate
			result = map[string]string{"instructions": tag}
		case "tools/list":
			var tools []map[string]string
			for _, name := range names {
				tools = append(tools, map[string]string{"name": name, "description": tag})
			}
			result = map[string]any{"tools": tools}
		case "tools/call":
			result = core.TextResult(tag + ":" + req.Params.Name + ":" + r.Header.Get("X-Test"))
		default:
			w.WriteHeader(http.StatusAccepted)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	u.url = srv.URL
	t.Cleanup(srv.Close)
	t.Cleanup(u.release)
	return u
}

func waitSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for connection")
	}
}

func assertCall(t *testing.T, mgr *mcpclient.Manager, name, want string) {
	t.Helper()
	res, ok := mgr.CallTool(name, nil)
	if !ok || res.IsError || len(res.Content) != 1 || res.Content[0].Text != want {
		t.Fatalf("call %q: handled=%v, result=%+v, want %q", name, ok, res, want)
	}
}

func TestSyncReplacesConnection(t *testing.T) {
	cfg, path := isolatedConfig(t)
	a := newUpstream(t, "A", false, "ping", "hidden")
	b := newUpstream(t, "B", false, "ping", "hidden")
	mgr := mcpclient.NewManager(cfg, nil)
	defer mgr.Close()
	syncConfig := func(url, header string) {
		t.Helper()
		data := fmt.Sprintf(`{"mcpServers":{"srv":{"url":%q,"headers":{"X-Test":%q}}}}`, url, header)
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		mgr.SyncClaudeCodeServers()
	}
	syncConfig(a.url, "one")
	assertCall(t, mgr, "srv__ping", "A:ping:one")
	hidden := []string{"hidden"}
	if _, err := mgr.SetServerEnabled("srv", nil, &hidden); err != nil {
		t.Fatal(err)
	}
	syncConfig(b.url, "two")
	assertCall(t, mgr, "srv__ping", "B:ping:two")
	syncConfig(b.url, "three")
	syncConfig(b.url, "three")
	assertCall(t, mgr, "srv__ping", "B:ping:three")
	if b.inits.Load() != 2 || len(mgr.Descriptors()) != 1 {
		t.Fatalf("unexpected reconnect or lost tool disable: inits=%d tools=%v", b.inits.Load(), mgr.Descriptors())
	}
	if _, err := mgr.BatchSetEnabled([]string{"srv"}, false); err != nil {
		t.Fatal(err)
	}
	syncConfig(a.url, "changed")
	if s := mgr.SnapshotOne("srv"); s.Status != "disabled" || s.Config.URL != b.url {
		t.Fatalf("manual disable overwritten: %+v", s)
	}
	if _, err := mgr.UpsertServer(mcpclient.ServerConfig{Name:"srv", URL:b.url, Enabled:true}, ""); err != nil {
		t.Fatal(err)
	}
	syncConfig(a.url, "again")
	assertCall(t, mgr, "srv__ping", "B:ping:")
}

func TestLateConnectionCannotPublish(t *testing.T) {
	for _, action := range []string{"replace", "delete", "disable", "close"} {
		t.Run(action, func(t *testing.T) {
			cfg, _ := isolatedConfig(t)
			a := newUpstream(t, "A", true, "ping")
			mgr := mcpclient.NewManager(cfg, nil)
			defer mgr.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = mgr.UpsertServer(mcpclient.ServerConfig{Name:"srv", URL:a.url, Enabled:true}, "")
			}()
			waitSignal(t, a.started)
			if len(mgr.Catalog()) != 0 || len(mgr.CatalogMode("summary")) != 0 {
				t.Fatal("pending server was published")
			}
			var err error
			switch action {
			case "replace":
				b := newUpstream(t, "B", false, "ping")
				_, err = mgr.UpsertServer(mcpclient.ServerConfig{Name:"srv", URL:b.url, Enabled:true}, "")
			case "delete":
				err = mgr.DeleteServer("srv")
			case "disable":
				off := false
				_, err = mgr.SetServerEnabled("srv", &off, nil)
			case "close":
				mgr.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			a.release()
			waitSignal(t, done)
			if action == "replace" {
				assertCall(t, mgr, "srv__ping", "B:ping:")
			} else if len(mgr.Catalog()) != 0 || len(mgr.Descriptors()) != 0 {
				t.Fatal("stale connection was published")
			}
		})
	}
}

func TestConcurrentFirstCalls(t *testing.T) {
	cfg, _ := isolatedConfig(t)
	u := newUpstream(t, "A", true, "ping")
	if err := mcpclient.SaveConfigFile(filepath.Join(cfg.State().ArtifactDir, mcpclient.ConfigFileName), []mcpclient.ServerConfig{
		{Name:"srv", URL:u.url, Enabled:true, Source:"manual"},
	}); err != nil {
		t.Fatal(err)
	}
	mgr := mcpclient.NewManager(cfg, nil)
	defer mgr.Close()
	const callers = 16
	results := make(chan core.ToolResult, callers)
	for range callers {
		go func() {
			res, _ := mgr.CallDirectTool("srv", "ping", nil)
			results <- res
		}()
	}
	waitSignal(t, u.started)
	mgr.StartAll()
	u.release()
	for range callers {
		select {
		case res := <-results:
			if res.IsError || len(res.Content) == 0 || res.Content[0].Text != "A:ping:" {
				t.Fatalf("first call failed: %+v", res)
			}
		case <-time.After(5*time.Second):
			t.Fatal("first call hung")
		}
	}
	if n := u.inits.Load(); n != 1 {
		t.Fatalf("initialize count = %d, want 1", n)
	}
}

func TestPublishedNameResolution(t *testing.T) {
	cfg, _ := isolatedConfig(t)
	mgr := mcpclient.NewManager(cfg, nil)
	defer mgr.Close()
	for _, sc := range []mcpclient.ServerConfig{
		{Name:"short", Prefix:"a", URL:newUpstream(t, "short", false, "a__b__ping").url, Enabled:true},
		{Name:"long", Prefix:"a__b", URL:newUpstream(t, "long", false, "ping").url, Enabled:true},
	} {
		if _, err := mgr.UpsertServer(sc, ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range mgr.Catalog() {
		for _, full := range entry.DeferredTools {
			for range 32 {
				desc, ok := mgr.DescribeTool(full)
				if !ok || desc["server"] != entry.Name {
					t.Fatalf("description for %q: %v", full, desc)
				}
			}
		}
	}
	assertCall(t, mgr, "a__b__ping", "long:ping:")
	assertCall(t, mgr, "a__a__b__ping", "short:a__b__ping:")
	if got, err := mgr.CallDirectTool("long", "ping", nil); err != nil || got.IsError || len(got.Content) == 0 || got.Content[0].Text != "long:ping:" {
		t.Fatalf("direct call: %+v %v", got, err)
	}
}

func TestSSEHeaderTimeout(t *testing.T) {
	isolatedConfig(t)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	done := make(chan mcpclient.TestResult, 1)
	go func() {
		done <- mcpclient.TestConnection(context.Background(), mcpclient.ServerConfig{Name:"sse", Transport:"sse", URL:srv.URL, TimeoutMs:100})
	}()
	select {
	case result := <-done:
		if result.OK || result.Error == "" {
			t.Fatalf("expected SSE timeout, got %+v", result)
		}
	case <-time.After(2*time.Second):
		t.Fatal("SSE response headers were not bounded by TimeoutMs")
	}
}
