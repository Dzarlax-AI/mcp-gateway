package main

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"time"

	"tailscale.com/logtail"
	"tailscale.com/tsnet"

	"mcp-gateway/internal/node"
)

// whoIs adapts the tsnet LocalClient to node.PeerIdentifier.
type whoIs struct{ ts *tsnet.Server }

func (w whoIs) WhoIs(ctx context.Context, remoteAddr string) (string, []string, error) {
	lc, err := w.ts.LocalClient()
	if err != nil {
		return "", nil, err
	}
	r, err := lc.WhoIs(ctx, remoteAddr)
	if err != nil {
		return "", nil, err
	}
	if r == nil || r.Node == nil {
		return "", nil, errors.New("no node information")
	}
	return string(r.Node.StableID), append([]string(nil), r.Node.Tags...), nil
}

// listenTailnet brings up the dedicated tsnet node and listens on :443.
func listenTailnet(cfg *node.Config, authKey string) (*tsnet.Server, net.Listener, node.PeerIdentifier, string, error) {
	// Explicit decisions, documented in the runbook:
	//  - The auth key comes only from tsnet_auth_key_file. TS_AUTHKEY /
	//    TS_AUTH_KEY from the environment are removed so tsnet cannot pick them
	//    up silently.
	//  - tsnet log upload to Tailscale (logtail) is disabled; the interactive
	//    login URL (UserLogf) and all tsnet logs are discarded so neither the
	//    URL nor internals reach stderr. Registration problems surface only as
	//    a generic error.
	os.Unsetenv("TS_AUTHKEY")
	os.Unsetenv("TS_AUTH_KEY")
	os.Setenv("TS_NO_LOGS_NO_SUPPORT", "true")
	logtail.Disable()
	discard := func(string, ...any) {}
	ts := &tsnet.Server{
		Hostname:  cfg.TailnetHostname,
		Dir:       cfg.TSNetStateDir,
		AuthKey:   authKey,
		Ephemeral: false,
		Logf:      discard,
		UserLogf:  discard,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	st, err := ts.Up(ctx)
	if err != nil {
		ts.Close()
		return nil, nil, nil, "", errors.New("tailnet start failed")
	}
	fqdn := ""
	if st != nil && st.Self != nil {
		fqdn = strings.TrimSuffix(st.Self.DNSName, ".")
	}
	ln, err := ts.Listen("tcp", ":443")
	if err != nil {
		ts.Close()
		return nil, nil, nil, "", errors.New("tailnet listen failed")
	}
	return ts, ln, whoIs{ts}, fqdn, nil
}
