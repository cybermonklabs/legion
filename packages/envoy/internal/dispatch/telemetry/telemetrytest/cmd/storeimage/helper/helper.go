// Package helper is the service the storeimage command serves: Go's net/rpc, in JSON
// (net/rpc/jsonrpc), over the process's standard input and output, which are the test binary's
// pipes to it. Its one service, Helper, has two methods:
//
//	Helper.Start(StartArgs) StartReply
//	Helper.Stop(id) bool
//
// Start runs the event store's servers (KindStore), its reader (KindReader) or the Postgres a test
// of the store runs Dispatch on (KindPostgres) with the Starter Run was given, and Stop removes
// what one start ran. When the process's standard input ends, because the test binary closed it or
// ended, or when the process is signalled, Run removes everything a start ran, that of starts still
// running then among it once they end, and answers a non-zero exit code if a removal failed. A
// reply it can no longer write, its test binary gone, does not stop that.
//
// It imports no testcontainers, so its own test binary, which starts itself as a helper and as a
// test binary that starts one, links none (.github/scripts/testcontainers_links.py), and neither
// does telemetrytest, which calls it; the command gives it the Starter that runs the containers.
// It is internal/testnats/cmd/natsimage/helper's service with the store's arguments.
package helper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/rpc"
	"net/rpc/jsonrpc"
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// The kinds of start.
const (
	// KindStore runs the store's servers: NATS and ClickHouse, on a Docker network of their own.
	KindStore = "store"
	// KindReader runs the reader, Redpanda Connect, on a store's network or on the host's.
	KindReader = "reader"
	// KindPostgres runs a Postgres server, for a test that runs Dispatch beside the store on a
	// target that names no server of its own (a requires-docker target takes no service).
	KindPostgres = "postgres"
)

// StartArgs is what Helper.Start runs. A store (KindStore) is NATSImage with the configuration
// NATSConfig and ClickHouseImage with the server configuration ServerConfig and the users
// configuration UsersConfig, each image "" for the command's own. A reader (KindReader) is
// ReaderImage ("" for the command's own) with the configuration file at the host path
// ReaderConfig and the environment Env, on the network of the store whose id is Store, or on the
// host's network where Store is "". A Postgres (KindPostgres) is PostgresImage, "" for the
// command's own. Log is the file the reader's output goes to; a store's and a Postgres's servers
// log to none, and their starts name none.
type StartArgs struct {
	Kind string

	NATSImage       string
	NATSConfig      string
	ClickHouseImage string
	ServerConfig    string
	UsersConfig     string

	Store        string
	ReaderImage  string
	ReaderConfig string
	Env          map[string]string

	PostgresImage string

	Log string
}

// StartReply is what Helper.Start ran: ID, which Helper.Stop takes. For a store: ClickHouse's HTTP
// URL, its native interface's host:port and NATS's client URL, each on the host, and NATS's URL and
// ClickHouse's native host:port as a reader on the store's network reaches them. For a reader on a
// store's network: its HTTP server's host:port on the host; a reader on the host's network serves
// at the address its Env names, and Address is "". For a Postgres: its postgres database's
// connection URL on the host.
type StartReply struct {
	ID string

	ClickHouseURL     string
	ClickHouseNative  string
	NATSURL           string
	NetworkNATSURL    string
	NetworkClickHouse string

	Address string

	PostgresURL string
}

// Starter runs args, the reader's output going to log (nil for a store), and answers the reply
// and the removal of what it ran; on an error it has removed whatever it started.
type Starter func(ctx context.Context, args StartArgs, log *os.File) (StartReply, func() error, error)

// Run serves Helper, starting with start, over this process's standard input and output until the
// input ends or the process is signalled, then removes everything a start ran, and answers the
// exit code.
func Run(start Starter) int { return run(start, nil) }

// run is Run, calling closed, when it is not nil, once the removal has begun: Start refuses from
// then on.
func run(start Starter, closed func()) int {
	// A reply written after the test binary died goes to a pipe with no reader. Unignored, that
	// write kills this process with SIGPIPE before removeAll runs, and with no reaper nothing
	// removes its containers; ignored, the write fails with EPIPE and removeAll still runs.
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	h := &Helper{ctx: ctx, start: start, closedHook: closed, running: map[string]*running{}}
	server := rpc.NewServer()
	if err := server.Register(h); err != nil {
		fmt.Fprintf(os.Stderr, "storeimage: register the service: %v\n", err)
		return 1
	}
	served := make(chan struct{})
	go func() {
		server.ServeCodec(jsonrpc.NewServerCodec(stdio{}))
		close(served)
	}()
	select {
	case <-served:
	case <-ctx.Done():
	}
	if err := h.removeAll(); err != nil {
		fmt.Fprintf(os.Stderr, "storeimage: %v\n", err)
		return 1
	}
	return 0
}

// stdio is this process's standard input and output as the one connection net/rpc serves.
type stdio struct{}

func (stdio) Read(p []byte) (int, error)  { return os.Stdin.Read(p) }
func (stdio) Write(p []byte) (int, error) { return os.Stdout.Write(p) }
func (stdio) Close() error                { return errors.Join(os.Stdin.Close(), os.Stdout.Close()) }

var _ io.ReadWriteCloser = stdio{}

// Helper is the service: what this process's starts ran, which removeAll ends. A start's run stays
// in running until its removal succeeds, so one whose removal failed at Stop is removed again by
// removeAll when the process ends: with no reaper, nothing else would remove it. Once removeAll has
// begun (closed), a Start refuses, and one already running puts its run in running when it ends;
// removeAll waits for those (starting) before it removes what running holds.
type Helper struct {
	ctx        context.Context
	start      Starter
	closedHook func()

	mu       sync.Mutex
	running  map[string]*running
	closed   bool
	starting sync.WaitGroup
}

// running is what one start ran, its removal, and the file the reader logs to (nil for a store),
// which closes once the removal succeeds. mu orders a Stop and removeAll that remove it at once,
// so it is removed once.
type running struct {
	terminate func() error
	log       *os.File

	mu      sync.Mutex
	removed bool
}

// Start runs args and answers once it runs. Everything a start ran goes into running, a start that
// ends after the removal began among it, so removeAll's drain, which waits for such starts, removes
// it and answers its failure: there is one path that removes what this process started.
func (h *Helper) Start(args StartArgs, reply *StartReply) error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return errors.New("the helper is ending, so it starts nothing")
	}
	h.starting.Add(1)
	h.mu.Unlock()
	defer h.starting.Done()
	var log *os.File
	if args.Log != "" {
		var err error
		if log, err = os.OpenFile(args.Log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err != nil {
			return fmt.Errorf("open the log of the %s: %w", args.Kind, err)
		}
	}
	started, terminate, err := h.start(h.ctx, args, log)
	if err != nil {
		if log != nil {
			err = errors.Join(err, log.Close())
		}
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.running[started.ID] = &running{terminate: terminate, log: log}
	if h.closed {
		return fmt.Errorf("the helper ended while %s %s started, so it removes it as it ends", args.Kind, started.ID)
	}
	*reply = started
	return nil
}

// Stop removes what the start that answered id ran. It forgets it only once the removal succeeds.
func (h *Helper) Stop(id string, removed *bool) error {
	h.mu.Lock()
	r, ok := h.running[id]
	h.mu.Unlock()
	if !ok {
		return fmt.Errorf("nothing this process started runs as %s", id)
	}
	if err := r.remove(); err != nil {
		return fmt.Errorf("remove %s: %w", id, err)
	}
	h.forget(id, r)
	*removed = true
	return nil
}

// removeAll removes everything this process started and still runs, what failed its removal before
// among it, and forgets each it removed. It first closes the helper and waits for the starts still
// running, each of which puts its run in running, so a start that ends after this one began leaves
// nothing that this removal does not remove or name.
func (h *Helper) removeAll() error {
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
	if h.closedHook != nil {
		h.closedHook()
	}
	h.starting.Wait()
	h.mu.Lock()
	all := maps.Clone(h.running)
	h.mu.Unlock()
	errs := make(chan error, len(all))
	var removing sync.WaitGroup
	for id, r := range all {
		removing.Go(func() {
			if err := r.remove(); err != nil {
				errs <- fmt.Errorf("remove %s: %w", id, err)
				return
			}
			h.forget(id, r)
		})
	}
	removing.Wait()
	close(errs)
	var joined []error
	for err := range errs {
		joined = append(joined, err)
	}
	return errors.Join(joined...)
}

// forget drops id from running, if it still names r.
func (h *Helper) forget(id string, r *running) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running[id] == r {
		delete(h.running, id)
	}
}

// remove removes r's run and then closes its log, if it has one, once: after a removal that
// succeeded it does nothing, and after one that failed it tries the removal again.
func (r *running) remove() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.removed {
		return nil
	}
	if err := r.terminate(); err != nil {
		return err
	}
	r.removed = true
	if r.log == nil {
		return nil
	}
	return r.log.Close()
}
