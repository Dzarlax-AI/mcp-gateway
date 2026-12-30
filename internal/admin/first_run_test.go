package admin

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"mcp-gateway/internal/config"
)

// A failed check saves nothing, so the page must stay editable and say so in a way
// a proxy's own 502 cannot imitate.
func TestFailedCheckIsMarkedNotSaved(t *testing.T) {
	h, s, _ := managementFixture(t) // unreachable endpoint
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	id := ""
	for id = range snap.Config.Servers {
		break
	}
	form := url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}}
	w := request(h, "POST", "/admin/servers/"+id+"/check", form, cookie)
	if w.Code != 502 || w.Header().Get(notSavedHeader) != "true" || !strings.Contains(w.Body.String(), `data-uncertain="false"`) {
		t.Fatal("failed check locks the page", w.Code, w.Header())
	}
	form.Set("revision", "999")
	w = request(h, "POST", "/admin/servers/"+id+"/check", form, cookie)
	if w.Code != 409 || w.Header().Get(notSavedHeader) != "" {
		t.Fatal("conflict marked as not saved", w.Code)
	}
}

func TestClientSetupIsShownWithTheKey(t *testing.T) {
	h, s := adminFixture(t)
	h.mcpEndpoint = "http://127.0.0.1:8080/mcp"
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(context.Background())
	w := request(h, "POST", "/admin/connection/keys/create", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "name": {"Laptop"}}, cookie)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	snap, _ = s.ReadSnapshot(context.Background())
	id := ""
	for key, p := range snap.Config.Principals {
		if p.Key != nil && p.Key.Name == "Laptop" {
			id = key
		}
	}
	page := func() string {
		return request(h, "GET", "/admin/connection/permissions/"+id, nil, cookie).Body.String()
	}
	body := page()
	if !strings.Contains(body, "data-setup-ready hidden") || strings.Contains(body, "data-setup-pending hidden") {
		t.Fatal("new client is not told to choose tools")
	}
	if !strings.Contains(body, "data-client-setup open") || strings.Count(body, `data-copy-key="`+id+`"`) != 1 || strings.Count(body, `id="codex-command"`) != 1 || strings.Contains(body, "mgw_"+strings.Repeat("a", 43)) {
		t.Fatal("new client has no single open setup panel")
	}
	c := clone(snap.Config)
	c.Servers["alpha"] = config.Server{URL: "http://127.0.0.1:9999/mcp", Tools: map[string]config.Tool{"read": {AccessMode: "shared"}}}
	p := c.Principals[id]
	p.ToolAllowlist = map[string][]string{"alpha": {"read"}}
	c.Principals[id] = p
	if _, err := s.CompareAndSwap(context.Background(), snap.Revision, c, nil); err != nil {
		t.Fatal(err)
	}
	if body = page(); strings.Contains(body, "data-client-setup open") || !strings.Contains(body, "data-client-setup") {
		t.Fatal("setup stays open for a configured client")
	}
	if list := request(h, "GET", "/admin/connection", nil, cookie).Body.String(); strings.Count(list, `id="codex-command"`) != 1 {
		t.Fatal("guides missing without a selected client")
	}
}
