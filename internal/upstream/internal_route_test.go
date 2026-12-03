package upstream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp-gateway/internal/config"
)

// routeFixture serves a synthetic MCP server over TLS. httptest certificates are
// valid for example.com, so a request for https://example.com/mcp succeeds only
// if the connection reached this listener and the host name was verified.
func routeFixture(t *testing.T, routes config.InternalRoutes) (*httptest.Server, *atomic.Int32, *atomic.Value) {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "route-fixture", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest, map[string]any) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{}, nil, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true})
	var hits atomic.Int32
	var lastHost atomic.Value
	web := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		lastHost.Store(r.Host + "|" + r.TLS.ServerName + "|" + r.Header.Get("Authorization"))
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(web.Close)
	addr := netip.MustParseAddrPort(strings.TrimPrefix(web.URL, "https://"))
	all := config.InternalRoutes{{Name: "fixture", Addr: addr}}
	all = append(all, routes...)
	previousRoutes, previousRoots := internalRoutes.Load(), testRootCAs
	internalRoutes.Store(&all)
	testRootCAs = web.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	t.Cleanup(func() { internalRoutes.Store(previousRoutes); testRootCAs = previousRoots })
	return web, &hits, &lastHost
}

func TestInternalRouteDialsPinnedAddressWithEndpointTLSIdentity(t *testing.T) {
	_, hits, last := routeFixture(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	srv := config.Server{URL: "https://example.com/mcp", InternalRoute: "fixture"}
	tools, err := FetchTools(ctx, srv, "synthetic-upstream-token")
	if err != nil || len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatal(tools, err)
	}
	if hits.Load() == 0 {
		t.Fatal("route listener not reached")
	}
	if got := last.Load().(string); got != "example.com|example.com|Bearer synthetic-upstream-token" {
		t.Fatalf("host/SNI/auth = %q", got)
	}
	// The same pinning applies to invocations, including read-once batch connections.
	for _, connect := range []func(context.Context, config.Server, string) (*mcp.ClientSession, func(), error){ConnectWithToken, ConnectReadOnceWithToken} {
		session, closeFn, err := connect(ctx, srv, "synthetic-upstream-token")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{}}); err != nil {
			t.Fatal(err)
		}
		closeFn()
	}
	// Unrestricted Connect reads its token from the named environment variable.
	envSrv := srv
	envSrv.TokenEnv = "MCP_GATEWAY_ROUTE_TEST_TOKEN"
	t.Setenv(envSrv.TokenEnv, "synthetic-env-token")
	session, closeFn, err := Connect(ctx, envSrv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	closeFn()
	if got := last.Load().(string); got != "example.com|example.com|Bearer synthetic-env-token" {
		t.Fatalf("unrestricted Connect host/SNI/auth = %q", got)
	}
}

func TestInternalRouteRequiresExplicitSelector(t *testing.T) {
	_, hits, _ := routeFixture(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// A server without InternalRoute uses public DNS, and this name never resolves,
	// so the configured route must not be reached.
	_, err := FetchTools(ctx, config.Server{URL: "https://route-optin.invalid/mcp"}, "synthetic-upstream-token")
	if err == nil || hits.Load() != 0 {
		t.Fatalf("err=%v hits=%d", err, hits.Load())
	}
}

func TestInternalRouteRejectsCertificateForOtherHost(t *testing.T) {
	_, hits, _ := routeFixture(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// The listener holds no certificate for this name, so no HTTP request (and no
	// credential) may reach it.
	_, err := FetchTools(ctx, config.Server{URL: "https://other.example.test/mcp", InternalRoute: "fixture"}, "synthetic-upstream-token")
	if err == nil || hits.Load() != 0 {
		t.Fatalf("err=%v hits=%d", err, hits.Load())
	}
}

func TestInternalRouteFailsClosed(t *testing.T) {
	_, hits, _ := routeFixture(t, config.InternalRoutes{{Name: "closed", Addr: netip.MustParseAddrPort("127.0.0.1:1")}})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for name, srv := range map[string]config.Server{
		"undefined name": {URL: "https://example.com/mcp", InternalRoute: "missing"},
		"closed port":    {URL: "https://example.com/mcp", InternalRoute: "closed"},
		"loopback http":  {URL: "http://127.0.0.1:9/mcp", InternalRoute: "fixture"},
		"explicit port":  {URL: "https://example.com:8443/mcp", InternalRoute: "fixture"},
	} {
		if _, err := FetchTools(ctx, srv, ""); err != ErrUpstream {
			t.Errorf("%s: %v", name, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("fixture reached %d times; no fallback to another address is allowed", hits.Load())
	}
}

func TestInternalRouteKeepsRedirectAndPinningRules(t *testing.T) {
	_, fixtureHits, _ := routeFixture(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// The target is the endpoint itself: authTransport would refuse any other URL
	// on its own, so only CheckRedirect stops this redirect. A 302 makes the client
	// switch POST to GET and follow it. Without CheckRedirect, each attempt would
	// hit this listener again, so the count rises above one per SDK attempt
	// (server/discover, then initialize).
	var redirectHits atomic.Int32
	redirect := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectHits.Add(1)
		http.Redirect(w, r, "https://example.com/mcp", http.StatusFound)
	}))
	defer redirect.Close()
	addr := netip.MustParseAddrPort(strings.TrimPrefix(redirect.URL, "https://"))
	routes := append(InternalRoutes(), config.InternalRoute{Name: "redirect", Addr: addr})
	internalRoutes.Store(&routes)
	if _, err := FetchTools(ctx, config.Server{URL: "https://example.com/mcp", InternalRoute: "redirect"}, ""); err == nil {
		t.Fatal("redirect followed over an internal route")
	}
	if redirectHits.Load() != 2 || fixtureHits.Load() != 0 {
		t.Fatalf("redirect hits=%d fixture hits=%d; want 2 (one per attempt) and 0", redirectHits.Load(), fixtureHits.Load())
	}
}

func TestConfigureInternalRoutes(t *testing.T) {
	previous := internalRoutes.Load()
	t.Cleanup(func() { internalRoutes.Store(previous) })
	if err := ConfigureInternalRoutes("traefik=127.0.0.1:443"); err == nil {
		t.Fatal("loopback route accepted from configuration")
	}
	if err := ConfigureInternalRoutes("traefik=10.0.0.2:443"); err != nil {
		t.Fatal(err)
	}
	if r := InternalRoutes(); len(r) != 1 || r[0].Name != "traefik" {
		t.Fatal(r)
	}
	if err := ConfigureInternalRoutes(""); err != nil || InternalRoutes() != nil {
		t.Fatal("empty list must disable routes")
	}
}
