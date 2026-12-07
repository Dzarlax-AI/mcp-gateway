package config

import "testing"

func TestSharedAccessModeValidation(t *testing.T) {
	t.Setenv("SIMPLE_TOKEN", "synthetic-client-token-12345")
	c := &Config{RegistryVersion: 2,
		Servers: map[string]Server{"s": {URL: "http://127.0.0.1:9876/mcp", Enabled: false, Tools: map[string]Tool{"read": {Enabled: true, AccessMode: "shared"}, "write": {Enabled: false, AccessMode: "shared"}}}}, Principals: map[string]Principal{"codex": {ToolAllowlist: map[string][]string{}, AccessPolicy: "legacy_shared",
			TokenEnv: "SIMPLE_TOKEN", Grants: map[string]map[string]Grant{}}}}
	if c.Validate() != nil {
		t.Fatal("invalid shared config")
	}
	srv := c.Servers["s"]
	srv.Tools["read"] = Tool{AccessMode: "wildcard"}
	c.Servers["s"] = srv
	if c.Validate() == nil {
		t.Fatal("unknown access mode accepted")
	}
}
