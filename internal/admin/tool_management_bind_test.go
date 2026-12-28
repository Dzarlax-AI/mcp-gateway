package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp-gateway/internal/catalog"
	"mcp-gateway/internal/readpolicy"
)

const changedAfterLoadMessage = "Definition changed after this page loaded: read_a. Refresh the page, review it and try again. No classifications were saved."

func bindHash(t *testing.T, h *handler, snapRev int64, tool *mcp.Tool) string {
	t.Helper()
	snap, _ := h.s.ReadSnapshot(context.Background())
	conn, err := catalog.FromSnapshot(snap, "test")
	if err != nil {
		t.Fatal(err)
	}
	hash, err := readpolicy.OperationFingerprint(tool, catalog.ConnectionBinding(conn))
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func bulkReadForm(rev int64, csrf string, tools ...string) url.Values {
	return url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(rev)}, "tools": tools, "operation_kind": {"read"}}
}

func TestBulkReadWithoutFingerprintsUsesOneLiveCheck(t *testing.T) {
	h, s, defs := managementFixture(t)
	cookie, csrf := login(t, h)
	endpoint, sessions, _ := classificationUpstream(t, defs, 0)
	snap := pointFixtureAt(t, s, endpoint)
	// No catalog is cached for the new connection, as after a restart.
	form := bulkReadForm(snap.Revision, csrf, "read_a", "read_b")
	w := request(h, "POST", "/admin/servers/test/bulk-operation", form, cookie)
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	if n := sessions.Load(); n != 1 {
		t.Fatalf("expected exactly one upstream list, got %d", n)
	}
	after, _ := s.ReadSnapshot(context.Background())
	if after.Revision != snap.Revision+1 {
		t.Fatal("not one CAS")
	}
	for _, d := range defs[:2] {
		got := after.Config.Servers["test"].Tools[d.Name]
		if got.OperationKind != "read" || got.OperationContractHash != bindHash(t, h, after.Revision, d) {
			t.Fatalf("bad binding for %s: %+v", d.Name, got)
		}
	}
	// A later upstream schema change still invalidates the saved manual read.
	changed := []*mcp.Tool{defs[0], {Name: "read_b", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"x": map[string]any{"type": "string"}}}}, defs[2]}
	publishManagement(t, h, after, changed)
	v := h.view(after, "")
	for _, tv := range v.Servers[0].Tools {
		switch tv.Name {
		case "read_b":
			if tv.OperationKind != "unknown" || tv.OperationReason != "manual_read_stale" || tv.BatchAllowed {
				t.Fatalf("changed schema must clear manual read: %+v", tv)
			}
		case "read_a":
			if tv.OperationKind != "read" || tv.OperationReason != "manual_read" {
				t.Fatalf("unchanged tool: %+v", tv)
			}
		}
	}
}

func TestBulkReadWithoutFingerprintsUsesFreshCache(t *testing.T) {
	h, s, defs := managementFixture(t) // unreachable endpoint: any contact fails with 502
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	w := request(h, "POST", "/admin/servers/test/bulk-operation", bulkReadForm(snap.Revision, csrf, "read_a", "read_b"), cookie)
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	after, _ := s.ReadSnapshot(context.Background())
	for _, d := range defs[:2] {
		if got := after.Config.Servers["test"].Tools[d.Name]; got.OperationKind != "read" || got.OperationContractHash != bindHash(t, h, after.Revision, d) {
			t.Fatalf("bad binding for %s: %+v", d.Name, got)
		}
	}
}

func TestBulkReadWithoutFingerprintsNeverUsesStaleCache(t *testing.T) {
	h, s, defs := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	conn, _ := catalog.FromSnapshot(snap, "test")
	h.catalog = catalog.New()
	t.Cleanup(h.catalog.Close)
	if err := h.catalog.Publish(conn, snap.Revision, time.Now().Add(-2*time.Minute), defs); err != nil {
		t.Fatal(err)
	}
	// The stale entry is not bound to; the live check against the unreachable endpoint fails.
	w := request(h, "POST", "/admin/servers/test/bulk-operation", bulkReadForm(snap.Revision, csrf, "read_a"), cookie)
	after, _ := s.ReadSnapshot(context.Background())
	if w.Code != 502 || after.Revision != snap.Revision {
		t.Fatal("stale cache must not be bound", w.Code)
	}
}

func TestBulkReadSubmittedMismatchRejectedWithMessage(t *testing.T) {
	h, s, _ := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	form := bulkReadForm(snap.Revision, csrf, "read_a", "read_b")
	form.Set("contract.read_a", strings.Repeat("a", 64))
	r := httptest.NewRequest("POST", "http://127.0.0.1:8081/admin/servers/test/bulk-operation", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://127.0.0.1:8081")
	r.Header.Set("Accept", "application/json")
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	after, _ := s.ReadSnapshot(context.Background())
	if w.Code != http.StatusConflict || strings.TrimSpace(w.Body.String()) != changedAfterLoadMessage || after.Revision != snap.Revision {
		t.Fatal(w.Code, w.Body.String())
	}
	if after.Config.Servers["test"].Tools["read_b"].OperationKind != "" {
		t.Fatal("partial save")
	}
}

func TestBulkReadMixedSelectionPerTool(t *testing.T) {
	h, s, defs := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	form := bulkReadForm(snap.Revision, csrf, "read_a", "read_b")
	form.Set("contract.read_a", bindHash(t, h, snap.Revision, defs[0]))
	w := request(h, "POST", "/admin/servers/test/bulk-operation", form, cookie)
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	after, _ := s.ReadSnapshot(context.Background())
	for _, d := range defs[:2] {
		if after.Config.Servers["test"].Tools[d.Name].OperationContractHash != bindHash(t, h, after.Revision, d) {
			t.Fatal("bad hash", d.Name)
		}
	}
	// One wrong submitted hash rejects the whole mixed selection.
	form = bulkReadForm(after.Revision, csrf, "read_a", "read_b")
	form.Set("operation_kind", "write")
	request(h, "POST", "/admin/servers/test/bulk-operation", form, cookie)
	reset, _ := s.ReadSnapshot(context.Background())
	form = bulkReadForm(reset.Revision, csrf, "read_a", "read_b")
	form.Set("contract.read_b", strings.Repeat("b", 64))
	w = request(h, "POST", "/admin/servers/test/bulk-operation", form, cookie)
	end, _ := s.ReadSnapshot(context.Background())
	if w.Code != 409 || end.Revision != reset.Revision {
		t.Fatal(w.Code)
	}
}

func TestSingleReadWithoutContractHashSaves(t *testing.T) {
	h, s, defs := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	w := request(h, "POST", "/admin/servers/test/tool-operation", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tool": {"read_a"}, "operation_kind": {"read"}}, cookie)
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	after, _ := s.ReadSnapshot(context.Background())
	got := after.Config.Servers["test"].Tools["read_a"]
	if got.OperationKind != "read" || got.OperationContractHash != bindHash(t, h, after.Revision, defs[0]) {
		t.Fatalf("%+v", got)
	}
}

func TestBulkReadMissingFromFreshCatalogFails(t *testing.T) {
	h, s, defs := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	publishManagement(t, h, snap, defs[1:]) // read_a disappeared upstream
	w := request(h, "POST", "/admin/servers/test/bulk-operation", bulkReadForm(snap.Revision, csrf, "read_a"), cookie)
	after, _ := s.ReadSnapshot(context.Background())
	if w.Code != 409 || after.Revision != snap.Revision {
		t.Fatal(w.Code)
	}
}
