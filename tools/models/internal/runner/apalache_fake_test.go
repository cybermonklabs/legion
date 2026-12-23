package runner

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
)

type fakeServer struct {
	pid, port  int
	mu         sync.Mutex
	exit       string
	refusing   bool
	disowned   bool
	hanging    bool
	crashing   bool
	unreadable int
	stopped    bool
}

func (f *fakeServer) Pid() int     { return f.pid }
func (f *fakeServer) Port() int    { return f.port }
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

// Observe answers as a look at a real server does.
func (f *fakeServer) Observe(ctx context.Context) Observation {
	f.mu.Lock()
	hanging := f.hanging
	f.mu.Unlock()
	if hanging {
		<-ctx.Done()
		return Observation{State: Ended}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.crashing && f.exit == "" {
		f.exit = "signal: killed"
	}
	switch {
	case f.exit != "":
		return Observation{State: Exited}
	case f.unreadable != 0:
		if f.unreadable > 0 {
			f.unreadable--
		}
		return Observation{State: Unknown, Detail: fmt.Sprintf("pid %d's tcp table: permission denied", f.pid)}
	case f.disowned:
		return Observation{State: Unowned, Detail: "no socket"}
	case f.refusing:
		return Observation{State: Refused, Detail: fmt.Sprintf("listening on port %d, where a dial failed: connection refused", f.port)}
	}
	return Observation{State: Ready, Port: f.port}
}

func (f *fakeServer) unread(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unreadable = n
}

func (f *fakeServer) crash() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.crashing = true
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

func (f *fakeServer) disown() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.disowned = true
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

type fakeServers struct {
	mu       sync.Mutex
	commands []checker.Command
	servers  []*fakeServer
}

func (fs *fakeServers) start(_ context.Context, c checker.Command, port int) (Server, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if got := c.Args[len(c.Args)-1]; port != 0 || got != "--port=0" {
		return nil, fmt.Errorf("server command %v with port %d, want --port=0 and 0, the kernel's choice", c.Args, port)
	}
	// The server's JVM gets the collector's malformed domain, so it asks DNS nothing.
	if !strings.Contains(c.Env["JVM_ARGS"], statisticsOptInDomain) {
		return nil, fmt.Errorf("server command %v with JVM_ARGS %q, which lacks %s", c.Args, c.Env["JVM_ARGS"], statisticsOptInDomain)
	}
	f := &fakeServer{pid: 1000 + len(fs.servers), port: 41000 + len(fs.servers)}
	fs.commands, fs.servers = append(fs.commands, c), append(fs.servers, f)
	return f, nil
}

func (fs *fakeServers) all() []*fakeServer {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return append([]*fakeServer(nil), fs.servers...)
}

func (fs *fakeServers) first(t *testing.T) *fakeServer {
	t.Helper()
	if all := fs.all(); len(all) != 0 {
		return all[0]
	}
	t.Error("the run started no Apalache server")
	return &fakeServer{}
}

func withFakeServers(t *testing.T, s *session) *fakeServers {
	t.Helper()
	fs := &fakeServers{}
	s.StartServer = fs.start
	t.Cleanup(func() { s.server.stop() })
	return fs
}

func endpointOf(c checker.Command) string {
	for _, arg := range c.Args {
		if v, ok := strings.CutPrefix(arg, "--server-endpoint=127.0.0.1:"); ok {
			return v
		}
	}
	return ""
}
