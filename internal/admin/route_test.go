package admin

import (
	"context"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"mcp-gateway/internal/catalog"
	"mcp-gateway/internal/config"
	"mcp-gateway/internal/readpolicy"
	"mcp-gateway/internal/store"
	"mcp-gateway/internal/upstream"
)

const routeEndpoint = "https://mcp.example.test/mcp"

func setRoutes(t *testing.T, raw string) {
	t.Helper()
	if err := upstream.ConfigureInternalRoutes(raw); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upstream.ConfigureInternalRoutes("") })
}

// routeFixture stores one enabled HTTPS server carrying tools, grants, batch settings
// and a manual read approval: everything a route change must leave alone.
func routeFixture(t *testing.T, classified bool, saved string) (*handler, store.Store, func(map[string]string) url.Values, func(path string, form url.Values) (int, string)) {
	t.Helper()
	h, s := adminFixture(t)
	h.batchClassified = classified
	snap, _ := s.ReadSnapshot(context.Background())
	c := snap.Config
	c.HTTPSAllowlist = []string{routeEndpoint}
	c.Servers["demo"] = config.Server{Enabled: true, URL: routeEndpoint, InternalRoute: saved, BatchReadEnabled: true, BatchReadProfile: "calendar-mcp-v1", BatchReadEndpoint: routeEndpoint,
		Tools: map[string]config.Tool{"read_a": {Enabled: true, AccessMode: "shared", OperationKind: "read", OperationContractHash: strings.Repeat("ab", 32)}, "write_x": {AccessMode: "shared"}}}
	p := c.Principals["codex"]
	p.Grants = map[string]map[string]config.Grant{"demo": {"read_a": {AllowedArguments: []string{"q"}, RequiredArguments: []string{}}}}
	c.Principals["codex"] = p
	if _, err := s.CompareAndSwap(context.Background(), snap.Revision, c, nil); err != nil {
		t.Fatal(err)
	}
	cookie, csrf := login(t, h)
	form := func(extra map[string]string) url.Values {
		snap, _ := s.ReadSnapshot(context.Background())
		v := url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}}
		for k, val := range extra {
			v.Set(k, val)
		}
		return v
	}
	post := func(path string, f url.Values) (int, string) {
		w := request(h, "POST", path, f, cookie)
		return w.Code, w.Body.String()
	}
	return h, s, form, post
}

func getPage(t *testing.T, h *handler, path string) string {
	t.Helper()
	cookie, _ := login(t, h)
	w := request(h, "GET", path, nil, cookie)
	if w.Code != 200 {
		t.Fatal(path, w.Code)
	}
	return html.UnescapeString(w.Body.String())
}

func TestRouteBlockOptionsAndHints(t *testing.T) {
	setRoutes(t, "traefik=10.0.0.2:443,relay=[fd00::2]:443")
	for _, classified := range []bool{false, true} {
		h, _, _, _ := routeFixture(t, classified, "traefik")
		body := getPage(t, h, map[bool]string{false: "/admin/servers", true: "/admin/servers/demo"}[classified])
		for _, want := range []string{
			"Public — connect through the endpoint's public DNS (default)",
			"Internal — traefik (10.0.0.2:443)", "Internal — relay ([fd00::2]:443)",
			"An internal route connects to an operator-approved private address on this host instead of the endpoint's public address. Requests skip the round trip through the public edge, so each request is usually much faster. The endpoint URL, TLS certificate check, authentication and redirect rules stay the same.",
			"With an internal route, requests no longer pass through the public edge (for example its firewall, rate limits or access rules). The certificate must still match the endpoint host name, so the credential is sent only to a server holding that certificate. Routes are defined by the deployment; this page only chooses one of them.",
			"Changing the route keeps the endpoint, authentication, tools, client permissions and read classifications. The server stays enabled. Run Check after saving to confirm the new route; the previous check result no longer applies.",
			"Requests to this server will bypass the public edge. Make sure the server does not rely on edge-only protection for its MCP path.",
			"Internal route · traefik", "Not checked on the current route.", "Compare routes", "Save route change",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("classified=%v missing %q", classified, want)
			}
		}
		if strings.Count(body, "<option value=\"traefik\"")+strings.Count(body, "<option value=\"relay\"") != 2 || strings.Contains(body, "name=\"internal_addr") {
			t.Fatal("options must come only from the deployment list")
		}
		if strings.Contains(body, "not configured") || strings.Contains(body, "is not defined by the deployment") {
			t.Fatal("unexpected empty/undefined text")
		}
	}
}

func TestRouteEmptyNonHTTPSAndUndefinedStates(t *testing.T) {
	setRoutes(t, "")
	h, _, _, _ := routeFixture(t, true, "")
	body := getPage(t, h, "/admin/servers/demo")
	if !strings.Contains(body, "Internal routes are not configured. To use one, allow the private address of the reverse proxy that serves this endpoint's host name in GATEWAY_UPSTREAM_INTERNAL_ROUTES, then restart the gateway. See the Internal routes guide.") ||
		strings.Contains(body, "data-route-select") || !strings.Contains(body, "Public route") || !strings.Contains(body, "An internal route connects") {
		t.Fatal("empty state")
	}
	h, _, _, _ = routeFixture(t, true, "gone")
	body = getPage(t, h, "/admin/servers/demo")
	if !strings.Contains(body, "The saved internal route gone is not defined by the deployment. Connections fail until you choose Public or a defined route.") || !strings.Contains(body, "Internal route not defined") {
		t.Fatal("undefined saved route")
	}
	// Classic list view shows the same badge.
	h.batchClassified = false
	if !strings.Contains(getPage(t, h, "/admin/servers"), "Internal route not defined") {
		t.Fatal("classic badge")
	}

	setRoutes(t, "traefik=10.0.0.2:443")
	h, s, _, _ := routeFixture(t, true, "")
	snap, _ := s.ReadSnapshot(context.Background())
	c := snap.Config
	c.HTTPSAllowlist = nil
	srv := c.Servers["demo"]
	srv.URL, srv.BatchReadEnabled, srv.BatchReadProfile, srv.BatchReadEndpoint = "http://127.0.0.1:9/mcp", false, "", ""
	c.Servers["demo"] = srv
	if _, err := s.CompareAndSwap(context.Background(), snap.Revision, c, nil); err != nil {
		t.Fatal(err)
	}
	body = getPage(t, h, "/admin/servers/demo")
	if !strings.Contains(body, "Internal routes apply only to HTTPS endpoints.") || strings.Contains(body, "data-route-select") {
		t.Fatal("non-HTTPS endpoint")
	}
}

func TestRouteChangeNeedsConfirmationAndKeepsState(t *testing.T) {
	setRoutes(t, "traefik=10.0.0.2:443")
	h, s, form, post := routeFixture(t, true, "")
	before, _ := s.ReadSnapshot(context.Background())
	code, body := post("/admin/servers/demo/route", form(map[string]string{"internal_route": "traefik"}))
	if code != 400 || !strings.Contains(body, "Route change not confirmed. No changes were saved.") {
		t.Fatal(code, body)
	}
	if now, _ := s.ReadSnapshot(context.Background()); now.Revision != before.Revision {
		t.Fatal("unconfirmed change was saved")
	}
	h.mu.Lock()
	h.probes["demo"] = probe{revision: before.Revision, at: time.Now(), took: time.Second}
	h.mu.Unlock()
	code, _ = post("/admin/servers/demo/route", form(map[string]string{"internal_route": "traefik", "confirm_route": "yes"}))
	if code != 303 {
		t.Fatal(code)
	}
	after, _ := s.ReadSnapshot(context.Background())
	was, now := before.Config.Servers["demo"], after.Config.Servers["demo"]
	if after.Revision != before.Revision+1 || now.InternalRoute != "traefik" {
		t.Fatal("route not saved", after.Revision)
	}
	now.InternalRoute = ""
	if fmt.Sprintf("%+v", was) != fmt.Sprintf("%+v", now) {
		t.Fatalf("route change altered other server state:\n%+v\n%+v", was, now)
	}
	if fmt.Sprint(before.Config.Principals) != fmt.Sprint(after.Config.Principals) {
		t.Fatal("grants changed")
	}
	if _, ok := h.currentProbe("demo", after); ok {
		t.Fatal("previous check result still applies after a route change")
	}
	if !strings.Contains(getPage(t, h, "/admin/servers/demo"), "Not checked on the current route.") {
		t.Fatal("status after route change")
	}
	// Ordinary settings save keeps the route.
	code, _ = post("/admin/servers/demo/update", form(map[string]string{"description": "x", "url": routeEndpoint, "auth_mode": "none"}))
	if got, _ := s.ReadSnapshot(context.Background()); code != 303 || got.Config.Servers["demo"].InternalRoute != "traefik" {
		t.Fatal("settings save lost the route", code)
	}
	// Back to Public.
	code, _ = post("/admin/servers/demo/route", form(map[string]string{"internal_route": "", "confirm_route": "yes"}))
	if got, _ := s.ReadSnapshot(context.Background()); code != 303 || got.Config.Servers["demo"].InternalRoute != "" {
		t.Fatal("public not restored", code)
	}
}

func TestRouteRejections(t *testing.T) {
	setRoutes(t, "traefik=10.0.0.2:443")
	h, s, form, post := routeFixture(t, false, "")
	before, _ := s.ReadSnapshot(context.Background())
	code, _ := post("/admin/servers/demo/route", form(map[string]string{"internal_route": "10.0.0.1:443", "confirm_route": "yes"}))
	code2, _ := post("/admin/servers/demo/route", form(map[string]string{"internal_route": "other", "confirm_route": "yes"}))
	stale := form(map[string]string{"internal_route": "traefik", "confirm_route": "yes"})
	stale.Set("revision", fmt.Sprint(before.Revision-1))
	code3, _ := post("/admin/servers/demo/route", stale)
	if code != 400 || code2 != 400 || code3 != 409 {
		t.Fatal(code, code2, code3)
	}
	// CSRF and Origin.
	cookie, _ := login(t, h)
	noCSRF := form(map[string]string{"internal_route": "traefik", "confirm_route": "yes"})
	noCSRF.Set("csrf", "wrong")
	if w := request(h, "POST", "/admin/servers/demo/route", noCSRF, cookie); w.Code != 403 {
		t.Fatal("csrf", w.Code)
	}
	if w := request(h, "POST", "/admin/servers/demo/compare-routes", noCSRF, cookie); w.Code != 403 {
		t.Fatal("compare csrf", w.Code)
	}
	if after, _ := s.ReadSnapshot(context.Background()); after.Revision != before.Revision {
		t.Fatal("rejected request changed the registry")
	}
}

func TestCheckTextsIncludeRouteAndDuration(t *testing.T) {
	setRoutes(t, "traefik=10.0.0.2:443")
	h, s, form, post := routeFixture(t, true, "traefik")
	snap, _ := s.ReadSnapshot(context.Background())
	key, _ := connectionKey(snap, "demo")
	h.mu.Lock()
	h.probes["demo"] = probe{revision: snap.Revision, key: key, at: time.Now().Add(-2 * time.Minute), route: "traefik", took: 1400 * time.Millisecond}
	h.mu.Unlock()
	body := getPage(t, h, "/admin/servers/demo")
	for _, want := range []string{"Checked 2 min ago via internal route traefik · 1.4 s", "Connection checked via internal route traefik in 1.4 s. Tools were listed; none were invoked."} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q", want)
		}
	}
	h.mu.Lock()
	h.probes["demo"] = probe{revision: snap.Revision, key: key, at: time.Now(), route: "", took: 6500 * time.Millisecond}
	h.mu.Unlock()
	if !strings.Contains(getPage(t, h, "/admin/servers/demo"), "Not checked on the current route.") {
		t.Fatal("probe from another route must not apply")
	}
	// Failure on an undefined route and on a defined one use the uniform texts.
	for _, tc := range []struct{ routes, want string }{
		{"", "Connection check failed. The saved internal route is not defined by the deployment. No tools were invoked."},
		{"traefik=10.0.0.2:443", "Connection check failed on internal route traefik. The address did not serve this endpoint's host name with a valid certificate, did not respond, or rejected the authentication. No tools were invoked."},
	} {
		setRoutes(t, tc.routes)
		h.checkHook = nil
		if got := checkFailure(config.Server{InternalRoute: "traefik"}, "public"); got != tc.want {
			t.Fatal(got)
		}
	}
	if checkFailure(config.Server{}, "public text") != "public text" {
		t.Fatal("public failure text must not change")
	}
	setRoutes(t, "")
	code, body := post("/admin/servers/demo/check", form(nil))
	if code != 502 || !strings.Contains(html.UnescapeString(body), "Connection check failed. The saved internal route is not defined by the deployment. No tools were invoked.") {
		t.Fatal(code, body)
	}
}

func TestPublicCheckReportsDurationAndRoute(t *testing.T) {
	h, s, defs := managementFixture(t)
	endpoint, _, _ := classificationUpstream(t, defs, 0)
	snap := pointFixtureAt(t, s, endpoint)
	cookie, csrf := login(t, h)
	w := request(h, "POST", "/admin/servers/test/check", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}}, cookie)
	if w.Code != 303 {
		t.Fatal(w.Code)
	}
	body := getPage(t, h, "/admin/servers/test")
	if !strings.Contains(body, "Connection checked via public route in ") || !strings.Contains(body, "Tools were listed; none were invoked.") || !strings.Contains(body, "via public route · ") {
		t.Fatal("check status")
	}
}

func fakeCheck(took time.Duration, fail map[string]bool) func(context.Context, store.Snapshot, string, config.Server) (probe, error) {
	return func(_ context.Context, snap store.Snapshot, id string, server config.Server) (probe, error) {
		if fail[server.InternalRoute] {
			return probe{}, errInput
		}
		key, _ := serverDigest(snap, id, server)
		return probe{key: key, at: time.Now(), route: server.InternalRoute, took: took}, nil
	}
}

func TestCompareRoutesSavesNothing(t *testing.T) {
	setRoutes(t, "traefik=10.0.0.2:443")
	h, s, form, post := routeFixture(t, true, "")
	before, _ := s.ReadSnapshot(context.Background())
	h.checkHook = func(ctx context.Context, snap store.Snapshot, id string, server config.Server) (probe, error) {
		d := 6500 * time.Millisecond
		if server.InternalRoute != "" {
			d = 1400 * time.Millisecond
		}
		return fakeCheck(d, nil)(ctx, snap, id, server)
	}
	code, body := post("/admin/servers/demo/compare-routes", form(map[string]string{"internal_route": "traefik"}))
	body = html.UnescapeString(body)
	if code != 200 || !strings.Contains(body, "Public route: 6.5 s · Internal route traefik: 1.4 s, certificate valid for mcp.example.test. Tools were listed; none were invoked.") || !strings.Contains(body, "Use internal route traefik") {
		t.Fatal(code, body)
	}
	after, _ := s.ReadSnapshot(context.Background())
	if after.Revision != before.Revision || fmt.Sprint(after.Config.Servers["demo"]) != fmt.Sprint(before.Config.Servers["demo"]) {
		t.Fatal("compare changed the registry")
	}
	// Use internal route goes through confirmation, then adopts the compared probe.
	if code, body = post("/admin/servers/demo/route", form(map[string]string{"internal_route": "traefik"})); code != 400 || !strings.Contains(body, "Route change not confirmed") {
		t.Fatal(code)
	}
	if code, _ = post("/admin/servers/demo/route", form(map[string]string{"internal_route": "traefik", "confirm_route": "yes"})); code != 303 {
		t.Fatal(code)
	}
	saved, _ := s.ReadSnapshot(context.Background())
	if _, ok := h.currentProbe("demo", saved); !ok {
		t.Fatal("successful internal compare should become the current probe for that route")
	}
	if !strings.Contains(getPage(t, h, "/admin/servers/demo"), "Checked just now via internal route traefik · 1.4 s") {
		t.Fatal("status after use")
	}
}

func TestCompareRoutesFailureAndConcurrency(t *testing.T) {
	setRoutes(t, "traefik=10.0.0.2:443")
	h, s, form, post := routeFixture(t, false, "")
	h.checkHook = fakeCheck(time.Second, map[string]bool{"traefik": true})
	code, body := post("/admin/servers/demo/compare-routes", form(map[string]string{"internal_route": "traefik"}))
	body = html.UnescapeString(body)
	if code != 200 || !strings.Contains(body, "Public route: 1.0 s · Internal route traefik: failed. The address did not serve this endpoint's host name with a valid certificate, did not respond, or rejected the authentication. No tools were invoked.") || strings.Contains(body, "Use internal route") {
		t.Fatal(code, body)
	}
	h.checkHook = fakeCheck(time.Second, map[string]bool{"": true})
	_, body = post("/admin/servers/demo/compare-routes", form(map[string]string{"internal_route": "traefik"}))
	if !strings.Contains(html.UnescapeString(body), "Public route: failed · Internal route traefik: 1.0 s") || !strings.Contains(body, "Use internal route traefik") {
		t.Fatal("public failed, internal ok must allow saving")
	}
	for _, name := range []string{"", "unknown"} {
		if code, _ = post("/admin/servers/demo/compare-routes", form(map[string]string{"internal_route": name})); code != 400 {
			t.Fatal("compare with", name, code)
		}
	}
	h.mu.Lock()
	h.comparing["demo"] = true
	h.mu.Unlock()
	if code, body = post("/admin/servers/demo/compare-routes", form(map[string]string{"internal_route": "traefik"})); code != 429 || !strings.Contains(body, "already running") {
		t.Fatal(code, body)
	}
	if now, _ := s.ReadSnapshot(context.Background()); now.Config.Servers["demo"].InternalRoute != "" {
		t.Fatal("compare saved a route")
	}
}

func TestRouteResponsesCarryNoSecrets(t *testing.T) {
	setRoutes(t, "traefik=10.0.0.2:443")
	h, s, form, post := routeFixture(t, true, "")
	snap, _ := s.ReadSnapshot(context.Background())
	secret := "synthetic-upstream-secret-value"
	t.Setenv("ROUTE_TEST_TOKEN", secret)
	c := snap.Config
	srv := c.Servers["demo"]
	srv.TokenEnv = "ROUTE_TEST_TOKEN"
	c.Servers["demo"] = srv
	if _, err := s.CompareAndSwap(context.Background(), snap.Revision, c, nil); err != nil {
		t.Fatal(err)
	}
	h.checkHook = fakeCheck(time.Second, nil)
	_, body := post("/admin/servers/demo/compare-routes", form(map[string]string{"internal_route": "traefik"}))
	_, body2 := post("/admin/servers/demo/route", form(map[string]string{"internal_route": "bogus"}))
	if strings.Contains(body+body2+getPage(t, h, "/admin/servers/demo"), secret) {
		t.Fatal("secret leaked")
	}
}

func TestActionStateCarriesRouteDisplayFields(t *testing.T) {
	setRoutes(t, "traefik=10.0.0.2:443")
	h, _, _, _ := routeFixture(t, true, "traefik")
	cookie, _ := login(t, h)
	r := httptestJSON(h, cookie)
	for _, want := range []string{`"route_badge":"Internal route · traefik"`, `"route_title":"10.0.0.2:443"`, `"route_status":"Not checked on the current route."`} {
		if !strings.Contains(r, want) {
			t.Fatalf("missing %s in %s", want, r)
		}
	}
}

func httptestJSON(h *handler, cookie *http.Cookie) string {
	r := httptest.NewRequest("GET", "http://127.0.0.1:8081/admin/servers", nil)
	r.Header.Set("Accept", "application/json")
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Body.String()
}

func TestRouteClearableWithEmptyEnvAndOtherReviewFixes(t *testing.T) {
	setRoutes(t, "")
	h, s, form, post := routeFixture(t, true, "gone")
	body := getPage(t, h, "/admin/servers/demo")
	if !strings.Contains(body, "data-route-select") || !strings.Contains(body, "Public — connect through") || !strings.Contains(body, "Internal routes are not configured.") || strings.Contains(body, "Compare routes") {
		t.Fatal("route form must stay available to clear a saved route")
	}
	if strings.Contains(body, "data-route-edge hidden") {
		t.Fatal("bypass warning must be visible without JavaScript")
	}
	// Non-HTTPS endpoint change with a saved route gets a specific message.
	code, out := post("/admin/servers/demo/update", form(map[string]string{"url": "http://127.0.0.1:9/mcp", "auth_mode": "none"}))
	if code != 400 || !strings.Contains(out, "Choose Public route before changing to a non-HTTPS endpoint. No changes were saved.") {
		t.Fatal(code, out)
	}
	if code, _ = post("/admin/servers/demo/route", form(map[string]string{"internal_route": "", "confirm_route": "yes"})); code != 303 {
		t.Fatal(code)
	}
	if got, _ := s.ReadSnapshot(context.Background()); got.Config.Servers["demo"].InternalRoute != "" {
		t.Fatal("route not cleared")
	}
}

func TestUnmeasuredProbeShowsNoDuration(t *testing.T) {
	setRoutes(t, "")
	h, s, _, _ := routeFixture(t, true, "")
	snap, _ := s.ReadSnapshot(context.Background())
	key, _ := connectionKey(snap, "demo")
	h.mu.Lock()
	h.probes["demo"] = probe{revision: snap.Revision, key: key, at: time.Now(), took: -1}
	h.mu.Unlock()
	body := getPage(t, h, "/admin/servers/demo")
	if strings.Contains(body, "0.0 s") || strings.Contains(body, "Connection checked via") || !strings.Contains(body, "Not checked on the current route.") {
		t.Fatal("unmeasured probe must not claim a check")
	}
}

func TestJSONFailureCarriesServerMessage(t *testing.T) {
	setRoutes(t, "")
	h, _, form, _ := routeFixture(t, true, "gone")
	cookie, csrf := login(t, h)
	f := form(map[string]string{"csrf": csrf})
	r := httptest.NewRequest("POST", "http://127.0.0.1:8081/admin/servers/demo/check", strings.NewReader(f.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://127.0.0.1:8081")
	r.Header.Set("Accept", "application/json")
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 502 || !strings.Contains(w.Body.String(), "The saved internal route is not defined by the deployment") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestToolOperationProbeIsUnmeasured(t *testing.T) {
	h, s, defs := managementFixture(t)
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	conn, _ := catalog.FromSnapshot(snap, "test")
	hash, _ := readpolicy.OperationFingerprint(defs[0], catalog.ConnectionBinding(conn))
	w := request(h, "POST", "/admin/servers/test/tool-operation", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tool": {"read_a"}, "operation_kind": {"read"}, "contract_hash": {hash}}, cookie)
	if w.Code != 303 {
		t.Fatal(w.Code)
	}
	body := html.UnescapeString(request(h, "GET", "/admin/servers/test", nil, cookie).Body.String())
	if strings.Contains(body, "Connection checked via") || strings.Contains(body, "0.0 s") {
		t.Fatal("cached probe shown as a measured check")
	}
}

func TestSameHostRouteHint(t *testing.T) {
	setRoutes(t, "traefik=172.25.0.2:443,relay=[fd00::2]:443")
	h, s, _, _ := routeFixture(t, true, "")
	set := func(f func(c *config.Config)) {
		snap, _ := s.ReadSnapshot(context.Background())
		c := snap.Config
		f(c)
		if _, err := s.CompareAndSwap(context.Background(), snap.Revision, c, nil); err != nil {
			t.Fatal(err)
		}
	}
	add := func(id, u, route string) func(c *config.Config) {
		return func(c *config.Config) {
			c.HTTPSAllowlist = append(c.HTTPSAllowlist, u)
			c.Servers[id] = config.Server{URL: u, InternalRoute: route, Tools: map[string]config.Tool{}}
		}
	}
	hint := func() string {
		body := getPage(t, h, "/admin/servers/demo")
		if i := strings.Index(body, "data-route-hint>"); i >= 0 {
			return body[i+len("data-route-hint>") : i+strings.Index(body[i:], "</p>")]
		}
		return ""
	}
	if hint() != "" {
		t.Fatal("hint without other servers")
	}
	set(add("other", "https://MCP.Example.Test./other", "traefik"))
	if got := hint(); got != "Other servers on mcp.example.test use the internal route traefik. Compare routes to check this one." {
		t.Fatalf("single: %q", got)
	}
	set(add("third", "https://mcp.example.test/third", "relay"))
	set(add("fourth", "https://mcp.example.test/fourth", "traefik"))
	if got := hint(); got != "Other servers on mcp.example.test use the internal routes relay, traefik. Compare routes to check this one." {
		t.Fatalf("plural: %q", got)
	}
	// Exclusions.
	set(func(c *config.Config) {
		delete(c.Servers, "third")
		delete(c.Servers, "fourth")
		s := c.Servers["other"]
		s.InternalRoute = "gone"
		c.Servers["other"] = s
	})
	if hint() != "" {
		t.Fatal("undefined route name on the other server")
	}
	set(func(c *config.Config) {
		s := c.Servers["other"]
		s.InternalRoute = "traefik"
		s.URL = "https://elsewhere.example.test/x"
		c.HTTPSAllowlist = append(c.HTTPSAllowlist, s.URL)
		c.Servers["other"] = s
	})
	if hint() != "" {
		t.Fatal("different host")
	}
	set(func(c *config.Config) {
		s := c.Servers["demo"]
		s.InternalRoute = "traefik"
		c.Servers["demo"] = s
		o := c.Servers["other"]
		o.URL = routeEndpoint
		c.Servers["other"] = o
	})
	if hint() != "" {
		t.Fatal("server already has a route")
	}
	set(func(c *config.Config) { s := c.Servers["demo"]; s.InternalRoute = ""; c.Servers["demo"] = s })
	if got := hint(); got == "" {
		t.Fatal("same host, different path should hint")
	}
	setRoutes(t, "")
	if hint() != "" {
		t.Fatal("no routes defined")
	}
	// Only the server itself, and escaping.
	if sameHostHint(&config.Config{Servers: map[string]config.Server{"a": {URL: routeEndpoint, InternalRoute: "traefik"}}}, "a", config.Server{URL: routeEndpoint}, config.InternalRoutes{{Name: "traefik"}}) != "" {
		t.Fatal("self match")
	}
	cfg := &config.Config{Servers: map[string]config.Server{"b": {URL: routeEndpoint, InternalRoute: "t<b>"}}}
	text := sameHostHint(cfg, "a", config.Server{URL: routeEndpoint}, config.InternalRoutes{{Name: "t<b>"}})
	var sb strings.Builder
	template.Must(template.New("x").Parse("<p>{{.}}</p>")).Execute(&sb, text)
	if strings.Contains(sb.String(), "<b>") {
		t.Fatal("not escaped")
	}
}

// A tool operation that reuses the cached catalog must not hide a successful
// Check of the same connection, and must not keep one for another connection.
func TestToolOperationKeepsMeasuredCheck(t *testing.T) {
	for _, sameKey := range []bool{true, false} {
		h, s, defs := managementFixture(t)
		cookie, csrf := login(t, h)
		snap, _ := s.ReadSnapshot(context.Background())
		key, _ := connectionKey(snap, "test")
		if !sameKey {
			key[0] ^= 1
		}
		h.mu.Lock()
		h.probes["test"] = probe{revision: snap.Revision, key: key, at: time.Now().Add(-2 * time.Minute), took: 1500 * time.Millisecond}
		h.mu.Unlock()
		conn, _ := catalog.FromSnapshot(snap, "test")
		hash, _ := readpolicy.OperationFingerprint(defs[0], catalog.ConnectionBinding(conn))
		w := request(h, "POST", "/admin/servers/test/tool-operation", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tool": {"read_a"}, "operation_kind": {"read"}, "contract_hash": {hash}}, cookie)
		if w.Code != 303 {
			t.Fatal(w.Code)
		}
		body := html.UnescapeString(request(h, "GET", "/admin/servers/test", nil, cookie).Body.String())
		checked := strings.Contains(body, "Checked 2 min ago via public route · 1.5 s")
		if checked != sameKey || strings.Contains(body, "Not checked on the current route.") == sameKey {
			t.Fatalf("sameKey=%v checked=%v", sameKey, checked)
		}
	}
}
