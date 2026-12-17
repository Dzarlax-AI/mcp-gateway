package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mcp-gateway/internal/accessauth"
	"mcp-gateway/internal/audit"
	"mcp-gateway/internal/config"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp-gateway/internal/catalog"
	"mcp-gateway/internal/policy"
	"mcp-gateway/internal/store"
	"mcp-gateway/internal/upstream"
)

const (
	readBatchMaxItems      = 8
	readBatchMaxActive     = 4
	readBatchGlobalWorkers = 8
	readBatchItemWorkers   = 3
	readBatchItemBudget    = 64 << 10
	readBatchOutputBudget  = 256 << 10
	readBatchSDKReserve    = 1 << 10
)

var readBatchDenied = errors.New("batch operation denied")

var readBatchID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ReadBatchExecutor runs classified batch reads. Authorization is always the
// per-tool operation classification plus ordinary access; there is no other mode.
type ReadBatchExecutor struct {
	mu     sync.Mutex
	active int
	global chan struct{}
}

func NewReadBatchExecutor() *ReadBatchExecutor {
	return &ReadBatchExecutor{global: make(chan struct{}, readBatchGlobalWorkers)}
}

func (b *ReadBatchExecutor) Validate() error {
	if b == nil {
		return readBatchDenied
	}
	return nil
}

type readBatchOperation struct {
	ID        string          `json:"id"`
	ServerID  string          `json:"server_id"`
	ToolName  string          `json:"tool_name"`
	Arguments json.RawMessage `json:"arguments"`
}

type readBatchRequest struct {
	Operations []readBatchOperation `json:"operations"`
}

type readBatchItemResult struct {
	ID              string              `json:"id"`
	Status          string              `json:"status"`
	Dispatched      bool                `json:"dispatched"`
	ToolResult      *mcp.CallToolResult `json:"tool_result,omitempty"`
	UpstreamIsError *bool               `json:"upstream_is_error,omitempty"`
	// Detail explains invalid_arguments from the upstream schema, never from argument values.
	Detail string `json:"detail,omitempty"`
}

func decodeReadBatch(raw json.RawMessage) ([]readBatchOperation, bool) {
	if rejectDuplicateJSONKeys(raw) != nil {
		return nil, false
	}
	var req readBatchRequest
	d := json.NewDecoder(bytesReader(raw))
	d.DisallowUnknownFields()
	d.UseNumber()
	if d.Decode(&req) != nil || d.Decode(new(any)) != io.EOF || len(req.Operations) < 1 || len(req.Operations) > readBatchMaxItems {
		return nil, false
	}
	seen := map[string]bool{}
	for _, op := range req.Operations {
		if !readBatchID.MatchString(op.ID) || seen[op.ID] || op.ServerID == "" || op.ToolName == "" || len(op.Arguments) == 0 || string(op.Arguments) == "null" {
			return nil, false
		}
		seen[op.ID] = true
		var args map[string]any
		dec := json.NewDecoder(bytesReader(op.Arguments))
		dec.UseNumber()
		if dec.Decode(&args) != nil || args == nil {
			return nil, false
		}
		if dec.Decode(new(any)) != io.EOF {
			return nil, false
		}
	}
	return req.Operations, true
}

// Small wrappers keep the batch parser's strict decoder behavior explicit.
func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }

func (g *Gateway) readBatch(ctx context.Context, headers http.Header, raw json.RawMessage) *mcp.CallToolResult {
	ops, ok := decodeReadBatch(raw)
	if !ok {
		return failure(ErrArguments)
	}
	b := g.ReadBatch
	if b == nil || g.Catalog == nil {
		return failure(readBatchDenied)
	}
	b.mu.Lock()
	if b.active >= readBatchMaxActive {
		b.mu.Unlock()
		return failure(errReadBatchBusy)
	}
	b.active++
	b.mu.Unlock()
	defer func() { b.mu.Lock(); b.active--; b.mu.Unlock() }()
	duration := g.Timeout
	if duration <= 0 {
		duration = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	results := make([]readBatchItemResult, len(ops))
	for i, op := range ops {
		results[i] = readBatchItemResult{ID: op.ID, Status: "unavailable"}
	}
	jobs := make(chan int, len(ops))
	for i := range ops {
		jobs <- i
	}
	close(jobs)
	workers := readBatchItemWorkers
	if len(ops) < workers {
		workers = len(ops)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				select {
				case b.global <- struct{}{}:
				case <-ctx.Done():
					mu.Lock()
					results[i].Status = "timeout"
					mu.Unlock()
					continue
				}
				r := b.execute(ctx, g, headers, ops[i])
				<-b.global
				mu.Lock()
				results[i] = r
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	complete := true
	for i := range results {
		if results[i].Status != "ok" {
			complete = false
		}
	}
	// Count upstream outcomes before size bounding mutates items, so batch_request
	// agrees with the batch_item events.
	wasOK := make([]bool, len(results))
	okCount, dispatched := 0, false
	for i := range results {
		wasOK[i] = results[i].Status == "ok"
		if wasOK[i] {
			okCount++
		}
		dispatched = dispatched || results[i].Dispatched
	}
	bounded := boundedReadBatchResult(complete, results)
	if trace, found := ctx.Value(callTraceKey{}).(*callTrace); found {
		trace.batchItems, trace.batchOK = len(results), okCount
		for i := range results {
			if wasOK[i] && results[i].Status == "result_omitted" {
				trace.batchOmitted = true
			}
		}
		if dispatched {
			markDispatched(ctx)
		}
	}
	return bounded
}

var errReadBatchBusy = errors.New("read batch busy")

func (b *ReadBatchExecutor) execute(ctx context.Context, g *Gateway, headers http.Header, op readBatchOperation) (output readBatchItemResult) {
	// denyReason records why classification denied the item, so a stale
	// manual read is visible in the audit instead of a bare "denied".
	denyReason := ""
	violation := ""
	defer func() {
		if g.Audit == nil {
			return
		}
		e := audit.Event{Kind: "batch_item", RequestID: audit.RequestID(), Outcome: output.Status, Dispatched: output.Dispatched}
		if readBatchID.MatchString(op.ID) {
			e.ItemID = op.ID
		}
		if config.ValidIdentifier(op.ServerID) {
			e.Server = op.ServerID
		}
		if config.ValidIdentifier(op.ToolName) {
			e.Tool = op.ToolName
		}
		if snap, err := g.snapshot(ctx); err == nil {
			e.Principal, _ = resolvePrincipal(ctx, snap.Config, headers)
			e.Revision = snap.Revision
		}
		if id, ok := ctx.Value(admittedPrincipalKey{}).(string); ok {
			e.Principal = id
		}
		e.Auth = "bearer"
		if headers.Get("X-API-Key") != "" {
			e.Auth = "api_key"
		}
		if _, ok := ctx.Value(accessIdentityKey{}).(accessauth.Identity); ok {
			e.Auth = "oauth"
		}
		e.Reason = output.Status
		if output.Status == "denied" && denyReason != "" {
			e.Reason = denyReason
		}
		if output.Status == "invalid_arguments" {
			e.Violation = violation
		}
		_ = g.Audit.Record(e)
	}()

	r := readBatchItemResult{ID: op.ID, Status: "denied"}
	var args map[string]any
	d := json.NewDecoder(bytesReader(op.Arguments))
	d.UseNumber()
	if d.Decode(&args) != nil || args == nil {
		r.Status, r.Detail, violation = "invalid_arguments", "arguments must be a JSON object", "type:/"
		return r
	}
	if ctx.Err() != nil {
		r.Status = "timeout"
		return r
	}
	var checkedTool *mcp.Tool
	admit := func() (store.Snapshot, string, catalog.Connection, error) {
		snap, principal, c, err := readBatchAdmit(ctx, g, headers, op, args)
		if err == nil && checkedTool != nil {
			latest, e := g.Catalog.Get(ctx, c, false)
			if e != nil {
				err = e
			} else {
				err = readBatchDenied
				for _, t := range latest {
					if t.Name == checkedTool.Name {
						if allowed, _ := g.batchEligibility(c.ID, c.Server, t, catalog.ConnectionBinding(c)); allowed && upstream.Validate(t.InputSchema, args) == nil {
							err = nil
						}
						break
					}
				}
			}
		}
		return snap, principal, c, err
	}
	snapshot, principal, conn, err := admit()
	if err != nil {
		r.Status = readBatchAdmissionStatus(ctx, err)
		return r
	}
	tools, refreshed, err := g.Catalog.GetWithStatus(ctx, conn, false)
	if err != nil {
		if ctx.Err() != nil {
			r.Status = "timeout"
		} else {
			r.Status = "unavailable"
		}
		return r
	}
	find := func() *mcp.Tool {
		for _, tool := range tools {
			if tool.Name == op.ToolName {
				return tool
			}
		}
		return nil
	}
	tool := find()
	if tool == nil && !refreshed {
		tools, err = g.Catalog.Get(ctx, conn, true)
		if err == nil {
			tool = find()
		}
	}
	if err != nil || tool == nil {
		if ctx.Err() != nil {
			r.Status = "timeout"
		} else {
			r.Status = "unavailable"
		}
		return r
	}
	checkedTool = tool
	if allowed, reason := conn.Server.ClassifiedReadDecision(tool, catalog.ConnectionBinding(conn)); !allowed {
		denyReason = reason
		return r
	}
	// Classified reads (automatic readOnlyHint or manual) are batchable; arguments are
	// validated only by the upstream input schema (docs/deployment/classified-batch.md).
	if err := upstream.Validate(tool.InputSchema, args); err != nil {
		r.Status, r.Detail = "invalid_arguments", err.Error()
		var ae *upstream.ArgumentError
		if errors.As(err, &ae) {
			violation = ae.Code()
		}
		return r
	}
	// Refresh current auth, grants, arguments, and the exact connection immediately before transport setup.
	_, _, beforeConnect, err := admit()
	if err != nil {
		r.Status = readBatchAdmissionStatus(ctx, err)
		return r
	}
	if catalog.Fingerprint(conn) != catalog.Fingerprint(beforeConnect) {
		return r
	}
	session, closeFn, err := upstream.ConnectReadOnceWithToken(ctx, conn.Server, conn.Token)
	if err != nil {
		if ctx.Err() != nil {
			r.Status = "timeout"
		} else {
			r.Status = "unavailable"
		}
		return r
	}
	defer closeFn()
	// initialize may block while credentials or grants are revoked; recheck before CallTool.
	_, _, beforeDispatch, err := admit()
	if err != nil || catalog.Fingerprint(conn) != catalog.Fingerprint(beforeDispatch) {
		if err != nil {
			r.Status = readBatchAdmissionStatus(ctx, err)
		}
		return r
	}
	if ctx.Err() != nil {
		r.Status = "timeout"
		return r
	}
	r.Dispatched = true
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: op.ToolName, Arguments: args})
	if err != nil || res == nil {
		g.Catalog.Invalidate(conn.ID, conn.Revision)
		if ctx.Err() != nil {
			r.Status = "timeout"
		} else {
			r.Status = "transport_error"
		}
		return r
	}
	processReadBatchUpstreamResult(&r, res)
	if res.IsError {
		g.Catalog.Invalidate(conn.ID, conn.Revision)
	}
	_ = snapshot
	_ = principal
	return r
}

func processReadBatchUpstreamResult(item *readBatchItemResult, res *mcp.CallToolResult) {
	upstreamIsError := res.IsError
	item.UpstreamIsError = &upstreamIsError
	if res.IsError || res.NeedsInput() {
		item.Status = "upstream_error"
	} else {
		item.Status = "ok"
	}
	copyResult := *res
	item.ToolResult = &copyResult
}

func readBatchAdmissionStatus(ctx context.Context, err error) string {
	if ctx.Err() != nil {
		return "timeout"
	}
	if errors.Is(err, readBatchDenied) {
		return "denied"
	}
	return "unavailable"
}

func readBatchAdmit(ctx context.Context, g *Gateway, headers http.Header, op readBatchOperation, args map[string]any) (store.Snapshot, string, catalog.Connection, error) {
	snapshot, err := g.snapshot(ctx)
	if err != nil {
		return snapshot, "", catalog.Connection{}, err
	}
	principal, err := resolvePrincipal(ctx, snapshot.Config, headers)
	if expected, ok := ctx.Value(admittedPrincipalKey{}).(string); err != nil || (ok && expected != principal) {
		return snapshot, "", catalog.Connection{}, readBatchDenied
	}
	grant, err := policy.Grant(snapshot.Config, principal, op.ServerID, op.ToolName)
	if err != nil || policy.Arguments(grant, args) != nil {
		return snapshot, "", catalog.Connection{}, readBatchDenied
	}
	_, ok := snapshot.Config.Servers[op.ServerID]
	if !ok {
		return snapshot, "", catalog.Connection{}, readBatchDenied
	}
	conn, err := catalog.FromSnapshot(snapshot, op.ServerID)
	if err != nil {
		return snapshot, "", catalog.Connection{}, err
	}
	return snapshot, principal, conn, nil
}

func boundedReadBatchResult(complete bool, items []readBatchItemResult) *mcp.CallToolResult {
	for i := range items {
		if items[i].ToolResult != nil && items[i].UpstreamIsError == nil {
			upstreamIsError := items[i].ToolResult.IsError
			items[i].UpstreamIsError = &upstreamIsError
		}
		if items[i].ToolResult != nil && serializedSize(items[i].ToolResult) > readBatchItemBudget {
			items[i].ToolResult = nil
			items[i].Status = "result_omitted"
			complete = false
		}
	}
	build := func(c bool) *mcp.CallToolResult {
		return result(map[string]any{"complete": c, "results": items})
	}
	res := build(complete)
	limit := readBatchOutputBudget - readBatchSDKReserve
	// Drop the largest tool result first (ties: higher index) until the
	// serialized response fits, so small results survive one large item.
	for serializedSize(res) > limit {
		largest, size := -1, -1
		for i := range items {
			if items[i].ToolResult == nil {
				continue
			}
			if n := serializedSize(items[i].ToolResult); n >= size {
				largest, size = i, n
			}
		}
		if largest < 0 {
			break
		}
		items[largest].ToolResult = nil
		items[largest].Status = "result_omitted"
		complete = false
		res = build(complete)
	}
	if serializedSize(res) <= limit {
		return res
	}
	// Last resort: metadata alone is too large; omit everything.
	for i := range items {
		if items[i].ToolResult != nil {
			items[i].ToolResult = nil
			items[i].Status = "result_omitted"
		}
	}
	return build(false)
}

func serializedSize(v any) int {
	b, e := json.Marshal(v)
	if e != nil {
		return readBatchOutputBudget + 1
	}
	return len(b)
}
