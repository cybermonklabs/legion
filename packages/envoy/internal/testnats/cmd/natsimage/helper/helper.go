// Package helper is the service the natsimage command serves: Go's net/rpc, in JSON
// (net/rpc/jsonrpc), over the process's standard input and output, which are the test binary's
// pipes to it. Its one service, Helper, has two methods:
//
//	Helper.Start(StartArgs{Release, Config, Log}) StartReply{Container, URL, Monitor}
//	Helper.Stop(container id) bool
//
// Start runs a container with the Starter Run was given, and Stop removes one. When the process's
// standard input ends, because the test binary closed it or ended, or when the process is
// signalled, Run removes every container a start made, those of starts still running then among
// them once they end, and answers a non-zero exit code if a removal failed. A reply it can no
// longer write, its test binary gone, does not stop that.
//
// It imports no testcontainers, so its own test binary, which starts itself as a helper and as a
// test binary that starts one, links none (.github/scripts/testcontainers_links.py); the command
// gives it the Starter that runs containers through the Testcontainers NATS module.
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

// StartArgs is what Helper.Start runs: the release, the server's whole configuration file or ""
// for none, and the file the server's log goes to.
type StartArgs struct {
	Release string
	Config  string
	Log     string
}

// StartReply is the container Helper.Start ran: its id, its client URL and its monitoring
// endpoint's base URL, each on the host.
type StartReply struct {
	Container string
	URL       string
	Monitor   string
}

// Starter runs a container of args' release, its server logging to log, and answers the reply
// and the container's termination; on an error it has removed whatever it started.
type Starter func(ctx context.Context, args StartArgs, log *os.File) (StartReply, func() error, error)

// Run serves Helper, starting containers with start, over this process's standard input and
// output until the input ends or the process is signalled, then removes every container a start
// made, and answers the exit code.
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
		fmt.Fprintf(os.Stderr, "natsimage: register the service: %v\n", err)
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
		fmt.Fprintf(os.Stderr, "natsimage: %v\n", err)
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

// Helper is the service: this process's containers, which removeAll ends. A container stays in
// running until its removal succeeds, so one whose removal failed at Stop is removed again by
// removeAll when the process ends: with no reaper, nothing else would remove it. Once removeAll
// has begun (closed), a Start refuses, and one already running puts its container in running when
// it ends; removeAll waits for those (starting) before it removes what running holds.
type Helper struct {
	ctx        context.Context
	start      Starter
	closedHook func()

	mu       sync.Mutex
	running  map[string]*running
	closed   bool
	starting sync.WaitGroup
}

// running is one container this process started, its termination, and the file its server logs
// to, which closes once the termination succeeds. mu orders a Stop and removeAll that remove it
// at once, so it is terminated once.
type running struct {
	terminate func() error
	log       *os.File

	mu      sync.Mutex
	removed bool
}

// Start runs a container of args' release and answers its id and URLs once the server has logged
// that it is ready. Every container a start made goes into running, a start that ends after the
// removal began among them, so removeAll's drain, which waits for such starts, removes it and
// answers its failure: there is one path that removes a container this process started.
func (h *Helper) Start(args StartArgs, reply *StartReply) error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return errors.New("the helper is ending, so it starts no container")
	}
	h.starting.Add(1)
	h.mu.Unlock()
	defer h.starting.Done()
	log, err := os.OpenFile(args.Log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("open the log of nats-server %s: %w", args.Release, err)
	}
	started, terminate, err := h.start(h.ctx, args, log)
	if err != nil {
		return errors.Join(err, log.Close())
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.running[started.Container] = &running{terminate: terminate, log: log}
	if h.closed {
		return fmt.Errorf("the helper ended while container %s started, so it removes the container as it ends", started.Container)
	}
	*reply = started
	return nil
}

// Stop removes the container id this process started. It forgets the container only once the
// removal succeeds.
func (h *Helper) Stop(id string, removed *bool) error {
	h.mu.Lock()
	r, ok := h.running[id]
	h.mu.Unlock()
	if !ok {
		return fmt.Errorf("no container %s of this process is running", id)
	}
	if err := r.remove(); err != nil {
		return fmt.Errorf("remove container %s: %w", id, err)
	}
	h.forget(id, r)
	*removed = true
	return nil
}

// removeAll removes every container this process started and still runs, those whose removal
// failed before among them, and forgets each it removed. It first closes the helper and waits for
// the starts still running, each of which puts its container in running, so a start that ends
// after this one began leaves no container that this removal does not remove or name.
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
				errs <- fmt.Errorf("remove container %s: %w", id, err)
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

// remove terminates r's container and then closes its log, once: after a removal that succeeded
// it does nothing, and after one that failed it tries the termination again.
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
	return r.log.Close()
}
