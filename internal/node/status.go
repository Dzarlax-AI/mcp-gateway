package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"
)

// Ring sizes of the status recorder.
const (
	maxRecentCalls = 100
	maxEvents      = 50
	statusVersion  = 1
)

// CallRecord is one finished tools/call. It carries names, a status category
// and a duration only: never arguments, results or credentials.
type CallRecord struct {
	At     time.Time `json:"at"`
	Server string    `json:"server"`
	Tool   string    `json:"tool"`
	Status string    `json:"status"`
	MS     int64     `json:"ms"`
}

// EventRecord is one child lifecycle or peer-rejection event.
type EventRecord struct {
	At       time.Time `json:"at"`
	Kind     string    `json:"kind"`
	Server   string    `json:"server"`
	Category string    `json:"category"`
}

// ServerStatus is the per-server part of the status document.
type ServerStatus struct {
	Name        string     `json:"name"`
	Running     bool       `json:"running"`
	Inflight    int        `json:"inflight"`
	LastUsed    *time.Time `json:"last_used"`
	LastCrash   *time.Time `json:"last_crash"`
	CallsTotal  int64      `json:"calls_total"`
	ErrorsTotal int64      `json:"errors_total"`
	Tools       int        `json:"tools"`
}

// TailnetStatus reports what serve knows about the tailnet listener.
type TailnetStatus struct {
	Up   bool   `json:"up"`
	FQDN string `json:"fqdn"`
}

// StatusDoc is the version 1 document served on GET /status.
type StatusDoc struct {
	Version     int            `json:"version"`
	NodeName    string         `json:"node_name"`
	StartedAt   time.Time      `json:"started_at"`
	Tailnet     TailnetStatus  `json:"tailnet"`
	Servers     []ServerStatus `json:"servers"`
	RecentCalls []CallRecord   `json:"recent_calls"`
	Events      []EventRecord  `json:"events"`
}

type counters struct{ calls, errs int64 }

// Recorder keeps bounded rings of recent calls and events plus per-server
// counters. It is safe for concurrent use.
type Recorder struct {
	mu     sync.Mutex
	calls  []CallRecord
	events []EventRecord
	count  map[string]*counters
}

func newRecorder() *Recorder { return &Recorder{count: map[string]*counters{}} }

// call records one finished tools/call.
func (r *Recorder) call(server, tool, status string, d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, CallRecord{At: time.Now().UTC(), Server: server, Tool: tool, Status: status, MS: d.Milliseconds()})
	if len(r.calls) > maxRecentCalls {
		r.calls = append(r.calls[:0], r.calls[len(r.calls)-maxRecentCalls:]...)
	}
	c := r.count[server]
	if c == nil {
		c = &counters{}
		r.count[server] = c
	}
	c.calls++
	if status != "ok" {
		c.errs++
	}
}

// event records one lifecycle event. category must be a fixed word.
func (r *Recorder) event(kind, server, category string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, EventRecord{At: time.Now().UTC(), Kind: kind, Server: server, Category: category})
	if len(r.events) > maxEvents {
		r.events = append(r.events[:0], r.events[len(r.events)-maxEvents:]...)
	}
}

func (r *Recorder) total(server string) (calls, errs int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c := r.count[server]; c != nil {
		return c.calls, c.errs
	}
	return 0, 0
}

// Recent returns copies of the rings, newest first.
func (r *Recorder) Recent() ([]CallRecord, []EventRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	calls := make([]CallRecord, len(r.calls))
	for i, c := range r.calls {
		calls[len(calls)-1-i] = c
	}
	events := make([]EventRecord, len(r.events))
	for i, e := range r.events {
		events[len(events)-1-i] = e
	}
	return calls, events
}

// WrapHandler returns a slog handler that forwards everything to inner and
// additionally records "peer rejected" lines (category only) as events.
func (r *Recorder) WrapHandler(inner slog.Handler) slog.Handler {
	return &recHandler{inner: inner, rec: r}
}

type recHandler struct {
	inner slog.Handler
	rec   *Recorder
}

func (h *recHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.inner.Enabled(ctx, l) }
func (h *recHandler) Handle(ctx context.Context, rec slog.Record) error {
	if rec.Message == "peer rejected" {
		cat := ""
		rec.Attrs(func(a slog.Attr) bool {
			if a.Key == "category" {
				cat = a.Value.String()
			}
			return true
		})
		h.rec.event("peer_rejected", "", cat)
	}
	return h.inner.Handle(ctx, rec)
}
func (h *recHandler) WithAttrs(a []slog.Attr) slog.Handler {
	return &recHandler{inner: h.inner.WithAttrs(a), rec: h.rec}
}
func (h *recHandler) WithGroup(n string) slog.Handler {
	return &recHandler{inner: h.inner.WithGroup(n), rec: h.rec}
}

// callStatus maps a call outcome to the fixed status vocabulary.
func callStatus(err error, toolErr bool) string {
	switch {
	case err == nil && toolErr:
		return "tool_error"
	case err == nil:
		return "ok"
	case errors.Is(err, ErrToolDenied):
		return "denied"
	case errors.Is(err, ErrBusy):
		return "busy"
	case errors.Is(err, ErrProcessLimit):
		return "process_limit"
	case errors.Is(err, ErrRestartDelay):
		return "restart_delay"
	case isRPCError(err):
		return "tool_error"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "process_error"
	}
}

// Recorder returns the supervisor's status recorder.
func (s *Supervisor) Recorder() *Recorder { return s.rec }

// Snapshot reports the current state of every configured server, sorted by name.
func (s *Supervisor) Snapshot() []ServerStatus {
	out := make([]ServerStatus, 0, len(s.servers))
	for name, st := range s.servers {
		st.mu.Lock()
		v := ServerStatus{Name: name, Running: st.p != nil && !st.p.isExited(), Inflight: st.inflight, Tools: len(st.cfg.Tools)}
		if !st.lastUsed.IsZero() {
			t := st.lastUsed.UTC()
			v.LastUsed = &t
		}
		if !st.crashedAt.IsZero() {
			t := st.crashedAt.UTC()
			v.LastCrash = &t
		}
		st.mu.Unlock()
		v.CallsTotal, v.ErrorsTotal = s.rec.total(name)
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// StatusOptions are test hooks for StartStatusServer.
type StatusOptions struct {
	// PeerUID resolves the peer's UID; nil uses the kernel peer credentials.
	PeerUID func(net.Conn) (int, error)
	// UID is the only allowed peer UID; zero value means the current user.
	UID *int
}

// StatusServer serves GET /status on a private Unix socket.
type StatusServer struct {
	path    string
	ln      net.Listener
	srv     *http.Server
	sup     *Supervisor
	name    string
	started time.Time

	mu      sync.Mutex
	tailnet TailnetStatus
	once    sync.Once
}

// StartStatusServer listens on cfg.StatusSocket. The parent directory must be
// private; a stale socket of the current user is replaced, anything else at the
// path is an error. Connections from other UIDs are closed unanswered.
func StartStatusServer(cfg *Config, sup *Supervisor, opts StatusOptions) (*StatusServer, error) {
	path := cfg.StatusSocket
	if !absPath(path) || len(path) > maxSocketPath {
		return nil, errors.New("status_socket: invalid path")
	}
	if err := CheckPrivateDir(filepath.Dir(path)); err != nil {
		return nil, errors.New("status_socket: parent directory: " + err.Error())
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("status_socket: existing path is not a socket")
		}
		if err := checkOwner(fi); err != nil {
			return nil, errors.New("status_socket: existing socket: " + err.Error())
		}
		c, err := net.DialTimeout("unix", path, 250*time.Millisecond)
		if err == nil {
			c.Close()
			return nil, errors.New("status_socket: already in use")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, errors.New("status_socket: existing socket state unknown")
		}
		if err := os.Remove(path); err != nil {
			return nil, errors.New("status_socket: cannot remove stale socket")
		}
	} else if !os.IsNotExist(err) {
		return nil, errors.New("status_socket: not accessible")
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, errors.New("status_socket: cannot listen")
	}
	ln.SetUnlinkOnClose(false) // Close removes the file exactly once
	if err := os.Chmod(path, 0o600); err != nil {
		_ = os.Remove(path)
		ln.Close()
		return nil, errors.New("status_socket: cannot set mode")
	}
	uid := os.Getuid()
	if opts.UID != nil {
		uid = *opts.UID
	}
	peer := opts.PeerUID
	if peer == nil {
		peer = peerUID
	}
	s := &StatusServer{path: path, ln: &uidListener{Listener: ln, uid: uid, peer: peer}, sup: sup, name: cfg.NodeName, started: time.Now().UTC()}
	s.srv = &http.Server{
		Handler:           http.HandlerFunc(s.handle),
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5 * time.Second,
		IdleTimeout:       10 * time.Second,
		MaxHeaderBytes:    4 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	go func() { _ = s.srv.Serve(s.ln) }()
	return s, nil
}

// SetTailnet records the tailnet state shown in the status document.
func (s *StatusServer) SetTailnet(up bool, fqdn string) {
	s.mu.Lock()
	s.tailnet = TailnetStatus{Up: up, FQDN: fqdn}
	s.mu.Unlock()
}

// Close stops the server and removes the socket file. It is idempotent.
func (s *StatusServer) Close() {
	s.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := s.srv.Shutdown(ctx); err != nil {
			_ = s.srv.Close()
		}
		_ = s.ln.Close()
		_ = os.Remove(s.path)
	})
}

// Document builds the current status document.
func (s *StatusServer) Document() StatusDoc {
	s.mu.Lock()
	tn := s.tailnet
	s.mu.Unlock()
	calls, events := s.sup.Recorder().Recent()
	return StatusDoc{Version: statusVersion, NodeName: s.name, StartedAt: s.started, Tailnet: tn,
		Servers: s.sup.Snapshot(), RecentCalls: calls, Events: events}
}

func (s *StatusServer) handle(w http.ResponseWriter, r *http.Request) {
	if len(r.Header.Values("Origin")) != 0 {
		deny(w, http.StatusForbidden)
		return
	}
	if r.URL.Path != "/status" {
		deny(w, http.StatusNotFound)
		return
	}
	if r.Method != http.MethodGet {
		deny(w, http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(s.Document())
}

// uidListener closes connections from other UIDs before any byte is read.
type uidListener struct {
	net.Listener
	uid  int
	peer func(net.Conn) (int, error)
}

func (l *uidListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if u, err := l.peer(c); err != nil || u != l.uid {
			c.Close()
			continue
		}
		return c, nil
	}
}
