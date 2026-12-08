package admin

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"mcp-gateway/internal/config"
	"mcp-gateway/internal/store"
	"mcp-gateway/internal/upstream"
)

//go:embed node_import.js
var nodeImportJS string

var nodeImportTpl = template.Must(template.New("node-import").Parse(nodeImportTemplate))

const (
	nodeCreate    = "create"
	nodeUnchanged = "unchanged"
	nodeUpdate    = "update"
	nodeReset     = "reset"
	nodeConflict  = "conflict"

	nodeFetchFailure = "The node did not answer on this route with the pinned certificate, or did not return a valid manifest. No changes were saved."
)

// nodeItem is one manifest server in the preview.
type nodeItem struct {
	Name, ID, URL, Description string
	Action                     string
	Note                       string   // conflict reason
	Changes                    []string // non-identity changes that will be written
	Resets                     []string // identity change: what changes and what is cleared
	Tools                      int      // tools the node offers; informational only
	credentialReplaced         bool
	identityChanged            bool
}

type nodePlan struct {
	Node, Host, Route, Pin string
	Items                  []nodeItem
	Removed                []string
	NeedsConfirm           bool
	Writes                 int
	Hash                   string
}

// nodeOwned reports whether a record is a node-mode server on this host. Only
// such records may be updated by an import; everything else is never touched.
func nodeOwned(s config.Server, host string) bool {
	return s.InternalRoute != "" && s.TLSServerSPKISHA256 != "" && s.TLSClientAuth && hostKey(s.URL) == host
}

func nodeServerURL(host, name string) string { return "https://" + host + "/mcp/" + name }

// planNodeImport compares a manifest with the registry and writes nothing.
// tokenSupplied tells whether the operator typed a token; token is the value that
// would be stored (typed, or reused from an existing server of this node).
func planNodeImport(snap store.Snapshot, m upstream.NodeManifest, host, route, pin, token string, tokenSupplied bool, credDigest string) nodePlan {
	c := snap.Config
	plan := nodePlan{Node: m.Node, Host: host, Route: route, Pin: pin}
	servers := append([]upstream.NodeManifestServer(nil), m.Servers...)
	sort.Slice(servers, func(i, j int) bool { return servers[i].Name < servers[j].Name })
	inManifest := map[string]bool{}
	for _, ms := range servers {
		id := m.Node + "." + ms.Name
		inManifest[id] = true
		item := nodeItem{Name: ms.Name, ID: id, URL: nodeServerURL(host, ms.Name), Description: ms.Description, Tools: len(ms.Tools)}
		existing, exists := c.Servers[id]
		switch {
		case !config.ValidServerID(id) || !config.ValidHTTPS(item.URL):
			item.Action, item.Note = nodeConflict, "The server ID derived from the node and server names is not valid. It is skipped."
		case !exists:
			item.Action = nodeCreate
			item.Changes = []string{"Created disabled with no tools enabled. Run Check, then enable it."}
		case !nodeOwned(existing, host):
			item.Action, item.Note = nodeConflict, "A server with this ID already exists and is not managed by this node host (a manual record, or one imported from another host name). It is left unchanged. To move a node to a new host name, delete the old records explicitly first."
		case existing.AuthHeader != "" || existing.TokenEnv != "":
			item.Action, item.Note = nodeConflict, "This server uses a custom credential source that import does not manage. It is left unchanged."
		default:
			planOwnedNodeServer(snap, &item, existing, route, pin, token, tokenSupplied)
		}
		if item.Action != nodeConflict && item.Action != nodeUnchanged {
			plan.Writes++
		}
		if item.identityChanged {
			plan.NeedsConfirm = true
		}
		plan.Items = append(plan.Items, item)
	}
	for id, s := range c.Servers {
		if nodeOwned(s, host) && !inManifest[id] {
			plan.Removed = append(plan.Removed, id)
		}
	}
	sort.Strings(plan.Removed)
	type hashItem struct {
		ID, Action, URL, Description string
		Changes, Resets              []string
	}
	hi := []hashItem{}
	for _, it := range plan.Items {
		hi = append(hi, hashItem{it.ID, it.Action, it.URL, it.Description, it.Changes, it.Resets})
	}
	// The hash also covers the manifest content that was shown, in canonical form
	// (servers by name, tools sorted), so ordering alone never changes it.
	type manifestEntry struct {
		Name, Description, ConfigHash string
		Tools                         []string
	}
	me := []manifestEntry{}
	for _, ms := range servers {
		tools := append([]string{}, ms.Tools...)
		sort.Strings(tools)
		me = append(me, manifestEntry{ms.Name, ms.Description, ms.ConfigHash, tools})
	}
	raw, _ := json.Marshal([]any{snap.Revision, plan.Node, host, route, pin, hi, plan.Removed, tokenSupplied, credDigest, me})
	sum := sha256.Sum256(raw)
	plan.Hash = hex.EncodeToString(sum[:])
	return plan
}

func planOwnedNodeServer(snap store.Snapshot, item *nodeItem, existing config.Server, route, pin, token string, tokenSupplied bool) {
	if tokenSupplied {
		stored, err := store.ResolveSnapshotSecret(snap, item.ID)
		item.credentialReplaced = existing.TokenRef == "" || err != nil || stored != token
	}
	if existing.TokenRef == "" {
		item.credentialReplaced = true
	}
	if existing.URL != item.URL {
		item.Resets = append(item.Resets, "Endpoint URL changes.")
	}
	if existing.InternalRoute != route {
		item.Resets = append(item.Resets, "Internal route changes from "+existing.InternalRoute+" to "+route+".")
	}
	if existing.TLSServerSPKISHA256 != pin {
		item.Resets = append(item.Resets, "Pinned node key changes.")
	}
	if len(item.Resets) > 0 {
		item.identityChanged = true
		item.Action = nodeReset
		item.Resets = append(item.Resets, nodeResetEffects(snap.Config, item.ID, existing)...)
	} else if item.credentialReplaced {
		item.Action = nodeUpdate
	}
	if existing.Description != item.Description {
		if item.Action == "" {
			item.Action = nodeUpdate
		}
		item.Changes = append(item.Changes, "Description updated.")
	}
	if item.credentialReplaced {
		item.Changes = append(item.Changes, "Credential replaced. The server is disabled, batch read is turned off and manual read approvals are cleared; tools and permissions are kept.")
	}
	if item.Action == "" {
		item.Action = nodeUnchanged
	}
}

// nodeResetEffects lists what an identity change clears. It mirrors the endpoint
// change rules of the server settings form: the server is disabled, tool settings
// (enablement, classification, approvals) are removed and client permissions for
// the server are cleared.
func nodeResetEffects(c *config.Config, id string, s config.Server) []string {
	var out []string
	if s.Enabled {
		out = append(out, "The server is disabled.")
	}
	if n := len(s.Tools); n > 0 {
		enabled, manual := 0, 0
		for _, t := range s.Tools {
			if t.Enabled {
				enabled++
			}
			if t.OperationKind != "" {
				manual++
			}
		}
		out = append(out, fmt.Sprintf("%d tool settings are removed (%d enabled, %d with a manual read or write classification). Run Check again afterwards.", n, enabled, manual))
	}
	principals := 0
	for _, p := range c.Principals {
		if len(p.ToolAllowlist[id]) > 0 || len(p.Grants[id]) > 0 {
			principals++
		}
	}
	if principals > 0 {
		out = append(out, fmt.Sprintf("Client permissions for this server are removed for %d client(s).", principals))
	}
	if s.BatchReadEnabled {
		out = append(out, "Batch read is turned off.")
	}
	return out
}

// applyNodePlan writes the plan into c and returns the credential changes. Items
// that conflict or are unchanged are never touched. Any error aborts the whole
// apply: the caller discards c, so nothing is partially written.
func applyNodePlan(c *config.Config, plan nodePlan, token string) (map[string]*string, []string, error) {
	secrets := map[string]*string{}
	touched := []string{}
	oldURLs := []string{}
	for _, item := range plan.Items {
		switch item.Action {
		case nodeCreate:
			if err := endpoint(c, item.URL, true); err != nil {
				return nil, nil, err
			}
			t := token
			secrets[item.ID] = &t
			c.Servers[item.ID] = config.Server{Description: item.Description, URL: item.URL, Tools: map[string]config.Tool{}, TokenRef: item.ID,
				InternalRoute: plan.Route, TLSServerSPKISHA256: plan.Pin, TLSClientAuth: true}
		case nodeUpdate, nodeReset:
			s, ok := c.Servers[item.ID]
			if !ok {
				return nil, nil, errInput
			}
			s.Description = item.Description
			if item.identityChanged {
				if err := endpoint(c, item.URL, true); err != nil {
					return nil, nil, err
				}
				oldURLs = append(oldURLs, s.URL)
				s.URL, s.InternalRoute, s.TLSServerSPKISHA256, s.TLSClientAuth = item.URL, plan.Route, plan.Pin, true
				s.Enabled = false
				s.Tools = map[string]config.Tool{}
				clearGrants(c, item.ID)
				s.BatchReadEnabled, s.BatchReadEndpoint = false, ""
			}
			if item.credentialReplaced {
				t := token
				secrets[item.ID] = &t
				s.TokenRef, s.TokenEnv = item.ID, ""
				s.Enabled = false
				s.BatchReadEnabled, s.BatchReadEndpoint = false, ""
				s.ClearManualReadOperations()
			}
			c.Servers[item.ID] = s
		default:
			continue
		}
		touched = append(touched, item.ID)
	}
	// Drop endpoints that no server uses any more.
	for _, old := range oldURLs {
		used := false
		for _, s := range c.Servers {
			used = used || s.URL == old
		}
		if used {
			continue
		}
		kept := c.HTTPSAllowlist[:0:0]
		for _, e := range c.HTTPSAllowlist {
			if e != old {
				kept = append(kept, e)
			}
		}
		c.HTTPSAllowlist = kept
	}
	return secrets, touched, nil
}

type nodeImportForm struct{ Host, Route, Pin string }

type nodeImportView struct {
	BasePath, CSRF, User string
	Revision             int64
	ClientSPKI           string
	ClientKeyMissing     bool
	Routes               []routeOption
	Form                 nodeImportForm
	Error, Message       string
	Plan                 *nodePlan
	Confirmed            bool
}

func (h *handler) nodeImportView(snap store.Snapshot, sess session, user string, f nodeImportForm) nodeImportView {
	v := nodeImportView{BasePath: h.a.basePath, CSRF: sess.csrf, User: user, Revision: snap.Revision, Form: f}
	v.ClientSPKI, v.ClientKeyMissing = upstream.ClientSPKI()
	v.ClientKeyMissing = !v.ClientKeyMissing
	for _, r := range upstream.InternalRoutes() {
		v.Routes = append(v.Routes, routeOption{Name: r.Name, Addr: r.Addr.String(), Selected: r.Name == f.Route})
	}
	return v
}

func (h *handler) renderNodeImport(w http.ResponseWriter, status int, v nodeImportView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = nodeImportTpl.Execute(w, v)
}

func (h *handler) fetchNodeManifest(ctx context.Context, host, route, pin, token string) (upstream.NodeManifest, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if h.nodeFetchHook != nil {
		return h.nodeFetchHook(ctx, host, route, pin, token)
	}
	return upstream.FetchNodeManifest(ctx, host, route, pin, token)
}

// effectiveNodeToken returns the token to use and whether the operator typed it.
// A stored credential is reused only when every owned record of this host already
// has exactly this route and pin and they all hold the same valid credential, so a
// stored token is never sent to an unconfirmed identity. Otherwise a typed token
// is required.
func effectiveNodeToken(snap store.Snapshot, host, route, pin, typed string) (string, bool, bool) {
	if typed != "" {
		return typed, true, true
	}
	token, found := "", false
	for id, s := range snap.Config.Servers {
		if !nodeOwned(s, host) {
			continue
		}
		if s.InternalRoute != route || s.TLSServerSPKISHA256 != pin || s.TokenRef != id || s.AuthHeader != "" {
			return "", false, false
		}
		t, err := store.ResolveSnapshotSecret(snap, id)
		if err != nil || !config.ValidCredential("", t) || (found && t != token) {
			return "", false, false
		}
		token, found = t, true
	}
	return token, false, found
}

// credentialDigest binds a plan to the credential it was previewed with without
// exposing it: a keyed digest under a per-process random key.
func (h *handler) credentialDigest(token string) string {
	h.mu.Lock()
	if h.nodeHashKey == nil {
		h.nodeHashKey = make([]byte, 32)
		_, _ = rand.Read(h.nodeHashKey)
	}
	key := h.nodeHashKey
	h.mu.Unlock()
	m := hmac.New(sha256.New, key)
	m.Write([]byte(token))
	return hex.EncodeToString(m.Sum(nil))
}

func (h *handler) nodeImport(w http.ResponseWriter, r *http.Request, snap store.Snapshot, sess session, user string) {
	if r.Method == "GET" && r.URL.Path == "/admin/nodes/import" {
		// Optional prefill from the servers page notice. Each value must pass the
		// same validation as a submitted form; otherwise it is ignored. The token
		// is never prefilled.
		var f nodeImportForm
		q := r.URL.Query()
		host, route, pin := strings.ToLower(strings.TrimSpace(q.Get("host"))), q.Get("route"), strings.TrimSpace(q.Get("pin"))
		_, defined := upstream.InternalRoutes().Lookup(route)
		if upstream.ValidNodeHost(host) && route != "" && defined && config.ValidSPKIPin(pin) {
			f = nodeImportForm{Host: host, Route: route, Pin: pin}
		}
		h.renderNodeImport(w, 200, h.nodeImportView(snap, sess, user, f))
		return
	}
	apply := r.URL.Path == "/admin/nodes/import/apply"
	if r.Method != "POST" || (!apply && r.URL.Path != "/admin/nodes/import/preview") {
		http.NotFound(w, r)
		return
	}
	f := nodeImportForm{Host: strings.ToLower(strings.TrimSpace(r.Form.Get("host"))), Route: r.Form.Get("internal_route"), Pin: strings.TrimSpace(r.Form.Get("pin"))}
	fail := func(status int, msg string) {
		v := h.nodeImportView(snap, sess, user, f)
		v.Error = msg
		h.renderNodeImport(w, status, v)
	}
	if _, ok := upstream.ClientSPKI(); !ok {
		fail(503, "The gateway has no upstream client key (GATEWAY_UPSTREAM_TLS_CLIENT_KEY_FILE), so nodes cannot be imported. No changes were saved.")
		return
	}
	if !upstream.ValidNodeHost(f.Host) {
		fail(400, "Enter the node's DNS name only (lowercase, no scheme, port, path or IP address). No changes were saved.")
		return
	}
	if _, defined := upstream.InternalRoutes().Lookup(f.Route); f.Route == "" || !defined {
		fail(400, "Choose a route defined by the deployment. No changes were saved.")
		return
	}
	if !config.ValidSPKIPin(f.Pin) {
		fail(400, "Enter the node key pin as 64 lowercase hexadecimal characters. No changes were saved.")
		return
	}
	typed := r.Form.Get("token")
	if typed != "" {
		bad := len(typed) > 4096 || !config.ValidCredential("", typed) || equal(typed, h.a.token)
		for _, p := range snap.Config.Principals {
			bad = bad || p.MatchesToken(typed)
		}
		if bad {
			fail(400, "Credential rejected. Check its format and use a value different from gateway client keys. No changes were saved.")
			return
		}
	}
	token, supplied, haveToken := effectiveNodeToken(snap, f.Host, f.Route, f.Pin, typed)
	if !haveToken {
		fail(400, "Enter the node token. A stored token is reused only when the host, route and pin match every existing server of this node. No changes were saved.")
		return
	}
	var expected int64
	if apply {
		var err error
		if expected, err = strconv.ParseInt(r.Form.Get("revision"), 10, 64); err != nil || expected != snap.Revision {
			h.auditMutation(w, snap, snap, user, "node_import", "", "conflict")
			http.Error(w, "Registry changed. Preview the import again before applying.", 409)
			return
		}
	}
	h.mu.Lock()
	if h.nodeImporting {
		h.mu.Unlock()
		fail(429, "A node import is already running. No changes were saved.")
		return
	}
	h.nodeImporting = true
	if h.nodeRefreshCancel != nil {
		h.nodeRefreshCancel() // a background notice refresh never delays an import
	}
	h.mu.Unlock()
	manifest, err := h.fetchNodeManifest(r.Context(), f.Host, f.Route, f.Pin, token)
	h.mu.Lock()
	h.nodeImporting = false
	h.mu.Unlock()
	if err != nil {
		switch {
		case errors.Is(err, upstream.ErrManifestForbidden):
			fail(502, "The node refused the request (host or origin check). No changes were saved.")
		case errors.Is(err, upstream.ErrManifestUnauthorized):
			fail(502, "The node rejected the token. No changes were saved.")
		case errors.Is(err, upstream.ErrClientAuthUnavailable):
			fail(503, "The gateway has no upstream client key. No changes were saved.")
		default:
			fail(502, nodeFetchFailure)
		}
		return
	}
	plan := planNodeImport(snap, manifest, f.Host, f.Route, f.Pin, token, supplied, h.credentialDigest(token))
	for _, it := range plan.Items {
		if it.identityChanged && !supplied {
			fail(400, "This import changes the identity of an existing server. Enter the node token and preview again. No changes were saved.")
			return
		}
	}
	v := h.nodeImportView(snap, sess, user, f)
	v.Plan = &plan
	if !apply {
		h.renderNodeImport(w, 200, v)
		return
	}
	if r.Form.Get("plan_hash") != plan.Hash {
		h.auditMutation(w, snap, snap, user, "node_import", "", "conflict")
		http.Error(w, "The node manifest or registry changed since the preview. Preview the import again.", 409)
		return
	}
	if plan.Writes == 0 {
		v.Message = "Nothing to import. No changes were saved."
		h.renderNodeImport(w, 200, v)
		return
	}
	if plan.NeedsConfirm && r.Form.Get("confirm_identity") != "yes" {
		v.Error = "Identity change not confirmed. No changes were saved."
		h.renderNodeImport(w, 400, v)
		return
	}
	c := clone(snap.Config)
	secrets, touched, aerr := applyNodePlan(c, plan, token)
	if aerr != nil || c.Validate() != nil {
		fail(400, "Invalid settings. No changes were saved.")
		return
	}
	saved, err := h.s.CompareAndSwap(r.Context(), expected, c, secrets)
	switch {
	case errors.Is(err, store.ErrConflict):
		h.auditMutation(w, snap, snap, user, "node_import", "", "conflict")
		http.Error(w, "Registry changed. Preview the import again.", 409)
		return
	case errors.Is(err, store.ErrSecret):
		h.auditMutation(w, snap, snap, user, "node_import", "", "rejected")
		fail(400, "Credential rejected. Check its format and use a value different from gateway client keys. No changes were saved.")
		return
	case err != nil:
		h.auditMutation(w, snap, snap, user, "node_import", "", "unknown")
		http.Error(w, "Change could not be confirmed. Reload before retrying.", 503)
		return
	}
	h.auditMutation(w, snap, saved, user, "node_import", "", "committed")
	for _, id := range touched {
		h.updateCatalog(snap, saved, id, nil, false)
	}
	h.mu.Lock()
	for _, id := range touched {
		delete(h.probes, id)
	}
	h.mu.Unlock()
	after := h.nodeImportView(saved, sess, user, f)
	after.Message = fmt.Sprintf("Import saved: %d server(s) written. New and reset servers are disabled; run Check on each, then enable it and grant clients access.", len(touched))
	after.Form.Route = f.Route
	h.renderNodeImport(w, 200, after)
}
