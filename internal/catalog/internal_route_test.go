package catalog

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp-gateway/internal/config"
	"mcp-gateway/internal/readpolicy"
)

// An internal route changes only where the connection is dialed; the certificate-
// verified endpoint host stays the identity. Route changes therefore keep cached
// tools and manual-read approvals valid (plan decision B0). Any future route mode
// without TLS verification must be added to Fingerprint instead.
func TestInternalRouteDoesNotChangeConnectionBinding(t *testing.T) {
	base := Connection{ID: "mail", Server: config.Server{URL: "https://mcp.example.test/mail/mcp", AuthHeader: "x-api-key", TokenRef: "mail"}, Token: "synthetic-upstream-token", Allowlist: []string{"https://mcp.example.test/mail/mcp"}}
	routed := base
	routed.Server.InternalRoute = "traefik"
	other := base
	other.Server.InternalRoute = "relay"
	if Fingerprint(base) != Fingerprint(routed) || ConnectionBinding(routed) != ConnectionBinding(other) {
		t.Fatal("internal route changed the connection binding")
	}
	tool := &mcp.Tool{Name: "search", InputSchema: map[string]any{"type": "object"}}
	hash, err := readpolicy.OperationFingerprint(tool, ConnectionBinding(base))
	if err != nil {
		t.Fatal(err)
	}
	if d := readpolicy.ClassifyOperation("read", hash, tool, ConnectionBinding(routed)); d.Reason != "manual_read" {
		t.Fatalf("manual read became %q after a route change", d.Reason)
	}
	// Control: an endpoint change still invalidates the approval.
	moved := routed
	moved.Server.URL = "https://mcp.example.test/other/mcp"
	if d := readpolicy.ClassifyOperation("read", hash, tool, ConnectionBinding(moved)); d.Reason != "manual_read_stale" {
		t.Fatalf("endpoint change kept approval: %q", d.Reason)
	}
}
