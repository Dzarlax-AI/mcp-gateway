package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp-gateway/internal/audit"
	"mcp-gateway/internal/catalog"
)

const wantTextTypeDetail = "arguments do not match upstream schema: /text: type (expected string, got null)"

type auditRecord struct {
	Kind, Outcome, Reason, Violation, Tool string
	Dispatched                             bool
}

func readAuditRecords(t *testing.T, dir string) []auditRecord {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	var out []auditRecord
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var r auditRecord
			if json.Unmarshal([]byte(line), &r) == nil && r.Kind != "audit" {
				out = append(out, r)
			}
		}
	}
	return out
}

// invoke_tool tells the caller which field broke the upstream schema and audits
// a value-free violation code, on both the catalog and the direct path.
func TestInvokeToolArgumentErrorDetailAndAudit(t *testing.T) {
	for _, withCatalog := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "catalog"}[withCatalog], func(t *testing.T) {
			f := newFixture(t)
			dir := filepath.Join(t.TempDir(), "audit")
			sink, err := audit.New(dir)
			if err != nil {
				t.Fatal(err)
			}
			g := &Gateway{Path: f.path, Audit: sink, Timeout: time.Second}
			if withCatalog {
				cat := catalog.New()
				t.Cleanup(cat.Close)
				g.Catalog = cat
			}
			raw, _ := json.Marshal(map[string]any{"server_id": "demo", "tool_name": "echo", "arguments": map[string]any{"text": nil}})
			res, _ := g.call(context.Background(), &mcp.CallToolRequest{Extra: &mcp.RequestExtra{Header: http.Header{"Authorization": {"Bearer " + clientToken}}}, Params: &mcp.CallToolParamsRaw{Name: "invoke_tool", Arguments: raw}})
			if res == nil || !res.IsError || res.Content[0].(*mcp.TextContent).Text != wantTextTypeDetail {
				t.Fatalf("result: %#v", res)
			}
			if f.calls.Load() != 0 {
				t.Fatal("invalid arguments dispatched")
			}
			got := readAuditRecords(t, dir)
			if len(got) != 1 || got[0] != (auditRecord{Kind: "mcp", Outcome: "denied", Reason: "invalid_arguments", Violation: "type:/text", Tool: "echo"}) {
				t.Fatalf("audit: %+v", got)
			}
		})
	}
}

func TestReadBatchArgumentErrorDetailAndAudit(t *testing.T) {
	f := newFixture(t)
	cat := catalog.New()
	t.Cleanup(cat.Close)
	dir := filepath.Join(t.TempDir(), "audit")
	sink, err := audit.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	g := &Gateway{Path: f.path, Catalog: cat, ReadBatch: NewReadBatchExecutor(), Audit: sink, Timeout: time.Second}
	raw := json.RawMessage(`{"operations":[{"id":"bad","server_id":"demo","tool_name":"echo","arguments":{"text":null}},{"id":"good","server_id":"demo","tool_name":"echo","arguments":{"text":"ok"}}]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	res := g.readBatch(ctx, http.Header{"Authorization": []string{"Bearer " + clientToken}}, raw)
	items := res.StructuredContent.(map[string]any)["results"].([]readBatchItemResult)
	if items[0].Status != "invalid_arguments" || items[0].Dispatched || items[0].Detail != wantTextTypeDetail {
		t.Fatalf("bad item: %#v", items[0])
	}
	if items[1].Status != "ok" || items[1].Detail != "" {
		t.Fatalf("good item: %#v", items[1])
	}
	if !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"detail":"`+wantTextTypeDetail+`"`) {
		t.Fatal("detail missing from serialized result")
	}
	found := false
	for _, r := range readAuditRecords(t, dir) {
		if r.Kind == "batch_item" && r.Outcome == "invalid_arguments" {
			if r.Violation != "type:/text" || r.Dispatched {
				t.Fatalf("batch item audit: %+v", r)
			}
			found = true
		}
		if r.Kind == "batch_item" && r.Outcome == "ok" && r.Violation != "" {
			t.Fatalf("violation on ok item: %+v", r)
		}
	}
	if !found {
		t.Fatal("no invalid_arguments batch_item event")
	}
}
