package admin

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp-gateway/internal/catalog"
	"mcp-gateway/internal/config"
	"mcp-gateway/internal/readpolicy"
	"mcp-gateway/internal/store"
)

func serverPathParts(path string) []string {
	if !strings.HasPrefix(path, "/admin/servers/") {
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(path, "/admin/servers/"), "/")
	if len(parts) < 1 || !config.ValidIdentifier(parts[0]) {
		return nil
	}
	return parts
}
func isServerDetailPath(path string) bool { return len(serverPathParts(path)) == 1 }
func isBulkToolPath(path string) bool {
	p := serverPathParts(path)
	return len(p) == 2 && (p[1] == "bulk-enable" || p[1] == "bulk-disable" || p[1] == "bulk-operation")
}
func (h *handler) returnURL(r *http.Request, id string) string {
	list := h.a.basePath + "/admin/servers"
	if h.batchClassified && config.ValidIdentifier(id) && !strings.HasSuffix(r.URL.Path, "/delete") {
		return list + "/" + url.PathEscape(id)
	}
	return list
}

// catalogNotLoadedReason marks a display decision made without any cached
// catalog. Runtime classification never uses it.
const catalogNotLoadedReason = "catalog_not_loaded"

// catalogNotLoaded keeps a saved manual read in the read group while the
// catalog is absent, and marks automatic tools as not yet classified.
// Write decisions do not depend on the catalog and stay unchanged.
func catalogNotLoaded(kind string, d readpolicy.OperationDecision) readpolicy.OperationDecision {
	switch kind {
	case "read":
		return readpolicy.OperationDecision{Kind: "read", Source: "manual", Reason: catalogNotLoadedReason}
	case "":
		return readpolicy.OperationDecision{Kind: "unknown", Source: "auto", Reason: catalogNotLoadedReason}
	}
	return d
}

// displayDecision is the classification the admin workspace shows and groups
// by. Without any cached catalog a saved classification cannot be verified,
// which is presented as catalog-not-loaded rather than stale.
func displayDecision(setting config.Tool, tool *mcp.Tool, binding string, catalogKnown bool) readpolicy.OperationDecision {
	d := readpolicy.ClassifyOperation(setting.OperationKind, setting.OperationContractHash, tool, binding)
	if !catalogKnown {
		d = catalogNotLoaded(setting.OperationKind, d)
	}
	return d
}

// removedReason marks a saved tool that a loaded catalog no longer lists. It
// cannot be classified or enabled, only removed from the list.
const removedReason = "tool_removed"

func operationLabel(d readpolicy.OperationDecision) string {
	if d.Reason == catalogNotLoadedReason {
		if d.Kind == "read" {
			return "Read · manual · not verified"
		}
		return "Catalog not loaded"
	}
	if d.Reason == removedReason {
		return "Removed from server"
	}
	switch d.Kind {
	case "read":
		if d.Source == "manual" {
			return "Read · manual"
		}
		return "Read · automatic"
	case "write":
		if d.Source == "manual" {
			return "Write · manual"
		}
		return "Write · automatic"
	default:
		return "Unclassified"
	}
}

// cachedProbe returns the cached catalog for a connection without contacting
// the upstream or extending its TTL. fresh reports whether it is within TTL.
func (h *handler) cachedProbe(snap store.Snapshot, id string) (p probe, fresh, found bool) {
	conn, err := catalog.FromSnapshot(snap, id)
	if err != nil {
		return probe{}, false, false
	}
	meta, ok := h.catalog.Peek(conn)
	if !ok {
		return probe{}, false, false
	}
	tools := map[string]*mcp.Tool{}
	for _, tool := range meta.Tools {
		tools[tool.Name] = tool
	}
	return probe{revision: snap.Revision, key: connectionDigest(conn.Server, conn.Token, snap.Config.HTTPSAllowlist), at: meta.At, took: -1, tools: tools}, meta.Fresh, true
}

// managementCatalog uses the same bounded metadata as dispatch, without extending
// its TTL. Only an explicit management operation may refresh an absent catalog.
func (h *handler) managementCatalog(r *http.Request, snap store.Snapshot, id string) (probe, bool, error) {
	if p, fresh, found := h.cachedProbe(snap, id); found && fresh {
		return p, false, nil
	}
	p, err := h.check(r.Context(), snap, id, snap.Config.Servers[id])
	return p, true, err
}

// keepCheckedCatalog retains a catalog fetched by a management operation that
// then failed validation, so the refreshed workspace shows the definitions the
// operator must review instead of asking for the same fetch again. It is kept
// apart from the shared catalog, which is published only after a successful
// registry CAS.
func (h *handler) keepCheckedCatalog(id string, p probe, checked bool) {
	if !checked {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.review == nil || len(h.review) >= 256 {
		h.review = map[string]probe{}
	}
	h.review[id] = p
}

// reviewProbe returns retained review metadata for the current connection.
func (h *handler) reviewProbe(s store.Snapshot, id string) (probe, bool) {
	h.mu.Lock()
	p, exists := h.review[id]
	h.mu.Unlock()
	key, err := connectionKey(s, id)
	return p, exists && err == nil && p.key == key && time.Since(p.at) < 15*time.Minute
}

var (
	errReadContractCatalog = errors.New("catalog unavailable")
	errReadContractConn    = errors.New("connection unavailable")
)

// contractMismatch names the selected tools that could not be bound: those the
// upstream no longer lists and those whose definition is not the reviewed one.
type contractMismatch struct{ missing, changed []string }

func (e *contractMismatch) Error() string { return "contract mismatch" }

// message is the operator-facing text. Tool names were validated as identifiers.
func (e *contractMismatch) message() string {
	var out []string
	if len(e.missing) > 0 {
		out = append(out, "No longer offered by the server: "+nameList(e.missing)+". Refresh, press Check and try again without it.")
	}
	if len(e.changed) > 0 {
		out = append(out, "Definition changed after this page loaded: "+nameList(e.changed)+". Refresh the page, review it and try again.")
	}
	return strings.Join(append(out, "No classifications were saved."), " ")
}

// nameList joins at most three names so a large selection keeps errors short.
func nameList(names []string) string {
	if len(names) > 3 {
		return strings.Join(names[:3], ", ") + " and " + strconv.Itoa(len(names)-3) + " more"
	}
	return strings.Join(names, ", ")
}

// readContracts binds each selected tool's manual read to a definition hash.
// A submitted hash is the definition the operator reviewed and must equal the
// current one. A tool with no submitted hash (the page had no catalog loaded)
// is bound to the current definition, but only from a fresh cached catalog or a
// live check made now: never from a stale cache or retained review metadata.
// A matching cached catalog is accepted for submitted hashes even past its TTL:
// the hash pins the exact reviewed definition and connection binding, and every
// dispatch rechecks it against the live catalog, so a changed definition
// becomes manual_read_stale and is never batched. A fresh cache that does not
// match is a mismatch. Otherwise the upstream is contacted once; on mismatch
// that fetch is retained for review. The bool result reports a live check.
func (h *handler) readContracts(r *http.Request, snap store.Snapshot, id string, names []string, submitted func(string) string) (probe, bool, map[string]string, error) {
	conn, err := catalog.FromSnapshot(snap, id)
	if err != nil {
		return probe{}, false, nil, errReadContractConn
	}
	binding := catalog.ConnectionBinding(conn)
	// match verifies submitted hashes and, only when current is true (the probe
	// is fresh as of this request), binds tools that submitted none.
	match := func(p probe, current bool) (map[string]string, *contractMismatch) {
		hashes, bad := map[string]string{}, &contractMismatch{}
		for _, name := range names {
			want := submitted(name)
			if p.tools[name] == nil {
				bad.missing = append(bad.missing, name)
				continue
			}
			hash, err := readpolicy.OperationFingerprint(p.tools[name], binding)
			if err != nil || (want == "" && !current) || (want != "" && want != hash) {
				bad.changed = append(bad.changed, name)
				continue
			}
			hashes[name] = hash
		}
		if len(bad.missing)+len(bad.changed) > 0 {
			return nil, bad
		}
		return hashes, nil
	}
	if p, fresh, found := h.cachedProbe(snap, id); found {
		hashes, bad := match(p, fresh)
		if bad == nil {
			return p, false, hashes, nil
		}
		if fresh {
			// The current catalog disagrees with what the operator reviewed.
			return probe{}, false, nil, bad
		}
	} else if p, found := h.reviewProbe(snap, id); found {
		// The definitions the workspace showed after a rejected operation.
		if hashes, bad := match(p, false); bad == nil {
			return p, false, hashes, nil
		}
	}
	p, err := h.check(r.Context(), snap, id, snap.Config.Servers[id])
	if err != nil {
		return probe{}, false, nil, errReadContractCatalog
	}
	hashes, bad := match(p, true)
	if bad != nil {
		h.keepCheckedCatalog(id, p, true)
		return probe{}, false, nil, bad
	}
	return p, true, hashes, nil
}

func readContractMessage(err error) string {
	var bad *contractMismatch
	if errors.As(err, &bad) {
		return bad.message()
	}
	return "Could not verify the selected tools. No classifications were saved."
}

func (h *handler) managementError(w http.ResponseWriter, r *http.Request, snap store.Snapshot, csrf, user, message string, code int) {
	markNotSaved(w, code)
	if !wantsJSON(r) && h.batchClassified {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
		// Keep the trusted error separate from submitted form values. Secrets are never
		// copied into rendering state or responses.
		h.renderWorkspaceError(w, r, snap, csrf, user, message, code)
		return
	}
	h.inputError(w, r, snap, csrf, user, message, code)
}

func (h *handler) toolManagement(w http.ResponseWriter, r *http.Request, snap store.Snapshot, csrf, user string) bool {
	parts := serverPathParts(r.URL.Path)
	if len(parts) != 2 || (parts[1] != "bulk-enable" && parts[1] != "bulk-disable" && parts[1] != "tool-operation" && parts[1] != "tool-remove" && parts[1] != "bulk-operation") {
		return false
	}
	if !h.batchClassified {
		http.NotFound(w, r)
		return true
	}
	id, action := parts[0], parts[1]
	// All edits happen on the clone. Reading the server from snap would share its Tools
	// map and leak unsaved changes into the snapshot that failure paths render.
	c := clone(snap.Config)
	server, exists := c.Servers[id]
	if !exists {
		http.NotFound(w, r)
		return true
	}
	fail := func(message string, status int) { h.managementError(w, r, snap, csrf, user, message, status) }
	var next *probe
	fresh := false
	if action == "tool-remove" {
		// A live check must confirm the absence, so a listed tool never loses its
		// settings. If it returns, it starts disabled.
		name := r.Form.Get("tool")
		if _, ok := server.Tools[name]; !ok {
			fail("This tool is no longer in the list. Refresh the page.", 409)
			return true
		}
		p, err := h.check(r.Context(), snap, id, server)
		if err != nil {
			fail("Could not verify the current tool catalog. No changes were saved.", 502)
			return true
		}
		if p.tools[name] != nil {
			h.keepCheckedCatalog(id, p, true)
			fail("The server still offers "+name+". Refresh, press Check and review it. No changes were saved.", 409)
			return true
		}
		// Only this tool: other absent tools keep their settings until reviewed.
		clearToolACL(c, id, name)
		clearToolGrants(c, id, name)
		delete(server.Tools, name)
		next, fresh = &p, true
	} else if action == "tool-operation" {
		name, kind := r.Form.Get("tool"), r.Form.Get("operation_kind")
		setting, ok := server.Tools[name]
		if !ok || (kind != "" && kind != "read" && kind != "write") {
			fail("Invalid tool classification.", 400)
			return true
		}
		setting.OperationKind, setting.OperationContractHash = kind, ""
		if kind == "read" {
			p, checked, hashes, err := h.readContracts(r, snap, id, []string{name}, func(string) string { return r.Form.Get("contract_hash") })
			switch {
			case errors.Is(err, errReadContractConn):
				fail("Connection unavailable.", 503)
				return true
			case errors.Is(err, errReadContractCatalog):
				fail("Could not verify the current tool catalog. No changes were saved.", 502)
				return true
			case err != nil:
				fail(readContractMessage(err), 409)
				return true
			}
			setting.OperationContractHash = hashes[name]
			next, fresh = &p, checked
		}
		server.Tools[name] = setting
	} else {
		names := r.Form["tools"]
		if len(names) == 0 || len(names) > 500 {
			fail("Select between 1 and 500 tools.", 400)
			return true
		}
		seen := map[string]bool{}
		for _, name := range names {
			if !config.ValidIdentifier(name) || seen[name] {
				fail("Invalid or repeated tool selection.", 400)
				return true
			}
			if _, ok := server.Tools[name]; !ok {
				fail("Not in the saved tool list: "+name+". Refresh the selection.", 409)
				return true
			}
			seen[name] = true
		}
		group := r.Form.Get("selection_kind")
		if group != "" && group != "read" && group != "write" && group != "unknown" {
			fail("Invalid operation group.", 400)
			return true
		}
		if action == "bulk-operation" {
			kinds, present := r.Form["operation_kind"]
			if !present || len(kinds) != 1 || (kinds[0] != "" && kinds[0] != "read" && kinds[0] != "write") {
				fail("Choose Read, Write or Automatic for the selected tools.", 400)
				return true
			}
			kind := kinds[0]
			hashes := map[string]string{}
			if kind == "read" {
				p, checked, verified, err := h.readContracts(r, snap, id, names, func(name string) string { return r.Form.Get("contract." + name) })
				switch {
				case errors.Is(err, errReadContractConn):
					fail("Connection unavailable.", 503)
					return true
				case errors.Is(err, errReadContractCatalog):
					fail("Could not verify the current tool catalog. No classifications were saved.", 502)
					return true
				case err != nil:
					fail(readContractMessage(err), 409)
					return true
				}
				hashes = verified
				next, fresh = &p, checked
			}
			for _, name := range names {
				setting := server.Tools[name]
				setting.OperationKind, setting.OperationContractHash = kind, hashes[name]
				server.Tools[name] = setting
			}
		} else {
			if action == "bulk-disable" && group != "" {
				conn, err := catalog.FromSnapshot(snap, id)
				if err != nil {
					fail("Connection unavailable. Refresh the selection.", 409)
					return true
				}
				metadata, known := h.catalog.Peek(conn)
				defs := map[string]*mcp.Tool{}
				for _, tool := range metadata.Tools {
					defs[tool.Name] = tool
				}
				var retyped []string
				for _, name := range names {
					// Validate against the same grouping the workspace displayed.
					d := displayDecision(server.Tools[name], defs[name], catalog.ConnectionBinding(conn), known)
					if d.Kind != group {
						retyped = append(retyped, name)
					}
				}
				if len(retyped) > 0 {
					fail("Type changed after this page loaded: "+nameList(retyped)+". Refresh the selection before disabling it. No changes were saved.", 409)
					return true
				}
			}
			if action == "bulk-enable" {
				p, checked, err := h.managementCatalog(r, snap, id)
				if err != nil {
					fail("Connection check failed. No selected tools were enabled.", 502)
					return true
				}
				var missing, retyped []string
				for _, name := range names {
					tool := p.tools[name]
					if tool == nil {
						missing = append(missing, name)
						continue
					}
					setting := server.Tools[name]
					conn, _ := catalog.FromSnapshot(snap, id)
					d := readpolicy.ClassifyOperation(setting.OperationKind, setting.OperationContractHash, tool, catalog.ConnectionBinding(conn))
					if group != "" && d.Kind != group {
						retyped = append(retyped, name)
					}
				}
				if len(missing)+len(retyped) > 0 {
					h.keepCheckedCatalog(id, p, checked)
					message := ""
					if len(missing) > 0 {
						message = "No longer offered by the server: " + nameList(missing) + ". Refresh, press Check and try again without it. "
					}
					if len(retyped) > 0 {
						message += "Type changed after this page loaded: " + nameList(retyped) + ". Refresh and review the selection before enabling it. "
					}
					fail(message+"No changes were saved.", 409)
					return true
				}
				reconcileCatalogACL(c, id, &server, p.tools)
				next, fresh = &p, checked
			}
			for _, name := range names {
				setting := server.Tools[name]
				setting.Enabled = action == "bulk-enable"
				server.Tools[name] = setting
			}
		}
	}
	c.Servers[id] = server
	if c.Validate() != nil {
		fail("Invalid tool settings. No changes were saved.", 400)
		return true
	}
	saved, err := h.s.CompareAndSwap(r.Context(), snap.Revision, c, nil)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			h.auditMutation(w, snap, snap, user, "tool_management", "", "conflict")
			fail("Registry changed. Refresh before retrying.", 409)
		} else {
			h.auditMutation(w, snap, snap, user, "tool_management", "", "unknown")
			fail("Change could not be confirmed. Refresh saved state before retrying.", 503)
		}
		return true
	}
	h.auditMutation(w, snap, saved, user, "tool_management", "", "committed")
	h.updateCatalog(snap, saved, id, next, fresh)
	if next != nil {
		h.mu.Lock()
		if len(h.probes) >= 256 {
			h.probes = map[string]probe{}
		}
		stored := *next
		stored.revision = saved.Revision
		// A cached catalog carries no check measurement. Keep the measured check
		// for the same connection so the route status stays accurate; its age,
		// and so its expiry, is unchanged.
		if old, ok := h.probes[id]; ok && stored.took < 0 && !old.failed && old.took >= 0 && old.key == stored.key && time.Since(old.at) < 15*time.Minute {
			stored.at, stored.route, stored.took = old.at, old.route, old.took
		}
		h.probes[id] = stored
		h.mu.Unlock()
	}
	if wantsJSON(r) {
		h.actionState(w, saved)
	} else {
		http.Redirect(w, r, h.returnURL(r, id), 303)
	}
	return true
}

func (h *handler) renderWorkspaceError(w http.ResponseWriter, r *http.Request, snap store.Snapshot, csrf, user, message string, code int) {
	v := h.view(snap, csrf)
	v.User, v.SSO, v.Error = user, h.a.sso(), message
	v.AuthProvider = h.a.provider()
	// A failed upstream check (502) happens before any write, so nothing is uncertain.
	v.Uncertain = code == 409 || (code >= 500 && code != http.StatusBadGateway)
	v.Draft = map[string]string{}
	for _, name := range []string{"id", "description", "keywords", "url", "auth_mode", "auth_header", "https_consent"} {
		v.Draft[name] = r.Form.Get(name)
	}
	p := workspacePage{page: v}
	parts := serverPathParts(r.URL.Path)
	if len(parts) > 0 {
		for i := range p.Servers {
			if p.Servers[i].ID == parts[0] {
				p.Selected = &p.Servers[i]
				break
			}
		}
	}
	if p.Selected != nil {
		selected := map[string]bool{}
		for _, name := range r.Form["tools"] {
			selected[name] = true
		}
		for i := range p.Selected.Tools {
			p.Selected.Tools[i].Selected = selected[p.Selected.Tools[i].Name]
		}
		if len(parts) == 2 && parts[1] == "update" {
			p.Selected.Server.Description = r.Form.Get("description")
			p.Selected.Server.Keywords = csv(r.Form.Get("keywords"))
			p.Selected.Server.URL = r.Form.Get("url")
			switch r.Form.Get("auth_mode") {
			case "none":
				p.Selected.Secret = false
				p.Selected.Server.AuthHeader = ""
			case "bearer":
				p.Selected.Secret = true
				p.Selected.Server.AuthHeader = ""
			case "header":
				p.Selected.Secret = true
				p.Selected.Server.AuthHeader = r.Form.Get("auth_header")
			}
		}
	}
	_ = workspaceTpl.Execute(w, p)
}
