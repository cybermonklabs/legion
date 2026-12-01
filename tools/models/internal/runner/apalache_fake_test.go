package runner

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
)

// fakeServer stands in for an Apalache server: no process, no socket and no channel, so a test
// may start it in a synctest bubble and stop it outside. kill ends it as a crash would; hang makes
// its probe wait for the probe's context, as a dial to a server that answers nothing does.
type fakeServer struct {
	pid, port int
	mu        sync.Mutex
	exit      string // Set once it has exited.
	refusing  bool
	hanging   bool
	stopped   bool
}

func (f *fakeServer) Pid() int     { return f.pid }
func (f *fakeServer) Tail() string { return "fake server output" }

func (f *fakeServer) Exited() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.exit != ""
}

func (f *fakeServer) Exit() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.exit
}

func (f *fakeServer) Accepts(ctx context.Context) bool {
	f.mu.Lock()
	hanging := f.hanging
	f.mu.Unlock()
	if hanging {
		<-ctx.Done()
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.refusing && f.exit == ""
}

func (f *fakeServer) hang() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hanging = true
}

func (f *fakeServer) refuse() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusing = true
}

func (f *fakeServer) kill() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.exit == "" {
		f.exit = "signal: killed"
	}
}

func (f *fakeServer) Stop() *time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.exit == "" {
		f.exit, f.stopped = "signal: killed", true
	}
	return new(time.Second)
}

func (f *fakeServer) wasStopped() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stopped
}

// fakeServers records each server the runner starts.
type fakeServers struct {
	mu       sync.Mutex
	commands []checker.Command
	servers  []*fakeServer
}

func (fs *fakeServers) start(_ context.Context, c checker.Command, port int) (Server, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if got := strings.TrimPrefix(c.Args[len(c.Args)-1], "--port="); got != strconv.Itoa(port) {
		return nil, fmt.Errorf("server command %v does not name port %d", c.Args, port)
	}
	f := &fakeServer{pid: 1000 + len(fs.servers), port: port}
	fs.commands, fs.servers = append(fs.commands, c), append(fs.servers, f)
	return f, nil
}

func (fs *fakeServers) all() []*fakeServer {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return append([]*fakeServer(nil), fs.servers...)
}

// first is the first server the run started. A run that started none fails the test, and gets a
// stand-in so the test goes on to its own verdict.
func (fs *fakeServers) first(t *testing.T) *fakeServer {
	t.Helper()
	if all := fs.all(); len(all) != 0 {
		return all[0]
	}
	t.Error("the run started no Apalache server")
	return &fakeServer{}
}

// withFakeServers gives s, and every run of its Runner, servers that fs records; the test's
// cleanup stops the server a session made outside a run.
func withFakeServers(t *testing.T, s *session) *fakeServers {
	t.Helper()
	fs := &fakeServers{}
	s.StartServer = fs.start
	t.Cleanup(func() { s.server.stop() })
	return fs
}

// endpointOf is the port a transpile's --server-endpoint names, or "".
func endpointOf(c checker.Command) string {
	for _, arg := range c.Args {
		if v, ok := strings.CutPrefix(arg, "--server-endpoint=localhost:"); ok {
			return v
		}
	}
	return ""
}
