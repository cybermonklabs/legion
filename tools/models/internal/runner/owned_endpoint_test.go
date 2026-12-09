package runner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// fixtureProc reads one captured case directory under testdata/apalache-endpoints/.
type fixtureProc struct {
	fdLinks []string
	tcp     []byte
	tcp6    []byte
	fdErr   error
	tcpErr  error
	tcp6Err error
}

func loadEndpointFixture(t *testing.T, name string) fixtureProc {
	t.Helper()
	dir := filepath.Join("testdata", "apalache-endpoints", name)
	linksRaw, err := os.ReadFile(filepath.Join(dir, "proc-fd-links.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var links []string
	for line := range strings.Lines(string(linksRaw)) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		_, target, ok := strings.Cut(line, " -> ")
		if !ok {
			t.Fatalf("fixture %s: malformed fd link line %q", name, line)
		}
		links = append(links, target)
	}
	tcp, err := os.ReadFile(filepath.Join(dir, "proc-net-tcp.raw"))
	if err != nil {
		t.Fatal(err)
	}
	tcp6, err := os.ReadFile(filepath.Join(dir, "proc-net-tcp6.raw"))
	if err != nil {
		t.Fatal(err)
	}
	return fixtureProc{fdLinks: links, tcp: tcp, tcp6: tcp6}
}

func (f fixtureProc) links(int) ([]string, error) {
	if f.fdErr != nil {
		return nil, f.fdErr
	}
	return f.fdLinks, nil
}

func (f fixtureProc) table(_ int, name string) ([]byte, error) {
	switch name {
	case "tcp":
		if f.tcpErr != nil {
			return nil, f.tcpErr
		}
		return f.tcp, nil
	case "tcp6":
		if f.tcp6Err != nil {
			return nil, f.tcp6Err
		}
		return f.tcp6, nil
	default:
		return nil, fmt.Errorf("unexpected table %q", name)
	}
}

// seqProc serves one procReader per observation, holding the last entry for subsequent looks.
type seqProc struct {
	mu      sync.Mutex
	steps   []func(pid int) procReader
	calls   int
	lastPID int
}

func (s *seqProc) current(pid int) procReader {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastPID = pid
	idx := s.calls
	if idx >= len(s.steps) {
		idx = len(s.steps) - 1
	}
	return s.steps[idx](pid)
}

func (s *seqProc) links(pid int) ([]string, error) {
	r := s.current(pid)
	links, err := r.links(pid)
	if err != nil {
		s.mu.Lock()
		s.calls++
		s.mu.Unlock()
	}
	return links, err
}

func (s *seqProc) table(pid int, name string) ([]byte, error) {
	r := s.current(pid)
	data, err := r.table(pid, name)
	if err != nil || name == "tcp6" {
		s.mu.Lock()
		s.calls++
		s.mu.Unlock()
	}
	return data, err
}

// fakeChild implements child for deterministic synctest readiness tests.
type fakeChild struct {
	pid  int
	done chan struct{}

	mu      sync.Mutex
	exited  bool
	exit    string
	tail    string
	stopped bool
}

func newFakeChild(pid int) *fakeChild {
	return &fakeChild{pid: pid, done: make(chan struct{}), tail: "no output"}
}

func (c *fakeChild) Pid() int              { return c.pid }
func (c *fakeChild) Done() <-chan struct{} { return c.done }
func (c *fakeChild) Exited() bool          { c.mu.Lock(); defer c.mu.Unlock(); return c.exited }
func (c *fakeChild) Exit() string          { c.mu.Lock(); defer c.mu.Unlock(); return c.exit }
func (c *fakeChild) Tail() string          { c.mu.Lock(); defer c.mu.Unlock(); return c.tail }
func (c *fakeChild) wasStopped() bool      { c.mu.Lock(); defer c.mu.Unlock(); return c.stopped }

func (c *fakeChild) finish(exit, tail string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.exited {
		c.exited, c.exit, c.tail = true, exit, tail
		close(c.done)
	}
}

func (c *fakeChild) Stop() *time.Duration {
	c.mu.Lock()
	if !c.exited {
		c.exited, c.exit, c.stopped = true, "signal: killed", true
		close(c.done)
	}
	c.mu.Unlock()
	return new(time.Second)
}

// TestApalacheOwnedEndpointUsesOnlyChildListeningSockets pairs the procfs parser with captured
// Linux fixtures and error cases so only the child's own LISTEN socket inodes determine readiness,
// and an unreadable descriptor or table never becomes an empty-success result.
func TestApalacheOwnedEndpointUsesOnlyChildListeningSockets(t *testing.T) {
	cases := []struct {
		name        string
		wantPorts   []int
		wantSockets int
	}{
		{name: "jvm-port0", wantPorts: []int{37661}, wantSockets: 2},
		{name: "foreign-beside-owned", wantPorts: []int{39161}, wantSockets: 1},
		{name: "non-listen-connected", wantPorts: nil, wantSockets: 2},
		{name: "no-listener", wantPorts: nil, wantSockets: 0},
		{name: "multiple-owned-ports", wantPorts: []int{38107, 45271}, wantSockets: 2},
		// Minimal synthetic fixture (IPv6 loopback was unavailable on the capture host).
		{name: "tcp4-tcp6-same-port", wantPorts: []int{41234}, wantSockets: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := loadEndpointFixture(t, tc.name)
			ports, sockets, err := listening(fx, 186)
			if err != nil {
				t.Fatalf("listening(%s): unexpected error %v", tc.name, err)
			}
			if !slices.Equal(ports, tc.wantPorts) || sockets != tc.wantSockets {
				t.Fatalf("listening(%s) = ports %v, sockets %d; want ports %v, sockets %d",
					tc.name, ports, sockets, tc.wantPorts, tc.wantSockets)
			}
		})
	}

	t.Run("read errors never become empty success", func(t *testing.T) {
		jvm := loadEndpointFixture(t, "jvm-port0")
		errCases := []struct {
			name   string
			reader procReader
			want   string
		}{
			{
				name:   "fd ENOENT",
				reader: fixtureProc{fdErr: &os.PathError{Op: "open", Path: "/proc/186/fd", Err: os.ErrNotExist}},
				want:   os.ErrNotExist.Error(),
			},
			{
				name:   "fd EACCES",
				reader: fixtureProc{fdErr: &os.PathError{Op: "open", Path: "/proc/186/fd", Err: os.ErrPermission}},
				want:   os.ErrPermission.Error(),
			},
			{
				name:   "tcp EACCES",
				reader: fixtureProc{fdLinks: jvm.fdLinks, tcpErr: &os.PathError{Op: "open", Path: "/proc/186/net/tcp", Err: os.ErrPermission}, tcp6: jvm.tcp6},
				want:   "tcp table",
			},
			{
				name:   "tcp6 ENOENT",
				reader: fixtureProc{fdLinks: jvm.fdLinks, tcp: jvm.tcp, tcp6Err: &os.PathError{Op: "open", Path: "/proc/186/net/tcp6", Err: os.ErrNotExist}},
				want:   "tcp6 table",
			},
			{
				name:   "missing table header",
				reader: fixtureProc{fdLinks: jvm.fdLinks, tcp: []byte(""), tcp6: jvm.tcp6},
				want:   "no header line",
			},
			{
				name:   "truncated tcp row",
				reader: fixtureProc{fdLinks: jvm.fdLinks, tcp: []byte("  sl local_address rem_address st\n   0: 00000000:931D 0A\n"), tcp6: jvm.tcp6},
				want:   "want at least 10",
			},
			{
				name:   "malformed local address",
				reader: fixtureProc{fdLinks: jvm.fdLinks, tcp: []byte("  sl local_address rem_address st tx rx tr tm retrnsmt uid timeout inode\n   0: badaddr 00000000:0000 0A 00:00 00:00 00 1001 0 2909396\n"), tcp6: jvm.tcp6},
				want:   "has no port",
			},
		}
		for _, ec := range errCases {
			t.Run(ec.name, func(t *testing.T) {
				ports, _, err := listening(ec.reader, 186)
				if err == nil || !strings.Contains(err.Error(), ec.want) || len(ports) != 0 {
					t.Fatalf("listening(%s) = ports %v, err %v; want error containing %q", ec.name, ports, err, ec.want)
				}
			})
		}
	})

	t.Run("procfs root with missing fd and missing tcp6", func(t *testing.T) {
		root := t.TempDir()
		if _, _, err := listening(procfs(root), 42); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing /proc/42/fd: got %v, want ENOENT", err)
		}
		if err := os.MkdirAll(filepath.Join(root, "42", "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "42", "net"), 0o755); err != nil {
			t.Fatal(err)
		}
		jvm := loadEndpointFixture(t, "jvm-port0")
		if err := os.WriteFile(filepath.Join(root, "42", "net", "tcp"), jvm.tcp, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := listening(procfs(root), 42); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "tcp6 table") {
			t.Fatalf("missing /proc/42/net/tcp6: got %v, want tcp6 ENOENT", err)
		}
	})

	t.Run("live procfs sees this process's own listener", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("procfs is Linux-only")
		}
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		wantPort := l.Addr().(*net.TCPAddr).Port
		ports, sockets, err := listening(procfs("/proc"), os.Getpid())
		if err != nil {
			t.Fatalf("listening(/proc, self): %v", err)
		}
		if sockets == 0 || !slices.Contains(ports, wantPort) {
			t.Fatalf("listening(/proc, self) = ports %v, sockets %d; want port %d", ports, sockets, wantPort)
		}
	})
}

// TestApalacheReadinessRejectsUnownedAndUncertainEndpoints verifies every readiness transition:
// foreign LISTEN sockets, non-LISTEN sockets, single owned LISTEN + dial, tcp4/tcp6 same-port
// deduplication, multiple distinct ports, transient/persistent procfs read failures, no listener,
// refused dial, child exit before/during observation, cancellation, and expired deadline.
func TestApalacheReadinessRejectsUnownedAndUncertainEndpoints(t *testing.T) {
	jvm := loadEndpointFixture(t, "jvm-port0")
	foreignBeside := loadEndpointFixture(t, "foreign-beside-owned")
	nonListen := loadEndpointFixture(t, "non-listen-connected")
	noListener := loadEndpointFixture(t, "no-listener")
	multiplePorts := loadEndpointFixture(t, "multiple-owned-ports")
	tcp4And6 := loadEndpointFixture(t, "tcp4-tcp6-same-port")

	// Foreign LISTEN table from foreign-beside-owned paired with a child owning no sockets.
	foreignOnly := fixtureProc{
		fdLinks: noListener.fdLinks,
		tcp:     foreignBeside.tcp,
		tcp6:    foreignBeside.tcp6,
	}

	type row struct {
		name         string
		setup        func(t *testing.T, ch *fakeChild) (procReader, func(context.Context, string) error)
		cancelAfter  time.Duration
		wantPort     int
		wantDialAddr string
		wantNoDial   bool
		wantStopped  bool
		wantErrParts []string
	}

	rows := []row{
		{
			name: "foreign LISTEN with live child and no owned socket",
			setup: func(*testing.T, *fakeChild) (procReader, func(context.Context, string) error) {
				return foreignOnly, func(context.Context, string) error { return nil }
			},
			wantNoDial:   true,
			wantStopped:  true,
			wantErrParts: []string{"pid 4201 (started with --port=0) did not serve: context deadline exceeded", "no socket"},
		},
		{
			name: "owned socket not LISTEN",
			setup: func(*testing.T, *fakeChild) (procReader, func(context.Context, string) error) {
				return nonListen, func(context.Context, string) error { return nil }
			},
			wantNoDial:   true,
			wantStopped:  true,
			wantErrParts: []string{"pid 4201 (started with --port=0) did not serve: context deadline exceeded", "2 sockets, none listening"},
		},
		{
			name: "exactly one owned LISTEN port and successful dial",
			setup: func(*testing.T, *fakeChild) (procReader, func(context.Context, string) error) {
				return jvm, func(context.Context, string) error { return nil }
			},
			wantPort:     37661,
			wantDialAddr: "localhost:37661",
		},
		{
			name: "tcp4 and tcp6 one-port deduplication",
			setup: func(*testing.T, *fakeChild) (procReader, func(context.Context, string) error) {
				return tcp4And6, func(context.Context, string) error { return nil }
			},
			wantPort:     41234,
			wantDialAddr: "localhost:41234",
		},
		{
			name: "multiple distinct owned LISTEN ports",
			setup: func(*testing.T, *fakeChild) (procReader, func(context.Context, string) error) {
				return multiplePorts, func(context.Context, string) error { return nil }
			},
			wantNoDial:   true,
			wantStopped:  true,
			wantErrParts: []string{"pid 4201 (started with --port=0) did not serve: context deadline exceeded", "listening on ports 38107, 45271"},
		},
		{
			name: "transient fd and table failure then owned readiness",
			setup: func(*testing.T, *fakeChild) (procReader, func(context.Context, string) error) {
				seq := &seqProc{steps: []func(int) procReader{
					func(int) procReader { return fixtureProc{fdErr: os.ErrNotExist} },
					func(int) procReader {
						return fixtureProc{fdLinks: jvm.fdLinks, tcpErr: os.ErrPermission, tcp6: jvm.tcp6}
					},
					func(int) procReader { return jvm },
				}}
				return seq, func(context.Context, string) error { return nil }
			},
			wantPort:     37661,
			wantDialAddr: "localhost:37661",
		},
		{
			name: "persistent read failure to deadline",
			setup: func(*testing.T, *fakeChild) (procReader, func(context.Context, string) error) {
				return fixtureProc{fdLinks: jvm.fdLinks, tcpErr: os.ErrPermission, tcp6: jvm.tcp6},
					func(context.Context, string) error { return nil }
			},
			wantNoDial:   true,
			wantStopped:  true,
			wantErrParts: []string{"pid 4201 (started with --port=0) did not serve: context deadline exceeded", "tcp table", "permission denied"},
		},
		{
			name: "no listener to deadline",
			setup: func(*testing.T, *fakeChild) (procReader, func(context.Context, string) error) {
				return noListener, func(context.Context, string) error { return nil }
			},
			wantNoDial:   true,
			wantStopped:  true,
			wantErrParts: []string{"pid 4201 (started with --port=0) did not serve: context deadline exceeded", "no socket"},
		},
		{
			name: "refused dial on owned LISTEN port",
			setup: func(*testing.T, *fakeChild) (procReader, func(context.Context, string) error) {
				return jvm, func(context.Context, string) error { return errors.New("connection refused") }
			},
			wantDialAddr: "localhost:37661",
			wantStopped:  true,
			wantErrParts: []string{"pid 4201 (started with --port=0) did not serve: context deadline exceeded", "listening on port 37661, where a dial failed: connection refused"},
		},
		{
			name: "child exit before observation",
			setup: func(_ *testing.T, ch *fakeChild) (procReader, func(context.Context, string) error) {
				ch.finish("exit status 1", "bind failed")
				return jvm, func(context.Context, string) error { return nil }
			},
			wantNoDial:   true,
			wantErrParts: []string{"pid 4201 (started with --port=0) exited (exit status 1) before it served", "observed: nothing", "output: bind failed"},
		},
		{
			name: "child exit during procfs observation",
			setup: func(_ *testing.T, ch *fakeChild) (procReader, func(context.Context, string) error) {
				seq := &seqProc{steps: []func(int) procReader{
					func(int) procReader {
						ch.finish("exit status 2", "crashed during start")
						return jvm
					},
				}}
				return seq, func(context.Context, string) error { return nil }
			},
			wantNoDial:   true,
			wantErrParts: []string{"pid 4201 (started with --port=0) exited (exit status 2) before it served", "output: crashed during start"},
		},
		{
			name: "child exit during dial",
			setup: func(_ *testing.T, ch *fakeChild) (procReader, func(context.Context, string) error) {
				return jvm, func(context.Context, string) error {
					ch.finish("signal: killed", "killed during dial")
					return nil
				}
			},
			wantDialAddr: "localhost:37661",
			wantErrParts: []string{"pid 4201 (started with --port=0) exited (signal: killed) before it served", "output: killed during dial"},
		},
		{
			name: "cancellation during wait",
			setup: func(*testing.T, *fakeChild) (procReader, func(context.Context, string) error) {
				return noListener, func(context.Context, string) error { return nil }
			},
			cancelAfter:  120 * time.Millisecond,
			wantNoDial:   true,
			wantStopped:  true,
			wantErrParts: []string{"pid 4201 (started with --port=0) did not serve: context canceled", "no socket"},
		},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ch := newFakeChild(4201)
				reader, dialFn := tc.setup(t, ch)
				var dialed []string
				proc := &apalacheProcess{
					child:     ch,
					requested: 0,
					proc:      reader,
					dial: func(ctx context.Context, addr string) error {
						dialed = append(dialed, addr)
						return dialFn(ctx, addr)
					},
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				if tc.cancelAfter > 0 {
					go func() {
						time.Sleep(tc.cancelAfter)
						cancel()
					}()
				}
				srv, err := awaitPort(ctx, proc)
				if tc.wantPort != 0 {
					if err != nil || srv == nil || srv.Port() != tc.wantPort {
						t.Fatalf("awaitPort = (%v, %v), want port %d", srv, err, tc.wantPort)
					}
					if ch.wasStopped() {
						t.Fatal("ready child was stopped")
					}
				} else {
					if srv != nil || err == nil {
						t.Fatalf("awaitPort = (%v, %v), want error", srv, err)
					}
					for _, part := range tc.wantErrParts {
						if !strings.Contains(err.Error(), part) {
							t.Errorf("error %q does not contain %q", err.Error(), part)
						}
					}
					if ch.wasStopped() != tc.wantStopped {
						t.Fatalf("child stopped = %t, want %t", ch.wasStopped(), tc.wantStopped)
					}
				}
				if tc.wantNoDial && len(dialed) != 0 {
					t.Fatalf("unexpected dials %v", dialed)
				}
				if tc.wantDialAddr != "" && !slices.Contains(dialed, tc.wantDialAddr) {
					t.Fatalf("dialed %v, want %q", dialed, tc.wantDialAddr)
				}
			})
		})
	}

	t.Run("deadline already expired before start", func(t *testing.T) {
		dir := t.TempDir()
		file(t, dir, "apalache-mc", "#!/bin/sh\ntouch \"$0.ran\"\nexec sleep 600\n")
		ended, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		srv, err := startApalache(ended, checker.Command{Args: []string{filepath.Join(dir, "apalache-mc"), "server", "--port=0"}, Dir: dir}, 0)
		if srv != nil || err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(err.Error(), "started nothing:") {
			t.Fatalf("startApalache after deadline = (%v, %v), want started nothing + deadline exceeded", srv, err)
		}
		if manifest.RegularFile(filepath.Join(dir, "apalache-mc.ran")) {
			t.Fatal("launcher ran after deadline")
		}
	})

	t.Run("Observe rejects foreign replacement listener on a live child", func(t *testing.T) {
		ch := newFakeChild(4202)
		dialed := false
		p := &apalacheProcess{
			child:     ch,
			requested: 0,
			port:      39161,
			proc:      foreignOnly, // Child owns no socket; foreign listener is in tcp table.
			dial: func(context.Context, string) error {
				dialed = true
				return nil
			},
		}
		obs := p.Observe(t.Context())
		if obs.State != Unowned || dialed {
			t.Fatalf("Observe = %+v (dialed=%t), want State=Unowned without dialing foreign listener", obs, dialed)
		}
	})
}

const ownedListenerHelperEnv = "LEGION_TEST_OWNED_LISTENER_HELPER"

// TestApalacheOwnedListenerHelper is a child process helper invoked exclusively by
// TestStartApalacheNeverAcceptsAForeignListener with -test.run=^TestApalacheOwnedListenerHelper$.
func TestApalacheOwnedListenerHelper(t *testing.T) {
	if os.Getenv(ownedListenerHelperEnv) != "1" {
		return
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		conn.Close()
	}
}

// TestStartApalacheNeverAcceptsAForeignListener exercises startApalache against real OS processes
// and real /proc: a live child that binds nothing is never declared ready when a foreign listener
// accepts in the same network namespace, whereas a child that binds its own port is discovered on
// its own distinct port while the foreign listener remains held.
func TestStartApalacheNeverAcceptsAForeignListener(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("procfs owned-endpoint discovery is Linux-only")
	}

	t.Run("live child without listener beside foreign listener", func(t *testing.T) {
		foreign, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer foreign.Close()
		foreignPort := foreign.Addr().(*net.TCPAddr).Port
		go func() {
			for {
				conn, err := foreign.Accept()
				if err != nil {
					return
				}
				conn.Close()
			}
		}()

		// Confirm the foreign listener is actually visible in the shared network namespace.
		selfPorts, _, err := listening(procfs("/proc"), os.Getpid())
		if err != nil || !slices.Contains(selfPorts, foreignPort) {
			t.Fatalf("foreign listener port %d not visible in /proc/self/net/tcp: ports=%v err=%v", foreignPort, selfPorts, err)
		}

		dir := t.TempDir()
		pidFile := filepath.Join(dir, "pid")
		file(t, dir, "apalache-mc", "#!/bin/sh\necho $$ > '"+pidFile+".new'\nmv '"+pidFile+".new' '"+pidFile+"'\nexec sleep 600\n")

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		type result struct {
			srv Server
			err error
		}
		done := make(chan result, 1)
		go func() {
			srv, err := startApalache(ctx, checker.Command{
				Args: []string{filepath.Join(dir, "apalache-mc"), "server", "--port=0"},
				Dir:  dir,
			}, 0)
			done <- result{srv, err}
		}()

		for !manifest.RegularFile(pidFile) {
			select {
			case r := <-done:
				t.Fatalf("startApalache returned before child wrote pid: srv=%v err=%v", r.srv, r.err)
			case <-time.After(10 * time.Millisecond):
			}
		}
		// Give startApalache several poll ticks while the foreign listener is open, then end ctx.
		time.Sleep(200 * time.Millisecond)
		cancel()

		r := <-done
		data, readErr := os.ReadFile(pidFile)
		pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		if r.srv != nil || r.err == nil || readErr != nil || pid == 0 {
			t.Fatalf("startApalache = (%v, %v), pid file %q (%v); want error and no server", r.srv, r.err, data, readErr)
		}
		wantPrefix := fmt.Sprintf("pid %d (started with --port=0) did not serve: context canceled; observed:", pid)
		if !strings.HasPrefix(r.err.Error(), wantPrefix) || !strings.Contains(r.err.Error(), "no socket") {
			t.Fatalf("error = %q, want prefix %q and observation 'no socket'", r.err.Error(), wantPrefix)
		}
		if strings.Contains(r.err.Error(), strconv.Itoa(foreignPort)) {
			t.Fatalf("error %q named foreign listener port %d", r.err.Error(), foreignPort)
		}
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("child pid %d still exists after startApalache returned: %v", pid, err)
		}
	})

	t.Run("child owns its own listener beside foreign listener", func(t *testing.T) {
		foreign, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer foreign.Close()
		foreignPort := foreign.Addr().(*net.TCPAddr).Port

		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		env := checker.Environment()
		env[ownedListenerHelperEnv] = "1"
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		srv, err := startApalache(ctx, checker.Command{
			Args: []string{exe, "-test.run=^TestApalacheOwnedListenerHelper$", "-test.count=1"},
			Env:  env,
		}, 0)
		if err != nil {
			t.Fatalf("startApalache with real listening child: %v", err)
		}
		defer srv.Stop()

		if srv.Port() <= 0 || srv.Port() == foreignPort {
			t.Fatalf("discovered port %d, want positive owned port distinct from foreign port %d", srv.Port(), foreignPort)
		}
		obs := srv.Observe(ctx)
		if obs.State != Ready || obs.Port != srv.Port() {
			t.Fatalf("Observe on live owned child = %+v, want Ready on port %d", obs, srv.Port())
		}
		pid := srv.Pid()
		srv.Stop()
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("child pid %d still exists after Stop: %v", pid, err)
		}
	})
}
