package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Errors returned to callers. Messages are deliberately generic.
var (
	ErrUnknownServer = errors.New("unknown server")
	ErrToolDenied    = errors.New("tool not allowed")
	ErrBusy          = errors.New("server busy")
	ErrProcessLimit  = errors.New("process limit reached")
	ErrProcessFailed = errors.New("upstream process failed")
	ErrRestartDelay  = errors.New("upstream process restarting, retry later")
	ErrStopped       = errors.New("node is shutting down")
)

const (
	maxStderrLog       = 5 << 20
	defaultQueueWait   = 5 * time.Second
	defaultCancelGrace = 2 * time.Second
	startTimeout       = 15 * time.Second
	closeBound         = 6 * time.Second
	terminateGrace     = 2500 * time.Millisecond // SDK: SIGTERM after this, SIGKILL after this again
)

// proc is one running child and its MCP client session.
type proc struct {
	cs       *mcp.ClientSession
	cmd      *exec.Cmd
	stopping atomic.Bool
	released sync.Once
	logf     io.Closer
	exited   chan struct{} // closed by the exit watcher when the child is gone
}

func (p *proc) isExited() bool {
	select {
	case <-p.exited:
		return true
	default:
		return false
	}
}

func (p *proc) closeLog() {
	if p.logf != nil {
		p.logf.Close()
	}
}

type startWait struct{ done chan struct{} }

type serverState struct {
	name string
	cfg  ServerConfig
	sem  chan struct{}

	mu        sync.Mutex
	p         *proc
	starting  *startWait
	inflight  int
	lastUsed  time.Time
	crashedAt time.Time
}

// Supervisor runs one lazily started child per configured server, shared by all
// incoming sessions.
//
// Behaviour established against go-sdk v1.8.0 CommandTransport: a crashed child
// makes in-flight and later calls fail with EOF immediately and ClientSession
// Wait returns; cancelling a call context sends notifications/cancelled to the
// child and leaves the process running; Close closes stdin, then SIGTERM, then
// SIGKILL. Calls are never retried.
type Supervisor struct {
	logger  *slog.Logger
	logDir  string
	idle    time.Duration
	maxProc int32
	servers map[string]*serverState
	rec     *Recorder

	// Backoff is the minimum time between a crash and the next start.
	Backoff time.Duration
	// QueueWait bounds how long a call waits for a free concurrency slot.
	QueueWait time.Duration
	// CancelGrace applies only to servers with max_concurrency > 1 (the operator
	// asserts such a server tolerates concurrency and cancellation): after a
	// cancelled or timed-out call its slot stays held this long, because the
	// child may still be working on it and the SDK cannot tell us when it stops.
	// For max_concurrency == 1 the child is killed and reaped instead, and the
	// slot is released only afterwards, so at most one request is ever in the
	// child.
	CancelGrace    time.Duration
	testAfterSpawn func(p *proc)
	// WatchdogMargin is added to call_timeout before a still-blocked request
	// causes its child to be killed.
	WatchdogMargin time.Duration
	// OnStart is a test hook called before each child start.
	OnStart func(server string)

	running atomic.Int32
	stopped atomic.Bool
	quit    chan struct{}
	wg      sync.WaitGroup

	lifeMu   sync.Mutex // guards spawn accounting against Shutdown
	lifeCond *sync.Cond
	spawning int
}

// NewSupervisor prepares (but does not start) all servers. Children are started
// lazily; the idle janitor starts immediately.
func NewSupervisor(cfg *Config, logger *slog.Logger) (*Supervisor, error) {
	logDir := cfg.LogDir
	if logDir == "" {
		logDir = filepath.Join(filepath.Dir(cfg.TSNetStateDir), "logs")
		if err := os.MkdirAll(logDir, 0o700); err != nil {
			return nil, errors.New("log directory: cannot create")
		}
	}
	if err := CheckPrivateDir(logDir); err != nil {
		return nil, fmt.Errorf("log directory: %w", err)
	}
	s := &Supervisor{logger: logger, logDir: logDir, idle: time.Duration(cfg.IdleTimeout), maxProc: int32(cfg.MaxProcesses),
		servers: map[string]*serverState{}, rec: newRecorder(), Backoff: 2 * time.Second, QueueWait: defaultQueueWait,
		CancelGrace: defaultCancelGrace, WatchdogMargin: 2 * time.Second, quit: make(chan struct{})}
	s.lifeCond = sync.NewCond(&s.lifeMu)
	for name, sc := range cfg.Servers {
		n := sc.MaxConcurrency
		if n < 1 {
			n = DefaultMaxConcurrency
		}
		s.servers[name] = &serverState{name: name, cfg: sc, sem: make(chan struct{}, n)}
	}
	s.wg.Add(1)
	go s.janitor()
	return s, nil
}

// Running reports the number of live child processes.
func (s *Supervisor) Running() int { return int(s.running.Load()) }

func (s *Supervisor) janitor() {
	defer s.wg.Done()
	tick := s.idle / 4
	if tick < 20*time.Millisecond {
		tick = 20 * time.Millisecond
	}
	if tick > 30*time.Second {
		tick = 30 * time.Second
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-s.quit:
			return
		case <-t.C:
		}
		for _, st := range s.servers {
			st.mu.Lock()
			// Never stop a process with in-flight calls.
			if st.p != nil && st.inflight == 0 && time.Since(st.lastUsed) >= s.idle {
				p := st.p
				st.p = nil
				st.mu.Unlock()
				s.logger.Info("child stopped", "server", st.name, "category", "idle")
				s.rec.event("child_stopped", st.name, "idle")
				go s.stopProc(p) // closing can take seconds; never stall the janitor
				continue
			}
			st.mu.Unlock()
		}
	}
}

// stopProc terminates a child gracefully and releases its process slot.
func (s *Supervisor) stopProc(p *proc) {
	p.stopping.Store(true)
	// Close closes stdin, then SIGTERM, then SIGKILL, but also waits for
	// outstanding calls; bound it so a wedged child cannot hang shutdown.
	done := make(chan struct{})
	go func() { _ = p.cs.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(closeBound):
		killGroup(p)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
	killGroup(p) // stragglers in the group
	p.released.Do(func() { s.running.Add(-1); p.closeLog() })
}

func killGroup(p *proc) {
	if p.cmd.Process != nil {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	}
}

// watchdog kills the child's process group if a request has not returned
// shortly after its deadline. A child that stops reading stdin can block the
// synchronous pipe write past the context deadline; the kill unblocks it with
// EPIPE and the exit watcher unpublishes the process. Stop the returned timer
// when the request returns.
func (s *Supervisor) watchdog(st *serverState, p *proc) *time.Timer {
	return time.AfterFunc(time.Duration(st.cfg.CallTimeout)+s.WatchdogMargin, func() {
		s.logger.Warn("child killed", "server", st.name, "category", "watchdog")
		s.rec.event("child_stopped", st.name, "watchdog")
		killGroup(p)
	})
}

// Shutdown stops accepting work, waits for in-progress starts, and terminates
// all children. When it returns no child started by this supervisor is alive.
func (s *Supervisor) Shutdown() {
	s.lifeMu.Lock()
	already := s.stopped.Swap(true)
	s.lifeMu.Unlock()
	if already {
		return
	}
	close(s.quit)
	s.wg.Wait()
	// Starts that began before stopped was set install or reap their own child
	// and signal here when done.
	s.lifeMu.Lock()
	for s.spawning > 0 {
		s.lifeCond.Wait()
	}
	s.lifeMu.Unlock()
	var wg sync.WaitGroup
	for _, st := range s.servers {
		st.mu.Lock()
		p := st.p
		st.p = nil
		st.mu.Unlock()
		if p != nil {
			wg.Add(1)
			go func() { defer wg.Done(); s.stopProc(p) }()
		}
	}
	wg.Wait()
	// Children that were being stopped by the janitor or by the crash handler.
	for s.running.Load() > 0 {
		time.Sleep(10 * time.Millisecond)
	}
}

// spawn starts a child. The caller has already reserved a process slot.
func (s *Supervisor) spawn(ctx context.Context, st *serverState) (*proc, error) {
	env, err := st.cfg.ChildEnv()
	if err != nil {
		s.running.Add(-1)
		s.logger.Error("child env invalid", "server", st.name, "category", "config")
		s.rec.event("start_failed", st.name, "config")
		return nil, ErrProcessFailed
	}
	if s.OnStart != nil {
		s.OnStart(st.name)
	}
	cmd := exec.Command(st.cfg.Command, st.cfg.Args...)
	cmd.Env = env // never inherit the node environment
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var logf io.Closer
	if w, err := newCappedLog(filepath.Join(s.logDir, st.name+".stderr.log")); err == nil {
		cmd.Stderr = w
		logf = w
	}
	closeLog := func() {
		if logf != nil {
			logf.Close()
		}
	}
	cctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "mcp-node", Version: "1"}, nil)
	cs, err := client.Connect(cctx, &mcp.CommandTransport{Command: cmd, TerminateDuration: terminateGrace}, nil)
	if err != nil {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		closeLog()
		s.running.Add(-1)
		s.logger.Error("child start failed", "server", st.name, "category", "start")
		s.rec.event("start_failed", st.name, "start")
		return nil, ErrProcessFailed
	}
	p := &proc{cs: cs, cmd: cmd, logf: logf, exited: make(chan struct{})}
	s.logger.Info("child started", "server", st.name)
	s.rec.event("child_started", st.name, "")
	go func() {
		_ = cs.Wait()
		close(p.exited)
		if p.stopping.Load() {
			return
		}
		_ = cs.Close() // reap: no zombie remains after a crash
		st.mu.Lock()
		if st.p == p {
			st.p = nil
		}
		st.crashedAt = time.Now() // also covers a child that died before it was published
		st.mu.Unlock()
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		p.released.Do(func() { s.running.Add(-1); p.closeLog() })
		s.logger.Warn("child exited", "server", st.name, "category", "crash")
		s.rec.event("child_exited", st.name, "crash")
	}()
	return p, nil
}

// acquire returns a live session for st and marks one call in flight. The
// start of a child does not hold st.mu: concurrent callers wait for it while
// honouring their own context, and the janitor is never stalled.
func (s *Supervisor) acquire(ctx context.Context, st *serverState) (*proc, func(), error) {
	for {
		if s.stopped.Load() {
			return nil, nil, ErrStopped
		}
		st.mu.Lock()
		if s.stopped.Load() {
			st.mu.Unlock()
			return nil, nil, ErrStopped
		}
		if st.p != nil && st.p.isExited() {
			// Dead session that the watcher has not unpublished yet: discard it
			// and restart (subject to backoff) instead of reusing it.
			st.p = nil
			if st.crashedAt.IsZero() {
				st.crashedAt = time.Now()
			}
		}
		if st.p != nil {
			st.inflight++
			st.lastUsed = time.Now()
			p := st.p
			st.mu.Unlock()
			return p, s.releaser(st), nil
		}
		if w := st.starting; w != nil {
			st.mu.Unlock()
			select {
			case <-w.done:
				continue
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		}
		if !st.crashedAt.IsZero() && time.Since(st.crashedAt) < s.Backoff {
			st.mu.Unlock()
			return nil, nil, ErrRestartDelay
		}
		reserved := false
		for {
			cur := s.running.Load()
			if cur >= s.maxProc {
				break
			}
			if s.running.CompareAndSwap(cur, cur+1) {
				reserved = true
				break
			}
		}
		if !reserved {
			st.mu.Unlock()
			return nil, nil, ErrProcessLimit
		}
		// Register the spawn with Shutdown before leaving the critical section.
		s.lifeMu.Lock()
		if s.stopped.Load() {
			s.lifeMu.Unlock()
			s.running.Add(-1)
			st.mu.Unlock()
			return nil, nil, ErrStopped
		}
		s.spawning++
		s.lifeMu.Unlock()
		w := &startWait{done: make(chan struct{})}
		st.starting = w
		st.mu.Unlock()

		p, err := s.spawn(ctx, st)
		if s.testAfterSpawn != nil && p != nil {
			s.testAfterSpawn(p)
		}

		st.mu.Lock()
		st.starting = nil
		switch {
		case err != nil:
			if ctx.Err() == nil {
				st.crashedAt = time.Now()
			}
		case s.stopped.Load():
			err = ErrStopped // Shutdown raced the start: reap our own child
		case p.isExited():
			// The child died right after initialize and its watcher already ran;
			// never publish a dead session.
			err = ErrProcessFailed
			st.crashedAt = time.Now()
		default:
			st.p = p
			st.inflight++
			st.lastUsed = time.Now()
		}
		st.mu.Unlock()
		if err == ErrStopped && p != nil {
			s.stopProc(p)
		}
		close(w.done)
		s.lifeMu.Lock()
		s.spawning--
		s.lifeCond.Broadcast()
		s.lifeMu.Unlock()
		if err != nil {
			return nil, nil, err
		}
		return p, s.releaser(st), nil
	}
}

func (s *Supervisor) releaser(st *serverState) func() {
	return func() {
		st.mu.Lock()
		st.inflight--
		st.lastUsed = time.Now()
		st.mu.Unlock()
	}
}

func (s *Supervisor) state(name string) (*serverState, error) {
	st, ok := s.servers[name]
	if !ok {
		return nil, ErrUnknownServer
	}
	return st, nil
}

// slot acquires a concurrency slot, waiting a short bounded time. The returned
// release takes a grace argument: after a cancelled or timed-out request the
// slot is kept for CancelGrace because the child may still be busy.
func (s *Supervisor) slot(ctx context.Context, st *serverState) (func(bool), error) {
	release := func(held bool) {
		if held && s.CancelGrace > 0 {
			go func() {
				time.Sleep(s.CancelGrace)
				<-st.sem
			}()
			return
		}
		<-st.sem
	}
	select {
	case st.sem <- struct{}{}:
		return release, nil
	default:
	}
	t := time.NewTimer(s.QueueWait)
	defer t.Stop()
	select {
	case st.sem <- struct{}{}:
		return release, nil
	case <-t.C:
		return nil, ErrBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ListTools returns the child's tools restricted to the configured allowlist.
func (s *Supervisor) ListTools(ctx context.Context, name string) ([]*mcp.Tool, error) {
	st, err := s.state(name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(st.cfg.CallTimeout))
	defer cancel()
	freeSlot, err := s.slot(ctx, st)
	if err != nil {
		return nil, err
	}
	aborted := false
	defer func() { freeSlot(aborted) }()
	p, release, err := s.acquire(ctx, st)
	if err != nil {
		return nil, err
	}
	defer release()
	cs := p.cs
	defer s.watchdog(st, p).Stop()
	allowed := allowSet(st.cfg.Tools)
	out := []*mcp.Tool{}
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			aborted = s.afterAbort(ctx, st, p)
			return nil, classify(ctx, err)
		}
		if allowed[t.Name] {
			out = append(out, t)
		}
	}
	return out, nil
}

// afterAbort handles a failed request. If the context ended and the server is
// limited to one request at a time, the child may still be executing the
// abandoned request, so it is killed and reaped here (the caller still holds
// the slot); the next call restarts it. It reports whether the slot must be
// held for CancelGrace instead (max_concurrency > 1).
func (s *Supervisor) afterAbort(ctx context.Context, st *serverState, p *proc) bool {
	if ctx.Err() == nil {
		return false
	}
	if cap(st.sem) > 1 {
		return true
	}
	st.mu.Lock()
	if st.p == p {
		st.p = nil
	}
	st.mu.Unlock()
	s.killProc(p)
	s.logger.Info("child stopped", "server", st.name, "category", "abandoned_request")
	s.rec.event("child_stopped", st.name, "abandoned_request")
	return false
}

// killProc kills the child's process group and reaps it.
func (s *Supervisor) killProc(p *proc) {
	p.stopping.Store(true)
	if p.cmd.Process != nil {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	}
	_ = p.cs.Close()
	p.released.Do(func() { s.running.Add(-1); p.closeLog() })
}

// classify maps a client error to a caller-facing error: context errors as
// such, JSON-RPC errors from a live child as that error, anything else as a
// process failure.
func classify(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var je *jsonrpc.Error
	if errors.As(err, &je) {
		return &jsonrpc.Error{Code: je.Code, Message: je.Message}
	}
	return ErrProcessFailed
}

// Call forwards one tools/call to the child. The tool must be in the allowlist;
// otherwise nothing is dispatched and no process is started. Never retried.
func (s *Supervisor) Call(ctx context.Context, name, tool string, args json.RawMessage) (*mcp.CallToolResult, error) {
	start := time.Now()
	res, err := s.call(ctx, name, tool, args)
	if _, known := s.servers[name]; known {
		if len(tool) > 128 {
			tool = tool[:128]
		}
		s.rec.call(name, tool, callStatus(err, res != nil && res.IsError), time.Since(start))
	}
	return res, err
}

func (s *Supervisor) call(ctx context.Context, name, tool string, args json.RawMessage) (*mcp.CallToolResult, error) {
	st, err := s.state(name)
	if err != nil {
		return nil, err
	}
	if !allowSet(st.cfg.Tools)[tool] {
		return nil, ErrToolDenied
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(st.cfg.CallTimeout))
	defer cancel()
	freeSlot, err := s.slot(ctx, st)
	if err != nil {
		return nil, err
	}
	aborted := false
	defer func() { freeSlot(aborted) }()
	p, release, err := s.acquire(ctx, st)
	if err != nil {
		return nil, err
	}
	defer release()
	cs := p.cs
	defer s.watchdog(st, p).Stop()
	params := &mcp.CallToolParams{Name: tool}
	if len(args) > 0 {
		params.Arguments = args
	}
	res, err := cs.CallTool(ctx, params)
	if err != nil {
		aborted = s.afterAbort(ctx, st, p)
		return nil, classify(ctx, err)
	}
	return res, nil
}

func allowSet(tools []string) map[string]bool {
	m := make(map[string]bool, len(tools))
	for _, t := range tools {
		m[t] = true
	}
	return m
}

// cappedLog appends child stderr to a 0600 file, truncating past maxStderrLog.
type cappedLog struct {
	mu   sync.Mutex
	f    *os.File
	size int64
}

func newCappedLog(path string) (*cappedLog, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &cappedLog{f: f, size: fi.Size()}, nil
}

func (c *cappedLog) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.size+int64(len(p)) > maxStderrLog {
		if err := c.f.Truncate(0); err == nil {
			c.size = 0
		}
	}
	n, err := c.f.Write(p)
	c.size += int64(n)
	return n, err
}

func (c *cappedLog) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.f.Close()
}
