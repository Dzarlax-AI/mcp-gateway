// Command mcp-node hosts local stdio MCP servers behind one pinned mutual-TLS
// listener on a dedicated Tailscale identity (tsnet).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"mcp-gateway/internal/node"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		err = keygen(os.Args[2:])
	case "spki":
		err = spki(os.Args[2:])
	case "check":
		err = check(os.Args[2:])
	case "probe":
		err = probe(os.Args[2:])
	case "serve":
		err = serve(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "mcp-node:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: mcp-node keygen -out FILE | spki -key FILE | check -config FILE | probe -server-file FILE | serve -config FILE")
	os.Exit(2)
}

func keygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	out := fs.String("out", "", "new key file (must not exist)")
	if err := fs.Parse(args); err != nil || *out == "" {
		return errors.New("keygen requires -out")
	}
	h, err := node.GenerateKeyFile(*out)
	if err != nil {
		return err
	}
	fmt.Println(node.FormatPin(h))
	return nil
}

func spki(args []string) error {
	fs := flag.NewFlagSet("spki", flag.ContinueOnError)
	key := fs.String("key", "", "key file")
	if err := fs.Parse(args); err != nil || *key == "" {
		return errors.New("spki requires -key")
	}
	// Accepts the gateway key types too (ECDSA P-256 and Ed25519); the node's
	// own TLS key is still restricted to P-256 where it is loaded.
	h, err := node.LoadAnyKeySPKI(*key)
	if err != nil {
		return fmt.Errorf("key file: %w", err)
	}
	fmt.Println(node.FormatPin(h))
	return nil
}

func loadConfig(name string, args []string) (*node.Config, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	path := fs.String("config", "", "config file")
	if err := fs.Parse(args); err != nil || *path == "" {
		return nil, fmt.Errorf("%s requires -config", name)
	}
	return node.LoadConfig(*path)
}

func check(args []string) error {
	cfg, err := loadConfig("check", args)
	if err != nil {
		return err
	}
	if _, err := node.ReadToken(cfg.TokenFile); err != nil {
		return err
	}
	if _, err := node.LoadKeyFile(cfg.TLSKeyFile); err != nil {
		return fmt.Errorf("tls_key_file: %w", err)
	}
	names := make([]string, 0, len(cfg.Servers))
	for n := range cfg.Servers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		// Parse env files (no child is started); errors are sanitized.
		if _, err := cfg.Servers[n].ChildEnv(); err != nil {
			return fmt.Errorf("servers.%s.%w", n, err)
		}
	}
	for _, n := range names {
		fmt.Printf("%s tools=%d\n", n, len(cfg.Servers[n].Tools))
	}
	return nil
}

func probe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	path := fs.String("server-file", "", "one server definition (servers.<name> schema), mode 0600")
	if err := fs.Parse(args); err != nil || *path == "" {
		return errors.New("probe requires -server-file")
	}
	sc, err := node.ReadServerFile(*path)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	tools, err := node.ProbeServer(ctx, sc)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		Tools []node.ProbeTool `json:"tools"`
	}{tools})
}

func serve(args []string) error {
	cfg, err := loadConfig("serve", args)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	sup, err := node.NewSupervisor(cfg, logger)
	if err != nil {
		return err
	}
	defer sup.Shutdown()
	var ss *node.StatusServer
	if cfg.StatusSocket != "" {
		if ss, err = node.StartStatusServer(cfg, sup, node.StatusOptions{}); err != nil {
			return err
		}
		defer ss.Close()
	}
	// Peer rejections are also recorded (category only) for the status socket.
	nodeLogger := slog.New(sup.Recorder().WrapHandler(logger.Handler()))

	var authKey string
	if cfg.TSNetAuthKeyFile != "" {
		if b, err := os.ReadFile(cfg.TSNetAuthKeyFile); err == nil {
			authKey = strings.TrimSpace(string(b))
		}
	}
	ts, ln, ident, fqdn, err := listenTailnet(cfg, authKey)
	authKey = ""
	if err != nil {
		return err
	}
	defer ts.Close()
	n, err := node.New(cfg, sup, ident, nodeLogger)
	if err != nil {
		return err
	}
	if ss != nil {
		ss.SetTailnet(true, fqdn)
	}
	n.SetFQDN(fqdn) // empty if unknown: only the bare hostname is then accepted
	srv := n.HTTPServer(n.Handler())
	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	srv.BaseContext = func(net.Listener) context.Context { return baseCtx }
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(n.Listener(ln)) }()
	logger.Info("serving", "node", cfg.NodeName, "servers", len(cfg.Servers))
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	logger.Info("shutting down")
	if ss != nil {
		ss.Close()
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		cancelBase() // cancel in-flight calls (forwards notifications/cancelled)
		srv.Close()
	}
	sup.Shutdown() // only after handlers finished or were cancelled
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
