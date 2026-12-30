package admin

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"mcp-gateway/internal/config"
)

func TestSetupGuideFollowsTheRegistry(t *testing.T) {
	h, s := adminFixture(t)
	h.batchClassified = true
	seen := map[string]bool{}
	h.clientSeen = func(id string) bool { return seen[id] }
	cookie, _ := login(t, h)
	guide := func() string {
		w := request(h, "GET", "/admin/setup", nil, cookie)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		return w.Body.String()
	}
	change := func(edit func(*config.Config)) {
		t.Helper()
		snap, _ := s.ReadSnapshot(context.Background())
		c := clone(snap.Config)
		edit(c)
		if _, err := s.CompareAndSwap(context.Background(), snap.Revision, c, nil); err != nil {
			t.Fatal(err)
		}
	}
	want := func(parts ...string) {
		t.Helper()
		body := guide()
		for _, part := range parts {
			if !strings.Contains(body, part) {
				t.Fatalf("missing %q in %s", part, body)
			}
		}
	}
	// The fixture's own client uses shared access; make it a restricted one.
	change(func(c *config.Config) {
		p := c.Principals["codex"]
		p.AccessPolicy = config.Restricted
		c.Principals["codex"] = p
	})
	want("step 1 of 4", "#add-server")
	change(func(c *config.Config) {
		c.Servers["alpha"] = config.Server{URL: "http://127.0.0.1:9999/mcp", Tools: map[string]config.Tool{}}
	})
	want("step 2 of 4", "Press Check", "/admin/servers/alpha")
	link := `href="/admin/servers/alpha">Open alpha`
	if body := request(h, "GET", "/admin/servers/alpha", nil, cookie).Body.String(); strings.Contains(body, link) {
		t.Fatal("guide links to its own page")
	}
	if body := request(h, "GET", "/admin/setup?page=%2Fadmin%2Fservers%2Falpha", nil, cookie).Body.String(); strings.Contains(body, link) {
		t.Fatal("refreshed guide links to its own page")
	}
	want(link)
	change(func(c *config.Config) {
		server := c.Servers["alpha"]
		server.Tools = map[string]config.Tool{"read": {AccessMode: "shared"}}
		c.Servers["alpha"] = server
	})
	want("step 2 of 4", "switch on the server")
	change(func(c *config.Config) {
		server := c.Servers["alpha"]
		server.Enabled = true
		server.Tools = map[string]config.Tool{"read": {AccessMode: "shared", Enabled: true}}
		c.Servers["alpha"] = server
	})
	want("step 3 of 4", "Create a client", `/admin/connection"`)

	key := func(created time.Time, tools ...string) config.Principal {
		p := config.Principal{AccessPolicy: config.Restricted, ToolAllowlist: map[string][]string{}, TokenHash: config.TokenDigest("mgw_" + strings.Repeat("b", 43)),
			Key: &config.ClientKey{Name: "Laptop", Prefix: "mgw_bbbbbbbb", CreatedAt: created.UTC().Format(time.RFC3339)}}
		if len(tools) > 0 {
			p.ToolAllowlist["alpha"] = tools
		}
		return p
	}
	change(func(c *config.Config) { c.Principals["key_new"] = key(time.Now()) })
	want("step 3 of 4", "Choose the tools Laptop may use", "/admin/connection/permissions/key_new")
	if body := request(h, "GET", "/admin/connection/permissions/key_new", nil, cookie).Body.String(); strings.Contains(body, ">Open Laptop</a>") {
		t.Fatal("guide links to its own page")
	}
	change(func(c *config.Config) { c.Principals["key_new"] = key(time.Now(), "read") })
	want("step 4 of 4", "first request", "/admin/connection/permissions/key_new")
	for _, path := range []string{"/admin/servers", "/admin/servers/alpha", "/admin/connection", "/admin/connection/permissions/key_new"} {
		if body := request(h, "GET", path, nil, cookie).Body.String(); strings.Count(body, "data-setup-guide") != 1 || !strings.Contains(body, "/admin/setup.js") {
			t.Fatal("guide missing on", path)
		}
	}

	// A request from a client without tools does not finish the setup.
	seen["codex"] = true
	want("step 4 of 4")
	seen["key_new"] = true
	want("Setup complete", `data-complete="true"`)
	for _, path := range []string{"/admin/servers", "/admin/connection"} {
		if body := request(h, "GET", path, nil, cookie).Body.String(); strings.Contains(body, "data-setup-guide") || strings.Contains(body, "/admin/setup.js") {
			t.Fatal("finished guide shown on", path)
		}
	}

	// After a restart nothing was seen yet; an established client still counts.
	seen = map[string]bool{}
	want("step 4 of 4")
	change(func(c *config.Config) { c.Principals["key_new"] = key(time.Now().Add(-48*time.Hour), "read") })
	want("Setup complete")
}

func TestSetupGuideNeedsASession(t *testing.T) {
	h, _ := adminFixture(t)
	if w := request(h, "GET", "/admin/setup", nil); w.Code != 303 || strings.Contains(w.Body.String(), "data-setup-guide") {
		t.Fatal("guide served without a session", w.Code)
	}
}

func TestDemoServerIsAddedInOneStep(t *testing.T) {
	h, s := adminFixture(t)
	h.batchClassified = true
	cookie, csrf := login(t, h)
	if body := request(h, "GET", "/admin/servers", nil, cookie).Body.String(); strings.Contains(body, "Add the demo server") {
		t.Fatal("demo offered without a demo server")
	}
	h.demoURL = "http://127.0.0.1:8081/mcp"
	body := request(h, "GET", "/admin/servers", nil, cookie).Body.String()
	_, form, found := strings.Cut(body, `action="/admin/servers/create"><input`)
	if !found || !strings.Contains(body, "Add the demo server") {
		t.Fatal("demo server not offered")
	}
	form, _, _ = strings.Cut(form, "</form>")
	values := url.Values{}
	for _, field := range strings.Split(form, `name="`)[1:] {
		name, rest, _ := strings.Cut(field, `"`)
		_, rest, _ = strings.Cut(rest, `value="`)
		values.Set(name, rest[:strings.Index(rest, `"`)])
	}
	snap, _ := s.ReadSnapshot(context.Background())
	if values.Get("csrf") != csrf || values.Get("revision") != fmt.Sprint(snap.Revision) {
		t.Fatal("stale demo form", values)
	}
	if w := request(h, "POST", "/admin/servers/create", values, cookie); w.Code != 303 {
		t.Fatal(w.Code, w.Body.String())
	}
	snap, _ = s.ReadSnapshot(context.Background())
	server, ok := snap.Config.Servers[demoServerID]
	if !ok || server.Enabled || server.URL != h.demoURL || server.TokenRef != "" || !strings.Contains(server.Description, "echo") {
		t.Fatal("demo server saved incorrectly", server)
	}
	if body = request(h, "GET", "/admin/setup", nil, cookie).Body.String(); strings.Contains(body, "Add the demo server") {
		t.Fatal("demo offered twice")
	}
}

func TestDemoURLMustBeLoopback(t *testing.T) {
	_, s := adminFixture(t)
	for _, raw := range []string{"https://example.com/mcp", "http://192.0.2.1/mcp", "http://localhost:8081/mcp", "x"} {
		if _, err := New(s, Options{Token: adminToken, Origin: "http://127.0.0.1:8081", DemoURL: raw}); err == nil {
			t.Fatal("accepted", raw)
		}
	}
}

// A client from the environment has no age, so granting it a tool is not enough.
func TestEnvironmentClientMustSendARequest(t *testing.T) {
	h, s := adminFixture(t)
	snap, _ := s.ReadSnapshot(context.Background())
	c := clone(snap.Config)
	c.Servers["alpha"] = config.Server{Enabled: true, URL: "http://127.0.0.1:9999/mcp", Tools: map[string]config.Tool{"read": {AccessMode: "shared", Enabled: true}}}
	snap, err := s.CompareAndSwap(context.Background(), snap.Revision, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v := h.setupView(snap, ""); v.Complete() || v.Current != 3 {
		t.Fatal("unseen environment client finished the setup", v.Current)
	}
	h.clientSeen = func(id string) bool { return id == "codex" }
	if !h.setupView(snap, "").Complete() {
		t.Fatal("seen environment client ignored")
	}
}

// Without read batches there are no server pages to link to.
func TestSetupLinkWithoutServerPages(t *testing.T) {
	h, s := adminFixture(t)
	cookie, _ := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	c := clone(snap.Config)
	c.Servers["alpha"] = config.Server{URL: "http://127.0.0.1:9999/mcp", Tools: map[string]config.Tool{}}
	snap, err := s.CompareAndSwap(context.Background(), snap.Revision, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, classified := range []bool{false, true} {
		h.batchClassified = classified
		v := h.setupView(snap, "")
		if w := request(h, "GET", v.Link, nil, cookie); v.Current != 1 || w.Code != 200 {
			t.Fatal("guide links to a missing page", v.Link, w.Code)
		}
	}
}
