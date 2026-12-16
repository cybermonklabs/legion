// Command natsimage runs nats-server containers of the published releases for one test binary of
// the daemon module, through the Testcontainers NATS module, and removes them when that binary is
// done with them. The daemon's test binaries start themselves again (internal/daemon's idle rig),
// so they link no testcontainers-go, whose package init each start would pay
// (.github/scripts/testcontainers_links.py says what it costs). This command links it instead,
// and a test binary starts it at most once, on its first container, and keeps it until the binary
// ends (packages/daemon/internal/testnats, container.go).
//
// It serves Go's net/rpc, in JSON (net/rpc/jsonrpc), over its standard input and output, which are
// the test binary's pipes to it. Its one service, Helper, has two methods:
//
//	Helper.Start(StartArgs{Release, Config, Log}) StartReply{Container, URL, Monitor}
//	Helper.Stop(container id) bool
//
// Start runs a container of the release's image (imageOf), with the NATS module's JetStream and
// debug and protocol trace, its monitoring endpoint, its configuration at /etc/nats.conf when Config
// is not empty, capped at one CPU and 512 MiB, and writes the server's log to the Log file as it
// comes; it answers once the server has logged that it is ready. When its standard input ends,
// because the test binary closed it or ended, or when it is signalled, it removes every container
// it started, those of starts still running then among them once they end, and exits, non-zero if
// a removal failed. A reply it can no longer write, its test binary gone, does not stop that.
//
// It is a test fixture: nothing deployed runs it, and it lives under internal/testnats so nothing
// outside this module imports it.
package main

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
	"strings"
	"sync"
	"syscall"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testnats"
)

// images is the image of each release a request may name, as .github/ci-images.yaml copies them
// and CI pulls them before the tests run (testnats.Image's doc).
var images = map[string]string{
	"2.10.29": testnats.LegacyImage,
	"2.15.1":  testnats.Image,
	"2.15.3":  testnats.HubImage,
}

// imageOf is the image Start runs for release: the reference the variable
// LEGION_TEST_NATS_IMAGE_<release, dots as underscores> holds when it is set, else images'. A
// target whose images Bazel loads into Docker passes their loaded references there, so no start
// pulls one, as Docker would for a digest reference it holds under a tag alone.
func imageOf(release string) (string, bool) {
	image, ok := images[release]
	if !ok {
		return "", false
	}
	if given := os.Getenv("LEGION_TEST_NATS_IMAGE_" + strings.ReplaceAll(release, ".", "_")); given != "" {
		return given, true
	}
	return image, true
}

// monitorPort is the container port of the server's monitoring endpoint, which the NATS module
// exposes; -m opens it.
const monitorPort = "8222/tcp"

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

// starter runs a container of args' release, its server logging to log, and answers the reply
// and the container's termination; on an error it has removed whatever it started.
type starter func(ctx context.Context, args StartArgs, log *os.File) (StartReply, func() error, error)

func main() { os.Exit(run(startRelease)) }

// run serves Helper, starting containers with start, over this process's standard input and
// output until the input ends or the process is signalled, then removes every container it
// started, those of starts still running among them, and answers the exit code.
func run(start starter) int {
	// A reply written after the test binary died goes to a pipe with no reader. Unignored, that
	// write kills this process with SIGPIPE before removeAll runs, and with no reaper nothing
	// removes its containers; ignored, the write fails with EPIPE and removeAll still runs.
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	h := &Helper{ctx: ctx, start: start, running: map[string]*running{}}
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
	ctx   context.Context
	start starter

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

// startRelease runs a container of args' release through the Testcontainers NATS module, as the
// package comment says, and answers once the server has logged that it is ready.
func startRelease(ctx context.Context, args StartArgs, log *os.File) (StartReply, func() error, error) {
	image, ok := imageOf(args.Release)
	if !ok {
		return StartReply{}, nil, fmt.Errorf("no image of nats-server %s is declared; the releases are 2.10.29, 2.15.1 and 2.15.3", args.Release)
	}
	options := []testcontainers.ContainerCustomizer{
		testcontainers.WithCmdArgs("-m", "8222"),
		testcontainers.WithHostConfigModifier(func(config *container.HostConfig) {
			// One CPU and 512 MiB, as every container the repository's tests start is capped on a
			// shared host: a test server holds a few small streams.
			config.NanoCPUs = 1_000_000_000
			config.Memory = 512 << 20
		}),
		testcontainers.WithLogConsumers(&logFile{file: log}),
		// The line nats-server logs once its client and monitoring listeners are up, in v2.10 and
		// v2.15 alike; the module's own wait is for the client port alone.
		testcontainers.WithWaitStrategy(wait.ForLog("Server is ready")),
	}
	if args.Config != "" {
		options = append(options, tcnats.WithConfigFile(strings.NewReader(args.Config)))
	}
	ctr, err := tcnats.Run(ctx, image, options...)
	var reply StartReply
	if err == nil {
		reply.Container = ctr.GetContainerID()
		reply.URL, err = ctr.ConnectionString(ctx)
	}
	if err == nil {
		reply.Monitor, err = ctr.PortEndpoint(ctx, monitorPort, "http")
	}
	if err != nil {
		return StartReply{}, nil, errors.Join(fmt.Errorf("start nats-server %s (%s): %w", args.Release, image, err), testcontainers.TerminateContainer(ctr))
	}
	return reply, func() error { return testcontainers.TerminateContainer(ctr) }, nil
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

// logFile writes each line the server logs to its file as it comes.
type logFile struct {
	mu   sync.Mutex
	file *os.File
}

func (l *logFile) Accept(entry testcontainers.Log) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.file.Write(entry.Content)
}
