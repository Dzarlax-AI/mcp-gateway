package catalog

import (
	"crypto/sha256"
	"encoding/json"
	"testing"

	"mcp-gateway/internal/config"
)

func TestNodeTrustFieldsChangeBindingOnlyWhenSet(t *testing.T) {
	base := Connection{ID: "mac", Server: config.Server{URL: "https://node.example.test/mcp", TokenRef: "mac", AuthHeader: "x-api-key"}, Token: "synthetic-upstream-token", Allowlist: []string{"https://node.example.test/mcp"}}
	// Golden value: servers without the new fields must keep their existing binding.
	legacy := struct {
		ID, URL, Header, Source, Token string
		Allowlist                      []string
	}{"mac", base.Server.URL, "x-api-key", "mac\x00", "synthetic-upstream-token", base.Allowlist}
	raw, _ := json.Marshal(legacy)
	if Fingerprint(base) != sha256.Sum256(raw) {
		t.Fatal("fingerprint of a server without node fields changed")
	}
	b0 := ConnectionBinding(base)
	pinned := base
	pinned.Server.TLSServerSPKISHA256 = "aa" + b0[:62]
	pinned.Server.TLSClientAuth = true
	repinned := pinned
	repinned.Server.TLSServerSPKISHA256 = "bb" + b0[:62]
	noClient := pinned
	noClient.Server.TLSClientAuth = false
	set := map[string]bool{b0: true, ConnectionBinding(pinned): true, ConnectionBinding(repinned): true, ConnectionBinding(noClient): true}
	if len(set) != 4 {
		t.Fatal("pin or client auth did not change the binding")
	}
	if Fingerprint(base) != Fingerprint(Connection{ID: "mac", Server: config.Server{URL: base.Server.URL, TokenRef: "mac", AuthHeader: "x-api-key"}, Token: base.Token, Allowlist: base.Allowlist}) {
		t.Fatal("binding unstable")
	}
}
