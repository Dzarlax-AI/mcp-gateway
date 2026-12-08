package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp-gateway/internal/catalog"
	"mcp-gateway/internal/readpolicy"
	"mcp-gateway/internal/store"
)

// classificationUpstream serves the management fixture's tools from a stateful
// synthetic MCP server and counts opened sessions (initialize requests), which
// background session closes cannot affect; DELETE (session close) is delayed.
func classificationUpstream(t *testing.T, defs []*mcp.Tool, delayDelete time.Duration) (string, *atomic.Int32, <-chan struct{}) {
	t.Helper()
	up := mcp.NewServer(&mcp.Implementation{Name: "classification", Version: "1"}, nil)
	for _, d := range defs {
		up.AddTool(d, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			t.Error("classification invoked a tool")
			return &mcp.CallToolResult{}, nil
		})
	}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return up }, nil)
	var requests atomic.Int32
	deleted := make(chan struct{}, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(b))
			var msg struct{ Method string }
			if json.Unmarshal(b, &msg) == nil && msg.Method == "initialize" {
				requests.Add(1)
			}
		}
		if r.Method == http.MethodDelete {
			time.Sleep(delayDelete)
			deleted <- struct{}{}
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/mcp", &requests, deleted
}

func pointFixtureAt(t *testing.T, s store.Store, endpoint string) store.Snapshot {
	t.Helper()
	snap, _ := s.ReadSnapshot(context.Background())
	c := snap.Config
	server := c.Servers["test"]
	server.URL = endpoint
	c.Servers["test"] = server
	snap, err := s.CompareAndSwap(context.Background(), snap.Revision, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestCheckDoesNotWaitForSessionClose(t *testing.T) {
	h, s, defs := managementFixture(t)
	endpoint, _, deleted := classificationUpstream(t, defs, 2*time.Second)
	snap := pointFixtureAt(t, s, endpoint)
	start := time.Now()
	p, err := h.check(context.Background(), snap, "test", snap.Config.Servers["test"])
	if err != nil || len(p.tools) != len(defs) {
		t.Fatalf("check: %v %d", err, len(p.tools))
	}
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("check waited for session close: %v", elapsed)
	}
	select {
	case <-deleted:
	case <-time.After(5 * time.Second):
		t.Fatal("session was not closed in the background")
	}
}

func TestReadClassificationUsesMatchingStaleCatalog(t *testing.T) {
	// The fixture endpoint is unreachable: any upstream contact fails with 502.
	h, s, defs := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	conn, _ := catalog.FromSnapshot(snap, "test")
	// A new provider stands in for a cache whose entry has aged past its TTL.
	h.catalog = catalog.New()
	t.Cleanup(h.catalog.Close)
	if err := h.catalog.Publish(conn, snap.Revision, time.Now().Add(-2*time.Minute), defs); err != nil {
		t.Fatal(err)
	}
	if meta, ok := h.catalog.Peek(conn); !ok || meta.Fresh {
		t.Fatal("fixture catalog must be cached and stale")
	}
	binding := catalog.ConnectionBinding(conn)
	hashA, _ := readpolicy.OperationFingerprint(defs[0], binding)
	hashB, _ := readpolicy.OperationFingerprint(defs[1], binding)

	w := request(h, "POST", "/admin/servers/test/tool-operation", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tool": {"read_b"}, "operation_kind": {"read"}, "contract_hash": {hashB}}, cookie)
	if w.Code != 303 {
		t.Fatalf("single read with matching stale catalog: %d %s", w.Code, w.Body.String())
	}
	snap, _ = s.ReadSnapshot(context.Background())
	if got := snap.Config.Servers["test"].Tools["read_b"]; got.OperationKind != "read" || got.OperationContractHash != hashB {
		t.Fatalf("not saved: %+v", got)
	}
	conn, _ = catalog.FromSnapshot(snap, "test")
	if meta, ok := h.catalog.Peek(conn); ok && meta.Fresh {
		t.Fatal("saving from a stale catalog must not extend its TTL")
	}

	w = request(h, "POST", "/admin/servers/test/bulk-operation", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tools": {"read_a", "read_b"}, "operation_kind": {"read"}, "contract.read_a": {hashA}, "contract.read_b": {hashB}}, cookie)
	if w.Code != 303 {
		t.Fatalf("bulk read with matching stale catalog: %d %s", w.Code, w.Body.String())
	}

	// A stale catalog that does not match falls back to the upstream (here: 502).
	snap, _ = s.ReadSnapshot(context.Background())
	w = request(h, "POST", "/admin/servers/test/tool-operation", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tool": {"read_a"}, "operation_kind": {"read"}, "contract_hash": {strings.Repeat("a", 64)}}, cookie)
	after, _ := s.ReadSnapshot(context.Background())
	if w.Code != 502 || after.Revision != snap.Revision {
		t.Fatalf("mismatched stale catalog must be verified upstream: %d", w.Code)
	}
}

func TestFailedReadClassificationRetainsCatalogForReview(t *testing.T) {
	h, s, defs := managementFixture(t)
	cookie, csrf := login(t, h)
	endpoint, requests, _ := classificationUpstream(t, defs, 0)
	snap := pointFixtureAt(t, s, endpoint)
	conn, _ := catalog.FromSnapshot(snap, "test")
	h.catalog.Invalidate("test", snap.Revision)

	// The page showed a definition that no longer matches the upstream.
	w := request(h, "POST", "/admin/servers/test/bulk-operation", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tools": {"read_a"}, "operation_kind": {"read"}, "contract.read_a": {strings.Repeat("a", 64)}}, cookie)
	after, _ := s.ReadSnapshot(context.Background())
	if w.Code != 409 || after.Revision != snap.Revision || requests.Load() == 0 {
		t.Fatalf("unreviewed contract: %d revision %d requests %d", w.Code, after.Revision, requests.Load())
	}
	if _, ok := h.catalog.Peek(conn); ok {
		t.Fatal("a rejected operation published into the shared catalog")
	}
	if p, ok := h.reviewProbe(after, "test"); !ok || len(p.tools) != len(defs) {
		t.Fatal("catalog fetched by the failed save was discarded")
	}

	// The refreshed page now carries the reviewed hash; saving needs no new fetch.
	hash := ""
	for _, tv := range h.view(after, "").Servers[0].Tools {
		if tv.Name == "read_a" {
			hash = tv.DefinitionHash
		}
	}
	if hash == "" {
		t.Fatal("refreshed page has no definition hash")
	}
	before := requests.Load()
	w = request(h, "POST", "/admin/servers/test/bulk-operation", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(after.Revision)}, "tools": {"read_a"}, "operation_kind": {"read"}, "contract.read_a": {hash}}, cookie)
	if w.Code != 303 || requests.Load() != before {
		t.Fatalf("save after refresh: %d, extra requests %d", w.Code, requests.Load()-before)
	}
}
