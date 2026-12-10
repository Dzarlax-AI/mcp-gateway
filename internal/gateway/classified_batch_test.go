package gateway

import (
	"context"
	"encoding/json"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp-gateway/internal/audit"
	"mcp-gateway/internal/catalog"
	"mcp-gateway/internal/config"
	"mcp-gateway/internal/readpolicy"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func classifiedFixture(t *testing.T) *connectorFixture {
	f := newConnectorFixture(t, "sqlite", filepath.Join(t.TempDir(), "classified.db"))
	f.g.ReadBatch = NewReadBatchExecutor()
	f.change(t, func(c *config.Config) {
		c.Servers["ha"] = config.Server{Enabled: true, URL: f.url, Tools: map[string]config.Tool{}}
	})
	return f
}
func addClassifiedTool(t *testing.T, f *connectorFixture, name string, read bool) *mcp.Tool {
	tool := &mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object", "additionalProperties": true}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: read}}
	f.upstream.AddTool(tool, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		f.calls.Add(1)
		return result(map[string]any{"ok": true}), nil
	})
	f.change(t, func(c *config.Config) {
		srv := c.Servers["ha"]
		srv.Tools[name] = config.Tool{Enabled: true, AccessMode: "shared"}
		c.Servers["ha"] = srv
	})
	return tool
}
func TestClassifiedBatchEligibilityAndRevocation(t *testing.T) {
	f := classifiedFixture(t)
	read := addClassifiedTool(t, f, "arbitrary_reader", true)
	unknown := addClassifiedTool(t, f, "arbitrary_operation", false)
	f.publish(t)
	if !f.batch(t, read.Name, 2) || f.calls.Load() != 2 {
		t.Fatal("annotated read not batched")
	}
	if f.batch(t, unknown.Name, 1) || f.calls.Load() != 2 {
		t.Fatal("unknown dispatched")
	}
	f.change(t, func(c *config.Config) {
		srv := c.Servers["ha"]
		x := srv.Tools[read.Name]
		x.OperationKind = "write"
		srv.Tools[read.Name] = x
		c.Servers["ha"] = srv
	})
	if f.batch(t, read.Name, 1) {
		t.Fatal("manual write did not override annotation")
	}
	snapshot, _ := f.db.ReadSnapshot(context.Background())
	connection, _ := catalog.FromSnapshot(snapshot, "ha")
	hash, _ := readpolicy.OperationFingerprint(unknown, catalog.ConnectionBinding(connection))
	f.change(t, func(c *config.Config) {
		srv := c.Servers["ha"]
		x := srv.Tools[unknown.Name]
		x.OperationKind = "read"
		x.OperationContractHash = hash
		srv.Tools[unknown.Name] = x
		c.Servers["ha"] = srv
	})
	if !f.batch(t, unknown.Name, 1) {
		t.Fatal("manual read denied")
	}
	changed := *unknown
	changed.InputSchema = map[string]any{"type": "object", "properties": map[string]any{"new": map[string]any{"type": "string"}}}
	f.upstream.AddTool(&changed, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		f.calls.Add(1)
		return result(nil), nil
	})
	f.publish(t)
	before := f.calls.Load()
	if f.batch(t, unknown.Name, 1) || f.calls.Load() != before {
		t.Fatal("stale manual read dispatched")
	}
}
func TestClassifiedBatchRechecksTypeAfterInitialize(t *testing.T) {
	for _, kind := range []string{"type", "tool", "server", "principal"} {
		t.Run(kind, func(t *testing.T) {
			f := classifiedFixture(t)
			tool := addClassifiedTool(t, f, "read_then_revoked", true)
			f.publish(t)
			f.initializeHook.Store(&initializeHook{fn: func() {
				f.change(t, func(c *config.Config) {
					srv := c.Servers["ha"]
					x := srv.Tools[tool.Name]
					switch kind {
					case "type":
						x.OperationKind = "write"
					case "tool":
						x.Enabled = false
					case "server":
						srv.Enabled = false
					case "principal":
						p := c.Principals["client"]
						p.AccessPolicy = config.Restricted
						p.ToolAllowlist = map[string][]string{}
						c.Principals["client"] = p
					}
					srv.Tools[tool.Name] = x
					c.Servers["ha"] = srv
				})
			}})
			if f.batch(t, tool.Name, 1) || f.calls.Load() != 0 {
				t.Fatal("revocation during initialize dispatched", kind)
			}
		})
	}
}
func TestClassifiedBatchUsesStandardInputSchemaAndMetadata(t *testing.T) {
	f := classifiedFixture(t)
	tool := addClassifiedTool(t, f, "dynamic_read", true)
	f.publish(t)
	r := f.call(t, "invoke_read_batch", map[string]any{"operations": []map[string]any{{"id": "one", "server_id": "ha", "tool_name": tool.Name, "arguments": map[string]any{"additional": "permitted"}}}})
	b, _ := json.Marshal(r.StructuredContent)
	var v struct{ Complete bool }
	json.Unmarshal(b, &v)
	if !v.Complete {
		t.Fatalf("standard schema rejected declared additional properties: %s", b)
	}
	r = f.call(t, "discover_tools", map[string]any{"server_id": "ha"})
	b, _ = json.Marshal(r.StructuredContent)
	var listing struct {
		Tools []struct {
			OperationKind string `json:"operation_kind"`
			Allowed       bool   `json:"batch_read_allowed"`
		}
	}
	if json.Unmarshal(b, &listing) != nil || len(listing.Tools) != 1 {
		t.Fatalf("metadata %s", b)
	}
	found := false
	for _, x := range listing.Tools {
		if x.OperationKind == "read" && x.Allowed {
			found = true
		}
	}
	if !found {
		t.Fatalf("classified metadata missing: %s", b)
	}
}

// batchStatuses runs one batch of single-argument reads and returns item statuses and complete.
func (f *connectorFixture) batchStatuses(t *testing.T, ops []map[string]any) (bool, []string, []bool) {
	t.Helper()
	r := f.call(t, "invoke_read_batch", map[string]any{"operations": ops})
	b, _ := json.Marshal(r.StructuredContent)
	var v struct {
		Complete bool
		Results  []struct {
			Status     string
			Dispatched bool
		}
	}
	if json.Unmarshal(b, &v) != nil || len(v.Results) != len(ops) {
		t.Fatalf("batch result %s", b)
	}
	statuses, dispatched := []string{}, []bool{}
	for _, x := range v.Results {
		statuses = append(statuses, x.Status)
		dispatched = append(dispatched, x.Dispatched)
	}
	return v.Complete, statuses, dispatched
}

// Pins the F7 rule from docs/deployment/classified-batch.md: a tool classified as read
// (automatic via readOnlyHint, or manual) is batchable and its arguments are validated
// only by the upstream input schema. A non-read tool is never batchable.
func TestClassifiedBatchReadArgumentsValidatedOnlyByUpstreamSchema(t *testing.T) {
	f := classifiedFixture(t)
	auto := addClassifiedTool(t, f, "auto_read", true)
	manual := addClassifiedTool(t, f, "manual_read", false)
	write := addClassifiedTool(t, f, "plain_write", false)
	f.publish(t)
	snapshot, _ := f.db.ReadSnapshot(context.Background())
	connection, _ := catalog.FromSnapshot(snapshot, "ha")
	hash, _ := readpolicy.OperationFingerprint(manual, catalog.ConnectionBinding(connection))
	f.change(t, func(c *config.Config) {
		srv := c.Servers["ha"]
		x := srv.Tools[manual.Name]
		x.OperationKind, x.OperationContractHash = "read", hash
		srv.Tools[manual.Name] = x
		c.Servers["ha"] = srv
	})
	f.publish(t)
	extra := map[string]any{"undeclared_extra": "value"}
	op := func(id, tool string) map[string]any {
		return map[string]any{"id": id, "server_id": "ha", "tool_name": tool, "arguments": extra}
	}
	before := f.calls.Load()
	complete, statuses, dispatched := f.batchStatuses(t, []map[string]any{op("a", auto.Name), op("m", manual.Name)})
	if !complete || statuses[0] != "ok" || statuses[1] != "ok" || !dispatched[0] || !dispatched[1] || f.calls.Load() != before+2 {
		t.Fatalf("read with schema-permitted extra argument not dispatched: %v %v", statuses, dispatched)
	}
	before = f.calls.Load()
	complete, statuses, dispatched = f.batchStatuses(t, []map[string]any{op("w", write.Name)})
	if complete || statuses[0] == "ok" || dispatched[0] || f.calls.Load() != before {
		t.Fatalf("non-read tool dispatched in batch: %v", statuses)
	}
}

func TestBatchRequestAuditOutcomeFromItems(t *testing.T) {
	f := classifiedFixture(t)
	read := addClassifiedTool(t, f, "audited_read", true)
	write := addClassifiedTool(t, f, "audited_write", false)
	big := &mcp.Tool{Name: "audited_big", InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}
	f.upstream.AddTool(big, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("x", 100<<10)}}}, nil
	})
	f.change(t, func(c *config.Config) {
		srv := c.Servers["ha"]
		srv.Tools[big.Name] = config.Tool{Enabled: true, AccessMode: "shared"}
		c.Servers["ha"] = srv
	})
	f.publish(t)
	dir := filepath.Join(t.TempDir(), "audit")
	sink, err := audit.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.g.Audit = sink
	op := func(id, tool string) map[string]any {
		return map[string]any{"id": id, "server_id": "ha", "tool_name": tool, "arguments": map[string]any{}}
	}
	f.batchStatuses(t, []map[string]any{op("a", read.Name)})
	f.batchStatuses(t, []map[string]any{op("a", read.Name), op("b", write.Name)})
	f.batchStatuses(t, []map[string]any{op("a", write.Name)})
	f.batchStatuses(t, []map[string]any{op("a", big.Name)})
	entries, _ := os.ReadDir(dir)
	type rec struct {
		Kind, Outcome, Reason, Decision string
		Dispatched                      bool
	}
	var got []rec
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var r rec
			if json.Unmarshal([]byte(line), &r) == nil && r.Kind == "batch_request" {
				got = append(got, r)
			}
		}
	}
	want := []rec{{"batch_request", "ok", "completed", "allow", true}, {"batch_request", "partial", "items_failed", "allow", true}, {"batch_request", "failed", "items_failed", "allow", false}, {"batch_request", "ok", "results_omitted", "allow", true}}
	if len(got) != len(want) {
		t.Fatalf("events %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("event %d: got %v want %v", i, got[i], want[i])
		}
	}
}

// Regression: adding another server (which appends its endpoint to the
// registry HTTPS allowlist) must not make existing manual reads stale.
func TestManualReadSurvivesAnotherServersEndpoint(t *testing.T) {
	f := classifiedFixture(t)
	unknown := addClassifiedTool(t, f, "arbitrary_operation", false)
	f.publish(t)
	snapshot, _ := f.db.ReadSnapshot(context.Background())
	connection, _ := catalog.FromSnapshot(snapshot, "ha")
	hash, _ := readpolicy.OperationFingerprint(unknown, catalog.ConnectionBinding(connection))
	f.change(t, func(c *config.Config) {
		srv := c.Servers["ha"]
		x := srv.Tools[unknown.Name]
		x.OperationKind, x.OperationContractHash = "read", hash
		srv.Tools[unknown.Name] = x
		c.Servers["ha"] = srv
	})
	if !f.batch(t, unknown.Name, 1) {
		t.Fatal("manual read denied")
	}
	f.change(t, func(c *config.Config) {
		c.HTTPSAllowlist = append(c.HTTPSAllowlist, "https://new-server.example.test/mcp")
		c.Servers["new-server"] = config.Server{URL: "https://new-server.example.test/mcp", Tools: map[string]config.Tool{}}
	})
	if !f.batch(t, unknown.Name, 1) {
		t.Fatal("adding another server made the manual read stale")
	}
}

// A stale manual read is audited with its classification reason, not a bare "denied".
func TestStaleManualReadAuditReason(t *testing.T) {
	f := classifiedFixture(t)
	tool := addClassifiedTool(t, f, "stale_reader", false)
	f.change(t, func(c *config.Config) {
		srv := c.Servers["ha"]
		x := srv.Tools[tool.Name]
		x.OperationKind, x.OperationContractHash = "read", strings.Repeat("ab", 32)
		srv.Tools[tool.Name] = x
		c.Servers["ha"] = srv
	})
	f.publish(t)
	dir := filepath.Join(t.TempDir(), "audit")
	sink, err := audit.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.g.Audit = sink
	if f.batch(t, tool.Name, 1) {
		t.Fatal("stale manual read dispatched")
	}
	entries, _ := os.ReadDir(dir)
	found := false
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var r struct{ Kind, Outcome, Reason string }
			if json.Unmarshal([]byte(line), &r) == nil && r.Kind == "batch_item" {
				if r.Outcome != "denied" || r.Reason != "manual_read_stale" {
					t.Fatalf("batch item audit: %+v", r)
				}
				found = true
			}
		}
	}
	if !found {
		t.Fatal("no batch_item audit event")
	}
}
