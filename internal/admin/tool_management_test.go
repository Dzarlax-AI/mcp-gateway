package admin

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp-gateway/internal/catalog"
	"mcp-gateway/internal/config"
	"mcp-gateway/internal/readpolicy"
	"mcp-gateway/internal/store"
)

func managementFixture(t *testing.T) (*handler, store.Store, []*mcp.Tool) {
	h, s := adminFixture(t)
	h.batchClassified = true
	h.catalog = catalog.New()
	t.Cleanup(h.catalog.Close)
	defs := []*mcp.Tool{{Name: "read_a", InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, {Name: "read_b", InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, {Name: "write_x", InputSchema: map[string]any{"type": "object"}}}
	snap, err := s.ReadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	c := snap.Config
	c.Servers["test"] = config.Server{Enabled: true, URL: "http://127.0.0.1:9/mcp", Tools: map[string]config.Tool{"read_a": {AccessMode: "shared"}, "read_b": {AccessMode: "shared"}, "write_x": {AccessMode: "shared", OperationKind: "write"}}}
	snap, err = s.CompareAndSwap(context.Background(), snap.Revision, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	publishManagement(t, h, snap, defs)
	return h, s, defs
}
func publishManagement(t *testing.T, h *handler, snap store.Snapshot, defs []*mcp.Tool) {
	t.Helper()
	conn, err := catalog.FromSnapshot(snap, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err = h.catalog.Publish(conn, snap.Revision, time.Now(), defs); err != nil {
		t.Fatal(err)
	}
}
func TestBulkToolEnableAtomicAndDisableOffline(t *testing.T) {
	h, s, _ := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	form := url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tools": {"read_a", "read_b"}, "selection_kind": {"read"}}
	w := request(h, "POST", "/admin/servers/test/bulk-enable", form, cookie)
	if w.Code != 303 || w.Header().Get("Location") != "/admin/servers/test" {
		t.Fatal(w.Code, w.Body.String())
	}
	after, _ := s.ReadSnapshot(context.Background())
	if after.Revision != snap.Revision+1 || !after.Config.Servers["test"].Tools["read_a"].Enabled || !after.Config.Servers["test"].Tools["read_b"].Enabled || after.Config.Servers["test"].Tools["write_x"].Enabled {
		t.Fatal("not one isolated bulk commit")
	}
	h.catalog.Invalidate("test", after.Revision)
	form.Set("revision", fmt.Sprint(after.Revision))
	form.Del("selection_kind")
	w = request(h, "POST", "/admin/servers/test/bulk-disable", form, cookie)
	if w.Code != 303 {
		t.Fatal("disable contacted offline upstream", w.Code)
	}
	end, _ := s.ReadSnapshot(context.Background())
	if end.Revision != after.Revision+1 || end.Config.Servers["test"].Tools["read_a"].Enabled {
		t.Fatal("bulk disable")
	}
}
func TestBulkSelectionFailuresDoNotCommit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		names []string
		group string
		want  int
	}{{"empty", nil, "", 400}, {"repeated", []string{"read_a", "read_a"}, "", 400}, {"missing", []string{"read_a", "missing"}, "", 409}, {"changed group", []string{"read_a", "write_x"}, "read", 409}, {"invalid group", []string{"read_a"}, "other", 400}, {"too many", make([]string, 501), "", 400}} {
		t.Run(tc.name, func(t *testing.T) {
			h, s, _ := managementFixture(t)
			cookie, csrf := login(t, h)
			before, _ := s.ReadSnapshot(context.Background())
			w := request(h, "POST", "/admin/servers/test/bulk-enable", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(before.Revision)}, "tools": tc.names, "selection_kind": {tc.group}}, cookie)
			after, _ := s.ReadSnapshot(context.Background())
			if w.Code != tc.want || after.Revision != before.Revision || after.Config.Servers["test"].Tools["read_a"].Enabled {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
}
func TestManualOperationClassification(t *testing.T) {
	h, s, defs := managementFixture(t)
	cookie, csrf := login(t, h)
	bindingSnapshot, _ := s.ReadSnapshot(context.Background())
	bindingConnection, _ := catalog.FromSnapshot(bindingSnapshot, "test")
	hash, _ := readpolicy.OperationFingerprint(defs[2], catalog.ConnectionBinding(bindingConnection))
	for _, tc := range []struct {
		kind, hash string
		want       int
	}{{"read", "", 303}, {"read", strings.Repeat("a", 64), 409}, {"read", hash, 303}, {"write", "", 303}, {"", "", 303}, {"other", "", 400}} {
		snap, _ := s.ReadSnapshot(context.Background())
		w := request(h, "POST", "/admin/servers/test/tool-operation", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tool": {"write_x"}, "operation_kind": {tc.kind}, "contract_hash": {tc.hash}}, cookie)
		if w.Code != tc.want {
			t.Fatal(tc.kind, w.Code, w.Body.String())
		}
		after, _ := s.ReadSnapshot(context.Background())
		setting := after.Config.Servers["test"].Tools["write_x"]
		if tc.want == 303 && (setting.OperationKind != tc.kind || (tc.kind == "read" && setting.OperationContractHash != hash)) {
			t.Fatal("classification not persisted")
		}
		if tc.want != 303 && after.Revision != snap.Revision {
			t.Fatal("rejected classification committed")
		}
	}
}
func TestBulkUnknownOutcomeCommitsOnce(t *testing.T) {
	h, s, _ := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	fault := &permissionUnknownStore{Store: s}
	h.s = fault
	w := request(h, "POST", "/admin/servers/test/bulk-enable", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tools": {"read_a", "read_b"}}, cookie)
	after, _ := s.ReadSnapshot(context.Background())
	if w.Code != 503 || fault.calls != 1 || after.Revision != snap.Revision+1 || !strings.Contains(w.Body.String(), "could not be confirmed") {
		t.Fatal("unknown outcome", w.Code, fault.calls)
	}
}
func TestClassifiedViewUsesSharedMetadata(t *testing.T) {
	h, s, _ := managementFixture(t)
	snap, _ := s.ReadSnapshot(context.Background())
	v := h.view(snap, "")
	if len(v.Servers) != 1 || !v.Servers[0].CatalogFresh || v.Servers[0].Tools[0].OperationKind != "read" || v.Servers[0].Tools[2].OperationKind != "write" {
		t.Fatalf("view %+v", v.Servers)
	}
	h.catalog.Invalidate("test", snap.Revision)
	v = h.view(snap, "")
	if v.Servers[0].CatalogKnown || v.Servers[0].CatalogFresh || v.Servers[0].Tools[0].OperationKind != "unknown" {
		t.Fatal("stale data presented as current")
	}
}

func TestBulkGroupDisableRevalidatesWithoutNetwork(t *testing.T) {
	h, s, defs := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	changed := *defs[0]
	changed.Annotations = nil
	publishManagement(t, h, snap, []*mcp.Tool{&changed, defs[1], defs[2]})
	w := request(h, "POST", "/admin/servers/test/bulk-disable", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tools": {"read_a", "read_b"}, "selection_kind": {"read"}}, cookie)
	after, _ := s.ReadSnapshot(context.Background())
	if w.Code != 409 || after.Revision != snap.Revision {
		t.Fatal("changed group disabled", w.Code)
	}
}
func TestBulkToolSelectionLimit(t *testing.T) {
	for _, n := range []int{500, 501} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			h, s, _ := managementFixture(t)
			cookie, csrf := login(t, h)
			snap, _ := s.ReadSnapshot(context.Background())
			srv := snap.Config.Servers["test"]
			names := []string{}
			defs := []*mcp.Tool{}
			srv.Tools = map[string]config.Tool{}
			for i := 0; i < n; i++ {
				name := fmt.Sprintf("tool_%03d", i)
				names = append(names, name)
				srv.Tools[name] = config.Tool{AccessMode: "shared"}
				if i < 500 {
					defs = append(defs, &mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}})
				}
			}
			snap.Config.Servers["test"] = srv
			snap, err := s.CompareAndSwap(context.Background(), snap.Revision, snap.Config, nil)
			if err != nil {
				t.Fatal(err)
			}
			publishManagement(t, h, snap, defs)
			w := request(h, "POST", "/admin/servers/test/bulk-enable", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tools": names}, cookie)
			want := 303
			if n == 501 {
				want = 400
			}
			if w.Code != want {
				t.Fatal(n, w.Code, w.Body.String())
			}
			after, _ := s.ReadSnapshot(context.Background())
			if n == 500 && after.Revision != snap.Revision+1 {
				t.Fatal("500 not atomic")
			}
			if n == 501 && after.Revision != snap.Revision {
				t.Fatal("501 committed")
			}
		})
	}
}
func TestWorkspaceErrorPreservesSafeDraftAndLocksUnknown(t *testing.T) {
	h, s, _ := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	w := request(h, "POST", "/admin/servers/test/update", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "description": {"Draft title"}, "url": {"not-an-endpoint"}, "auth_mode": {"none"}, "secret": {"never-return-this-secret"}}, cookie)
	body := w.Body.String()
	if w.Code != 400 || !strings.Contains(body, "Draft title") || strings.Contains(body, "never-return-this-secret") || !strings.Contains(body, `role="alert"`) {
		t.Fatal("draft/error response", w.Code)
	}
	fault := &permissionUnknownStore{Store: s}
	h.s = fault
	w = request(h, "POST", "/admin/servers/test/bulk-enable", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tools": {"read_a"}}, cookie)
	if w.Code != 503 || !strings.Contains(w.Body.String(), `data-uncertain="true"`) || !strings.Contains(w.Body.String(), `checked`) {
		t.Fatal("unknown outcome not locked")
	}
}

func TestClassifiedManagementPostgres(t *testing.T) {
	dsn := os.Getenv("TEST_MANAGEMENT_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires empty disposable PostgreSQL")
	}
	ctx := context.Background()
	t.Setenv("MANAGEMENT_PG_CLIENT", "synthetic-management-pg-client-token")
	if err := store.Migrate(ctx, "postgres", dsn); err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{7}, 32)
	db, err := store.Open("postgres", dsn, key)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := &config.Config{RegistryVersion: config.RegistryVersion, Servers: map[string]config.Server{"test": {Enabled: true, URL: "http://127.0.0.1:9/mcp", Tools: map[string]config.Tool{"read_a": {AccessMode: "shared"}, "read_b": {AccessMode: "shared"}, "write_x": {AccessMode: "shared"}}}}, Principals: map[string]config.Principal{"codex": {AccessPolicy: config.LegacyShared, ToolAllowlist: map[string][]string{}, TokenEnv: "MANAGEMENT_PG_CLIENT"}}}
	snap, err := db.CompareAndSwap(ctx, 0, cfg, nil)
	if err != nil {
		t.Fatal("requires empty disposable management DB", err)
	}
	cache := catalog.New()
	defer cache.Close()
	web, err := New(db, Options{Token: adminToken, Origin: "http://127.0.0.1:8081", Catalog: cache, BatchClassified: true})
	if err != nil {
		t.Fatal(err)
	}
	h := web.(*handler)
	defs := []*mcp.Tool{{Name: "read_a", InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, {Name: "read_b", InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, {Name: "write_x", InputSchema: map[string]any{"type": "object"}}}
	publishManagement(t, h, snap, defs)
	cookie, csrf := login(t, h)
	w := request(h, "POST", "/admin/servers/test/bulk-enable", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tools": {"read_a", "read_b"}, "selection_kind": {"read"}}, cookie)
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	after, _ := db.ReadSnapshot(ctx)
	if after.Revision != snap.Revision+1 || !after.Config.Servers["test"].Tools["read_a"].Enabled || after.Config.Servers["test"].Tools["write_x"].Enabled {
		t.Fatal("postgres bulk atomicity")
	}
	conn, _ := catalog.FromSnapshot(after, "test")
	hash, _ := readpolicy.OperationFingerprint(defs[2], catalog.ConnectionBinding(conn))
	w = request(h, "POST", "/admin/servers/test/tool-operation", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(after.Revision)}, "tool": {"write_x"}, "operation_kind": {"read"}, "contract_hash": {hash}}, cookie)
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	reopened, err := store.Open("postgres", dsn, key)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	persisted, err := reopened.ReadSnapshot(ctx)
	if err != nil || persisted.Config.Servers["test"].Tools["write_x"].OperationContractHash != hash {
		t.Fatal("postgres classification reopen", err)
	}
}

func TestBulkOperationAtomicReadAndOfflineReset(t *testing.T) {
	h, s, defs := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	conn, _ := catalog.FromSnapshot(snap, "test")
	form := url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tools": {"read_a", "write_x"}, "operation_kind": {"read"}}
	for _, tool := range []*mcp.Tool{defs[0], defs[2]} {
		hash, _ := readpolicy.OperationFingerprint(tool, catalog.ConnectionBinding(conn))
		form.Set("contract."+tool.Name, hash)
	}
	w := request(h, "POST", "/admin/servers/test/bulk-operation", form, cookie)
	if w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	after, _ := s.ReadSnapshot(context.Background())
	if after.Revision != snap.Revision+1 {
		t.Fatal("not one CAS")
	}
	for _, name := range form["tools"] {
		a := after.Config.Servers["test"].Tools[name]
		b := snap.Config.Servers["test"].Tools[name]
		if a.OperationKind != "read" || a.OperationContractHash == "" || a.Enabled != b.Enabled || a.AccessMode != b.AccessMode {
			t.Fatal("bad classification or switch delta", name)
		}
	}
	if after.Config.Servers["test"].Tools["read_b"].OperationKind != "" {
		t.Fatal("unselected tool changed")
	}
	h.catalog.Invalidate("test", after.Revision)
	for _, kind := range []string{"write", ""} {
		before, _ := s.ReadSnapshot(context.Background())
		form.Set("revision", fmt.Sprint(before.Revision))
		form.Set("operation_kind", kind)
		w = request(h, "POST", "/admin/servers/test/bulk-operation", form, cookie)
		if w.Code != 303 {
			t.Fatal("offline classification failed", kind, w.Code)
		}
		end, _ := s.ReadSnapshot(context.Background())
		if end.Revision != before.Revision+1 {
			t.Fatal("not one offline CAS")
		}
		for _, name := range form["tools"] {
			setting := end.Config.Servers["test"].Tools[name]
			if setting.OperationKind != kind || setting.OperationContractHash != "" {
				t.Fatal("reset did not clear read approval")
			}
		}
	}
}

func TestBulkOperationRejectsEntireSelection(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(url.Values)
		code int
	}{
		{"stale second contract", func(f url.Values) { f.Set("contract.read_b", strings.Repeat("a", 64)) }, 409},
		{"missing selected tool", func(f url.Values) { f.Add("tools", "missing") }, 409},
		{"repeated tool", func(f url.Values) { f.Add("tools", "read_a") }, 400},
		{"empty selection", func(f url.Values) { f.Del("tools") }, 400},
		{"too many", func(f url.Values) { f["tools"] = make([]string, 501) }, 400},
		{"invalid kind", func(f url.Values) { f.Set("operation_kind", "other") }, 400},
		{"missing kind", func(f url.Values) { f.Del("operation_kind") }, 400},
		{"duplicate kind", func(f url.Values) { f.Add("operation_kind", "write") }, 400},
		{"duplicate hash", func(f url.Values) { f.Add("contract.read_a", "other") }, 400},
		{"stale revision", func(f url.Values) { f.Set("revision", "1") }, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, s, defs := managementFixture(t)
			cookie, csrf := login(t, h)
			before, _ := s.ReadSnapshot(context.Background())
			conn, _ := catalog.FromSnapshot(before, "test")
			form := url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(before.Revision)}, "tools": {"read_a", "read_b"}, "operation_kind": {"read"}}
			for _, tool := range defs[:2] {
				hash, _ := readpolicy.OperationFingerprint(tool, catalog.ConnectionBinding(conn))
				form.Set("contract."+tool.Name, hash)
			}
			tc.edit(form)
			w := request(h, "POST", "/admin/servers/test/bulk-operation", form, cookie)
			after, _ := s.ReadSnapshot(context.Background())
			if w.Code != tc.code || after.Revision != before.Revision || after.Config.Servers["test"].Tools["read_a"].OperationKind != "" {
				t.Fatal("partial or unexpected commit", w.Code, w.Body.String())
			}
		})
	}
}

func TestBulkOperationUnknownOutcomeDoesNotRetry(t *testing.T) {
	h, s, _ := managementFixture(t)
	cookie, csrf := login(t, h)
	before, _ := s.ReadSnapshot(context.Background())
	fault := &permissionUnknownStore{Store: s}
	h.s = fault
	w := request(h, "POST", "/admin/servers/test/bulk-operation", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(before.Revision)}, "tools": {"read_a", "read_b"}, "operation_kind": {"write"}}, cookie)
	after, _ := s.ReadSnapshot(context.Background())
	if w.Code != 503 || fault.calls != 1 || after.Revision != before.Revision+1 || after.Config.Servers["test"].Tools["read_b"].OperationKind != "write" {
		t.Fatal("unknown outcome retried or not atomic", w.Code)
	}
}

func TestBulkOperationFiveHundredToolsOneCommit(t *testing.T) {
	h, s, _ := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	server := snap.Config.Servers["test"]
	server.Tools = map[string]config.Tool{}
	names := []string{}
	for i := 0; i < 500; i++ {
		name := fmt.Sprintf("tool_%03d", i)
		names = append(names, name)
		server.Tools[name] = config.Tool{AccessMode: "shared", Enabled: i%2 == 0}
	}
	snap.Config.Servers["test"] = server
	snap, err := s.CompareAndSwap(context.Background(), snap.Revision, snap.Config, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := request(h, "POST", "/admin/servers/test/bulk-operation", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tools": names, "operation_kind": {"write"}}, cookie)
	after, _ := s.ReadSnapshot(context.Background())
	if w.Code != 303 || after.Revision != snap.Revision+1 {
		t.Fatal(w.Code, "not one commit")
	}
	for name, setting := range after.Config.Servers["test"].Tools {
		if setting.OperationKind != "write" || setting.Enabled != server.Tools[name].Enabled {
			t.Fatal("wrong setting", name)
		}
	}
}

func TestManualReadWithoutCachedCatalogIsNotStale(t *testing.T) {
	h, s, defs := managementFixture(t)
	snap, _ := s.ReadSnapshot(context.Background())
	conn, _ := catalog.FromSnapshot(snap, "test")
	hash, _ := readpolicy.OperationFingerprint(defs[1], catalog.ConnectionBinding(conn))
	c := snap.Config
	server := c.Servers["test"]
	server.Tools["read_b"] = config.Tool{AccessMode: "shared", OperationKind: "read", OperationContractHash: hash}
	c.Servers["test"] = server
	snap, err := s.CompareAndSwap(context.Background(), snap.Revision, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool := func(v page, name string) toolView {
		for _, tv := range v.Servers[0].Tools {
			if tv.Name == name {
				return tv
			}
		}
		t.Fatalf("missing %s", name)
		return toolView{}
	}
	publishManagement(t, h, snap, defs)
	if got := tool(h.view(snap, ""), "read_b"); got.OperationKind != "read" || got.OperationReason != "manual_read" {
		t.Fatalf("verified manual read: %+v", got)
	}

	// Empty cache, as after a restart: the saved read is shown as unverified, not stale.
	h.catalog.Invalidate("test", snap.Revision)
	v := h.view(snap, "")
	got := tool(v, "read_b")
	if got.OperationKind != "read" || got.OperationReason != catalogNotLoadedReason || got.OperationLabel != "Read · manual · not verified" || got.BatchAllowed {
		t.Fatalf("manual read without catalog: %+v", got)
	}
	if auto := tool(v, "read_a"); auto.OperationKind != "unknown" || auto.OperationLabel != "Catalog not loaded" {
		t.Fatalf("automatic tool without catalog: %+v", auto)
	}
	if write := tool(v, "write_x"); write.OperationKind != "write" {
		t.Fatalf("manual write without catalog: %+v", write)
	}
	wp := workspacePage{page: v}
	wp.Selected = &wp.Servers[0]
	var out bytes.Buffer
	if err := workspaceTpl.Execute(&out, wp); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Catalog not loaded. Press Check to verify this classification.") {
		t.Fatal("missing catalog-not-loaded help")
	}

	// A loaded catalog that no longer matches the saved contract is still stale.
	changed := []*mcp.Tool{defs[0], {Name: "read_b", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"x": map[string]any{"type": "string"}}}}, defs[2]}
	publishManagement(t, h, snap, changed)
	stale := h.view(snap, "")
	if got := tool(stale, "read_b"); got.OperationKind != "unknown" || got.OperationReason != "manual_read_stale" {
		t.Fatalf("changed contract must stay stale: %+v", got)
	}
	if stale.StaleReads != 1 || stale.Servers[0].StaleReads != 1 {
		t.Fatalf("stale count: page %d server %d", stale.StaleReads, stale.Servers[0].StaleReads)
	}
	out.Reset()
	if err := workspaceTpl.Execute(&out, workspacePage{page: stale}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "data-stale-banner>1 manual read approvals") || !strings.Contains(out.String(), "1 stale read<") {
		t.Fatal("stale reads not surfaced in the workspace")
	}
	if v.StaleReads != 0 {
		t.Fatal("unverified reads without a catalog counted as stale")
	}
	if v.Servers[0].Unclassified != 0 {
		t.Fatal("tools without a loaded catalog counted as unclassified")
	}
	if stale.Servers[0].Unclassified < 1 {
		t.Fatalf("stale read not counted as unclassified: %d", stale.Servers[0].Unclassified)
	}
	// The sidebar flags the server, and the stale read is not counted twice.
	html := out.String()
	for _, want := range []string{`data-attention="true"`, `<span class="chip" data-attention-kind="stale_reads">1 stale read</span>`, `<option value="attention">Needs attention</option>`} {
		if !strings.Contains(html, want) {
			t.Fatalf("missing %s", want)
		}
	}
	if strings.Contains(html, `data-attention-kind="unclassified"`) {
		t.Fatal("stale read also listed as unclassified")
	}
	if len(v.Servers[0].Attention()) != 0 {
		t.Fatalf("catalog not loaded must not need attention: %+v", v.Servers[0].Attention())
	}
	// Without a catalog the server is labelled, but is not a reason for attention.
	out.Reset()
	if err := workspaceTpl.Execute(&out, workspacePage{page: v}); err != nil {
		t.Fatal(err)
	}
	if !v.Servers[0].NotChecked() || !strings.Contains(out.String(), `data-attention="false" data-not-checked="true"`) || !strings.Contains(out.String(), `data-attention-kind="not_checked"`) {
		t.Fatal("server without a catalog must be labelled Not checked")
	}
	if stale.Servers[0].NotChecked() || strings.Contains(html, `data-attention-kind="not_checked"`) {
		t.Fatal("server with a catalog labelled Not checked")
	}
	// Actions refresh the sidebar from the JSON state.
	cookie, _ := login(t, h)
	if body := httptestJSON(h, cookie); !strings.Contains(body, `"attention":[{"kind":"stale_reads","label":"1 stale read"}],"stale_reads":1,"not_checked":false`) {
		t.Fatalf("state lacks attention: %s", body)
	}
}

func TestBulkDisableManualReadsWithoutCachedCatalog(t *testing.T) {
	h, s, defs := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	conn, _ := catalog.FromSnapshot(snap, "test")
	c := snap.Config
	server := c.Servers["test"]
	for _, i := range []int{0, 1} {
		hash, _ := readpolicy.OperationFingerprint(defs[i], catalog.ConnectionBinding(conn))
		server.Tools[defs[i].Name] = config.Tool{AccessMode: "shared", Enabled: true, OperationKind: "read", OperationContractHash: hash}
	}
	c.Servers["test"] = server
	snap, err := s.CompareAndSwap(context.Background(), snap.Revision, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.catalog.Invalidate("test", snap.Revision)
	w := request(h, "POST", "/admin/servers/test/bulk-disable", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tools": {"read_a", "read_b"}, "selection_kind": {"read"}}, cookie)
	after, _ := s.ReadSnapshot(context.Background())
	if w.Code != 303 || after.Revision != snap.Revision+1 {
		t.Fatal("offline disable of displayed reads failed", w.Code, w.Body.String())
	}
	for _, name := range []string{"read_a", "read_b"} {
		if tool := after.Config.Servers["test"].Tools[name]; tool.Enabled || tool.OperationKind != "read" {
			t.Fatalf("%s: %+v", name, tool)
		}
	}
}
