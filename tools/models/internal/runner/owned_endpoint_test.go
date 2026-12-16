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

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/tools/models/internal/checker"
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
	mu    sync.Mutex
	steps []func() procReader
	calls int
}

func (s *seqProc) current() procReader {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := s.calls
	if idx >= len(s.steps) {
		idx = len(s.steps) - 1
	}
	return s.steps[idx]()
}

func (s *seqProc) links(pid int) ([]string, error) {
	r := s.current()
	links, err := r.links(pid)
	if err != nil {
		s.mu.Lock()
		s.calls++
		s.mu.Unlock()
	}
	return links, err
}

func (s *seqProc) table(pid int, name string) ([]byte, error) {
	r := s.current()
	data, err := r.table(pid, name)
	if err != nil || name == "tcp6" {
		s.mu.Lock()
		s.calls++
		s.mu.Unlock()
	}
	return data, err
}

// pidsRead is a procReader that records the pid each read of descriptors asks for.
type pidsRead struct {
	procReader
	pids []int
}

func (r *pidsRead) links(pid int) ([]string, error) {
	r.pids = append(r.pids, pid)
	return r.procReader.links(pid)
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
		{name: "tcp4-tcp6-same-port", wantPorts: []int{33593}, wantSockets: 2},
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

// oneLinkFails reads a procfs root, but its read of the link at path fails with err, as the read of
// the link of a descriptor that closed after the read of its fd directory fails with ENOENT. asked
// records that a read of path was asked for.
type oneLinkFails struct {
	procfs
	path  string
	err   error
	asked bool
}

func (r *oneLinkFails) links(pid int) ([]string, error) {
	return r.linksWith(pid, func(name string) (string, error) {
		if name == r.path {
			r.asked = true
			return "", r.err
		}
		return os.Readlink(name)
	})
}

// TestProcfsLinksSkipsADescriptorClosedDuringScan reads a procfs root whose process holds the
// descriptors and TCP tables of the jvm-port0 capture and one descriptor more, which closes after
// the read of its fd directory, so the read of its link fails with ENOENT. No procfs closes a
// descriptor between those two reads on demand, so the test answers the read of that one link. The
// listener on another descriptor is still the process's one port, and a read of that link that
// fails otherwise is still an error.
func TestProcfsLinksSkipsADescriptorClosedDuringScan(t *testing.T) {
	jvm := loadEndpointFixture(t, "jvm-port0")
	root := t.TempDir()
	fd := filepath.Join(root, "42", "fd")
	tables := filepath.Join(root, "42", "net")
	for _, dir := range []string{fd, tables} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The capture's descriptors are 0 to 19, in order; 18 and 19 hold its two sockets.
	for n, target := range jvm.fdLinks {
		if err := os.Symlink(target, filepath.Join(fd, strconv.Itoa(n))); err != nil {
			t.Fatal(err)
		}
	}
	closed := filepath.Join(fd, strconv.Itoa(len(jvm.fdLinks)))
	if err := os.Symlink("pipe:[2909400]", closed); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"tcp": jvm.tcp, "tcp6": jvm.tcp6} {
		if err := os.WriteFile(filepath.Join(tables, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	gone := &oneLinkFails{procfs: procfs(root), path: closed, err: &os.PathError{Op: "readlink", Path: closed, Err: syscall.ENOENT}}
	ports, sockets, err := listening(gone, 42)
	if err != nil {
		t.Fatalf("listening with descriptor %s closed during the scan: %v; want ports [37661], sockets 2", closed, err)
	}
	if !gone.asked {
		t.Fatalf("listening never read the link of descriptor %s", closed)
	}
	if !slices.Equal(ports, []int{37661}) || sockets != 2 {
		t.Fatalf("listening with descriptor %s closed during the scan = ports %v, sockets %d; want ports [37661], sockets 2", closed, ports, sockets)
	}

	denied := &oneLinkFails{procfs: procfs(root), path: closed, err: &os.PathError{Op: "readlink", Path: closed, Err: syscall.EACCES}}
	if ports, _, err := listening(denied, 42); !errors.Is(err, syscall.EACCES) || len(ports) != 0 {
		t.Fatalf("listening with the link of descriptor %s unreadable = ports %v, err %v; want EACCES", closed, ports, err)
	}
}

// TestApalacheReadinessRejectsUnownedAndUncertainEndpoints drives a start through each readiness
// transition: a foreign LISTEN socket beside a live child that owns none, an owned socket not in
// LISTEN, one owned LISTEN port that a dial reaches, IPv4 and IPv6 sockets on one port, several
// owned ports, reads that fail and then succeed, reads that fail to the deadline, no listener, a
// refused dial, the child's exit before a look, during its reads and during its dial, and
// cancellation. Each start reads its child's pid alone. A start whose deadline passed before it
// began is TestStartApalacheStartsNothingAfterItsDeadline. The last subtest looks at a started
// server, whose port its start saw.
func TestApalacheReadinessRejectsUnownedAndUncertainEndpoints(t *testing.T) {
	jvm := loadEndpointFixture(t, "jvm-port0")
	foreignBeside := loadEndpointFixture(t, "foreign-beside-owned")
	nonListen := loadEndpointFixture(t, "non-listen-connected")
	noListener := loadEndpointFixture(t, "no-listener")
	multiplePorts := loadEndpointFixture(t, "multiple-owned-ports")
	tcp4And6 := loadEndpointFixture(t, "tcp4-tcp6-same-port")

	foreignOnly := fixtureProc{
		fdLinks: noListener.fdLinks,
		tcp:     foreignBeside.tcp,
		tcp6:    foreignBeside.tcp6,
	}

	rows := []struct {
		name string
		// reader serves the child's looks; where it is nil, setup makes one that acts on the child.
		reader procReader
		setup  func(ch *fakeChild) procReader
		// dial answers each dial, which connects where dial is nil.
		dial        func(ch *fakeChild) error
		cancelAfter time.Duration
		wantPort    int
		// wantDial is the address of every dial, or "" where no dial may run.
		wantDial string
		// wantErr is the context error that a start which ends before its child exits wraps, and
		// then stops the child; nil where the child is ready or exits.
		wantErr error
		// wantParts is what the error names beside the child's pid and --port=0: what the looks
		// saw, or the child's exit and output.
		wantParts []string
	}{
		{
			name:      "foreign LISTEN with live child and no owned socket",
			reader:    foreignOnly,
			wantErr:   context.DeadlineExceeded,
			wantParts: []string{"no socket"},
		},
		{
			name:      "owned socket not LISTEN",
			reader:    nonListen,
			wantErr:   context.DeadlineExceeded,
			wantParts: []string{"2 sockets, none listening"},
		},
		{
			name:     "exactly one owned LISTEN port and successful dial",
			reader:   jvm,
			wantPort: 37661,
			wantDial: "localhost:37661",
		},
		{
			name:     "tcp4 and tcp6 one-port deduplication",
			reader:   tcp4And6,
			wantPort: 33593,
			wantDial: "localhost:33593",
		},
		{
			name:      "multiple distinct owned LISTEN ports",
			reader:    multiplePorts,
			wantErr:   context.DeadlineExceeded,
			wantParts: []string{"listening on ports 38107, 45271"},
		},
		{
			name: "transient fd and table failure then owned readiness",
			reader: &seqProc{steps: []func() procReader{
				func() procReader { return fixtureProc{fdErr: os.ErrNotExist} },
				func() procReader { return fixtureProc{fdLinks: jvm.fdLinks, tcpErr: os.ErrPermission, tcp6: jvm.tcp6} },
				func() procReader { return jvm },
			}},
			wantPort: 37661,
			wantDial: "localhost:37661",
		},
		{
			name:      "persistent read failure to deadline",
			reader:    fixtureProc{fdLinks: jvm.fdLinks, tcpErr: os.ErrPermission, tcp6: jvm.tcp6},
			wantErr:   context.DeadlineExceeded,
			wantParts: []string{"tcp table", "permission denied"},
		},
		{
			name:      "no listener to deadline",
			reader:    noListener,
			wantErr:   context.DeadlineExceeded,
			wantParts: []string{"no socket"},
		},
		{
			name:      "refused dial on owned LISTEN port",
			reader:    jvm,
			dial:      func(*fakeChild) error { return errors.New("connection refused") },
			wantDial:  "localhost:37661",
			wantErr:   context.DeadlineExceeded,
			wantParts: []string{"port 37661", "connection refused"},
		},
		{
			name: "child exit before observation",
			setup: func(ch *fakeChild) procReader {
				ch.finish("exit status 1", "bind failed") // Before the start's first look.
				return jvm
			},
			wantParts: []string{"exit status 1", "observed: nothing", "bind failed"},
		},
		{
			name: "child exit during procfs observation",
			setup: func(ch *fakeChild) procReader {
				return &seqProc{steps: []func() procReader{func() procReader {
					ch.finish("exit status 2", "crashed during start")
					return jvm
				}}}
			},
			wantParts: []string{"exit status 2", "crashed during start"},
		},
		{
			name:   "child exit during dial",
			reader: jvm,
			dial: func(ch *fakeChild) error {
				ch.finish("signal: killed", "killed during dial")
				return nil
			},
			wantDial:  "localhost:37661",
			wantParts: []string{"signal: killed", "killed during dial"},
		},
		{
			name:        "cancellation during wait",
			reader:      noListener,
			cancelAfter: 120 * time.Millisecond,
			wantErr:     context.Canceled,
			wantParts:   []string{"no socket"},
		},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ch := newFakeChild(4201)
				reader := tc.reader
				if tc.setup != nil {
					reader = tc.setup(ch)
				}
				read := &pidsRead{procReader: reader}
				var dialed []string
				proc := &apalacheProcess{
					child:     ch,
					requested: 0,
					proc:      read,
					dial: func(_ context.Context, addr string) error {
						dialed = append(dialed, addr)
						if tc.dial == nil {
							return nil
						}
						return tc.dial(ch)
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
				switch {
				case tc.wantPort != 0:
					if err != nil || srv == nil || srv.Port() != tc.wantPort {
						t.Fatalf("awaitPort = (%v, %v), want port %d", srv, err, tc.wantPort)
					}
				case srv != nil || err == nil:
					t.Fatalf("awaitPort = (%v, %v), want an error", srv, err)
				case tc.wantErr != nil && !errors.Is(err, tc.wantErr),
					tc.wantErr == nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)):
					t.Fatalf("awaitPort error %q; want it to wrap the context's error %v, or none where the child exits", err, tc.wantErr)
				default:
					for _, part := range append([]string{"pid 4201 ", "--port=0"}, tc.wantParts...) {
						if !strings.Contains(err.Error(), part) {
							t.Errorf("error %q does not name %q", err, part)
						}
					}
				}
				if ch.wasStopped() != (tc.wantErr != nil) {
					t.Fatalf("child stopped = %t, want %t", ch.wasStopped(), tc.wantErr != nil)
				}
				if slices.ContainsFunc(read.pids, func(pid int) bool { return pid != 4201 }) {
					t.Fatalf("the start read pids %v, want its child's 4201 alone", read.pids)
				}
				if tc.wantDial == "" && len(dialed) != 0 ||
					tc.wantDial != "" && (len(dialed) == 0 || slices.ContainsFunc(dialed, func(addr string) bool { return addr != tc.wantDial })) {
					t.Fatalf("dialed %v, want %q", dialed, tc.wantDial)
				}
			})
		})
	}

	t.Run("Observe of a started server refuses a port it does not own", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			reader procReader
			parts  []string
		}{
			// The child owns no socket, and another process listens on its port.
			{"another process's listener on its port", foreignOnly, []string{"no socket"}},
			// The child listens on one port, not the one its start saw.
			{"its own listener on another port", jvm, []string{"37661", "39161"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				read := &pidsRead{procReader: tc.reader}
				dialed := false
				p := &apalacheProcess{
					child:     newFakeChild(4202),
					requested: 0,
					port:      39161,
					proc:      read,
					dial: func(context.Context, string) error {
						dialed = true
						return nil
					},
				}
				o := p.Observe(t.Context())
				if o.State != Unowned || dialed || !slices.Equal(read.pids, []int{4202}) {
					t.Fatalf("Observe = %+v, dialed %t, pids read %v; want Unowned, no dial, and its child's 4202 read alone", o, dialed, read.pids)
				}
				for _, part := range tc.parts {
					if !strings.Contains(o.Detail, part) {
						t.Errorf("detail %q does not name %q", o.Detail, part)
					}
				}
			})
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

// countedLooks reads the real /proc, records the pid of each look that reads both TCP tables, and
// closes looked once want looks have. The one start that uses it makes its looks one after another.
type countedLooks struct {
	procfs
	want   int
	pids   []int
	looked chan struct{}
}

func (c *countedLooks) table(pid int, name string) ([]byte, error) {
	data, err := c.procfs.table(pid, name)
	if name == "tcp6" && err == nil {
		if c.pids = append(c.pids, pid); len(c.pids) == c.want {
			close(c.looked)
		}
	}
	return data, err
}

// TestStartApalacheNeverAcceptsAForeignListener runs real processes and reads the real /proc while
// another process's listener accepts connections in their network namespace: a live child that
// binds nothing is never ready, its start dials nothing, and the start stops and reaps the child
// when its context ends; a child that binds a port of its own is ready on that port.
func TestStartApalacheNeverAcceptsAForeignListener(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("procfs owned-endpoint discovery is Linux-only")
	}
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
	// The foreign listener is in the namespace's tables, which each look at a child reads.
	if ports, _, err := listening(procfs("/proc"), os.Getpid()); err != nil || !slices.Contains(ports, foreignPort) {
		t.Fatalf("foreign listener port %d not visible in /proc/self/net/tcp: ports=%v err=%v", foreignPort, ports, err)
	}

	// The test ends the start's context once the start has looked at the child three times, so no
	// clock decides whether it looked while the foreign listener accepted; the context's timeout
	// only ends a start whose looks never read the tables.
	t.Run("live child without listener", func(t *testing.T) {
		dir := t.TempDir()
		file(t, dir, "apalache-mc", "#!/bin/sh\nexec sleep 600\n")
		child, err := checker.Start(checker.Command{Args: []string{filepath.Join(dir, "apalache-mc"), "server", "--port=0"}, Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { child.Stop() })
		looks := &countedLooks{procfs: "/proc", want: 3, looked: make(chan struct{})}
		var dialed []string
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		type result struct {
			srv Server
			err error
		}
		done := make(chan result, 1)
		go func() {
			srv, err := awaitPort(ctx, &apalacheProcess{child: child, requested: 0, proc: looks, dial: func(ctx context.Context, addr string) error {
				dialed = append(dialed, addr)
				return dialTCP(ctx, addr)
			}})
			done <- result{srv, err}
		}()
		select {
		case <-looks.looked:
		case r := <-done:
			t.Fatalf("the start ended before it looked at the child %d times: (%v, %v)", looks.want, r.srv, r.err)
		}
		cancel()
		r := <-done
		pid := child.Pid()
		switch {
		case r.srv != nil || !errors.Is(r.err, context.Canceled):
			t.Fatalf("start = (%v, %v), want no server and the cancellation", r.srv, r.err)
		case len(dialed) != 0:
			t.Fatalf("the start dialed %v, want no dial: the child owns no listener", dialed)
		case slices.ContainsFunc(looks.pids, func(p int) bool { return p != pid }):
			t.Fatalf("the start read pids %v, want its child's %d alone", looks.pids, pid)
		}
		for _, part := range []string{fmt.Sprintf("pid %d ", pid), "--port=0", "no socket"} {
			if !strings.Contains(r.err.Error(), part) {
				t.Errorf("error %q does not name %q", r.err, part)
			}
		}
		if strings.Contains(r.err.Error(), fmt.Sprintf("port %d", foreignPort)) {
			t.Errorf("error %q names the foreign listener's port %d", r.err, foreignPort)
		}
		if err := syscall.Kill(pid, 0); !child.Exited() || !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("child pid %d still exists after its start ended (exited %t, kill: %v)", pid, child.Exited(), err)
		}
	})

	t.Run("child owns its own listener", func(t *testing.T) {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		env := checker.Env{}
		for _, entry := range testexec.SelfEnv(os.Environ(), ownedListenerHelperEnv+"=1") {
			key, value, _ := strings.Cut(entry, "=")
			env[key] = value
		}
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
