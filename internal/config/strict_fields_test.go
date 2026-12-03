package config

import (
	"errors"
	"strings"
	"testing"
)

const strictBase = `{"principals":{"local":{"access_policy":"legacy_shared","grants":{},"token_env":"TEST_STRICT_TOKEN","tool_allowlist":{}}},"registry_version":2,"servers":{"demo":{"tools":{"echo":{}},"url":"http://127.0.0.1:8081/mcp"}}}`

func TestDecodeFieldNameCase(t *testing.T) {
	t.Setenv("TEST_STRICT_TOKEN", "client-token-long-enough")
	if _, e := Decode([]byte(strictBase)); e != nil {
		t.Fatal(e)
	}
	for name, raw := range map[string]string{
		"principal field":  strings.Replace(strictBase, `"access_policy"`, `"Access_Policy"`, 1),
		"server field":     strings.Replace(strictBase, `"url"`, `"URL"`, 1),
		"tool field":       strings.Replace(strictBase, `"echo":{}`, `"echo":{"Enabled":true}`, 1),
		"top level field":  strings.Replace(strictBase, `"servers"`, `"Servers"`, 1),
		"grant field":      strings.Replace(strictBase, `"grants":{}`, `"grants":{"demo":{"echo":{"Allowed_Arguments":[]}}}`, 1),
		"case-fold dup":    strings.Replace(strictBase, `"access_policy":"legacy_shared"`, `"access_policy":"legacy_shared","ACCESS_POLICY":"restricted"`, 1),
		"override by case": strings.Replace(strictBase, `"access_policy":"legacy_shared"`, `"Access_Policy":"restricted"`, 1),
	} {
		if _, e := Decode([]byte(raw)); !errors.Is(e, ErrConfig) {
			t.Fatalf("%s: %v", name, e)
		}
	}
}
func TestDecodeMapKeysStayCaseSensitive(t *testing.T) {
	t.Setenv("TEST_STRICT_TOKEN", "client-token-long-enough")
	raw := strings.Replace(strictBase, `"servers":{"demo":{"tools":{"echo":{}},"url":"http://127.0.0.1:8081/mcp"}}`,
		`"servers":{"Demo":{"tools":{"Echo":{},"echo":{}},"url":"http://127.0.0.1:8081/mcp"},"demo":{"tools":{"echo":{}},"url":"http://127.0.0.1:8081/mcp"}}`, 1)
	c, e := Decode([]byte(raw))
	if e != nil {
		t.Fatal(e)
	}
	if len(c.Servers) != 2 || len(c.Servers["Demo"].Tools) != 2 {
		t.Fatal("case-distinct keys lost")
	}
}
func TestServerIDReservedNamespace(t *testing.T) {
	t.Setenv("TEST_STRICT_TOKEN", "client-token-long-enough")
	raw := strings.Replace(strictBase, `"servers":{"demo"`, `"servers":{"client-key:x"`, 1)
	if _, e := Decode([]byte(raw)); !errors.Is(e, ErrConfig) {
		t.Fatal("reserved server id accepted", e)
	}
	if ValidServerID("client-key:x") || !ValidServerID("client-keys") || !ValidServerID("a:client-key:x") {
		t.Fatal("ValidServerID")
	}
}
