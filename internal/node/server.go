package node

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// RequestReadTimeout bounds how long a client may take to send a request.
const RequestReadTimeout = 60 * time.Second

// Node ties config, supervisor, MCP front ends and the secured listener.
type Node struct {
	cfg      *Config
	sup      *Supervisor
	logger   *slog.Logger
	tokenSum [sha256.Size]byte
	ident    PeerIdentifier
	tlsCfg   *tls.Config
	mcp      map[string]http.Handler
	fqdn     atomic.Value // string: the node's MagicDNS name, lowercase, no trailing dot
}

// New builds a Node. It reads the token and TLS key but starts no processes.
func New(cfg *Config, sup *Supervisor, ident PeerIdentifier, logger *slog.Logger) (*Node, error) {
	tok, err := ReadToken(cfg.TokenFile)
	if err != nil {
		return nil, err
	}
	key, err := LoadKeyFile(cfg.TLSKeyFile)
	if err != nil {
		return nil, errors.New("tls_key_file: " + err.Error())
	}
	tc, err := ServerTLSConfig(key, cfg.TailnetHostname, cfg.GatewaySPKI)
	if err != nil {
		return nil, err
	}
	n := &Node{cfg: cfg, sup: sup, logger: logger, tokenSum: sha256.Sum256(tok), ident: ident, tlsCfg: tc,
		mcp: map[string]http.Handler{}}
	for name := range cfg.Servers {
		srv := newProxyServer(name, sup, logger)
		// The SDK's DNS-rebinding guard only engages on loopback listeners, which
		// the tailnet listener never is. The node enforces its own Host check in
		// Handler instead; pinned mutual TLS already excludes browsers.
		n.mcp[name] = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{DisableLocalhostProtection: true, SessionTimeout: sessionTimeout(cfg, name)})
	}
	return n, nil
}

// Listener wraps inner with the peer guard and the pinned mutual-TLS layer.
func (n *Node) Listener(inner net.Listener) net.Listener {
	g := NewGuardListener(inner, n.ident, n.cfg.AllowedPeerNodes, n.cfg.AllowedPeerTags, n.logger)
	return tls.NewListener(g, n.tlsCfg)
}

// HTTPServer returns an http.Server using h (normally n.Handler()).
func (n *Node) HTTPServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		// Bounds reading the request including its body. No WriteTimeout:
		// responses may be long-lived streams.
		ReadTimeout:    RequestReadTimeout,
		IdleTimeout:    2 * time.Minute,
		MaxHeaderBytes: 16 << 10,
		ErrorLog:       log.New(io.Discard, "", 0), // handshake errors carry only peer addresses; we log categories ourselves
	}
}

func (n *Node) authorized(r *http.Request) bool {
	const p = "Bearer "
	h := r.Header.Get("Authorization")
	if len(h) <= len(p) || !strings.EqualFold(h[:len(p)], p) {
		return false
	}
	sum := sha256.Sum256([]byte(h[len(p):]))
	return subtle.ConstantTimeCompare(sum[:], n.tokenSum[:]) == 1
}

// Handler is the HTTP surface: /mcp/{server}, /manifest, /healthz. Auth and
// Origin checks happen before any routing or process start.
func (n *Node) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("Origin")) != 0 || !n.hostAllowed(r.Host) {
			deny(w, http.StatusForbidden)
			return
		}
		if !n.authorized(r) {
			deny(w, http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/healthz":
			if r.Method != http.MethodGet {
				deny(w, http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("ok"))
		case r.URL.Path == "/manifest":
			if r.Method != http.MethodGet {
				deny(w, http.StatusMethodNotAllowed)
				return
			}
			n.manifest(w)
		case strings.HasPrefix(r.URL.Path, "/mcp/"):
			name := strings.TrimPrefix(r.URL.Path, "/mcp/")
			h, ok := n.mcp[name]
			if !ok {
				deny(w, http.StatusNotFound)
				return
			}
			h.ServeHTTP(w, r)
		default:
			deny(w, http.StatusNotFound)
		}
	})
}

// SetFQDN records the node's actual MagicDNS name (from tsnet after Up). Until
// it is set only the bare tailnet hostname is accepted.
func (n *Node) SetFQDN(name string) {
	n.fqdn.Store(strings.ToLower(strings.TrimSuffix(name, ".")))
}

// hostAllowed accepts the bare tailnet hostname and the node's own MagicDNS
// FQDN, each with an optional :443. Any other Host is refused before routing.
func (n *Node) hostAllowed(host string) bool {
	host = strings.ToLower(host)
	if h, p, err := net.SplitHostPort(host); err == nil {
		if p != "443" {
			return false
		}
		host = h
	}
	want := strings.ToLower(n.cfg.TailnetHostname)
	if host == want {
		return true
	}
	fq, _ := n.fqdn.Load().(string)
	return fq != "" && host == fq
}

func deny(w http.ResponseWriter, code int) {
	http.Error(w, http.StatusText(code), code)
}

type manifestServer struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tools       []string `json:"tools"`
	ConfigHash  string   `json:"config_hash"`
}

type manifestDoc struct {
	Node    string           `json:"node"`
	Version int              `json:"version"`
	Servers []manifestServer `json:"servers"`
}

// Manifest builds the manifest document without touching any process.
func (n *Node) Manifest() manifestDoc { return buildManifest(n.cfg) }

// buildManifest is the manifest for cfg; Validate uses it to bound the size.
func buildManifest(cfg *Config) manifestDoc {
	d := manifestDoc{Node: cfg.NodeName, Version: 1, Servers: []manifestServer{}}
	for name, s := range cfg.Servers {
		tools := append([]string{}, s.Tools...)
		sort.Strings(tools)
		d.Servers = append(d.Servers, manifestServer{Name: name, Description: s.Description, Tools: tools, ConfigHash: s.ConfigHash()})
	}
	sort.Slice(d.Servers, func(i, j int) bool { return d.Servers[i].Name < d.Servers[j].Name })
	return d
}

func (n *Node) manifest(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(n.Manifest())
}

// newProxyServer builds the MCP server for one stdio server. Requests are
// answered by middleware so that the tool list and calls always reflect the
// child and the node-side allowlist.
func newProxyServer(name string, sup *Supervisor, logger *slog.Logger) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "mcp-node/" + name, Version: "1"},
		&mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}})
	srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			switch method {
			case "tools/list":
				start := time.Now()
				tools, err := sup.ListTools(ctx, name)
				logCall(logger, method, name, "", start, err, false)
				if err != nil {
					return nil, err
				}
				return &mcp.ListToolsResult{Tools: tools}, nil
			case "tools/call":
				r, ok := req.(*mcp.ServerRequest[*mcp.CallToolParamsRaw])
				if !ok || r.Params == nil {
					return nil, errors.New("invalid request")
				}
				start := time.Now()
				res, err := sup.Call(ctx, name, r.Params.Name, r.Params.Arguments)
				isErr := res != nil && res.IsError
				logCall(logger, method, name, r.Params.Name, start, err, isErr)
				if err != nil {
					return nil, err
				}
				return res, nil
			}
			return next(ctx, method, req)
		}
	})
	return srv
}

func logCall(l *slog.Logger, method, server, tool string, start time.Time, err error, toolErr bool) {
	cat := "ok"
	switch {
	case err == nil && toolErr:
		cat = "tool_error"
	case err == nil:
	case errors.Is(err, ErrToolDenied):
		cat = "denied"
	case errors.Is(err, ErrBusy):
		cat = "busy"
	case errors.Is(err, ErrProcessLimit):
		cat = "process_limit"
	case errors.Is(err, ErrRestartDelay):
		cat = "restart_delay"
	case isRPCError(err):
		cat = "child_error"
	case errors.Is(err, context.DeadlineExceeded):
		cat = "timeout"
	case errors.Is(err, context.Canceled):
		cat = "canceled"
	default:
		cat = "process_error"
	}
	l.Info("call", "method", method, "server", server, "tool", tool, "duration_ms", time.Since(start).Milliseconds(), "status", cat)
}

func isRPCError(err error) bool {
	var je *jsonrpc.Error
	return errors.As(err, &je)
}

// sessionTimeout is the SDK idle-session timeout: idle_timeout, but never
// shorter than twice the server's call_timeout so a long call is not orphaned.
func sessionTimeout(cfg *Config, name string) time.Duration {
	d := time.Duration(cfg.IdleTimeout)
	if m := 2 * time.Duration(cfg.Servers[name].CallTimeout); m > d {
		d = m
	}
	return d
}
