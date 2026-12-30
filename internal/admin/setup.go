package admin

import (
	_ "embed"
	"html/template"
	"net/http"
	"net/url"
	"time"

	"mcp-gateway/internal/config"
	"mcp-gateway/internal/policy"
	"mcp-gateway/internal/store"
)

//go:embed setup.js
var setupJS string

// newClientAge limits how long the setup guide waits for a client. Requests are
// remembered in process memory only, so after a restart an older client counts
// as connected and an established installation never sees the guide again.
const newClientAge = 24 * time.Hour

const demoServerID = "demo"

type setupStep struct {
	Title string
	Done  bool
}

// setupView is the first-run guide: what is done, and the one next action.
type setupView struct {
	BasePath, CSRF string
	Revision       int64
	Steps          []setupStep
	Current        int // index of the next step; len(Steps) when complete
	Text           string
	Link, LinkText string
	// DemoURL offers the bundled demo server while no server is configured.
	DemoURL string
	// Here is the path of the page that shows the guide; it needs no link to itself.
	Here string
}

func (v setupView) Complete() bool { return v.Current == len(v.Steps) }
func (v setupView) ShowLink() bool { return v.Link != v.Here }
func (v setupView) Number() int    { return v.Current + 1 }

func effectiveTools(c *config.Config, principal string) int {
	n := 0
	for sid, server := range c.Servers {
		for tool := range server.Tools {
			if _, e := policy.Grant(c, principal, sid, tool); e == nil {
				n++
			}
		}
	}
	return n
}

func (h *handler) setupView(snap store.Snapshot, csrf string) setupView {
	c := snap.Config
	v := setupView{BasePath: h.a.basePath, CSRF: csrf, Revision: snap.Revision}

	// The server closest to being usable is the one to continue with.
	serverID, best := "", -1
	for id, s := range c.Servers {
		score, on := 0, false
		for _, t := range s.Tools {
			on = on || t.Enabled
		}
		if len(s.Tools) > 0 {
			score++
		}
		if on {
			score++
		}
		if s.Enabled {
			score++
		}
		if score > best || score == best && id < serverID {
			serverID, best = id, score
		}
	}

	// The client to continue with: one that can already use a tool, otherwise the
	// newest key. A client from the environment has no creation time.
	clientID, clientName, created := "", "", ""
	ready, connected := false, false
	for id, p := range c.Principals {
		usable := effectiveTools(c, id) > 0
		at, name := "", id
		if p.Key != nil {
			at, name = p.Key.CreatedAt, p.Key.Name
		}
		if usable {
			t, err := time.Parse(time.RFC3339, at)
			connected = connected || err != nil || time.Since(t) > newClientAge || h.clientSeen != nil && h.clientSeen(id)
		}
		if !usable && (ready || p.Key == nil) {
			continue
		}
		if usable && !ready || at > created || at == created && id < clientID {
			clientID, clientName, created = id, name, at
		}
		ready = ready || usable
	}

	v.Steps = []setupStep{
		{"Add a server", len(c.Servers) > 0},
		{"Turn on its tools", best == 3},
		{"Create a client", ready},
		{"Connect the client", connected},
	}
	for v.Current < len(v.Steps) && v.Steps[v.Current].Done {
		v.Current++
	}
	serverLink := h.a.basePath + "/admin/servers/" + url.PathEscape(serverID)
	clientLink := h.a.basePath + "/admin/connection/permissions/" + url.PathEscape(clientID)
	switch v.Current {
	case 0:
		v.Text = "Enter the address of an MCP server. It stays off until you turn it on."
		v.Link, v.LinkText = h.a.basePath+"/admin/servers#add-server", "Add a server"
		if h.demoURL != "" {
			v.DemoURL = h.demoURL
			v.Text = "Try the gateway with the demo server first, or enter the address of your own. A new server stays off until you turn it on."
		}
	case 1:
		v.Link, v.LinkText = serverLink, "Open "+serverID
		if len(c.Servers[serverID].Tools) == 0 {
			v.Text = "Press Check on the page of " + serverID + " to load its tools."
		} else {
			v.Text = "On the page of " + serverID + ", switch on the server and the tools you want to use."
		}
	case 2:
		if clientID == "" {
			v.Text = "Name your AI client under New client and create its key. Each client gets its own key and its own list of tools."
			v.Link, v.LinkText = h.a.basePath+"/admin/connection", "Create a client"
			break
		}
		v.Link, v.LinkText = clientLink, "Open "+clientName
		v.Text = "Choose the tools " + clientName + " may use and save its permissions."
		for _, names := range c.Principals[clientID].ToolAllowlist {
			if len(names) > 0 {
				v.Text = "The tools chosen for " + clientName + " are turned off. Turn them on, or choose others."
			}
		}
	case 3:
		v.Text = "Follow Connect this client on the page of " + clientName + ", then ask it: “Which servers can you use through the gateway?” This step completes on its first request."
		v.Link, v.LinkText = clientLink, "Open "+clientName
	}
	return v
}

// setup serves the guide alone, so open pages can follow progress made elsewhere.
func (h *handler) setup(w http.ResponseWriter, r *http.Request, snap store.Snapshot, csrf string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	v := h.setupView(snap, csrf)
	v.Here = r.URL.Query().Get("page") // compared with the link only
	_ = setupTpl.ExecuteTemplate(w, "setupGuide", v)
}

var setupTpl = template.Must(template.New("setup").Parse(setupTemplate))
