package runner

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// One Apalache server serves every transpile of a run. `quint compile --target=tlaplus` uses the
// server that answers on its --server-endpoint, and starts one of its own there only when none
// answers (quint/src/apalache.ts:572-627 at v0.35.0), so a transpile on a fresh port started a JVM
// and stopped it after. The run starts the server quint would have started, the same launcher with
// the same argument (`apalache-mc server --port=N`, quint/src/apalache.ts:497-507), with --port=0,
// so the kernel picks the port as the server binds it, never Apalache's default 8822, and the run
// gives each transpile the port the server's own process listens on (owned_endpoint.go). It stops
// the server when the run ends, also on an interrupt or a limit. One server serves concurrent
// requests, as the launcher's note on its GC settings says.
//
// A server that exits, that does not serve within the transpile's bound, that no longer owns a
// listening socket on its port, or whose port refuses a connection, gives the transpile NORESULT
// that names the server, never a verdict on the model; the next transpile starts another server.

// Server is the run's Apalache server as the runner sees it.
type Server interface {
	Pid() int
	// Port is the port the server's own process listens on, which its start saw; never the 0 its
	// command asked for.
	Port() int
	Exited() bool
	Exit() string
	Tail() string
	// Observe looks once, within ctx, at whether the server still owns its port and accepts a
	// connection there.
	Observe(ctx context.Context) Observation
	Stop() *time.Duration
}

// StartServer starts command, an Apalache server whose command asks for port (the run asks for 0,
// the kernel's choice), and returns it once its own process owns LISTEN sockets on exactly one
// port and accepts a connection there, within ctx.
type StartServer func(ctx context.Context, command checker.Command, port int) (Server, error)

// startApalache starts the server and waits until its process owns its port and accepts a
// connection there, it exits, or ctx ends (awaitPort). Where ctx has ended before the start, it
// starts nothing.
func startApalache(ctx context.Context, command checker.Command, port int) (Server, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("started nothing: %w", err)
	}
	started, err := checker.Start(command)
	if err != nil {
		return nil, err
	}
	return awaitPort(ctx, &apalacheProcess{child: started, requested: port, proc: procfs("/proc"), dial: dialTCP})
}

type apalacheServer struct {
	// busy is the server's lock, which guards the fields after it; mu guards busy, and free, whose
	// lock is mu from when newApalacheServer makes the server, wakes its waiters. A waiter that free
	// wakes reads free.L before it holds mu, so nothing writes free.L after that. A transpile's wait
	// for the lock ends at the transpile's deadline, as a wait for a sync.Mutex could not, and the
	// lock holds no channel, so a test may start the server in a synctest bubble and stop it outside.
	mu     sync.Mutex
	free   sync.Cond
	busy   bool
	proc   Server
	served int
	log    io.Writer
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

func serverName(proc Server) string {
	return fmt.Sprintf("the Apalache server on localhost:%d (pid %d)", proc.Port(), proc.Pid())
}

// lateServer is a server that did not serve within the transpile's bound.
type lateServer struct{ error }

func noServerWithin(bound time.Duration) lateServer {
	return lateServer{fmt.Errorf("no Apalache server accepted a connection within the transpile bound of %gs", bound.Seconds())}
}

// endpoint returns the run's server, first starting one where none runs or the last one has
// exited. The wait for the server's lock, which another transpile holds while it starts the
// server, and this transpile's own start end at deadline, the end of the transpile's bound.
func (a *apalacheServer) endpoint(ctx context.Context, q *search, deadline time.Time, bound time.Duration) (Server, error) {
	waited, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := a.lock(waited); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%s", limitDetail(ctx, "interrupted"))
		}
		return nil, noServerWithin(bound)
	}
	defer a.unlock()
	if a.proc != nil && a.proc.Exited() {
		logf(a.log, "models: %s exited (%s): %s; starting another\n", serverName(a.proc), a.proc.Exit(), a.proc.Tail())
		a.discard()
	}
	if a.proc == nil {
		if !time.Now().Before(deadline) {
			return nil, noServerWithin(bound)
		}
		if err := a.start(ctx, q, deadline, bound); err != nil {
			return nil, err
		}
	}
	a.served++
	return a.proc, nil
}

// start starts the run's server with --port=0, within deadline. A start that fails names the
// server's pid, its --port=0 and what the start saw of its sockets, also on standard error.
func (a *apalacheServer) start(ctx context.Context, q *search, deadline time.Time, bound time.Duration) error {
	dir, err := os.MkdirTemp(q.work, "apalache-") // The launcher writes tmp/ and _apalache-out/ here.
	if err != nil {
		return err
	}
	launcher := filepath.Join(q.env["QUINT_HOME"], "apalache-dist-"+q.apalache, "apalache", "bin", "apalache-mc")
	start := q.StartServer
	if start == nil {
		start = startApalache
	}
	// In place of the launcher's 4G default heap (apalache-mc:45-49): the fit rule counts this
	// server at manifest.TranspileHeapGiB.
	env := maps.Clone(q.env)
	env["JVM_ARGS"] = fmt.Sprintf("-Xmx%dg -Xss16m", manifest.TranspileHeapGiB)
	waited, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	began := time.Now()
	proc, err := start(waited, checker.Command{Args: []string{launcher, "server", "--port=0"}, Dir: dir, Env: env}, 0)
	if err != nil {
		const name = "the Apalache server started with --port=0"
		logf(a.log, "models: %s did not serve: %s\n", name, err)
		switch {
		case ctx.Err() != nil:
			return fmt.Errorf("%s", limitDetail(ctx, "interrupted"))
		case waited.Err() != nil:
			return lateServer{fmt.Errorf("%s did not serve within the transpile bound of %gs: %w", name, bound.Seconds(), err)}
		}
		return fmt.Errorf("%s: %w", name, err)
	}
	if proc.Port() <= 0 {
		proc.Stop()
		err := fmt.Errorf("pid %d (started with --port=0) reported no assigned port", proc.Pid())
		logf(a.log, "models: the Apalache server started with --port=0 did not serve: %s\n", err)
		return fmt.Errorf("the Apalache server started with --port=0: %w", err)
	}
	a.proc, a.served = proc, 0
	logf(a.log, "models: %s, started with --port=0, accepts connections after %.1fs\n", serverName(proc), time.Since(began).Seconds())
	return nil
}

// gone names proc, the server that a failed transpile used, where it is no longer the run's
// server: it exited, it no longer owns a listening socket on its port (whatever else listens
// there), or its port refuses a connection, and then it is stopped. It returns "" for a server
// that still owns its port and accepts a connection there, where the failure is the transpile's
// own. A look that cannot read the server's sockets decides nothing, and gone looks again every
// startupCadence. The wait for the server's lock and the looks end with ctx and at deadline, the
// end of the transpile's bound; where either ends first, gone returns the error of that end and
// decides nothing.
func (a *apalacheServer) gone(ctx context.Context, deadline time.Time, proc Server) (string, error) {
	waited, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := a.lock(waited); err != nil {
		return "", err
	}
	defer a.unlock()
	name := serverName(proc)
	var next *time.Timer // Made at the first wait, so a look that decides at once makes none.
	defer func() {
		if next != nil {
			next.Stop()
		}
	}()
look:
	for proc == a.proc && !proc.Exited() {
		o := proc.Observe(waited)
		switch o.State {
		case Ready:
			return "", nil
		case Unowned, Refused:
			how := "stopped accepting connections"
			if o.State == Unowned {
				how = "no longer owns a listening socket on its port"
			}
			logf(a.log, "models: %s %s (%s); stopping it\n", name, how, o.Detail)
			a.discard()
			return fmt.Sprintf("%s %s: %s", name, how, o.Detail), nil
		case Exited:
			break look
		}
		if next == nil {
			next = time.NewTimer(startupCadence)
		} else {
			next.Reset(startupCadence)
		}
		select {
		case <-waited.Done():
			return "", waited.Err()
		case <-next.C:
		}
	}
	detail := fmt.Sprintf("%s exited (%s): %s", name, proc.Exit(), proc.Tail())
	if proc == a.proc {
		logf(a.log, "models: %s\n", detail)
		a.discard()
	}
	return detail, nil
}

// discard stops the run's server and says what it served.
func (a *apalacheServer) discard() {
	cpu := a.proc.Stop()
	used := "; its CPU is unknown: " + a.proc.Exit() // The wait for it failed.
	if cpu != nil {
		used = fmt.Sprintf(" with %.1fs of CPU", cpu.Seconds())
	}
	logf(a.log, "models: %s served %d transpiles%s\n", serverName(a.proc), a.served, used)
	a.proc = nil
}

// stop ends the run's server, if one runs.
func (a *apalacheServer) stop() {
	if a == nil {
		return
	}
	_ = a.lock(context.Background())
	defer a.unlock()
	if a.proc != nil {
		a.discard()
	}
}
