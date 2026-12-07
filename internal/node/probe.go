package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// ProbeTimeout bounds the whole probe, including process start.
	ProbeTimeout  = 15 * time.Second
	maxProbeTools = 1024
	maxServerFile = 1 << 20
)

// probeTimeout is ProbeTimeout; tests shorten it.
var probeTimeout = ProbeTimeout

// ProbeTool is one tool reported by a probed server.
type ProbeTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// ReadServerFile loads one server definition (the servers.<name> schema) from a
// private regular file. tools is optional. Errors never include values.
func ReadServerFile(path string) (ServerConfig, error) {
	var s ServerConfig
	if err := CheckPrivateFile(path); err != nil {
		return s, errors.New("server file: " + err.Error())
	}
	f, err := os.Open(path)
	if err != nil {
		return s, errors.New("server file: unreadable")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxServerFile+1))
	if err != nil || len(raw) > maxServerFile {
		return s, errors.New("server file: unreadable or too large")
	}
	if err := rejectDuplicateKeys(raw); err != nil {
		return s, errors.New("server file: duplicate key in JSON document")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return s, errors.New("server file: invalid JSON document or unknown field")
	}
	if _, err := dec.Token(); err != io.EOF {
		return s, errors.New("server file: trailing data after the JSON document")
	}
	if err := s.validate(false); err != nil {
		return s, errors.New("server file: " + err.Error())
	}
	return s, nil
}

// ProbeServer starts the candidate exactly like the supervisor does (environment
// only from env/env_file, working directory /, own process group), runs
// initialize and tools/list, and kills and reaps the process group. It never
// issues tools/call. Errors are generic and value-free.
// probeTerminateGrace is short: on a failed Connect the SDK closes the session
// itself and waits this long twice (stdin close, SIGTERM) before SIGKILL, so
// the probe stays close to its overall timeout. The group kill follows.
const probeTerminateGrace = 100 * time.Millisecond

func ProbeServer(ctx context.Context, sc ServerConfig) ([]ProbeTool, error) {
	env, err := sc.ChildEnv()
	if err != nil {
		return nil, errors.New("probe: " + err.Error())
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.Command(sc.Command, sc.Args...)
	cmd.Env = env
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	kill := func() {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "mcp-node-probe", Version: "1"}, nil)
	cs, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd, TerminateDuration: probeTerminateGrace}, nil)
	if err != nil {
		kill()
		if e := ctxError(ctx); e != nil {
			return nil, e
		}
		return nil, errors.New("probe: server failed to start or initialize")
	}
	defer func() {
		kill()
		_ = cs.Close()
	}()
	// Watchdog: a child that stops reading stdin can block the SDK's
	// synchronous pipe write (for example a later tools/list page) past the
	// context deadline. Kill the group independently at the deadline, as the
	// supervisor's watchdog does. cmd.Process is set once Connect returns.
	// This deferred stop runs before the cleanup above, so the pid is never
	// signalled after it is reaped.
	pgid := cmd.Process.Pid
	stopWatchdog := context.AfterFunc(ctx, func() { _ = syscall.Kill(-pgid, syscall.SIGKILL) })
	defer stopWatchdog()
	// Explicit pagination: the SDK iterator can loop on a cached page without
	// checking the context, so check it before each page, reject repeated
	// cursors and bound the page count.
	out := []ProbeTool{}
	seen := map[string]bool{}
	params := &mcp.ListToolsParams{}
	for page := 0; ; page++ {
		if e := ctxError(ctx); e != nil {
			kill()
			return nil, e
		}
		if page >= maxProbePages {
			kill()
			return nil, errors.New("probe: too many tools/list pages")
		}
		res, err := cs.ListTools(ctx, params)
		if err != nil {
			kill()
			if e := ctxError(ctx); e != nil {
				return nil, e
			}
			return nil, errors.New("probe: tools/list failed")
		}
		for _, t := range res.Tools {
			if t == nil {
				continue
			}
			if len(out) >= maxProbeTools {
				return nil, errors.New("probe: too many tools")
			}
			out = append(out, ProbeTool{Name: t.Name, Description: t.Description})
		}
		if res.NextCursor == "" {
			return out, nil
		}
		if seen[res.NextCursor] {
			kill()
			return nil, errors.New("probe: tools/list repeated a cursor")
		}
		seen[res.NextCursor] = true
		params = &mcp.ListToolsParams{Cursor: res.NextCursor}
	}
}

// maxProbePages bounds tools/list pagination.
const maxProbePages = 64

// ctxError distinguishes an operator cancellation from the probe deadline.
func ctxError(ctx context.Context) error {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return errors.New("probe: timed out")
	case ctx.Err() != nil:
		return errors.New("probe: canceled")
	}
	return nil
}
