package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"io"
	"mcp-gateway/internal/catalog"
	"mcp-gateway/internal/config"
	"mcp-gateway/internal/store"

	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type initializeHook struct{ fn func() }
type connectorFixture struct {
	initializeHook atomic.Pointer[initializeHook]
	db             store.Store
	cache          *catalog.Provider
	upstream       *mcp.Server
	g              *Gateway
	session        *mcp.ClientSession
	calls          atomic.Int64
	url            string
}

func newConnectorFixture(t *testing.T, kind, location string) *connectorFixture {
	t.Helper()
	ctx := context.Background()
	t.Setenv("CONNECTOR_CLIENT", "synthetic-connector-client-token")
	if e := store.Migrate(ctx, kind, location); e != nil {
		t.Fatal(e)
	}
	db, e := store.Open(kind, location, bytes.Repeat([]byte{13}, 32))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	cfg := &config.Config{RegistryVersion: 2,
		Servers: map[string]config.Server{}, Principals: map[string]config.Principal{"client": {ToolAllowlist: map[string][]string{}, AccessPolicy: "legacy_shared",
			TokenEnv: "CONNECTOR_CLIENT", Grants: map[string]map[string]config.Grant{}}}}
	if _, e = db.CompareAndSwap(ctx, 0, cfg, nil); e != nil {
		t.Fatal("requires empty test DB", e)
	}
	f := &connectorFixture{db: db, cache: catalog.New(), upstream: mcp.NewServer(&mcp.Implementation{Name: "synthetic-upstream", Version: "1"}, nil)}
	t.Cleanup(f.cache.Close)
	add := func(tool *mcp.Tool) {
		f.upstream.AddTool(tool, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			f.calls.Add(1)
			time.Sleep(10 * time.Millisecond)
			return result(map[string]any{"synthetic": true}), nil
		})
	}
	add(&mcp.Tool{Name: "llm__GetDateTime", Description: "Synthetic clock read", InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}})
	baseHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return f.upstream }, nil)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			var v struct{ Method string }
			json.Unmarshal(body, &v)
			if v.Method == "initialize" {
				if hook := f.initializeHook.Swap(nil); hook != nil {
					hook.fn()
				}
			}
		}
		baseHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(web.Close)
	f.url = web.URL
	f.g = &Gateway{Store: db, Catalog: f.cache, ReadBatch: NewReadBatchExecutor(), Timeout: time.Second}
	h, e := f.g.Handler()
	if e != nil {
		t.Fatal(e)
	}
	gw := httptest.NewServer(h)
	t.Cleanup(gw.Close)
	client := clientHeaderHTTPClient("synthetic-connector-client-token", "X-API-Key")
	t.Cleanup(client.CloseIdleConnections)
	f.session, e = mcp.NewClient(&mcp.Implementation{Name: "same-session-test", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: gw.URL + "/mcp", HTTPClient: client, MaxRetries: -1, DisableStandaloneSSE: true}, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { f.session.Close() })
	return f
}
func (f *connectorFixture) change(t *testing.T, fn func(*config.Config)) {
	t.Helper()
	s, e := f.db.ReadSnapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	fn(s.Config)
	if _, e = f.db.CompareAndSwap(context.Background(), s.Revision, s.Config, nil); e != nil {
		t.Fatal(e)
	}
}
func (f *connectorFixture) publish(t *testing.T) {
	t.Helper()
	s, _ := f.db.ReadSnapshot(context.Background())
	c, e := catalog.FromSnapshot(s, "ha")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.cache.Get(context.Background(), c, true); e != nil {
		t.Fatal(e)
	}
}
func (f *connectorFixture) call(t *testing.T, name string, args any) *mcp.CallToolResult {
	t.Helper()
	r, e := f.session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func (f *connectorFixture) batch(t *testing.T, name string, n int) bool {
	t.Helper()
	ops := []map[string]any{}
	for i := 0; i < n; i++ {
		ops = append(ops, map[string]any{"id": fmt.Sprint(i), "server_id": "ha", "tool_name": name, "arguments": map[string]any{}})
	}
	r := f.call(t, "invoke_read_batch", map[string]any{"operations": ops})
	b, _ := json.Marshal(r.StructuredContent)
	var v struct {
		Complete bool
		Results  []struct {
			Status     string
			Dispatched bool
		}
	}
	json.Unmarshal(b, &v)
	if v.Complete {
		if len(v.Results) != n {
			t.Fatal("missing items")
		}
		for _, x := range v.Results {
			if x.Status != "ok" || !x.Dispatched {
				t.Fatal("bad item")
			}
		}
	}
	return !r.IsError && v.Complete
}
func (f *connectorFixture) enable(t *testing.T) {
	f.change(t, func(c *config.Config) {
		c.Servers["ha"] = config.Server{Enabled: true, URL: f.url, Tools: map[string]config.Tool{"llm__GetDateTime": {Enabled: true, AccessMode: "shared"}}}
	})
}

// addRead registers a synthetic upstream read-only tool.
func (f *connectorFixture) addRead(name, description string, readOnly bool) *mcp.Tool {
	tool := &mcp.Tool{Name: name, Description: description, InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly}}
	f.upstream.AddTool(tool, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		f.calls.Add(1)
		return result(map[string]any{"synthetic": true}), nil
	})
	return tool
}

func TestClassifiedFixtureSameSDKSession(t *testing.T) {
	run := func(t *testing.T, kind, location string) {
		f := newConnectorFixture(t, kind, location)
		r := f.call(t, "discover_server", map[string]any{})
		b, _ := json.Marshal(r.StructuredContent)
		if string(b) != "{\"servers\":[]}" {
			t.Fatal(string(b))
		}
		f.enable(t)
		f.publish(t)
		if !f.batch(t, "llm__GetDateTime", 1) {
			t.Fatal("new connector not admitted")
		}
		if e := f.db.Close(); e != nil {
			t.Fatal(e)
		}
		reopened, e := store.Open(kind, location, bytes.Repeat([]byte{13}, 32))
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { reopened.Close() })
		f.db = reopened
		f.g.Store = reopened
		persisted, e := reopened.ReadSnapshot(context.Background())
		if e != nil || !persisted.Config.Servers["ha"].Tools["llm__GetDateTime"].Enabled {
			t.Fatal("tool settings not persistent", e)
		}
		if !f.batch(t, "llm__GetDateTime", 1) {
			t.Fatal("existing MCP session after store reopen")
		}

		// Upstream adds both an annotated read and an unannotated (unknown) tool.
		read := f.addRead("get_current", "annotated read", true)
		unknown := f.addRead("get_mutate", "unknown", false)
		f.change(t, func(c *config.Config) {
			s := c.Servers["ha"]
			for _, tool := range []*mcp.Tool{read, unknown} {
				s.Tools[tool.Name] = config.Tool{Enabled: true, AccessMode: "shared"}
			}
			c.Servers["ha"] = s
		})
		f.publish(t)
		if !f.batch(t, read.Name, 3) {
			t.Fatal("new annotated read not admitted")
		}
		before := f.calls.Load()
		if f.batch(t, unknown.Name, 1) || f.calls.Load() != before {
			t.Fatal("unknown dispatched")
		}
		// Upstream withdraws the read-only annotation: the refreshed catalog revokes batch.
		f.addRead(read.Name, "annotation removed", false)
		f.publish(t)
		if f.batch(t, read.Name, 1) || f.calls.Load() != before {
			t.Fatal("changed annotation dispatched")
		}
		f.change(t, func(c *config.Config) {
			s := c.Servers["ha"]
			x := s.Tools["llm__GetDateTime"]
			x.Enabled = false
			s.Tools["llm__GetDateTime"] = x
			c.Servers["ha"] = s
		})
		if f.batch(t, "llm__GetDateTime", 1) || f.calls.Load() != before {
			t.Fatal("disabled tool dispatched")
		}
	}
	t.Run("sqlite", func(t *testing.T) { run(t, "sqlite", filepath.Join(t.TempDir(), "registry.db")) })
	if dsn := os.Getenv("TEST_CONNECTOR_POSTGRES_DSN"); dsn != "" {
		t.Run("postgres", func(t *testing.T) { run(t, "postgres", dsn) })
	}
}

func TestClassifiedFixtureTTLExistingSession(t *testing.T) {
	if testing.Short() {
		t.Skip("real 60-second TTL acceptance")
	}
	f := newConnectorFixture(t, "sqlite", filepath.Join(t.TempDir(), "registry.db"))
	f.enable(t)
	f.publish(t)
	// Keep an existing tool present so absence-triggered refresh cannot mask TTL. The
	// upstream update both changes its description and withdraws the read-only annotation.
	changed := f.addRead("llm__GetDateTime", "upstream update", false)
	r := f.call(t, "search_tools", map[string]any{"server_id": "ha", "query": "llm__GetDateTime"})
	b, _ := json.Marshal(r.StructuredContent)
	if bytes.Contains(b, []byte("upstream update")) {
		t.Fatal("fixture was not warm")
	}
	newRead := f.addRead("get_new_read", "new read", true)
	f.change(t, func(c *config.Config) {
		s := c.Servers["ha"]
		s.Tools[newRead.Name] = config.Tool{Enabled: true, AccessMode: "shared"}
		c.Servers["ha"] = s
	})
	unseen := f.call(t, "search_tools", map[string]any{"server_id": "ha", "query": newRead.Name})
	unseenJSON, _ := json.Marshal(unseen.StructuredContent)
	if bytes.Contains(unseenJSON, []byte(newRead.Name)) {
		t.Fatal("new tool was visible before TTL")
	}
	time.Sleep(61 * time.Second)
	r = f.call(t, "search_tools", map[string]any{"server_id": "ha", "query": "llm__GetDateTime"})
	b, _ = json.Marshal(r.StructuredContent)
	if !bytes.Contains(b, []byte("upstream update")) || !bytes.Contains(b, []byte(`"batch_read_allowed":false`)) {
		t.Fatalf("TTL did not refresh/revoke %s", b)
	}
	if f.batch(t, changed.Name, 1) || f.calls.Load() != 0 {
		t.Fatal("stale metadata allowed dispatch")
	}
	found := f.call(t, "search_tools", map[string]any{"server_id": "ha", "query": newRead.Name})
	foundJSON, _ := json.Marshal(found.StructuredContent)
	if !bytes.Contains(foundJSON, []byte(newRead.Name)) || !bytes.Contains(foundJSON, []byte(`"batch_read_allowed":true`)) {
		t.Fatalf("TTL did not discover eligible new read: %s", foundJSON)
	}
	if !f.batch(t, newRead.Name, 1) || f.calls.Load() != 1 {
		t.Fatal("new read not callable after TTL in existing session")
	}
}

func TestClassifiedFixtureFreshRegistryDenials(t *testing.T) {
	for _, name := range []string{"server_disabled", "tool_disabled", "type_changed", "client_revoked"} {
		t.Run(name, func(t *testing.T) {
			f := newConnectorFixture(t, "sqlite", filepath.Join(t.TempDir(), "registry.db"))
			f.enable(t)
			f.publish(t)
			if !f.batch(t, "llm__GetDateTime", 1) {
				t.Fatal("initial read failed")
			}
			before := f.calls.Load()
			t.Setenv("CONNECTOR_OTHER", "synthetic-replacement-client-token")
			f.change(t, func(c *config.Config) {
				s := c.Servers["ha"]
				switch name {
				case "server_disabled":
					s.Enabled = false
				case "tool_disabled":
					x := s.Tools["llm__GetDateTime"]
					x.Enabled = false
					s.Tools["llm__GetDateTime"] = x
				case "type_changed":
					x := s.Tools["llm__GetDateTime"]
					x.OperationKind = "write"
					s.Tools["llm__GetDateTime"] = x
				case "client_revoked":
					p := c.Principals["client"]
					p.TokenEnv = "CONNECTOR_OTHER"
					c.Principals["client"] = p
				}
				c.Servers["ha"] = s
			})
			if name == "client_revoked" {
				_, err := f.session.CallTool(context.Background(), &mcp.CallToolParams{Name: "invoke_read_batch", Arguments: map[string]any{"operations": []map[string]any{{"id": "x", "server_id": "ha", "tool_name": "llm__GetDateTime", "arguments": map[string]any{}}}}})
				if err == nil || !strings.Contains(err.Error(), "Unauthorized") || f.calls.Load() != before {
					t.Fatal("revoked client passed HTTP admission", err)
				}
			} else if f.batch(t, "llm__GetDateTime", 1) || f.calls.Load() != before {
				t.Fatal("fresh admission failed")
			}
		})
	}
}

func TestClassifiedFixtureRestrictedACLRevocationAfterInitialize(t *testing.T) {
	f := newConnectorFixture(t, "sqlite", filepath.Join(t.TempDir(), "registry.db"))
	f.enable(t)
	f.publish(t)
	f.change(t, func(c *config.Config) {
		p := c.Principals["client"]
		p.AccessPolicy = config.Restricted
		p.ToolAllowlist = map[string][]string{"ha": {"llm__GetDateTime"}}
		c.Principals["client"] = p
	})
	if !f.batch(t, "llm__GetDateTime", 1) {
		t.Fatal("restricted positive control")
	}
	before := f.calls.Load()
	arrived, release := make(chan struct{}), make(chan struct{})
	f.initializeHook.Store(&initializeHook{fn: func() { close(arrived); <-release }})
	done := make(chan bool)
	go func() { done <- f.batch(t, "llm__GetDateTime", 1) }()
	<-arrived
	f.change(t, func(c *config.Config) {
		p := c.Principals["client"]
		p.ToolAllowlist = map[string][]string{}
		c.Principals["client"] = p
	})
	close(release)
	if <-done || f.calls.Load() != before {
		t.Fatal("revoked ACL dispatched batch")
	}
}
