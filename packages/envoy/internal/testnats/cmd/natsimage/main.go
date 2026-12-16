// Command natsimage runs nats-server containers of the published releases for one test binary of
// the daemon module, through the Testcontainers NATS module, and removes them when that binary is
// done with them. The daemon's test binaries start themselves again (internal/daemon's idle rig),
// so they link no testcontainers-go, whose package init each start would pay
// (.github/scripts/testcontainers_links.py says what it costs). This command links it instead,
// and a test binary starts it at most once, on its first container, and keeps it until the binary
// ends (packages/daemon/internal/testnats, container.go).
//
// It reads one request per line on its standard input and writes one reply per line on its
// standard output, each a JSON object:
//
//	{"id":1,"start":{"release":"2.15.3","config":"<nats-server.conf>","log":"<file>"}}
//	{"id":1,"container":"<container id>","url":"nats://localhost:32770","monitor":"http://localhost:32771"}
//	{"id":2,"stop":"<container id>"}
//	{"id":2}
//
// A request that fails is answered {"id":n,"error":"..."}. Requests run concurrently, and each reply
// carries its request's id. A container runs the release's image (images), with the NATS module's
// JetStream and debug and protocol trace, its monitoring endpoint, its configuration at
// /etc/nats.conf when config is not empty, capped at one CPU and 512 MiB, and the server's log goes
// to the log file as it comes. When its standard input ends, because the test binary closed it or
// ended, or when it is signalled, it removes every container it started and exits.
//
// It is a test fixture: nothing deployed runs it, and it lives under internal/testnats so nothing
// outside this module imports it.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// monitorPort is the container port of the server's monitoring endpoint, which the NATS module
// exposes; -m opens it.
const monitorPort = "8222/tcp"

type request struct {
	ID    int64  `json:"id"`
	Start *start `json:"start,omitempty"`
	Stop  string `json:"stop,omitempty"`
}

type start struct {
	Release string `json:"release"`
	Config  string `json:"config,omitempty"`
	Log     string `json:"log"`
}

type reply struct {
	ID        int64  `json:"id"`
	Container string `json:"container,omitempty"`
	URL       string `json:"url,omitempty"`
	Monitor   string `json:"monitor,omitempty"`
	Error     string `json:"error,omitempty"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	h := &helper{out: os.Stdout, running: map[string]*running{}}
	if err := errors.Join(h.serve(ctx, os.Stdin), h.removeAll()); err != nil {
		fmt.Fprintf(os.Stderr, "natsimage: %v\n", err)
		os.Exit(1)
	}
}

// helper is this process's containers and the stream its replies go to.
type helper struct {
	outMu sync.Mutex
	out   io.Writer

	mu      sync.Mutex
	running map[string]*running
}

// running is one container this process started, and the file its server logs to.
type running struct {
	container *tcnats.NATSContainer
	log       *os.File
}

// serve answers each request of in until in ends or ctx is done, then waits for the requests
// still being answered.
func (h *helper) serve(ctx context.Context, in io.Reader) error {
	lines := make(chan string)
	scanned := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 64<<10), 4<<20)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		scanned <- scanner.Err()
		close(lines)
	}()
	var answering sync.WaitGroup
	defer answering.Wait()
	for {
		select {
		case <-ctx.Done():
			return nil
		case line, ok := <-lines:
			if !ok {
				return <-scanned
			}
			var r request
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				return fmt.Errorf("read the request %q: %w", line, err)
			}
			answering.Go(func() { h.answer(ctx, r) })
		}
	}
}

// answer runs r and writes its reply.
func (h *helper) answer(ctx context.Context, r request) {
	answer := reply{ID: r.ID}
	var err error
	switch {
	case r.Start != nil:
		answer.Container, answer.URL, answer.Monitor, err = h.start(ctx, *r.Start)
	case r.Stop != "":
		err = h.stop(r.Stop)
	default:
		err = errors.New("the request names neither a start nor a stop")
	}
	if err != nil {
		answer.Error = err.Error()
	}
	line, err := json.Marshal(answer)
	if err != nil {
		line = fmt.Appendf(nil, `{"id":%d,"error":%q}`, r.ID, err.Error())
	}
	h.outMu.Lock()
	defer h.outMu.Unlock()
	_, _ = h.out.Write(append(line, '\n'))
}

// start runs a container of s's release and returns its id, its client URL and its monitoring
// endpoint's base URL once the server has logged that it is ready.
func (h *helper) start(ctx context.Context, s start) (id, url, monitor string, err error) {
	image, ok := images[s.Release]
	if !ok {
		return "", "", "", fmt.Errorf("no image of nats-server %s is declared; the releases are 2.10.29, 2.15.1 and 2.15.3", s.Release)
	}
	log, err := os.OpenFile(s.Log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return "", "", "", fmt.Errorf("open the log of nats-server %s: %w", s.Release, err)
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
	if s.Config != "" {
		options = append(options, tcnats.WithConfigFile(strings.NewReader(s.Config)))
	}
	ctr, err := tcnats.Run(ctx, image, options...)
	if err == nil {
		id = ctr.GetContainerID()
		url, err = ctr.ConnectionString(ctx)
	}
	if err == nil {
		monitor, err = ctr.PortEndpoint(ctx, monitorPort, "http")
	}
	if err != nil {
		return "", "", "", errors.Join(fmt.Errorf("start nats-server %s (%s): %w", s.Release, image, err), testcontainers.TerminateContainer(ctr), log.Close())
	}
	h.mu.Lock()
	h.running[id] = &running{container: ctr, log: log}
	h.mu.Unlock()
	return id, url, monitor, nil
}

// stop removes the container id this process started.
func (h *helper) stop(id string) error {
	h.mu.Lock()
	r, ok := h.running[id]
	delete(h.running, id)
	h.mu.Unlock()
	if !ok {
		return fmt.Errorf("no container %s of this process is running", id)
	}
	return r.remove()
}

// removeAll removes every container this process started and still runs.
func (h *helper) removeAll() error {
	h.mu.Lock()
	all := h.running
	h.running = map[string]*running{}
	h.mu.Unlock()
	errs := make(chan error, len(all))
	var removing sync.WaitGroup
	for _, r := range all {
		removing.Go(func() { errs <- r.remove() })
	}
	removing.Wait()
	close(errs)
	var joined []error
	for err := range errs {
		joined = append(joined, err)
	}
	return errors.Join(joined...)
}

// remove terminates r's container and closes its log.
func (r *running) remove() error {
	return errors.Join(testcontainers.TerminateContainer(r.container), r.log.Close())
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
