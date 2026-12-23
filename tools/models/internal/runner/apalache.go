package runner

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// Server is the run's Apalache server as the runner sees it.
type Server interface {
	Pid() int
	Port() int
	Exited() bool
	Exit() string
	Tail() string
	Observe(ctx context.Context) Observation
	Stop() *time.Duration
}

// StartServer starts command, an Apalache server whose command asks for port (the run asks for 0,
// the kernel's choice), and returns it once its own process owns LISTEN sockets on exactly one
// port and accepts a connection there, within ctx.
type StartServer func(ctx context.Context, command checker.Command, port int) (Server, error)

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

type lateServer struct{ error }

func noServerWithin(bound time.Duration) lateServer {
	return lateServer{fmt.Errorf("no Apalache server accepted a connection within the transpile bound of %gs", bound.Seconds())}
}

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

func (a *apalacheServer) start(ctx context.Context, q *search, deadline time.Time, bound time.Duration) error {
	dir, err := os.MkdirTemp(q.work, "apalache-")
	if err != nil {
		return err
	}
	// Keep the heap the fit rule counts and suppress the statistics collector's DNS lookup.
	env := maps.Clone(q.env)
	env["JVM_ARGS"] = strings.TrimSpace(fmt.Sprintf("%s -Xmx%dg -Xss16m %s", env["JVM_ARGS"], manifest.TranspileHeapGiB, statisticsOptInDomain))
	launcher := filepath.Join(q.env["QUINT_HOME"], "apalache-dist-"+q.apalache, "apalache", "bin", "apalache-mc")
	start := q.StartServer
	if start == nil {
		start = startApalache
	}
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

func (a *apalacheServer) gone(ctx context.Context, deadline time.Time, proc Server) (string, error) {
	waited, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if err := a.lock(waited); err != nil {
		return "", err
	}
	defer a.unlock()
	name := serverName(proc)
	var next *time.Timer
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

func (a *apalacheServer) discard() {
	cpu := a.proc.Stop()
	used := "; its CPU is unknown: " + a.proc.Exit()
	if cpu != nil {
		used = fmt.Sprintf(" with %.1fs of CPU", cpu.Seconds())
	}
	logf(a.log, "models: %s served %d transpiles%s\n", serverName(a.proc), a.served, used)
	a.proc = nil
}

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
