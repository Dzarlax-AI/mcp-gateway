package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"mcp-gateway/internal/config"
)

func jsonRequest(h http.Handler, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "http://127.0.0.1:8081"+path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://127.0.0.1:8081")
	r.Header.Set("Accept", "application/json")
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// removedFixture has write_x saved, permitted and granted, but absent upstream.
func removedFixture(t *testing.T) (*handler, *serverView, func() (*config.Config, int64)) {
	h, s, defs := managementFixture(t)
	ctx := context.Background()
	snap, _ := s.ReadSnapshot(ctx)
	c := clone(snap.Config)
	p := c.Principals["codex"]
	p.AccessPolicy = config.Restricted
	p.ToolAllowlist = map[string][]string{"test": {"read_a", "write_x"}}
	p.Grants = map[string]map[string]config.Grant{"test": {"read_a": {}, "write_x": {}}}
	c.Principals["codex"] = p
	snap, err := s.CompareAndSwap(ctx, snap.Revision, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	endpoint, _, _ := classificationUpstream(t, defs[:2], 0)
	snap = pointFixtureAt(t, s, endpoint)
	publishManagement(t, h, snap, defs[:2])
	v := h.view(snap, "")
	for i := range v.Servers {
		if v.Servers[i].ID == "test" {
			return h, &v.Servers[i], func() (*config.Config, int64) {
				now, _ := s.ReadSnapshot(ctx)
				return now.Config, now.Revision
			}
		}
	}
	t.Fatal("no server")
	return nil, nil, nil
}

func TestRemovedToolIsShownButNotSelectable(t *testing.T) {
	h, sv, _ := removedFixture(t)
	if sv.RemovedTools != 1 || sv.StaleReads != 0 || sv.Unclassified != 0 {
		t.Fatalf("%+v", sv)
	}
	if a := sv.Attention(); len(a) != 1 || a[0].Label != "1 removed" {
		t.Fatal(a)
	}
	cookie, _ := login(t, h)
	body := request(h, "GET", "/admin/servers/test", nil, cookie).Body.String()
	_, row, ok := strings.Cut(body, `data-tool="write_x"`)
	row, _, _ = strings.Cut(row, `data-tool=`)
	if !ok || !strings.Contains(row, "Removed from server") || !strings.Contains(row, "data-select disabled") || !strings.Contains(row, "/tool-remove") || strings.Contains(row, "data-toggle") || strings.Contains(row, "/tool-operation") {
		t.Fatal(row)
	}
	if strings.Count(body, "/tool-remove") != 1 {
		t.Fatal("a listed tool offers removal")
	}
}

func TestRemovedToolWithoutCatalogIsNotGuessed(t *testing.T) {
	h, _, now := removedFixture(t)
	_, rev := now()
	h.catalog.Invalidate("test", rev)
	cookie, _ := login(t, h)
	if body := request(h, "GET", "/admin/servers/test", nil, cookie).Body.String(); strings.Contains(body, "/tool-remove") {
		t.Fatal("removal offered without a catalog")
	}
}

func TestToolRemoveDeletesSettingsPermissionsAndGrants(t *testing.T) {
	h, _, now := removedFixture(t)
	cookie, csrf := login(t, h)
	_, rev := now()
	form := url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(rev)}, "tool": {"write_x"}}
	if w := request(h, "POST", "/admin/servers/test/tool-remove", form, cookie); w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	c, after := now()
	p := c.Principals["codex"]
	_, tool := c.Servers["test"].Tools["write_x"]
	_, grant := p.Grants["test"]["write_x"]
	if after != rev+1 || tool || grant || strings.Join(p.ToolAllowlist["test"], ",") != "read_a" {
		t.Fatalf("%d %+v", after, p)
	}
	if _, kept := p.Grants["test"]["read_a"]; !kept || len(c.Servers["test"].Tools) != 2 {
		t.Fatal("another tool changed")
	}
	// The live check becomes the current catalog instead of dropping it.
	body := request(h, "GET", "/admin/servers/test", nil, cookie).Body.String()
	if !strings.Contains(body, "Catalog current") || strings.Contains(body, "/tool-remove") {
		t.Fatal("catalog lost or tool still listed")
	}
}

func TestToolRemoveRefusals(t *testing.T) {
	h, _, now := removedFixture(t)
	cookie, csrf := login(t, h)
	_, rev := now()
	try := func(tool string, code int, want string) {
		t.Helper()
		form := url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(rev)}, "tool": {tool}}
		w := jsonRequest(h, "/admin/servers/test/tool-remove", form, cookie)
		if _, after := now(); w.Code != code || !strings.Contains(w.Body.String(), want) || after != rev {
			t.Fatal(tool, w.Code, w.Body.String())
		}
	}
	try("read_a", 409, "The server still offers read_a.")
	try("never_saved", 409, "no longer in the list")
}

func TestToolRemoveNeedsLiveConfirmation(t *testing.T) {
	h, s, defs := managementFixture(t) // unreachable endpoint
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	publishManagement(t, h, snap, defs[:2]) // even a fresh cache is not enough
	form := url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tool": {"write_x"}}
	w := jsonRequest(h, "/admin/servers/test/tool-remove", form, cookie)
	if after, _ := s.ReadSnapshot(context.Background()); w.Code != 502 || after.Revision != snap.Revision {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestBulkErrorsNameTheTools(t *testing.T) {
	h, _, now := removedFixture(t)
	cookie, csrf := login(t, h)
	_, rev := now()
	form := bulkReadForm(rev, csrf, "read_a", "read_b", "write_x")
	form.Set("contract.read_b", "outdated")
	for action, want := range map[string]string{
		"bulk-operation": "No longer offered by the server: write_x. Refresh, press Check and try again without it. Definition changed after this page loaded: read_b.",
		"bulk-enable":    "No longer offered by the server: write_x.",
	} {
		w := jsonRequest(h, "/admin/servers/test/"+action, form, cookie)
		if _, after := now(); w.Code != 409 || !strings.Contains(w.Body.String(), want) || after != rev {
			t.Fatal(action, w.Code, w.Body.String())
		}
	}
	if got := nameList([]string{"a", "b", "c", "d", "e"}); got != "a, b, c and 2 more" {
		t.Fatal(got)
	}
}

func TestToolRemoveLeavesOtherAbsentToolsAlone(t *testing.T) {
	h, _, now := removedFixture(t)
	cookie, csrf := login(t, h)
	c, rev := now()
	next := clone(c)
	next.Servers["test"].Tools["also_gone"] = config.Tool{Enabled: true, AccessMode: "shared", OperationKind: "write"}
	next.Principals["codex"].ToolAllowlist["test"] = []string{"read_a", "write_x", "also_gone"}
	snap, err := h.s.CompareAndSwap(context.Background(), rev, next, nil)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tool": {"write_x"}}
	if w := request(h, "POST", "/admin/servers/test/tool-remove", form, cookie); w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	c, _ = now()
	if !c.Servers["test"].Tools["also_gone"].Enabled || strings.Join(c.Principals["codex"].ToolAllowlist["test"], ",") != "read_a,also_gone" {
		t.Fatal("another absent tool changed")
	}
}

func TestBulkSwitchErrorsNameEveryTool(t *testing.T) {
	h, s, defs := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	form := url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tools": {"read_a", "read_b", "write_x"}, "selection_kind": {"unknown"}}
	try := func(action, want string) {
		t.Helper()
		w := jsonRequest(h, "/admin/servers/test/"+action, form, cookie)
		if after, _ := s.ReadSnapshot(context.Background()); w.Code != 409 || !strings.Contains(w.Body.String(), want) || after.Revision != snap.Revision {
			t.Fatal(action, w.Code, w.Body.String())
		}
	}
	try("bulk-disable", "Type changed after this page loaded: read_a, read_b, write_x.")
	publishManagement(t, h, snap, defs[:1])
	try("bulk-enable", "No longer offered by the server: read_b, write_x. Refresh, press Check and try again without it. Type changed after this page loaded: read_a.")
}
