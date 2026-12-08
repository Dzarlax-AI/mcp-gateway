package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"mcp-gateway/internal/store"
	"mcp-gateway/internal/upstream"
)

const (
	nodeNoticeTTL      = 5 * time.Minute
	nodeNoticeMaxHosts = 16
	nodeNoticeTimeout  = 3 * time.Minute
)

// nodeCheck is the cached, display-only result of comparing one known node's
// manifest with the registry. It holds counts only: no token, no pin beyond the
// import form's own prefill values, and no error text from the node.
type nodeCheck struct {
	at                                   time.Time
	revision                             int64  // snapshot the result was computed against
	digest                               string // digest of the host's records at that snapshot
	route, pin, node                     string
	create, update, reset, conflict, rem int
	failed                               bool
}

// nodeGroup is a known node derived from the registry: a host whose node-owned
// records all share one route and pin and whose stored credential may be reused.
type nodeGroup struct{ host, route, pin, digest string }

// nodeNotice is what the servers page renders.
type nodeNotice struct {
	Text, Host, Route, Pin string
	Failed                 bool
}

// knownNodeGroups lists checkable nodes. A host is skipped unless
// effectiveNodeToken accepts its own route and pin, so a stored token is never
// sent to an identity that not every record of the host already confirms.
func knownNodeGroups(snap store.Snapshot) []nodeGroup {
	first := map[string]nodeGroup{}
	for _, s := range snap.Config.Servers {
		host := hostKey(s.URL)
		if host == "" || !nodeOwned(s, host) {
			continue
		}
		if _, ok := first[host]; !ok {
			first[host] = nodeGroup{host: host, route: s.InternalRoute, pin: s.TLSServerSPKISHA256}
		}
	}
	out := []nodeGroup{}
	for _, g := range first {
		if !upstream.ValidNodeHost(g.host) {
			continue
		}
		if _, _, ok := effectiveNodeToken(snap, g.host, g.route, g.pin, ""); !ok {
			continue
		}
		g.digest = nodeDigest(snap, g.host)
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].host < out[j].host })
	return out
}

// nodeDigest covers what planNodeImport reads for one host: its node-owned
// records and any record sharing a node ID prefix (possible conflicts). Secret
// values are not included; credential agreement is enforced at fetch time.
func nodeDigest(snap store.Snapshot, host string) string {
	prefixes := map[string]bool{}
	for id, s := range snap.Config.Servers {
		if nodeOwned(s, host) {
			prefixes[strings.SplitN(id, ".", 2)[0]+"."] = true
		}
	}
	type rec struct {
		ID, URL, Route, Pin, Desc, TokenRef     string
		Owned, ClientAuth, AuthHeader, TokenEnv bool
	}
	ids := []string{}
	for id := range snap.Config.Servers {
		for p := range prefixes {
			if strings.HasPrefix(id, p) {
				ids = append(ids, id)
				break
			}
		}
	}
	sort.Strings(ids)
	recs := []rec{}
	for _, id := range ids {
		s := snap.Config.Servers[id]
		recs = append(recs, rec{id, s.URL, s.InternalRoute, s.TLSServerSPKISHA256, s.Description, s.TokenRef, nodeOwned(s, host), s.TLSClientAuth, s.AuthHeader != "", s.TokenEnv != ""})
	}
	raw, _ := json.Marshal(recs)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

func joinAnd(parts []string) string {
	if len(parts) <= 1 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// nodeNotices returns the banners for the current registry snapshot and, when
// the cache is missing or stale, starts at most one background refresh. It never
// blocks on the network and never writes.
func (h *handler) nodeNotices(snap store.Snapshot) []nodeNotice {
	if _, ok := upstream.ClientSPKI(); !ok {
		return nil
	}
	groups := knownNodeGroups(snap)
	if len(groups) > nodeNoticeMaxHosts {
		groups = groups[:nodeNoticeMaxHosts]
	}
	if len(groups) == 0 {
		return nil
	}
	now := time.Now()
	var out []nodeNotice
	var stale []nodeGroup // only these are refetched; fresh nodes keep their TTL
	h.mu.Lock()
	var newest int64
	for _, c := range h.nodeChecks {
		if c.revision > newest {
			newest = c.revision
		}
	}
	for _, g := range groups {
		c, ok := h.nodeChecks[g.host]
		valid := ok && c.digest == g.digest && c.route == g.route && c.pin == g.pin
		if !valid || now.Sub(c.at) > nodeNoticeTTL {
			stale = append(stale, g)
		}
		if !valid {
			continue
		}
		n := nodeNotice{Host: g.host, Route: g.route, Pin: g.pin}
		name := c.node
		if name == "" {
			name = g.host
		}
		switch {
		case c.failed:
			n.Failed = true
			n.Text = fmt.Sprintf("Could not read the manifest of node %s (checked %s). Use Import node to check it.", name, ageLabel(c.at))
		case c.create+c.update+c.reset+c.conflict > 0:
			var parts []string
			if c.create > 0 {
				parts = append(parts, plural(c.create, "new server", "new servers"))
			}
			if c.update > 0 {
				parts = append(parts, plural(c.update, "changed server", "changed servers"))
			}
			if c.reset > 0 {
				parts = append(parts, plural(c.reset, "identity change", "identity changes"))
			}
			if c.conflict > 0 {
				parts = append(parts, plural(c.conflict, "conflicting server", "conflicting servers"))
			}
			n.Text = fmt.Sprintf("Node %s (%s) has %s.", name, g.host, joinAnd(parts))
			if c.rem > 0 {
				n.Text += fmt.Sprintf(" Removed on node: %d.", c.rem)
			}
		default:
			continue
		}
		out = append(out, n)
	}
	var ctx context.Context
	start := len(stale) > 0 && !h.nodeRefreshing && !h.nodeImporting && snap.Revision >= newest
	if start {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), nodeNoticeTimeout)
		h.nodeRefreshing, h.nodeRefreshCancel = true, cancel
	}
	h.mu.Unlock()
	if start {
		go h.refreshNodeChecks(ctx, stale)
	}
	return out
}

// refreshNodeChecks reads each node manifest once and caches only the summary.
// ctx is independent of the page request and is cancelled when an import starts.
// Each host is re-read from a fresh snapshot just before its fetch.
func (h *handler) refreshNodeChecks(ctx context.Context, groups []nodeGroup) {
	defer func() {
		h.mu.Lock()
		if h.nodeRefreshCancel != nil {
			h.nodeRefreshCancel()
		}
		h.nodeRefreshing, h.nodeRefreshCancel = false, nil
		hook := h.nodeRefreshHook
		h.mu.Unlock()
		if hook != nil {
			hook()
		}
	}()
	if h.nodeRefreshStart != nil {
		h.nodeRefreshStart()
	}
	for _, g := range groups {
		h.mu.Lock()
		busy := h.nodeImporting
		h.mu.Unlock()
		if busy || ctx.Err() != nil {
			return
		}
		fresh, err := h.s.ReadSnapshot(ctx)
		if err != nil {
			continue
		}
		var cur *nodeGroup
		for _, k := range knownNodeGroups(fresh) {
			if k.host == g.host && k.route == g.route && k.pin == g.pin {
				k := k
				cur = &k
			}
		}
		if cur == nil {
			continue
		}
		token, supplied, ok := effectiveNodeToken(fresh, cur.host, cur.route, cur.pin, "")
		if !ok {
			continue
		}
		c := nodeCheck{at: time.Now(), revision: fresh.Revision, digest: cur.digest, route: cur.route, pin: cur.pin}
		m, err := h.fetchNodeManifest(ctx, cur.host, cur.route, cur.pin, token)
		if ctx.Err() != nil {
			return // aborted by an import or timeout: discard
		}
		if err != nil {
			c.failed = true
		} else {
			plan := planNodeImport(fresh, m, cur.host, cur.route, cur.pin, token, supplied, "")
			c.node = m.Node
			for _, it := range plan.Items {
				switch it.Action {
				case nodeCreate:
					c.create++
				case nodeUpdate:
					c.update++
				case nodeReset:
					c.reset++
				case nodeConflict:
					c.conflict++
				}
			}
			c.rem = len(plan.Removed)
		}
		h.mu.Lock()
		if h.nodeChecks == nil {
			h.nodeChecks = map[string]nodeCheck{}
		}
		if old, ok := h.nodeChecks[cur.host]; !ok || old.revision <= c.revision {
			if len(h.nodeChecks) >= 4*nodeNoticeMaxHosts {
				h.nodeChecks = map[string]nodeCheck{}
			}
			h.nodeChecks[cur.host] = c
		}
		h.mu.Unlock()
	}
}
