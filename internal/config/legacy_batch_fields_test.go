package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLegacyBatchReadFieldsAreToleratedAndDropped(t *testing.T) {
	t.Setenv("LEGACY_BATCH_TOKEN", "synthetic-legacy-client-token")
	doc := `{"principals":{"p":{"access_policy":"legacy_shared","grants":{},"token_env":"LEGACY_BATCH_TOKEN","tool_allowlist":{}}},"registry_version":2,"servers":{"s":{"batch_read_enabled":true,"batch_read_endpoint":"http://127.0.0.1:18081/mcp","batch_read_profile":"calendar-mcp-v1","enabled":true,"tools":{},"url":"http://127.0.0.1:18081/mcp"}}}`
	c, err := Decode([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	s := c.Servers["s"]
	if s.BatchReadEnabled || s.BatchReadProfile != "" || s.BatchReadEndpoint != "" {
		t.Fatalf("legacy fields kept: %+v", s)
	}
	out, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "batch_read_") {
		t.Fatalf("legacy fields written back: %s", out)
	}
	// Unknown fields stay rejected, and inconsistent legacy values are no longer validated.
	if _, err := Decode([]byte(strings.Replace(doc, `"enabled":true,"tools"`, `"enabled":true,"batch_read_extra":1,"tools"`, 1))); err == nil {
		t.Fatal("unknown field accepted")
	}
	if _, err := Decode([]byte(strings.Replace(doc, `"calendar-mcp-v1"`, `"unknown-profile"`, 1))); err != nil {
		t.Fatal(err)
	}
}
