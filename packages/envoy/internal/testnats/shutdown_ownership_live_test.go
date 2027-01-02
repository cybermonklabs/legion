//go:build unix

package testnats

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACleanupCutoffRetainsTheShutdownAndStore(t *testing.T) {
	t.Parallel()
	starts := []struct {
		name     string
		inMemory bool
		start    func(testing.TB) (*Server, string)
	}{{"disk", false, Start}, {"memory", true, StartOnMemoryFilesystem}, {"memory with a configuration", true, func(t testing.TB) (*Server, string) {
		return StartConfig(t, ownConfig, []string{"-js"}, false, inMemory)
	}}}
	for _, start := range starts {
		for _, mode := range []string{"stop", "lame-duck"} {
			for _, phase := range []string{"shutdown", "wait"} {
				t.Run(start.name+"/"+mode+"/"+phase, func(t *testing.T) {
					testCleanupCutoffRetainsTheShutdownAndStore(t, start.inMemory, start.start, mode, phase)
				})
			}
		}
	}
}

func testCleanupCutoffRetainsTheShutdownAndStore(t *testing.T, inMemory bool, start func(testing.TB) (*Server, string), mode, phase string) {
	if inMemory {
		if err := memoryFilesystem(memoryRoot); err != nil {
			t.Skipf("no memory filesystem: %s %v", memoryRoot, err)
		}
	}
	owner := &lifecycleOwner{errorRecorder: &errorRecorder{TB: t}}
	server, _ := start(owner)
	t.Cleanup(owner.run)
	instance := filepath.Dir(server.StoreDir())
	owned := filepath.Dir(instance)
	if inMemory && (filepath.Dir(owned) != memoryRoot || !strings.HasPrefix(filepath.Base(owned), ownedDirectory)) {
		t.Skipf("the store went to the disk, at %s: memoryDirectoryOrDisk logged why", server.StoreDir())
	}
	marker := filepath.Join(server.StoreDir(), "owned")
	if err := os.WriteFile(marker, []byte("still owned"), 0o600); err != nil {
		t.Fatal(err)
	}
	hold, returned := holdInstanceShutdown(t, server, mode, phase)

	owner.deadline = time.Now().Add(time.Second)
	owner.run()
	wantOwnedStore(t, marker)
	wantShutdownFailure(t, owner.recorded(), server)
	if !relayClosed(server) {
		t.Fatal("expired cleanup left the relay open")
	}
	wantStartRefused(t, server)

	server.Stop(owner)
	failures := owner.recorded()
	if len(failures) != 2 {
		t.Fatalf("the repeated stop recorded %d failures, want 2 including cleanup: %q", len(failures), failures)
	}
	wantShutdownFailure(t, failures[1:], server)
	wantOwnedStore(t, marker)

	owner.run()
	if failures := owner.recorded(); len(failures) != 3 {
		t.Fatalf("the repeated cleanup recorded %d failures, want 3: %q", len(failures), failures)
	}
	wantOwnedStore(t, marker)
	hold.release()
	testwait.Receive(t, "the held shutdown to return", returned)
	server.Stop(t)
	owner.run()
	if _, err := os.Stat(instance); !os.IsNotExist(err) {
		t.Fatalf("the completed instance's directory remains after cleanup: %v", err)
	}
	if _, err := os.Stat(owned); inMemory && !os.IsNotExist(err) {
		t.Fatalf("the memory directory of the completed instance remains after cleanup: %v", err)
	}
	if failures := owner.recorded(); len(failures) != 3 {
		t.Fatalf("cleanup after completion added a failure: %q", failures)
	}
	hold.wantBegunOnce(t, mode)
	if got := hold.waits.Load(); got != 1 {
		t.Fatalf("the instance's WaitForShutdown ran %d times, want 1", got)
	}
}

func TestAServerThatOutlivesItsTestKeepsItsStoreUntilItIsDown(t *testing.T) {
	t.Parallel()
	owner := &lifecycleOwner{errorRecorder: &errorRecorder{TB: t}}
	server, stop := StartUnbound(owner)
	t.Cleanup(func() { _ = stop() })
	marker := filepath.Join(server.StoreDir(), "owned")
	if err := os.WriteFile(marker, []byte("still owned"), 0o600); err != nil {
		t.Fatal(err)
	}
	hold, returned := holdInstanceShutdown(t, server, "stop", "wait")

	owner.deadline = time.Now().Add(time.Second)
	if err := stop(); err == nil || !strings.Contains(err.Error(), server.URL()) {
		t.Fatalf("the stop of %s while its shutdown is held returned %v, want an error that names the server", server.URL(), err)
	}
	wantOwnedStore(t, marker)
	wantStartRefused(t, server)

	hold.release()
	testwait.Receive(t, "the held shutdown to return", returned)
	owner.deadline = time.Time{}
	_ = stop()
	if _, err := os.Stat(filepath.Dir(server.StoreDir())); !os.IsNotExist(err) {
		t.Fatalf("the directory of the server that is down remains: %v", err)
	}
	hold.wantBegunOnce(t, "stop")
}

// A pipe in place of a stream's metadata file holds nats-server's Start in its recovery of the store until the pipe closes.
func TestAStartThatGaveUpShutsDownOnlyOnceItHasReturned(t *testing.T) {
	t.Parallel()
	server, _ := Start(t)
	server.Stop(t)
	stream := filepath.Join(server.StoreDir(), "jetstream", natsserver.DEFAULT_GLOBAL_ACCOUNT, "streams", "held")
	if err := os.MkdirAll(stream, 0o700); err != nil {
		t.Fatal(err)
	}
	pipe := filepath.Join(stream, natsserver.JetStreamMetaFile)
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := os.OpenFile(pipe, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() {
		if err := os.RemoveAll(stream); err != nil {
			t.Errorf("remove the held stream: %v", err)
		}
		if err := held.Close(); err != nil {
			t.Errorf("close the held stream's pipe: %v", err)
		}
	})
	t.Cleanup(release)
	const shuttingDown = "Initiating Shutdown..."
	stopped := strings.Count(server.log.String(), shuttingDown)
	if stopped != 1 {
		t.Fatalf("the first instance logged %q %d times, want 1", shuttingDown, stopped)
	}

	start := &fatalRecorder{TB: &lifecycleOwner{errorRecorder: &errorRecorder{TB: t}, deadline: time.Now()}}
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		server.Start(start)
	}()
	testwait.Receive(t, "the start to give up", returned)
	if !strings.Contains(start.message, "nats-server's Start to return") {
		t.Fatalf("the start failed with %q, want it to give up waiting for nats-server's Start", start.message)
	}
	if testwait.Holds(time.Second, testwait.Poll, func() bool { return strings.Count(server.log.String(), shuttingDown) > stopped }) {
		t.Fatal("the server that gave up its start was shut down while nats-server's Start still ran")
	}
	wantStartRefused(t, server)

	release()
	server.Stop(t)
	if got := strings.Count(server.log.String(), shuttingDown); got != stopped+1 {
		t.Fatalf("the two instances logged %q %d times once Start had returned, want %d", shuttingDown, got, stopped+1)
	}
}

func TestACompletedShutdownAllowsRestartOnTheSameStore(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"stop", "lame-duck"} {
		t.Run(mode, func(t *testing.T) {
			server, uri := Start(t)
			conn := Connect(t, uri)
			t.Cleanup(conn.Close)
			js, err := conn.JetStream(MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.AddStream(&natsgo.StreamConfig{Name: "OWNED", Subjects: []string{"owned"}, Storage: natsgo.FileStorage}); err != nil {
				t.Fatal(err)
			}
			if _, err := js.Publish("owned", []byte("survives shutdown")); err != nil {
				t.Fatal(err)
			}
			conn.Close()

			hold, returned := holdInstanceShutdown(t, server, mode, "wait")
			recorder := &errorRecorder{TB: t}
			if stopInTurn(recorder, []*Server{server}, time.Now(), true, "at the held completion cutoff", false) {
				t.Fatal("a stop cut off while the shutdown is held reported the server down")
			}
			wantShutdownFailure(t, recorder.recorded(), server)
			wantStartRefused(t, server)
			hold.release()
			testwait.Receive(t, "the held shutdown to return", returned)
			server.Stop(t)
			hold.wantBegunOnce(t, mode)

			for _, restart := range []func(){func() { server.Start(t) }, func() { server.Restart(t, hostOnlyConfig) }} {
				restart()
				if got := server.URL(); got != uri {
					t.Fatalf("restart changed URL from %s to %s", uri, got)
				}
				reader := Connect(t, uri)
				defer reader.Close()
				stored, err := reader.JetStream(MaxWait(t))
				if err != nil {
					t.Fatal(err)
				}
				message, err := stored.GetMsg("OWNED", 1)
				if err != nil {
					t.Fatalf("read the disk-backed message after restart: %v", err)
				}
				if string(message.Data) != "survives shutdown" {
					t.Fatalf("message after restart: %q", message.Data)
				}
				reader.Close()
			}
			server.Terminate(t)
			server.Stop(t)
		})
	}
}

func TestAnUnfinishedShutdownPreventsStoreAndConfigMutation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"stop", "lame-duck"} {
		t.Run(mode, func(t *testing.T) {
			owner := &lifecycleOwner{errorRecorder: &errorRecorder{TB: t}}
			server, uri := Start(owner)
			t.Cleanup(owner.run)
			conn := Connect(t, uri)
			t.Cleanup(conn.Close)
			js, err := conn.JetStream(MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.AddStream(&natsgo.StreamConfig{Name: "UNCUT", Subjects: []string{"uncut"}, Storage: natsgo.FileStorage}); err != nil {
				t.Fatal(err)
			}
			if _, err := js.Publish("uncut", []byte("must remain whole")); err != nil {
				t.Fatal(err)
			}
			conn.Close()

			hold, returned := holdInstanceShutdown(t, server, mode, "wait")
			messages := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", "UNCUT", "msgs")
			var files []storedFile
			for _, path := range []string{filepath.Join(messages, "1.blk"), filepath.Join(messages, "index.db"), server.configPath} {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("read %s before attempting mutation during held completion: %v", path, err)
				}
				files = append(files, storedFile{path, data})
			}
			owner.deadline = time.Now().Add(time.Second)
			keepCalled := false
			var before, after int64
			refusals := []struct {
				name string
				call func(testing.TB)
			}{
				{"CutStream", func(tb testing.TB) {
					before, after = server.CutStream(tb, "UNCUT", func(int64) int64 {
						keepCalled = true
						return 0
					})
				}},
				{"Restart", func(tb testing.TB) { server.Restart(tb, "jetstream {}\nserver_name: changed-on-restart\n") }},
				{"FlipStored", func(tb testing.TB) { server.FlipStored(tb, "UNCUT", []byte("must remain whole")) }},
			}
			for i, refusal := range refusals {
				recorder := &fatalRecorder{TB: owner}
				testwait.Returns(t, refusal.name+" to refuse a change before shutdown completion", func() { refusal.call(recorder) })
				failures := owner.recorded()
				if len(failures) != i+1 {
					t.Fatalf("%s left %d failures, want %d, one for each refusal so far: %q", refusal.name, len(failures), i+1, failures)
				}
				wantShutdownFailure(t, failures[i:], server)
				if recorder.message != "" {
					t.Fatalf("%s reached a later fatal: %q", refusal.name, recorder.message)
				}
				if server.running() {
					t.Fatalf("%s launched before shutdown completion", refusal.name)
				}
			}
			if keepCalled || before != 0 || after != 0 {
				t.Errorf("CutStream proceeded before shutdown completion: keep called %t, sizes %d and %d", keepCalled, before, after)
			}
			for _, file := range files {
				data, err := os.ReadFile(file.path)
				if err != nil || string(data) != string(file.data) {
					t.Errorf("unfinished shutdown allowed mutation of %s: error %v, contents unchanged %t", file.path, err, string(data) == string(file.data))
				}
			}

			hold.release()
			testwait.Receive(t, "the held shutdown to return", returned)
			hold.wantBegunOnce(t, mode)
			owner.deadline = time.Time{}
			server.Start(t)
			reader := Connect(t, uri)
			defer reader.Close()
			stored, err := reader.JetStream(MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			message, err := stored.GetMsg("UNCUT", 1)
			if err != nil {
				t.Fatalf("read the preserved message after refused mutations and restart: %v", err)
			}
			if string(message.Data) != "must remain whole" {
				t.Fatalf("message after refused mutations and restart: %q", message.Data)
			}
			reader.Close()
			server.Stop(t)
			owner.run()
			if failures := owner.recorded(); len(failures) != len(refusals) {
				t.Fatalf("cleanup after completion added a failure: %q", failures)
			}
		})
	}
}

//nolint:paralleltest // goroutinetest.Running searches every goroutine for (*serverStop).join, which another test's stop would match.
func TestRegisteredCleanupJoinsRealShutdownAfterStopCutoff(t *testing.T) {
	owner := &lifecycleOwner{errorRecorder: &errorRecorder{TB: t}}
	server, _ := Start(owner)
	t.Cleanup(owner.run)
	marker := filepath.Join(server.StoreDir(), "owned")
	if err := os.WriteFile(marker, []byte("still owned"), 0o600); err != nil {
		t.Fatal(err)
	}
	actual := server.natsServer()
	server.mu.Lock()
	down := server.stopping.down
	server.mu.Unlock()
	gate := &shutdownNoticeHold{Logger: server.log, reached: make(chan struct{}), gate: make(chan struct{})}
	actual.SetLoggerV2(gate, false, false, false)
	stopped := make(chan struct{})
	t.Cleanup(func() {
		gate.release()
		testwait.ReceiveInCleanup(t, "the bounded Stop to return", stopped)
		server.Stop(t)
		actual.WaitForShutdown()
	})
	owner.deadline = time.Now().Add(time.Second)
	go func() {
		defer close(stopped)
		server.Stop(owner)
	}()
	testwait.Receive(t, "real Shutdown to enter its synchronous shutdown notice", gate.reached)
	testwait.Receive(t, "Stop to report its cutoff while real Shutdown is held", stopped)
	wantShutdownFailure(t, owner.recorded(), server)
	wantOwnedStore(t, marker)

	owner.deadline = time.Now().Add(testwait.Margin())
	giveUp, _ := testwait.GiveUpAt(owner)
	last, _, _ := testwait.BeforeDeadline(owner)
	if now := time.Now(); giveUp.After(now) || !last.After(now) {
		t.Fatalf("the owner's deadline does not separate Stop's give-up at %s, already past, from cleanup's end at %s, still ahead", giveUp, last)
	}
	actorDone := make(chan struct{})
	cancelActor := make(chan struct{})
	actorResult := make(chan error, 1)
	t.Cleanup(func() {
		close(cancelActor)
		gate.release()
		testwait.ReceiveInCleanup(t, "the cleanup release actor to return", actorDone)
	})
	go func() {
		defer close(actorDone)
		for len(goroutinetest.Running("testnats.(*serverStop).join(")) == 0 {
			select {
			case <-cancelActor:
				return
			case <-time.After(testwait.Poll):
			}
		}
		defer gate.release()
		data, err := os.ReadFile(marker)
		if err != nil || string(data) != "still owned" {
			actorResult <- fmt.Errorf("cleanup lost the unfinished real instance's store: data %q, error %v", data, err)
			return
		}
		if relayClosed(server) {
			actorResult <- fmt.Errorf("cleanup closed the relay before joining real Shutdown")
			return
		}
		actorResult <- nil
	}()
	owner.run()
	select {
	case <-down:
	default:
		t.Error("registered cleanup returned before real Shutdown completed")
	}
	testwait.Receive(t, "the cleanup release actor to return", actorDone)
	if err := <-actorResult; err != nil {
		t.Fatal(err)
	}
	if failures := owner.recorded(); len(failures) != 1 {
		t.Fatalf("joined cleanup added a failure after Stop's cutoff: %q", failures)
	}
	if _, err := os.Stat(filepath.Dir(server.StoreDir())); !os.IsNotExist(err) {
		t.Fatalf("the completed real instance's directory remains after cleanup: %v", err)
	}
	if !relayClosed(server) {
		t.Fatal("joined cleanup left the relay open")
	}
	if got := gate.stops.Load(); got != 1 {
		t.Fatalf("real Shutdown began %d times, want 1", got)
	}
}

type shutdownNoticeHold struct {
	natsserver.Logger
	reached chan struct{}
	gate    chan struct{}
	seen    sync.Once
	once    sync.Once
	stops   atomic.Int32
}

func (h *shutdownNoticeHold) Noticef(format string, args ...any) {
	h.Logger.Noticef(format, args...)
	if fmt.Sprintf(format, args...) == "Initiating Shutdown..." {
		h.stops.Add(1)
		h.seen.Do(func() { close(h.reached) })
		<-h.gate
	}
}

func (h *shutdownNoticeHold) release() { h.once.Do(func() { close(h.gate) }) }

type lifecycleOwner struct {
	*errorRecorder
	cleanups []func()
	deadline time.Time
}

func (o *lifecycleOwner) Cleanup(clean func()) { o.cleanups = append(o.cleanups, clean) }

func (o *lifecycleOwner) Deadline() (time.Time, bool) {
	if !o.deadline.IsZero() {
		return o.deadline, true
	}
	return o.errorRecorder.Deadline()
}

func (o *lifecycleOwner) run() {
	for i := len(o.cleanups) - 1; i >= 0; i-- {
		o.cleanups[i]()
	}
}

type errorRecorder struct {
	testing.TB
	mu     sync.Mutex
	errors []string
}

func (r *errorRecorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *errorRecorder) Deadline() (time.Time, bool) { return deadlineOf(r.TB) }

func (r *errorRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.errors...)
}

type fatalRecorder struct {
	testing.TB
	message string
}

func (f *fatalRecorder) Fatal(args ...any) {
	f.message = fmt.Sprint(args...)
	runtime.Goexit()
}

func (f *fatalRecorder) Fatalf(format string, args ...any) {
	f.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func (f *fatalRecorder) Deadline() (time.Time, bool) { return deadlineOf(f.TB) }

func deadlineOf(tb testing.TB) (time.Time, bool) {
	if timed, ok := tb.(interface{ Deadline() (time.Time, bool) }); ok {
		return timed.Deadline()
	}
	return time.Time{}, false
}

type storedFile struct {
	path string
	data []byte
}

func relayClosed(server *Server) bool {
	server.relay.mu.Lock()
	defer server.relay.mu.Unlock()
	return server.relay.closed
}

func wantOwnedStore(t testing.TB, marker string) {
	t.Helper()
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "still owned" {
		t.Fatalf("the unfinished instance lost its store: data %q, error %v", data, err)
	}
}

func wantShutdownFailure(t testing.TB, failures []string, server *Server) {
	t.Helper()
	if len(failures) != 1 {
		t.Fatalf("shutdown recorded %d failures, want 1: %q", len(failures), failures)
	}
	for _, fact := range []string{server.URL(), server.StoreDir()} {
		if !strings.Contains(failures[0], fact) {
			t.Fatalf("shutdown failure does not name the instance's %q: %s", fact, failures[0])
		}
	}
}

type heldInstanceShutdown struct {
	shutdownServer
	phase     string
	reached   chan struct{}
	gate      chan struct{}
	once      sync.Once
	shutdowns atomic.Int32
	lameDucks atomic.Int32
	waits     atomic.Int32
}

func (h *heldInstanceShutdown) hold(phase string) {
	if h.phase == phase {
		close(h.reached)
		<-h.gate
	}
}

func (h *heldInstanceShutdown) Shutdown() {
	h.shutdowns.Add(1)
	h.hold("shutdown")
	h.shutdownServer.Shutdown()
}

func (h *heldInstanceShutdown) LameDuckShutdown() {
	h.lameDucks.Add(1)
	h.hold("shutdown")
	h.shutdownServer.LameDuckShutdown()
}

func (h *heldInstanceShutdown) wantBegunOnce(t testing.TB, mode string) {
	t.Helper()
	wantShutdowns, wantLameDucks := int32(1), int32(0)
	if mode == "lame-duck" {
		wantShutdowns, wantLameDucks = 0, 1
	}
	if shutdowns, lameDucks := h.shutdowns.Load(), h.lameDucks.Load(); shutdowns != wantShutdowns || lameDucks != wantLameDucks {
		t.Fatalf("the %s instance's shutdown began through Shutdown %d and LameDuckShutdown %d times, want %d and %d",
			mode, shutdowns, lameDucks, wantShutdowns, wantLameDucks)
	}
}

func (h *heldInstanceShutdown) WaitForShutdown() {
	h.waits.Add(1)
	h.hold("wait")
	h.shutdownServer.WaitForShutdown()
}

func (h *heldInstanceShutdown) release() { h.once.Do(func() { close(h.gate) }) }

func holdInstanceShutdown(t testing.TB, server *Server, mode, phase string) (*heldInstanceShutdown, <-chan struct{}) {
	t.Helper()
	hold := &heldInstanceShutdown{phase: phase, reached: make(chan struct{}), gate: make(chan struct{})}
	server.mu.Lock()
	hold.shutdownServer = server.stopping.srv
	server.stopping.srv = hold
	server.mu.Unlock()
	returned := make(chan struct{})
	t.Cleanup(func() {
		hold.release()
		testwait.ReceiveInCleanup(t, "the held shutdown to return", returned)
	})
	if mode == "lame-duck" {
		go func() {
			defer close(returned)
			_ = server.LameDuck()
		}()
	} else {
		down := server.beginShutdown(false).down
		go func() {
			<-down
			close(returned)
		}()
	}
	testwait.Receive(t, "shutdown to reach the held "+phase+" phase", hold.reached)
	return hold, returned
}

func wantStartRefused(t testing.TB, server *Server) {
	t.Helper()
	refused := &fatalRecorder{TB: t}
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		server.Start(refused)
	}()
	testwait.Receive(t, "Start to refuse reuse of the unfinished instance's store", returned)
	if !strings.Contains(refused.message, "shutdown") || server.running() {
		t.Fatalf("Start reused an unfinished instance's store: failure %q, running %t", refused.message, server.running())
	}
}
