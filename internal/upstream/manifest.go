package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"regexp"
	"strings"

	"mcp-gateway/internal/config"
)

// Manifest limits. The manifest lists names only; tools come from a normal Check.
const (
	manifestMaxBytes   = 256 << 10
	manifestMaxServers = 64
	manifestMaxTools   = 256
)

// Manifest fetch failures. Messages are fixed strings: they never include the
// token, the response body or any peer-controlled text.
var (
	ErrManifestUnauthorized = errors.New("node rejected the credential")
	ErrManifestForbidden    = errors.New("node refused the request (host or origin)")
	ErrManifestInvalid      = errors.New("node manifest is invalid")
	ErrManifestUnavailable  = errors.New("node manifest unavailable")
)

var manifestName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

// ValidManifestName reports whether a node or server name is acceptable.
func ValidManifestName(s string) bool { return manifestName.MatchString(s) }

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidNodeHost accepts a lowercase DNS name only: no IP literal, scheme, port,
// path, userinfo or trailing dot.
func ValidNodeHost(h string) bool {
	if h == "" || len(h) > 253 || h != strings.ToLower(h) {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return false
	}
	labels := strings.Split(h, ".")
	for _, l := range labels {
		if !dnsLabel.MatchString(l) {
			return false
		}
	}
	// A numeric final label would make this an IPv4-like form such as 1.2.3.4.
	last := labels[len(labels)-1]
	return strings.Trim(last, "0123456789") != ""
}

// NodeManifestServer is one server offered by a node.
type NodeManifestServer struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tools       []string `json:"tools"`
	ConfigHash  string   `json:"config_hash"`
}

// NodeManifest is the decoded GET /manifest document.
type NodeManifest struct {
	Node    string               `json:"node"`
	Version int                  `json:"version"`
	Servers []NodeManifestServer `json:"servers"`
}

// FetchNodeManifest requests https://<host>/manifest through the same node-mode
// transport as MCP connections: TLS 1.3, SPKI pin from the operator, gateway
// client certificate, pinned internal route dial, no redirects, no retries.
// Nothing is sent before the pin has been verified by the handshake.
func FetchNodeManifest(ctx context.Context, host, route, pin, token string) (NodeManifest, error) {
	s := config.Server{URL: "https://" + host + "/manifest", InternalRoute: route, TLSServerSPKISHA256: pin, TLSClientAuth: true}
	if !ValidNodeHost(host) || !config.ValidHTTPS(s.URL) || !config.ValidSPKIPin(pin) || !config.ValidCredential("", token) {
		return NodeManifest{}, ErrUpstream
	}
	h, err := buildHTTPClient(ctx, s, token, true)
	if err != nil {
		if errors.Is(err, ErrClientAuthUnavailable) {
			return NodeManifest{}, err
		}
		return NodeManifest{}, ErrUpstream
	}
	defer h.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return NodeManifest{}, ErrUpstream
	}
	req.Header.Set("Accept", "application/json")
	res, err := h.Do(req)
	if err != nil {
		return NodeManifest{}, ErrManifestUnavailable
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		return NodeManifest{}, ErrManifestUnauthorized
	case res.StatusCode == http.StatusForbidden:
		return NodeManifest{}, ErrManifestForbidden
	case res.StatusCode != http.StatusOK:
		return NodeManifest{}, ErrManifestUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, manifestMaxBytes+1))
	if err != nil || len(raw) > manifestMaxBytes {
		return NodeManifest{}, ErrManifestInvalid
	}
	return decodeManifest(raw)
}

func decodeManifest(raw []byte) (NodeManifest, error) {
	var m NodeManifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&m) != nil {
		return NodeManifest{}, ErrManifestInvalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return NodeManifest{}, ErrManifestInvalid
	}
	if m.Version != 1 || !manifestName.MatchString(m.Node) || len(m.Servers) > manifestMaxServers {
		return NodeManifest{}, ErrManifestInvalid
	}
	seen := map[string]bool{}
	for _, s := range m.Servers {
		if !manifestName.MatchString(s.Name) || seen[s.Name] || len(s.Tools) > manifestMaxTools || len(s.Description) > 1024 {
			return NodeManifest{}, ErrManifestInvalid
		}
		seen[s.Name] = true
		for _, t := range s.Tools {
			if !config.ValidIdentifier(t) {
				return NodeManifest{}, ErrManifestInvalid
			}
		}
	}
	return m, nil
}
