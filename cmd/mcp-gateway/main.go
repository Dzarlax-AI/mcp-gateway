package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"mcp-gateway/internal/admin"
	"mcp-gateway/internal/audit"
	"mcp-gateway/internal/catalog"
	"mcp-gateway/internal/envflag"
	"mcp-gateway/internal/skills"
	"mcp-gateway/internal/store"
	"mcp-gateway/internal/upstream"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mcp-gateway/internal/accessauth"
	"mcp-gateway/internal/config"
	"mcp-gateway/internal/gateway"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		if healthCheck() != nil {
			os.Exit(1)
		}
		return
	}
	if e := run(); e != nil {
		log.Print(e)
		os.Exit(1)
	}
}
func run() error {
	// Removed admin settings are rejected even when no admin listener is configured.
	if e := removedAdminSettings(); e != nil {
		return e
	}
	auditSink, e := audit.FromEnv()
	if e != nil {
		return e
	}
	// Parsed before storage opens; an invalid list stops startup without touching it.
	if e := upstream.ConfigureInternalRoutes(os.Getenv(config.InternalRoutesEnv)); e != nil {
		return e
	}
	if e := upstream.ConfigureClientKeyFile(os.Getenv(upstream.ClientKeyFileEnv)); e != nil {
		return e
	}
	addr := os.Getenv("GATEWAY_LISTEN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	origin := os.Getenv("GATEWAY_PUBLIC_ORIGIN")
	if e := validateListen(addr, origin); e != nil {
		return e
	}
	path := os.Getenv("GATEWAY_CONFIG")
	if path == "" {
		path = "config/local.json"
	}
	registry, e := openRegistry()
	if e != nil {
		return startupHint(e)
	}
	if registry != nil {
		defer registry.Close()
	}
	if os.Getenv("GATEWAY_ADMIN_ADDR") != "" && registry == nil {
		return errors.New("admin requires sqlite or postgres storage")
	}
	var catalogs *catalog.Provider
	searchEnabled, err := envflag.Bool("GATEWAY_TOOL_SEARCH_ENABLED")
	if err != nil {
		return errors.New("GATEWAY_TOOL_SEARCH_ENABLED must be a boolean")
	}
	if searchEnabled {
		catalogs = catalog.New()
		defer catalogs.Close()
	}
	batch, e := readBatchOptions(catalogs != nil)
	if e != nil {
		return e
	}
	oauth, e := accessOAuthOptions(origin)
	if e != nil {
		return e
	}
	skillSource, skillTools, e := skillsFromEnv()
	if e != nil {
		return e
	}
	seen := &gateway.SeenClients{}
	h, e := (&gateway.Gateway{Seen: seen, Skills: skillSource, SkillTools: skillTools, Path: path, Store: registry, Catalog: catalogs, ReadBatch: batch, Timeout: 10 * time.Second, PublicOrigin: origin, AccessOAuth: oauth, Audit: auditSink}).Handler()
	if e != nil {
		return startupHint(e)
	}
	listeners := []net.Listener{}
	servers := []*http.Server{}
	defer func() {
		for _, l := range listeners {
			l.Close()
		}
	}()
	add := func(address string, handler http.Handler) error {
		l, e := net.Listen("tcp", address)
		if e != nil {
			return errors.New("cannot open listener")
		}
		listeners = append(listeners, l)
		servers = append(servers, &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second})
		return nil
	}
	if e = add(addr, h); e != nil {
		return e
	}
	if adminAddr := os.Getenv("GATEWAY_ADMIN_ADDR"); adminAddr != "" {
		adminOrigin := os.Getenv("GATEWAY_ADMIN_ORIGIN")
		if adminOrigin == "" {
			adminOrigin = "http://" + adminAddr
		}
		if e = validateAdminListen(adminAddr, adminOrigin); e != nil {
			return e
		}
		opts, e := adminOptions(adminOrigin)
		if e != nil {
			return e
		}
		opts.ClientSeen = seen.Has
		if opts.DemoURL = os.Getenv("GATEWAY_DEMO_SERVER_URL"); opts.DemoURL != "" && !config.ValidURL(opts.DemoURL) {
			return errors.New("GATEWAY_DEMO_SERVER_URL must be an http URL with a loopback IP")
		}
		opts.Audit = auditSink
		opts.Skills = skillSource
		opts.Catalog = catalogs
		opts.BatchClassified = batch != nil
		opts.MCPEndpoint = connectionEndpoint(addr, origin)
		a, e := admin.New(registry, opts)
		if e != nil {
			return e
		}
		if e = add(adminAddr, a); e != nil {
			return e
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, len(servers))
	for i, s := range servers {
		go func() { log.Print("gateway listening on ", listeners[i].Addr()); done <- s.Serve(listeners[i]) }()
	}
	select {
	case <-ctx.Done():
	case e = <-done:
	}
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, s := range servers {
		s.Shutdown(c)
	}
	if e == nil || errors.Is(e, http.ErrServerClosed) {
		return nil
	}
	return errors.New("HTTP server stopped unexpectedly")
}

func accessOAuthOptions(publicOrigin string) (*accessauth.Verifier, error) {
	enabled, err := envflag.Bool("GATEWAY_MCP_ACCESS_ENABLED")
	if err != nil {
		return nil, errors.New("GATEWAY_MCP_ACCESS_ENABLED must be a boolean")
	}
	issuer, audience, rawMap := os.Getenv("GATEWAY_MCP_ACCESS_ISSUER"), os.Getenv("GATEWAY_MCP_ACCESS_AUD"), os.Getenv("GATEWAY_MCP_ACCESS_USER_MAP")
	if !enabled {
		if issuer != "" || audience != "" || rawMap != "" {
			return nil, errors.New("Access OAuth settings require GATEWAY_MCP_ACCESS_ENABLED=true")
		}
		return nil, nil
	}
	if publicOrigin == "" || issuer == "" || audience == "" || rawMap == "" {
		return nil, errors.New("Access OAuth requires public origin, issuer, audience and user map")
	}
	obj, err := config.DecodeObject([]byte(rawMap))
	if err != nil || len(obj) == 0 {
		return nil, errors.New("GATEWAY_MCP_ACCESS_USER_MAP must be a nonempty strict JSON object")
	}
	users := make(map[string]string, len(obj))
	for email, value := range obj {
		principal, ok := value.(string)
		if !ok {
			return nil, errors.New("GATEWAY_MCP_ACCESS_USER_MAP values must be principal IDs")
		}
		users[email] = principal
	}
	v, err := accessauth.New(accessauth.Options{Issuer: issuer, Audience: audience, Users: users})
	if err != nil {
		return nil, errors.New("invalid Access OAuth configuration")
	}
	return v, nil
}

func connectionEndpoint(addr, publicOrigin string) string {
	if endpoint := os.Getenv("GATEWAY_MCP_EXTERNAL_URL"); endpoint != "" {
		return endpoint
	}
	if publicOrigin == "" {
		return "http://" + addr + "/mcp"
	}
	return ""
}

// startupHint adds the next step to storage errors, which name no cause of their own.
// It never repeats configured paths, addresses or driver messages.
func startupHint(err error) error {
	switch {
	case errors.Is(err, store.ErrEmpty):
		return fmt.Errorf("%w; run \"registry import --file config/bootstrap.json\" before the first start", err)
	case err == store.ErrStore:
		return fmt.Errorf("%w; check that the database is reachable and \"registry migrate\" has been run; a SQLite file must have mode 0600 and belong to the gateway's user", err)
	}
	return err
}

func openRegistry() (store.Store, error) {
	kind := os.Getenv("GATEWAY_STORAGE")
	if kind == "" || kind == "file" {
		return nil, nil
	}
	location := os.Getenv("GATEWAY_DATABASE_URL")
	if kind == "sqlite" {
		location = os.Getenv("GATEWAY_SQLITE_PATH")
		if location == "" {
			location = "/var/lib/gateway/gateway.db"
		}
	}
	key, e := base64.StdEncoding.DecodeString(os.Getenv("GATEWAY_SECRET_KEY"))
	if e != nil || len(key) != 32 {
		return nil, errors.New("GATEWAY_SECRET_KEY requires base64-encoded 32 bytes")
	}
	return store.Open(kind, location, key)
}
func validateAdminListen(addr, origin string) error {
	u, e := url.Parse(origin)
	if e != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return errors.New("invalid admin origin")
	}
	host, port, e := net.SplitHostPort(addr)
	ip := net.ParseIP(host)
	p, pe := strconv.Atoi(port)
	if e != nil || ip == nil || pe != nil || p < 1 || p > 65535 {
		return errors.New("admin requires literal IP and port")
	}
	if u.Scheme == "https" {
		return gateway.ValidatePublicOrigin(origin)
	}
	if u.Scheme != "http" || !ip.IsLoopback() || u.Host != addr {
		return errors.New("non-loopback admin requires HTTPS origin")
	}
	return nil
}

func validateListen(addr, origin string) error {
	if e := gateway.ValidatePublicOrigin(origin); e != nil {
		return e
	}
	host, port, e := net.SplitHostPort(addr)
	ip := net.ParseIP(host)
	p, pe := strconv.Atoi(port)
	if e != nil || ip == nil || pe != nil || p < 1 || p > 65535 || (!ip.IsLoopback() && origin == "") {
		return errors.New("listen address requires a literal IP and port; non-loopback requires public HTTPS origin")
	}
	return nil
}

// removedAdminSettings rejects the removed authentik admin mode and its
// trusted-proxy settings. Empty values are ignored; only names are reported.
func removedAdminSettings() error {
	if os.Getenv("GATEWAY_ADMIN_AUTH_MODE") == "authentik" {
		return errors.New("GATEWAY_ADMIN_AUTH_MODE=authentik was removed; use cloudflare or token")
	}
	for _, name := range []string{"GATEWAY_ADMIN_TRUSTED_PROXY_CIDRS", "GATEWAY_ADMIN_ALLOWED_USERS", "GATEWAY_ADMIN_ALLOWED_GROUPS"} {
		if os.Getenv(name) != "" {
			return errors.New(name + " is no longer supported; the authentik admin mode was removed, use GATEWAY_ADMIN_AUTH_MODE=cloudflare or token")
		}
	}
	return nil
}

func adminOptions(origin string) (admin.Options, error) {
	if err := removedAdminSettings(); err != nil {
		return admin.Options{}, err
	}
	list := func(name string) []string {
		if raw := os.Getenv(name); raw != "" {
			return strings.Split(raw, ",")
		}
		return nil
	}
	return admin.Options{AccessIssuer: os.Getenv("GATEWAY_ADMIN_ACCESS_ISSUER"), AccessAudience: os.Getenv("GATEWAY_ADMIN_ACCESS_AUD"), AccessEmails: list("GATEWAY_ADMIN_ACCESS_ALLOWED_EMAILS"), Token: os.Getenv("GATEWAY_ADMIN_TOKEN"), Origin: origin, BasePath: os.Getenv("GATEWAY_ADMIN_BASE_PATH"), AuthMode: os.Getenv("GATEWAY_ADMIN_AUTH_MODE")}, nil
}

// skillsFromEnv returns an untyped nil when skills are disabled. The directory and
// the tools flag are then ignored, so turning one flag off rolls the feature back.
func skillsFromEnv() (source skills.Source, tools bool, err error) {
	enabled, err := envflag.Bool("GATEWAY_SKILLS_ENABLED")
	if err != nil {
		return nil, false, errors.New("GATEWAY_SKILLS_ENABLED must be a boolean")
	}
	if !enabled {
		return nil, false, nil
	}
	if tools, err = envflag.SkillTools(); err != nil {
		return nil, false, err
	}
	loaded, err := skills.Open(os.Getenv("GATEWAY_SKILLS_DIR"), log.Printf)
	if err != nil {
		return nil, false, err
	}
	return loaded, tools, nil
}

// readBatchOptions validates the explicit opt-in without mutating registry data.
func readBatchOptions(searchEnabled bool) (*gateway.ReadBatchExecutor, error) {
	enabled, err := envflag.Bool("GATEWAY_READ_BATCH_ENABLED")
	if err != nil {
		return nil, errors.New("GATEWAY_READ_BATCH_ENABLED must be a boolean")
	}
	if !enabled {
		return nil, nil
	}
	if !searchEnabled {
		return nil, errors.New("read batch requires tool search")
	}
	// Removed modes and the operator allowlist: empty values are ignored,
	// non-empty ones fail startup. Only names are reported, never values.
	switch mode := os.Getenv("GATEWAY_READ_BATCH_POLICY_MODE"); mode {
	case "", "classified":
	case "file", "registry":
		return nil, errors.New("read batch policy mode " + mode + " was removed; use GATEWAY_READ_BATCH_POLICY_MODE=classified")
	default:
		return nil, errors.New("invalid read batch policy mode")
	}
	if os.Getenv("GATEWAY_READ_BATCH_ALLOWLIST") != "" {
		return nil, errors.New("GATEWAY_READ_BATCH_ALLOWLIST is no longer supported; the file read batch mode was removed, use GATEWAY_READ_BATCH_POLICY_MODE=classified")
	}
	return gateway.NewReadBatchExecutor(), nil
}
