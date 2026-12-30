package gateway

import (
	"net/http/httptest"
	"strings"
	"testing"

	"mcp-gateway/internal/config"
)

func TestOnlyAuthenticatedPostsMarkAClient(t *testing.T) {
	var none *SeenClients
	none.mark(nil, "demo")
	if none.Has("demo") {
		t.Fatal("nil recorder remembered a client")
	}
	seen := &SeenClients{}
	f := newFixture(t)
	verifier, token := accessFixture(t, map[string]string{"alice@example.net": "local"})
	h, err := (&Gateway{Path: f.path, PublicOrigin: "https://mcp.example.org", AccessOAuth: verifier, Seen: seen}).Handler()
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, path, header, value string) int {
		r := httptest.NewRequest(method, "http://mcp.example.org"+path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set(header, value)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	send("POST", "/mcp", "X-Unrelated", "x")
	send("POST", "/mcp", "Authorization", "Bearer synthetic-wrong-token-123456")
	send("GET", "/mcp", "Authorization", "Bearer "+clientToken)
	send("POST", "/mcp/oauth", "Cf-Access-Jwt-Assertion", token("unknown@example.net"))
	if seen.Has("local") {
		t.Fatal("marked without an authenticated POST")
	}
	for path, header := range map[string][2]string{"/mcp": {"Authorization", "Bearer " + clientToken}, "/mcp/oauth": {"Cf-Access-Jwt-Assertion", token("alice@example.net")}} {
		seen.ids.Clear()
		if code := send("POST", path, header[0], header[1]); code != 200 || !seen.Has("local") || seen.Has("other") {
			t.Fatal("authenticated client not recorded on", path, code)
		}
	}
}

func TestRequestWithoutToolsDoesNotMarkAClient(t *testing.T) {
	seen := &SeenClients{}
	c := &config.Config{RegistryVersion: 2, Servers: map[string]config.Server{"alpha": {Enabled: true, URL: "http://127.0.0.1:9/mcp", Tools: map[string]config.Tool{"read": {Enabled: true, AccessMode: "shared"}}}},
		Principals: map[string]config.Principal{"new": {AccessPolicy: config.Restricted, ToolAllowlist: map[string][]string{}}}}
	seen.mark(c, "new")
	if seen.Has("new") {
		t.Fatal("client without tools recorded")
	}
	c.Principals["new"] = config.Principal{AccessPolicy: config.Restricted, ToolAllowlist: map[string][]string{"alpha": {"read"}}}
	seen.mark(c, "new")
	if !seen.Has("new") {
		t.Fatal("client with a tool not recorded")
	}
}
