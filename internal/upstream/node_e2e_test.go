package upstream

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp-gateway/internal/config"
	"mcp-gateway/internal/node"
)

// The node end-to-end test re-executes this test binary as a synthetic stdio
// MCP server when E2E_NODE_CHILD is set.
func TestMain(m *testing.M) {
	if os.Getenv("E2E_NODE_CHILD") != "" {
		runE2EChild()
		return
	}
	os.Exit(m.Run())
}

func runE2EChild() {
	s := mcp.NewServer(&mcp.Implementation{Name: "e2e-child", Version: "1"}, nil)
	for _, name := range []string{"echo", "hidden"} {
		tool := name
		s.AddTool(&mcp.Tool{Name: tool, InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: tool + ":ok"}}}, nil
			})
	}
	_ = s.Run(context.Background(), &mcp.StdioTransport{})
}

type e2eIdent struct{}

func (e2eIdent) WhoIs(context.Context, string) (string, []string, error) {
	return "nodeGATEWAY", []string{"tag:mcp-gateway"}, nil
}

type e2eNode struct {
	pin   string
	token string
	hits  *atomic.Int32
}

// startE2ENode runs a real internal/node listener (peer guard, pinned mTLS,
// bearer) on loopback and registers it as internal route "macnode".
func startE2ENode(t *testing.T, gatewayPin string) e2eNode {
	t.Helper()
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	pin, err := node.GenerateKeyFile(filepath.Join(dir, "node.key"))
	if err != nil {
		t.Fatal(err)
	}
	token := "e2e-synthetic-node-token-0123456789abcdef"
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := &node.Config{
		NodeName: "mac", TailnetHostname: "mcp-node", TSNetStateDir: state,
		AllowedPeerTags: []string{"tag:mcp-gateway"}, AllowedPeerNodes: []string{"nodeGATEWAY"},
		TLSKeyFile: filepath.Join(dir, "node.key"), GatewaySPKI: []string{gatewayPin}, TokenFile: filepath.Join(dir, "token"),
		Servers: map[string]node.ServerConfig{
			"files": {Description: "synthetic files", Command: exe, Env: map[string]string{"E2E_NODE_CHILD": "1"}, Tools: []string{"echo"}},
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sup, err := node.NewSupervisor(cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	nd, err := node.New(cfg, sup, e2eIdent{}, logger)
	if err != nil {
		t.Fatal(err)
	}
	nd.SetFQDN(e2eHost) // the node's MagicDNS name is accepted as Host
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	h := nd.Handler()
	srv := nd.HTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); h.ServeHTTP(w, r) }))
	go srv.Serve(nd.Listener(ln))
	t.Cleanup(func() { srv.Close(); sup.Shutdown() })

	routes := config.InternalRoutes{{Name: "macnode", Addr: netip.MustParseAddrPort(ln.Addr().String())}}
	previous := internalRoutes.Load()
	internalRoutes.Store(&routes)
	t.Cleanup(func() { internalRoutes.Store(previous) })
	return e2eNode{pin: pin, token: token, hits: &hits}
}

func e2eGatewayKey(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gateway-client.key")
	if _, err := node.GenerateKeyFile(path); err != nil {
		t.Fatal(err)
	}
	if err := ConfigureClientKeyFile(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ConfigureClientKeyFile("") })
	pin, ok := ClientSPKI()
	if !ok {
		t.Fatal("client SPKI unavailable")
	}
	return pin
}

const e2eHost = "mcp-node.tail-example.ts.net"

func e2eServer(pin string) config.Server {
	return config.Server{URL: "https://" + e2eHost + "/mcp/files", InternalRoute: "macnode", TLSServerSPKISHA256: pin, TLSClientAuth: true}
}

func TestNodeEndToEnd(t *testing.T) {
	n := startE2ENode(t, e2eGatewayKey(t))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	m, err := FetchNodeManifest(ctx, e2eHost, "macnode", n.pin, n.token)
	if err != nil || m.Node != "mac" || len(m.Servers) != 1 || m.Servers[0].Name != "files" {
		t.Fatalf("manifest = %+v, %v", m, err)
	}

	tools, err := FetchTools(ctx, e2eServer(n.pin), n.token)
	if err != nil || len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatalf("tools = %v, %v (allowlist must hide 'hidden')", tools, err)
	}

	session, closeFn, err := ConnectWithToken(ctx, e2eServer(n.pin), n.token)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFn()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{}})
	if err != nil || res.IsError || len(res.Content) != 1 || res.Content[0].(*mcp.TextContent).Text != "echo:ok" {
		t.Fatalf("call = %+v, %v", res, err)
	}
	if res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "hidden", Arguments: map[string]any{}}); err == nil && !res.IsError {
		t.Fatal("tool outside the node allowlist was dispatched")
	}
}

func TestNodeEndToEndWrongPinsReachNothing(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	t.Run("gateway has wrong node pin", func(t *testing.T) {
		n := startE2ENode(t, e2eGatewayKey(t))
		wrong := "0000000000000000000000000000000000000000000000000000000000000000"
		if _, err := FetchTools(ctx, e2eServer(wrong), n.token); err == nil {
			t.Fatal("wrong node pin accepted")
		}
		if _, err := FetchNodeManifest(ctx, e2eHost, "macnode", wrong, n.token); err == nil {
			t.Fatal("manifest with wrong pin accepted")
		}
		if n.hits.Load() != 0 {
			t.Fatalf("node handler reached %d times", n.hits.Load())
		}
	})
	t.Run("node does not trust gateway key", func(t *testing.T) {
		_ = e2eGatewayKey(t)
		n := startE2ENode(t, "1111111111111111111111111111111111111111111111111111111111111111")
		if _, err := FetchTools(ctx, e2eServer(n.pin), n.token); err == nil {
			t.Fatal("untrusted gateway key accepted")
		}
		if n.hits.Load() != 0 {
			t.Fatalf("node handler reached %d times", n.hits.Load())
		}
	})
	t.Run("wrong token", func(t *testing.T) {
		n := startE2ENode(t, e2eGatewayKey(t))
		_, err := FetchTools(ctx, e2eServer(n.pin), "not-the-node-token-0123456789abcdef")
		// FetchTools maps failures to ErrUpstream, so check the context directly:
		// a credential rejection must be immediate, not a timeout.
		if err == nil || ctx.Err() != nil {
			t.Fatalf("wrong token: err=%v ctx=%v", err, ctx.Err())
		}
	})
}
