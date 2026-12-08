package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"mcp-gateway/internal/config"
	"mcp-gateway/internal/store"
	"mcp-gateway/internal/upstream"
)

const (
	routeNotChecked      = "Not checked on the current route."
	internalRouteFailure = "The address did not serve this endpoint's host name with a valid certificate, did not respond, or rejected the authentication. No tools were invoked."
)

type routeOption struct {
	Name, Addr string
	Selected   bool
}

// routeView is display data for the Route block, badges and the check status.
// The route address comes from the deployment list only.
type routeView struct {
	RouteHTTPS       bool
	RouteUndefined   bool
	RouteBadge       string
	RouteTitle       string
	RouteStatus      string
	CheckResult      string
	RouteOptions     []routeOption
	RouteInternalNow bool
	RouteHint        string
}

func hostKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

// sameHostHint suggests a route already used by other servers on the same host.
// It reads the registry snapshot only and never selects anything.
func sameHostHint(c *config.Config, id string, server config.Server, routes config.InternalRoutes) string {
	if server.InternalRoute != "" || len(routes) == 0 || !config.ValidHTTPS(server.URL) {
		return ""
	}
	host := hostKey(server.URL)
	names := map[string]bool{}
	for otherID, other := range c.Servers {
		if otherID == id || other.InternalRoute == "" || !config.ValidHTTPS(other.URL) || hostKey(other.URL) != host {
			continue
		}
		if _, ok := routes.Lookup(other.InternalRoute); ok {
			names[other.InternalRoute] = true
		}
	}
	if len(names) == 0 {
		return ""
	}
	list := make([]string, 0, len(names))
	for n := range names {
		list = append(list, n)
	}
	sort.Strings(list)
	word := "route"
	if len(list) > 1 {
		word = "routes"
	}
	return "Other servers on " + host + " use the internal " + word + " " + strings.Join(list, ", ") + ". Compare routes to check this one."
}

type compareView struct {
	ID, Route, Text string
	CanUse          bool
}

type comparedProbe struct {
	revision int64
	p        probe
}

func routeLabel(route string) string {
	if route == "" {
		return "public route"
	}
	return "internal route " + route
}

func seconds(d time.Duration) string { return fmt.Sprintf("%.1f s", d.Seconds()) }

func ageLabel(at time.Time) string {
	d := time.Since(at)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d/time.Minute))
	}
	return fmt.Sprintf("%d h ago", int(d/time.Hour))
}

func newRouteView(server config.Server, routes config.InternalRoutes, p probe, checked bool) routeView {
	v := routeView{RouteHTTPS: config.ValidHTTPS(server.URL), RouteBadge: "Public route", RouteStatus: routeNotChecked}
	if server.InternalRoute != "" {
		v.RouteInternalNow = true
		if addr, ok := routes.Lookup(server.InternalRoute); ok {
			v.RouteBadge, v.RouteTitle = "Internal route · "+server.InternalRoute, addr.String()
		} else {
			v.RouteUndefined = true
			v.RouteBadge = "Internal route not defined"
		}
	}
	if v.RouteHTTPS {
		for _, route := range routes {
			v.RouteOptions = append(v.RouteOptions, routeOption{Name: route.Name, Addr: route.Addr.String(), Selected: route.Name == server.InternalRoute})
		}
	}
	if checked && p.took >= 0 && p.route == server.InternalRoute {
		v.RouteStatus = fmt.Sprintf("Checked %s via %s · %s", ageLabel(p.at), routeLabel(p.route), seconds(p.took))
		v.CheckResult = fmt.Sprintf("Connection checked via %s in %s. Tools were listed; none were invoked.", routeLabel(p.route), seconds(p.took))
	}
	return v
}

// checkFailure keeps the public-route text unchanged. On an internal route one
// text covers a closed port, a timeout and a bad certificate, so Check cannot
// be used to scan the network.
func checkFailure(server config.Server, public string) string {
	if server.InternalRoute == "" {
		return public
	}
	if _, ok := upstream.InternalRoutes().Lookup(server.InternalRoute); !ok {
		return "Connection check failed. The saved internal route is not defined by the deployment. No tools were invoked."
	}
	return "Connection check failed on internal route " + server.InternalRoute + ". " + internalRouteFailure
}

// adoptCompared lets a successful internal Compare result become the current
// probe once the same route is saved. It applies only to the exact revision and
// connection inputs that were compared.
func (h *handler) adoptCompared(snap store.Snapshot, id string, server config.Server, rev int64) *probe {
	h.mu.Lock()
	c, ok := h.compared[id]
	h.mu.Unlock()
	if !ok || c.revision != rev || c.p.route != server.InternalRoute || time.Since(c.p.at) >= 15*time.Minute {
		return nil
	}
	key, err := serverDigest(snap, id, server)
	if err != nil || key != c.p.key {
		return nil
	}
	p := c.p
	return &p
}

func (h *handler) checkWith(ctx context.Context, snap store.Snapshot, id string, server config.Server) (probe, error) {
	if h.checkHook != nil {
		return h.checkHook(ctx, snap, id, server)
	}
	return h.check(ctx, snap, id, server)
}

func (h *handler) compareRoutes(w http.ResponseWriter, r *http.Request, snap store.Snapshot, csrf, user, id string, server config.Server) {
	name := r.Form.Get("internal_route")
	if _, defined := upstream.InternalRoutes().Lookup(name); name == "" || !defined || !config.ValidHTTPS(server.URL) {
		h.inputError(w, r, snap, csrf, user, "Choose a route defined by the deployment to compare. No changes were saved.", 400)
		return
	}
	h.mu.Lock()
	if h.comparing[id] {
		h.mu.Unlock()
		h.inputError(w, r, snap, csrf, user, "A route comparison is already running for this server. No changes were saved.", 429)
		return
	}
	h.comparing[id] = true
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(h.comparing, id); h.mu.Unlock() }()

	public, internal := server, server
	public.InternalRoute, internal.InternalRoute = "", name
	var pub, in probe
	var pubErr, inErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); pub, pubErr = h.checkWith(r.Context(), snap, id, public) }()
	go func() { defer wg.Done(); in, inErr = h.checkWith(r.Context(), snap, id, internal) }()
	wg.Wait()

	text := "Public route: "
	if pubErr != nil {
		text += "failed"
	} else {
		text += seconds(pub.took)
	}
	text += " · Internal route " + name + ": "
	if inErr != nil {
		text += "failed. " + internalRouteFailure
	} else {
		host := ""
		if u, err := url.Parse(server.URL); err == nil {
			host = u.Hostname()
		}
		text += seconds(in.took) + ", certificate valid for " + host + ". Tools were listed; none were invoked."
	}
	if inErr == nil {
		current, rerr := h.s.ReadSnapshot(r.Context())
		h.mu.Lock()
		if len(h.compared) >= 256 {
			h.compared = map[string]comparedProbe{}
		}
		h.compared[id] = comparedProbe{revision: snap.Revision, p: in}
		existing, has := h.probes[id]
		if name == server.InternalRoute && rerr == nil && current.Revision == snap.Revision && !(has && existing.at.After(in.at)) {
			adopted := in
			adopted.revision = snap.Revision
			if len(h.probes) >= 256 {
				h.probes = map[string]probe{}
			}
			h.probes[id] = adopted
		}
		h.mu.Unlock()
	}
	cmp := &compareView{ID: id, Route: name, Text: text, CanUse: inErr == nil && name != server.InternalRoute}
	if wantsJSON(r) {
		writeJSON(w, map[string]any{"compare": cmp.Text, "route": name, "can_use": cmp.CanUse})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	v := h.view(snap, csrf)
	v.User, v.Authentik, v.AuthProvider, v.Compare = user, h.a.sso(), h.a.provider(), cmp
	if h.batchClassified {
		h.renderWorkspacePage(w, v, id)
		return
	}
	_ = h.tpl.Execute(w, v)
}

const routeCSS = `.route-badge,[data-route-badge]{font-size:12px}[data-route-badge][data-route-error=true],.route-warning{color:#b42318}.route-block{margin:14px 0;padding:12px;border:1px solid #c9d1dc;border-radius:6px}.route-confirm{margin-top:10px}`

const routeTemplate = `{{define "routeWarn"}}<p>Changing the route keeps the endpoint, authentication, tools, client permissions and read classifications. The server stays enabled. Run Check after saving to confirm the new route; the previous check result no longer applies.</p><p data-route-edge>Requests to this server will bypass the public edge. Make sure the server does not rely on edge-only protection for its MCP path.</p>{{end}}
{{define "route"}}{{$root:=index . 0}}{{$s:=index . 1}}<section class="route-block" data-route data-route-server="{{$s.ID}}"><h3>Route</h3>
{{if $s.RouteHint}}<p data-route-hint>{{$s.RouteHint}}</p>{{end}}
<p>An internal route connects to an operator-approved private address on this host instead of the endpoint's public address. Requests skip the round trip through the public edge, so each request is usually much faster. The endpoint URL, TLS certificate check, authentication and redirect rules stay the same.</p>
<p>With an internal route, requests no longer pass through the public edge (for example its firewall, rate limits or access rules). The certificate must still match the endpoint host name, so the credential is sent only to a server holding that certificate. Routes are defined by the deployment; this page only chooses one of them.</p>
{{if $s.RouteUndefined}}<p role="alert" class="route-warning" data-route-undefined>The saved internal route {{$s.Server.InternalRoute}} is not defined by the deployment. Connections fail until you choose Public or a defined route.</p>{{end}}
{{if not $s.RouteHTTPS}}<p data-route-note>Internal routes apply only to HTTPS endpoints.</p>
{{else if or $s.RouteOptions $s.RouteInternalNow}}<form method="post" action="{{$root.BasePath}}/admin/servers/{{$s.ID}}/route" data-route-form><input type="hidden" name="csrf" value="{{$root.CSRF}}"><input type="hidden" name="revision" value="{{$root.Revision}}"><label>Route<select name="internal_route" data-route-select><option value="" {{if not $s.Server.InternalRoute}}selected{{else if $s.RouteUndefined}}selected{{end}}>Public — connect through the endpoint's public DNS (default)</option>{{range $s.RouteOptions}}<option value="{{.Name}}" {{if .Selected}}selected{{end}}>Internal — {{.Name}} ({{.Addr}})</option>{{end}}</select></label>
<div class="route-confirm" data-route-confirm>{{template "routeWarn"}}<label><input type="checkbox" name="confirm_route" value="yes"> Confirm route change</label> <button>Save route change</button> {{if $s.RouteOptions}}<button class="secondary" name="compare" value="yes" formaction="{{$root.BasePath}}/admin/servers/{{$s.ID}}/compare-routes">Compare routes</button>{{end}}</div></form>{{if not $s.RouteOptions}}<p data-route-empty>Internal routes are not configured. To use one, allow the private address of the reverse proxy that serves this endpoint's host name in GATEWAY_UPSTREAM_INTERNAL_ROUTES, then restart the gateway. See the Internal routes guide.</p>{{end}}
{{else}}<p data-route-empty>Internal routes are not configured. To use one, allow the private address of the reverse proxy that serves this endpoint's host name in GATEWAY_UPSTREAM_INTERNAL_ROUTES, then restart the gateway. See the Internal routes guide.</p>{{end}}
{{if and $root.Compare (eq $root.Compare.ID $s.ID)}}<div role="status" data-compare-result><p>{{$root.Compare.Text}}</p>{{if $root.Compare.CanUse}}<form method="post" action="{{$root.BasePath}}/admin/servers/{{$s.ID}}/route" data-route-use><input type="hidden" name="csrf" value="{{$root.CSRF}}"><input type="hidden" name="revision" value="{{$root.Revision}}"><input type="hidden" name="internal_route" value="{{$root.Compare.Route}}">{{template "routeWarn"}}<label><input type="checkbox" name="confirm_route" value="yes"> Confirm route change</label> <button>Use internal route {{$root.Compare.Route}}</button></form>{{end}}</div>{{end}}</section>{{end}}
{{define "nodeNotices"}}{{range .NodeNotices}}<p role="status" data-node-notice>{{.Text}} {{if not .Failed}}<a href="{{$.BasePath}}/admin/nodes/import?host={{.Host}}&amp;route={{.Route}}&amp;pin={{.Pin}}">Review import &rarr;</a>{{end}}</p>{{end}}{{end}}`

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
