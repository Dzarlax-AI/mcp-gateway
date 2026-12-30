package main

import (
	"strings"
	"testing"
)

func TestDemoServerRefusesUnsafeSettings(t *testing.T) {
	for _, tc := range []struct{ mode, addr, token, want string }{
		{"server", "0.0.0.0:0", "", "loopback"},
		{"server", "0.0.0.0:0", "synthetic-demo-token-123456", "loopback"},
		{"server", "127.0.0.1:0", "short", "at least 16"},
		{"client", "", "", "at least 16"},
	} {
		t.Setenv("DEMO_UPSTREAM_TOKEN", tc.token)
		t.Setenv("GATEWAY_DEMO_TOKEN", tc.token)
		if err := run(tc.mode, "http://127.0.0.1:1/mcp", tc.addr); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatal(tc, err)
		}
	}
}
