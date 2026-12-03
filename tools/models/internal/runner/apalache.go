package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
)

// One Apalache server serves every transpile of a run. `quint compile --target=tlaplus` uses the
// server that answers on its --server-endpoint, and starts one of its own there only when none
// answers (quint/src/apalache.ts:572-627 at v0.35.0), so a transpile on a fresh port started a JVM
// and stopped it after. The run starts the server quint would have started, the same launcher with
// the same argument (`apalache-mc server --port=N`, quint/src/apalache.ts:497-507), on a free port
// the run picks, never Apalache's default 8822, and stops it when the run ends, also on an
// interrupt or a limit. One server serves concurrent requests, as the launcher's note on its GC
// settings says.
//
// A server that exits or stops accepting connections, and a port another process has taken, give
// the transpile NORESULT that names the server, never a verdict on the model; the next transpile
// starts another server.

// Server is the run's Apalache server as the runner sees it.
type Server interface {
	Pid() int
	Exited() bool                     // Whether the process has exited.
	Exit() string                     // How it exited, once it has.
	Tail() string                     // Its last line of output.
	Accepts(ctx context.Context) bool // Whether a connection to its port succeeds now, within ctx.
	Stop() *time.Duration             // Ends it and returns its CPU time, or nil where that is unknown.
}

// StartServer starts command, an Apalache server on localhost:port, and returns it once it
// accepts a connection there, within ctx.
type StartServer func(ctx context.Context, command checker.Command, port int) (Server, error)

type apalacheProcess struct {
	*checker.Server
	addr string
}

// Accepts dials the server within ctx, and within a second, so a wait for its start still sees it
// exit.
func (p apalacheProcess) Accepts(ctx context.Context) bool {
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", p.addr)
	if err == nil {
		conn.Close()
	}
	return err == nil
}

// startApalache starts the server on a port no other process accepts connections on, and waits
// until it accepts one, it exits, or ctx ends. Where ctx ends before the start, it starts nothing:
// a probe that ctx cut short tells nothing of the port.
func startApalache(ctx context.Context, command checker.Command, port int) (Server, error) {
	addr := "localhost:" + strconv.Itoa(port)
	if (apalacheProcess{addr: addr}).Accepts(ctx) {
		return nil, errors.New("another process accepts connections there")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("started nothing: %w", err)
	}
	started, err := checker.Start(command)
	if err != nil {
		return nil, err
	}
	proc := apalacheProcess{started, addr}
	for {
		if proc.Accepts(ctx) && !proc.Exited() {
			return proc, nil
		}
		select {
		case <-proc.Done():
			return nil, fmt.Errorf("pid %d exited (%s) before it accepted a connection: %s", proc.Pid(), proc.Exit(), proc.Tail())
		case <-ctx.Done():
			proc.Stop()
			return nil, fmt.Errorf("pid %d did not accept a connection: %w", proc.Pid(), ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

type apalacheServer struct {
	// busy is the server's lock, which guards the fields after it; mu guards busy, and free, whose
	// lock is mu from when newApalacheServer makes the server, wakes its waiters. A waiter that free
	// wakes reads free.L before it holds mu, so nothing writes free.L after that. A transpile's wait
	// for the lock ends at the transpile's deadline, as a wait for a sync.Mutex could not, and the
	// lock holds no channel, so a test may start the server in a synctest bubble and stop it outside.
	mu      sync.Mutex
	free    sync.Cond
	busy    bool
	proc    Server
	port    int
	release func()
	served  int
	log     io.Writer
}

func newApalacheServer() *apalacheServer {
	a := &apalacheServer{}
	a.free.L = &a.mu
	return a
}

// lock takes the server's lock, or returns ctx's error where ctx has ended or ends first, also
// where the lock is free.
func (a *apalacheServer) lock(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	stop := context.AfterFunc(ctx, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.free.Broadcast()
	})
	defer stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !a.busy {
			break
		}
		a.free.Wait()
	}
	a.busy = true
	return nil
}

func (a *apalacheServer) unlock() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.busy = false
	a.free.Broadcast()
}

// A session made outside a run (as some tests make one) gets its server on first use.
var apalacheServerInit sync.Mutex

func (s *session) apalacheServer() *apalacheServer {
	apalacheServerInit.Lock()
	defer apalacheServerInit.Unlock()
	if s.server == nil {
		s.server = newApalacheServer()
	}
	if s.server.log == nil {
		s.server.log = io.Discard
		if s.Stderr != nil {
			s.server.log = s.Stderr
		}
	}
	return s.server
}

func serverName(port int, proc Server) string {
	return fmt.Sprintf("the Apalache server on localhost:%d (pid %d)", port, proc.Pid())
}

// lateServer is a server that did not accept a connection within the transpile's bound.
type lateServer struct{ error }

func noServerWithin(bound time.Duration) lateServer {
	return lateServer{fmt.Errorf("no Apalache server accepted a connection within the transpile bound of %gs", bound.Seconds())}
}

// endpoint returns the port of the run's server and the server, first starting one where none
// runs or the last one has exited. The wait for the server's lock, which another transpile holds
// while it starts the server, and this transpile's own start end at deadline, the end of the
// transpile's bound.
func (a *apalacheServer) endpoint(ctx context.Context, q *search, deadline time.Time, bound time.Duration) (int, Server, error) {
	waited, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := a.lock(waited); err != nil {
		if ctx.Err() != nil {
			return 0, nil, fmt.Errorf("%s", limitDetail(ctx, "interrupted"))
		}
		return 0, nil, noServerWithin(bound)
	}
	defer a.unlock()
	if a.proc != nil && a.proc.Exited() {
		logf(a.log, "models: %s exited (%s): %s; starting another\n", serverName(a.port, a.proc), a.proc.Exit(), a.proc.Tail())
		a.discard()
	}
	if a.proc == nil {
		if !time.Now().Before(deadline) {
			return 0, nil, noServerWithin(bound)
		}
		if err := a.start(ctx, q, deadline, bound); err != nil {
			return 0, nil, err
		}
	}
	a.served++
	return a.port, a.proc, nil
}

func (a *apalacheServer) start(ctx context.Context, q *search, deadline time.Time, bound time.Duration) error {
	port, release, err := tlcPorts.reserve(ctx)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(q.work, "apalache-") // The launcher writes tmp/ and _apalache-out/ here.
	if err != nil {
		release()
		return err
	}
	launcher := filepath.Join(q.env["QUINT_HOME"], "apalache-dist-"+q.apalache, "apalache", "bin", "apalache-mc")
	start := q.StartServer
	if start == nil {
		start = startApalache
	}
	waited, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	began := time.Now()
	proc, err := start(waited, checker.Command{Args: []string{launcher, "server", "--port=" + strconv.Itoa(port)}, Dir: dir, Env: q.env}, port)
	if err != nil {
		release()
		name := fmt.Sprintf("the Apalache server on localhost:%d", port)
		switch {
		case ctx.Err() != nil:
			return fmt.Errorf("%s", limitDetail(ctx, "interrupted"))
		case waited.Err() != nil:
			return lateServer{fmt.Errorf("%s did not accept a connection within the transpile bound of %gs", name, bound.Seconds())}
		}
		return fmt.Errorf("%s: %w", name, err)
	}
	a.proc, a.port, a.release, a.served = proc, port, release, 0
	logf(a.log, "models: %s accepts connections after %.1fs\n", serverName(port, proc), time.Since(began).Seconds())
	return nil
}

// gone names proc, the server on port that a failed transpile used, where it is no longer the
// run's server: it exited, or it no longer accepts a connection, and then it is stopped. It
// returns "" for a server that still serves, where the failure is the transpile's own. The wait
// for the server's lock and the probe end with ctx and at deadline, the end of the transpile's
// bound; where either ends first, gone returns the error of that end and decides nothing.
func (a *apalacheServer) gone(ctx context.Context, deadline time.Time, port int, proc Server) (string, error) {
	waited, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := a.lock(waited); err != nil {
		return "", err
	}
	defer a.unlock()
	name := serverName(port, proc)
	if proc == a.proc && !proc.Exited() {
		if proc.Accepts(waited) {
			return "", nil
		}
		if err := waited.Err(); err != nil { // The probe ended with the bound, not with the server.
			return "", err
		}
		logf(a.log, "models: %s no longer accepts a connection; stopping it\n", name)
		a.discard()
		return name + " stopped accepting connections", nil
	}
	detail := fmt.Sprintf("%s exited (%s): %s", name, proc.Exit(), proc.Tail())
	if proc == a.proc {
		logf(a.log, "models: %s\n", detail)
		a.discard()
	}
	return detail, nil
}

// discard stops the run's server, says what it served, and frees its port.
func (a *apalacheServer) discard() {
	cpu := a.proc.Stop()
	used := "; its CPU is unknown: " + a.proc.Exit() // The wait for it failed.
	if cpu != nil {
		used = fmt.Sprintf(" with %.1fs of CPU", cpu.Seconds())
	}
	logf(a.log, "models: %s served %d transpiles%s\n", serverName(a.port, a.proc), a.served, used)
	a.release()
	a.proc, a.release = nil, nil
}

// stop ends the run's server, if one runs.
func (a *apalacheServer) stop() {
	if a == nil {
		return
	}
	_ = a.lock(context.Background()) // No context ends this wait.
	defer a.unlock()
	if a.proc != nil {
		a.discard()
	}
}
