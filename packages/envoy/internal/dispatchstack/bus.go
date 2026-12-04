package dispatchstack

import (
	"context"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"sync"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// A stack's bus: one JetStream server per stack, in the launcher's own process, which the stack's
// Dispatch takes as its NATS_URLS, which turns its outbox on, and its fake Envoy reads the frames
// that outbox publishes off and writes the role claims it reads. One server per stack, as one
// Postgres per stack: Dispatch creates the ENVOY_NOTIFICATIONS stream in it at boot, and a stack's
// fake Envoy reads every session's frames, so two stacks on one bus would read each other's.
//
// It is nats-server as internal/testnats/cmd/natsd runs it, JetStream on and 127.0.0.1 alone, on a
// client port the kernel chooses (natsserver.RANDOM_PORT): a port chosen here and handed to it
// would be any other process's to take first. Its store is under the stack's own directory of the
// run's. A run of one stack that names a bus in DISPATCH_E2E_NATS_URLS starts none (startStackBus).

// stackBus is one stack's bus.
type stackBus struct {
	// urls are the bus's client URLs, the stack's DISPATCH_E2E_NATS_URLS.
	urls []string
	// server is the bus the launcher runs, nil for the bus the caller named.
	server *natsserver.Server
}

// startStackBus is stack index's bus: the one the run names when it names one, which a run of one
// stack alone may (Settings.RefuseStacks), and otherwise a JetStream server started in this
// process, its store at <runDir>/worker-<index>/nats-store and its log written to log, returned
// once it accepts connections.
func startStackBus(ctx context.Context, s Settings, runDir string, index int, log io.Writer) (*stackBus, error) {
	if s.NATSURLs != nil {
		return &stackBus{urls: s.NATSURLs}, nil
	}
	what := fmt.Sprintf("stack %d's bus", index)
	opts := &natsserver.Options{
		Host:      "127.0.0.1",
		Port:      natsserver.RANDOM_PORT,
		JetStream: true,
		StoreDir:  filepath.Join(runDir, fmt.Sprintf("worker-%d", index), "nats-store"),
		NoSigs:    true,
	}
	server, err := natsserver.NewServer(opts)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	logged := &busLog{lines: newLineTail(log), fatal: make(chan struct{})}
	server.SetLoggerV2(logged, false, false, false)
	// Start returns once the server has said "Server is ready", after its client listener is up.
	started := make(chan struct{})
	go func() {
		server.Start()
		close(started)
	}()
	// The server's end: a fatal error it logged (its listener refused among them), which its own
	// logger would have exited the process on, or its shutdown.
	shutDown := make(chan struct{})
	go func() {
		server.WaitForShutdown()
		close(shutDown)
	}()
	ended := make(chan struct{})
	go func() {
		select {
		case <-logged.fatal:
		case <-shutDown:
		}
		close(ended)
	}()
	err = awaitReady(ctx, readiness{
		service:  what,
		waitsFor: "accept connections on 127.0.0.1",
		bound:    busBound,
		probe: func(context.Context) (bool, string) {
			select {
			case <-started:
			default:
				return false, "its start has not returned"
			}
			if !server.ReadyForConnections(time.Millisecond) {
				return false, "it accepts no connection yet"
			}
			return true, ""
		},
		ended:     ended,
		howEnded:  func() string { return "it logged a fatal error or shut down" },
		lastLines: logged.lines.String,
	})
	if err != nil {
		server.Shutdown()
		server.WaitForShutdown()
		return nil, err
	}
	address, ok := server.Addr().(*net.TCPAddr)
	if !ok {
		server.Shutdown()
		server.WaitForShutdown()
		return nil, fmt.Errorf("%s listens on %v, no TCP address", what, server.Addr())
	}
	return &stackBus{urls: []string{"nats://" + address.String()}, server: server}, nil
}

// stop shuts the launcher's bus down and returns once it has; a bus the caller named is left as
// it is.
func (b *stackBus) stop() {
	if b.server == nil {
		return
	}
	b.server.Shutdown()
	b.server.WaitForShutdown()
}

// busLog is the bus's logger: each line on the stack's log, the last of them kept for a failed
// start, and a fatal error reported rather than ending the launcher, as nats-server's own logger
// would.
type busLog struct {
	lines     *lineTail
	fatal     chan struct{}
	fatalOnce sync.Once
}

func (l *busLog) printf(level, format string, v ...any) {
	_, _ = fmt.Fprintf(l.lines, "[%s] "+format+"\n", append([]any{level}, v...)...)
}

func (l *busLog) Noticef(format string, v ...any) { l.printf("INF", format, v...) }
func (l *busLog) Warnf(format string, v ...any)   { l.printf("WRN", format, v...) }
func (l *busLog) Errorf(format string, v ...any)  { l.printf("ERR", format, v...) }
func (l *busLog) Debugf(format string, v ...any)  { l.printf("DBG", format, v...) }
func (l *busLog) Tracef(format string, v ...any)  { l.printf("TRC", format, v...) }
func (l *busLog) Fatalf(format string, v ...any) {
	l.printf("FTL", format, v...)
	l.fatalOnce.Do(func() { close(l.fatal) })
}
