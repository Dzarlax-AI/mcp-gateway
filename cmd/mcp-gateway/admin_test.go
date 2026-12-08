package main

import (
	"strings"
	"testing"
)

func TestAdminBindRequiresExplicitHTTPS(t *testing.T) {
	for _, x := range [][2]string{{"127.0.0.1:8081", "http://127.0.0.1:8081"}, {"0.0.0.0:8081", "https://mcp.example.com"}} {
		if e := validateAdminListen(x[0], x[1]); e != nil {
			t.Fatal(e)
		}
	}
	for _, x := range [][2]string{{"0.0.0.0:8081", "http://example.com"}, {"127.0.0.1:8081", "http://evil.example"}, {"127.0.0.1:8081", "http://127.0.0.1:8081/?token=x"}, {"localhost:8081", "https://mcp.example.com"}} {
		if e := validateAdminListen(x[0], x[1]); e == nil {
			t.Fatal("unsafe admin bind", x)
		}
	}
}

func TestAdminLegacyAuthEnvironment(t *testing.T) {
	for _, name := range []string{"GATEWAY_ADMIN_TRUSTED_PROXY_CIDRS", "GATEWAY_ADMIN_ALLOWED_USERS", "GATEWAY_ADMIN_ALLOWED_GROUPS"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GATEWAY_ADMIN_AUTH_MODE", "cloudflare")
			t.Setenv(name, "secret-value-123")
			_, err := adminOptions("https://mcp.example.com")
			if err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "secret-value-123") {
				t.Fatal("non-empty legacy variable must fail without echoing its value", err)
			}
		})
	}
	for _, mode := range []string{"", "token", "cloudflare"} {
		t.Run("empty/"+mode, func(t *testing.T) {
			t.Setenv("GATEWAY_ADMIN_AUTH_MODE", mode)
			t.Setenv("GATEWAY_ADMIN_TRUSTED_PROXY_CIDRS", "")
			t.Setenv("GATEWAY_ADMIN_ALLOWED_USERS", "")
			t.Setenv("GATEWAY_ADMIN_ALLOWED_GROUPS", "")
			o, err := adminOptions("https://mcp.example.com")
			if err != nil || o.AuthMode != mode {
				t.Fatal("empty legacy variables must be ignored", err)
			}
		})
	}
}

func TestRemovedAdminSettingsWithoutAdminListener(t *testing.T) {
	t.Setenv("GATEWAY_ADMIN_ADDR", "")
	t.Setenv("GATEWAY_ADMIN_AUTH_MODE", "authentik")
	if err := removedAdminSettings(); err == nil || !strings.Contains(err.Error(), "authentik") {
		t.Fatal("authentik mode must be rejected without an admin listener", err)
	}
	t.Setenv("GATEWAY_ADMIN_AUTH_MODE", "")
	t.Setenv("GATEWAY_ADMIN_ALLOWED_USERS", "secret-value-123")
	if err := removedAdminSettings(); err == nil || !strings.Contains(err.Error(), "GATEWAY_ADMIN_ALLOWED_USERS") || strings.Contains(err.Error(), "secret-value-123") {
		t.Fatal("non-empty legacy variable must be rejected without an admin listener", err)
	}
	t.Setenv("GATEWAY_ADMIN_ALLOWED_USERS", "")
	if err := removedAdminSettings(); err != nil {
		t.Fatal("empty legacy variables must be ignored", err)
	}
	// run() checks removed settings before anything else.
	t.Setenv("GATEWAY_ADMIN_AUTH_MODE", "authentik")
	if err := run(); err == nil || !strings.Contains(err.Error(), "authentik") {
		t.Fatal("startup must fail before any listener or storage", err)
	}
}

func TestAdminAccessEnvironment(t *testing.T) {
	t.Setenv("GATEWAY_ADMIN_AUTH_MODE", "cloudflare")
	t.Setenv("GATEWAY_ADMIN_ACCESS_ISSUER", "https://issuer.example.org")
	t.Setenv("GATEWAY_ADMIN_ACCESS_AUD", "admin-aud")
	t.Setenv("GATEWAY_ADMIN_ACCESS_ALLOWED_EMAILS", "alice@example.net,bob@example.net")
	t.Setenv("GATEWAY_MCP_ACCESS_AUD", "mcp-aud")
	o, err := adminOptions("https://mcp.example.com")
	if err != nil || o.AuthMode != "cloudflare" || o.AccessIssuer != "https://issuer.example.org" || o.AccessAudience != "admin-aud" || len(o.AccessEmails) != 2 {
		t.Fatal("admin Access env contract")
	}
	t.Setenv("GATEWAY_ADMIN_ACCESS_ALLOWED_EMAILS", "alice@example.net,")
	if o, _ = adminOptions("https://mcp.example.com"); len(o.AccessEmails) != 2 || o.AccessEmails[1] != "" {
		t.Fatal("empty entry must reach validation")
	}
}
