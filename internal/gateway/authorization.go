package gateway

import (
	"context"
	"errors"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp-gateway/internal/catalog"
	"mcp-gateway/internal/policy"
	"mcp-gateway/internal/store"
	"mcp-gateway/internal/upstream"
	"net/http"
	"sync/atomic"
)

// admitPolicy performs the principal, visibility, tool-grant and argument
// checks that precede connection construction. It needs no Connection, so
// callers can tell "policy hides this server" from "server visible but its
// connection cannot be built". admitOperation runs it first, unchanged.
func (g *Gateway) admitPolicy(ctx context.Context, headers http.Header, a input, invoke bool) (store.Snapshot, string, error) {
	snap, e := g.snapshot(ctx)
	if e != nil {
		return snap, "", e
	}
	if trace, ok := ctx.Value(callTraceKey{}).(*callTrace); ok {
		trace.revision.Store(snap.Revision)
	}
	p, e := resolvePrincipal(ctx, snap.Config, headers)
	if expected, ok := ctx.Value(admittedPrincipalKey{}).(string); e != nil || (ok && expected != p) {
		return snap, "", policy.ErrDenied
	}
	if !policy.Visible(snap.Config, p, a.Server) {
		return snap, p, policy.ErrDenied
	}
	if a.Tool != "" {
		grant, e := policy.Grant(snap.Config, p, a.Server, a.Tool)
		if e != nil {
			return snap, p, policy.ErrDenied
		}
		if invoke && policy.Arguments(grant, a.Arguments) != nil {
			return snap, p, policy.ErrDenied
		}
	}
	return snap, p, nil
}

// admitOperation always resolves current identity and policy, even for a warm catalog.
func (g *Gateway) admitOperation(ctx context.Context, headers http.Header, a input, binding catalog.Connection, invoke bool) (store.Snapshot, string, catalog.Connection, error) {
	snap, p, e := g.admitPolicy(ctx, headers, a, invoke)
	if e != nil {
		return snap, p, catalog.Connection{}, e
	}
	conn, e := catalog.FromSnapshot(snap, a.Server)
	if e != nil {
		return snap, p, conn, e
	}
	if catalog.Fingerprint(conn) != catalog.Fingerprint(binding) {
		return snap, p, conn, policy.ErrDenied
	}
	return snap, p, conn, nil
}
func (g *Gateway) checkDispatch(ctx context.Context, headers http.Header, a input, binding catalog.Connection, tool *mcp.Tool) error {
	_, _, conn, e := g.admitOperation(ctx, headers, a, binding, true)
	if e != nil {
		return e
	}
	if g.Catalog != nil {
		tools, e := g.Catalog.Get(ctx, conn, false)
		if e != nil {
			return e
		}
		tool = nil
		for _, t := range tools {
			if t.Name == a.Tool {
				tool = t
				break
			}
		}
		if tool == nil {
			return policy.ErrDenied
		}
	}
	if _, _, _, e = g.admitOperation(ctx, headers, a, binding, true); e != nil {
		return e
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return upstream.Validate(tool.InputSchema, a.Arguments)
}

type admittedPrincipalKey struct{}

type callTraceKey struct{}
type callTrace struct {
	dispatched bool
	// Set only by invoke_read_batch after all workers finished.
	batchItems, batchOK int
	batchOmitted        bool // an upstream-ok result was dropped for size only
	revision            atomic.Int64
	// Value-free code of the upstream schema violation that rejected invoke_tool.
	violation string
}

// noteArgumentError records a value-free upstream schema violation for the
// request's audit event; other errors are ignored.
func noteArgumentError(ctx context.Context, err error) {
	var ae *upstream.ArgumentError
	if !errors.As(err, &ae) {
		return
	}
	if t, ok := ctx.Value(callTraceKey{}).(*callTrace); ok {
		t.violation = ae.Code()
	}
}

func markDispatched(ctx context.Context) {
	if t, ok := ctx.Value(callTraceKey{}).(*callTrace); ok {
		t.dispatched = true
	}
}
