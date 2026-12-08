package admin

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"mcp-gateway/internal/accessauth"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
)

type session struct {
	csrf    string
	user    string
	expires time.Time
}
type attempt struct {
	count int
	until time.Time
	seq   uint64
}
type auth struct {
	basePath            string
	mu                  sync.Mutex
	sessions            map[string]session
	attempts            map[string]attempt
	attemptSeq          uint64
	token, host, origin string
	secure              bool
	access              *accessauth.Verifier
}

func random() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("random source unavailable")
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
func newAuth(token, origin string) (*auth, error) {
	if len(token) < 16 || strings.ContainsAny(token, " \r\n\t") {
		return nil, errInput
	}
	a, err := newBaseAuth(origin)
	if err != nil {
		return nil, err
	}
	a.token = token
	return a, nil
}
func newBaseAuth(origin string) (*auth, error) {
	u, e := url.Parse(origin)
	if e != nil || u.User != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.Path != "" || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) {
		return nil, errInput
	}
	return &auth{sessions: map[string]session{}, attempts: map[string]attempt{}, host: u.Host, origin: origin, secure: u.Scheme == "https"}, nil
}
func (a *auth) cookie(w http.ResponseWriter, name, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: a.basePath + "/admin/", HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteStrictMode, MaxAge: age})
}
func (a *auth) validRequest(r *http.Request) bool {
	if r.Host != a.host {
		return false
	}
	if r.Method == http.MethodPost {
		v := r.Header.Values("Origin")
		return len(v) == 1 && v[0] == a.origin
	}
	return true
}
func (a *auth) current(r *http.Request) (session, bool) {
	c, e := r.Cookie("gateway_admin")
	if e != nil {
		return session{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[c.Value]
	if !ok || time.Now().After(s.expires) {
		delete(a.sessions, c.Value)
		return session{}, false
	}
	return s, true
}
func (a *auth) csrf(r *http.Request, want string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(r.Form.Get("csrf")), []byte(want)) == 1
}

// reserveLogin reserves one token-attempt slot for peer and reports whether the attempt
// may proceed. Every attempt reserves a slot up front, so parallel requests cannot all
// pass the check before any of them is counted. A slot is kept when the attempt fails
// and returned by refundLogin when it succeeds, so successful logins never consume
// the budget. When the table is full and the peer is new, the oldest entry is evicted
// rather than refusing the new peer.
//
// The bucket is keyed by RemoteAddr. Behind a reverse proxy every client shares the
// proxy's address and therefore one bucket. Trusting forwarded headers is out of scope.
//
// The returned window identifies the reservation so a late refund cannot reduce a
// replacement window created after the original one expired.
func (a *auth) reserveLogin(peer string) (uint64, bool) {
	peer = loginPeer(peer)
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	a.pruneAttemptsLocked(now)
	v, ok := a.attempts[peer]
	if ok && v.count >= maxLoginFailures {
		return 0, false
	}
	if !ok {
		if len(a.attempts) >= maxLoginPeers {
			a.evictOldestAttemptLocked()
		}
		a.attemptSeq++
		v = attempt{until: now.Add(time.Minute), seq: a.attemptSeq}
	}
	v.count++
	a.attempts[peer] = v
	return v.seq, true
}

// refundLogin returns the slot reserved by a login that succeeded. It is a no-op when
// that reservation's window has expired or was replaced.
func (a *auth) refundLogin(peer string, window uint64) {
	peer = loginPeer(peer)
	a.mu.Lock()
	defer a.mu.Unlock()
	v, ok := a.attempts[peer]
	if !ok || v.seq != window || time.Now().After(v.until) {
		return
	}
	v.count--
	if v.count <= 0 {
		delete(a.attempts, peer)
		return
	}
	a.attempts[peer] = v
}

const (
	maxLoginFailures = 5
	maxLoginPeers    = 1024
)

func loginPeer(peer string) string {
	if host, _, err := net.SplitHostPort(peer); err == nil {
		return host
	}
	return peer
}

// pruneAttemptsLocked drops expired windows. Caller must hold a.mu.
func (a *auth) pruneAttemptsLocked(now time.Time) {
	for k, v := range a.attempts {
		if now.After(v.until) {
			delete(a.attempts, k)
		}
	}
}

// evictOldestAttemptLocked removes the entry created first. Caller must hold a.mu.
func (a *auth) evictOldestAttemptLocked() {
	var oldest string
	var oldestSeq uint64
	for k, v := range a.attempts {
		if oldest == "" || v.seq < oldestSeq {
			oldest, oldestSeq = k, v.seq
		}
	}
	if oldest != "" {
		delete(a.attempts, oldest)
	}
}
func (a *auth) login(w http.ResponseWriter, r *http.Request) bool {
	c, e := r.Cookie("gateway_login_csrf")
	if e != nil || !a.csrf(r, c.Value) {
		http.Error(w, "Invalid CSRF token", 403)
		return false
	}
	window, ok := a.reserveLogin(r.RemoteAddr)
	if !ok {
		http.Error(w, "Too many login attempts", 429)
		return false
	}
	if subtle.ConstantTimeCompare([]byte(r.Form.Get("token")), []byte(a.token)) != 1 {
		// The reserved slot stays consumed: this attempt failed.
		http.Error(w, "Invalid credentials", 401)
		return false
	}
	a.refundLogin(r.RemoteAddr, window)
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for k, v := range a.sessions {
		if now.After(v.expires) {
			delete(a.sessions, k)
		}
	}
	if len(a.sessions) >= 256 {
		http.Error(w, "Session limit reached", 429)
		return false
	}
	id := random()
	a.sessions[id] = session{csrf: random(), expires: now.Add(8 * time.Hour)}
	a.cookie(w, "gateway_admin", id, 8*3600)
	a.cookie(w, "gateway_login_csrf", "", -1)
	http.Redirect(w, r, a.basePath+"/admin/servers", http.StatusSeeOther)
	return true
}
func (a *auth) logout(w http.ResponseWriter, r *http.Request) {
	if c, e := r.Cookie("gateway_admin"); e == nil {
		a.mu.Lock()
		delete(a.sessions, c.Value)
		a.mu.Unlock()
	}
	a.cookie(w, "gateway_admin", "", -1)
	target := a.basePath + "/admin/login"
	if a.access != nil {
		target = "/cdn-cgi/access/logout"
	}
	http.Redirect(w, r, target, 303)
}

func identityValue(s string) bool {
	if s == "" || len(s) > 256 || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == ',' || r == '|' {
			return false
		}
	}
	return true
}

func identitySet(values []string) (map[string]bool, error) {
	result := map[string]bool{}
	if len(values) > 256 {
		return nil, errInput
	}
	for _, v := range values {
		// Configuration permits padding around comma-separated entries.
		v = strings.TrimSpace(v)
		if !identityValue(v) || result[v] {
			return nil, errInput
		}
		result[v] = true
	}
	return result, nil
}

// errAuthentikRemoved reports the removed trusted-proxy admin mode.
var errAuthentikRemoved = errors.New("admin auth mode authentik was removed; use cloudflare or token")

func newConfiguredAuth(o Options) (*auth, error) {
	switch o.AuthMode {
	case "", "token":
		if hasAccessOptions(o) {
			return nil, errInput
		}
		return newAuth(o.Token, o.Origin)
	case "cloudflare":
		return newAccessAuth(o)
	case "authentik":
		return nil, errAuthentikRemoved
	}
	return nil, errInput
}

func (a *auth) ssoSession(w http.ResponseWriter, r *http.Request, user string) (session, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for id, s := range a.sessions {
		if now.After(s.expires) {
			delete(a.sessions, id)
		}
	}
	// A changed identity cannot reuse or keep the old browser session alive.
	if c, err := r.Cookie("gateway_admin"); err == nil {
		delete(a.sessions, c.Value)
	}
	if len(a.sessions) >= 256 {
		return session{}, false
	}
	id := random()
	s := session{csrf: random(), user: user, expires: now.Add(8 * time.Hour)}
	a.sessions[id] = s
	a.cookie(w, "gateway_admin", id, 8*3600)
	return s, true
}
