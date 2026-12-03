package node

import (
	"context"
	"log/slog"
	"net"
	"sync"
	"time"
)

// maxPendingChecks bounds simultaneous identity lookups; excess connections are
// closed immediately.
const maxPendingChecks = 16

// PeerIdentifier resolves the tailnet identity of a remote address.
type PeerIdentifier interface {
	WhoIs(ctx context.Context, remoteAddr string) (nodeID string, tags []string, err error)
}

// GuardListener wraps a listener and closes every connection whose peer is not
// an allowed node with an allowed tag, before any bytes are read (so before
// the TLS handshake). Failures are closed silently and logged as a category
// plus the peer node id only.
type GuardListener struct {
	inner net.Listener
	ident PeerIdentifier
	nodes map[string]bool
	tags  map[string]bool
	log   *slog.Logger

	sem       chan struct{} // bounds concurrent WhoIs checks
	ch        chan net.Conn
	done      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
}

// NewGuardListener starts accepting on inner. nodes and tags must be non-empty.
func NewGuardListener(inner net.Listener, ident PeerIdentifier, nodes, tags []string, log *slog.Logger) *GuardListener {
	g := &GuardListener{inner: inner, ident: ident, nodes: map[string]bool{}, tags: map[string]bool{}, log: log,
		sem: make(chan struct{}, maxPendingChecks), ch: make(chan net.Conn), done: make(chan struct{})}
	for _, n := range nodes {
		g.nodes[n] = true
	}
	for _, t := range tags {
		g.tags[t] = true
	}
	go g.loop()
	return g
}

func (g *GuardListener) loop() {
	for {
		c, err := g.inner.Accept()
		if err != nil {
			select {
			case <-g.done:
				return
			default:
			}
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			g.closeOnce.Do(func() { close(g.done) })
			return
		}
		select {
		case g.sem <- struct{}{}:
		default:
			g.log.Warn("peer rejected", "category", "too_many_pending")
			c.Close()
			continue
		}
		g.wg.Add(1)
		go func() {
			defer g.wg.Done()
			defer func() { <-g.sem }()
			g.vet(c)
		}()
	}
}

func (g *GuardListener) vet(c net.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id, tags, err := g.ident.WhoIs(ctx, c.RemoteAddr().String())
	if err != nil {
		g.log.Warn("peer rejected", "category", "whois_error")
		c.Close()
		return
	}
	if !g.nodes[id] {
		g.log.Warn("peer rejected", "category", "node_not_allowed", "peer_node_id", id)
		c.Close()
		return
	}
	ok := false
	for _, t := range tags {
		if g.tags[t] {
			ok = true
		}
	}
	if !ok {
		g.log.Warn("peer rejected", "category", "tag_not_allowed", "peer_node_id", id)
		c.Close()
		return
	}
	select {
	case g.ch <- c:
	case <-g.done:
		c.Close()
	}
}

// Accept returns the next vetted connection.
func (g *GuardListener) Accept() (net.Conn, error) {
	select {
	case c := <-g.ch:
		return c, nil
	case <-g.done:
		return nil, net.ErrClosed
	}
}

// Close stops the listener.
func (g *GuardListener) Close() error {
	g.closeOnce.Do(func() { close(g.done) })
	return g.inner.Close()
}

// Addr returns the inner address.
func (g *GuardListener) Addr() net.Addr { return g.inner.Addr() }
