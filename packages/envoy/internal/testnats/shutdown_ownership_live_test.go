//go:build unix && natslive

package testnats

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACleanupCutoffRetainsTheShutdownAndStore(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"stop", "lame-duck"} {
		for _, phase := range []string{"shutdown", "wait"} {
			t.Run(mode+"/"+phase, func(t *testing.T) {
				owner := &lifecycleOwner{errorRecorder: &errorRecorder{TB: t}}
				server, _ := Start(owner)
				t.Cleanup(owner.run)
				marker := filepath.Join(server.StoreDir(), "owned")
				if err := os.WriteFile(marker, []byte("still owned"), 0o600); err != nil {
					t.Fatal(err)
				}
				hold, returned := holdInstanceShutdown(t, server, mode, phase)
				defer func() {
					hold.release()
					testwait.ReceiveInCleanup(t, "the held shutdown to return", returned)
				}()

				owner.setDeadline(time.Now().Add(testwait.CleanupShare()))
				owner.run()
				wantOwnedStore(t, marker)
				wantShutdownCutoff(t, owner.recorded(), server, "when its cleanup allowance ended")
				wantStartRefused(t, server)

				server.Stop(owner)
				failures := owner.recorded()
				if len(failures) != 2 {
					t.Fatalf("the repeated stop recorded %d failures, want 2 including cleanup: %q", len(failures), failures)
				}
				wantShutdownCutoff(t, failures[1:], server, "when every wait for a fact gives up")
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
				if _, err := os.Stat(filepath.Dir(server.StoreDir())); !os.IsNotExist(err) {
					t.Fatalf("the completed instance's directory remains after cleanup: %v", err)
				}
				if failures := owner.recorded(); len(failures) != 3 {
					t.Fatalf("cleanup after completion added a failure: %q", failures)
				}
				if got := hold.stops.Load(); got != 1 {
					t.Fatalf("the instance's shutdown began %d times, want 1", got)
				}
				if got := hold.waits.Load(); got != 1 {
					t.Fatalf("the instance's WaitForShutdown ran %d times, want 1", got)
				}
			})
		}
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
			defer func() {
				hold.release()
				testwait.ReceiveInCleanup(t, "the held shutdown to return", returned)
			}()
			recorder := &errorRecorder{TB: t}
			server.stopBy(recorder, time.Now(), true, "at the held completion cutoff")
			wantShutdownCutoff(t, recorder.recorded(), server, "at the held completion cutoff")
			wantStartRefused(t, server)
			hold.release()
			testwait.Receive(t, "the held shutdown to return", returned)
			server.Stop(t)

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
			defer func() {
				hold.release()
				testwait.ReceiveInCleanup(t, "the held shutdown to return", returned)
			}()
			messages := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", "UNCUT", "msgs")
			var files []struct {
				path string
				data []byte
			}
			for _, path := range []string{filepath.Join(messages, "1.blk"), filepath.Join(messages, "index.db"), server.configPath} {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("read %s before attempting mutation during held completion: %v", path, err)
				}
				files = append(files, struct {
					path string
					data []byte
				}{path, data})
			}
			owner.setDeadline(time.Now().Add(testwait.CleanupShare()))
			called := false
			var before, after int64
			cut := &fatalRecorder{TB: owner}
			testwait.Returns(t, "CutStream to refuse mutation before shutdown completion", func() {
				before, after = server.CutStream(cut, "UNCUT", func(int64) int64 {
					called = true
					return 0
				})
			})
			if called || before != 0 || after != 0 {
				t.Fatalf("CutStream proceeded before shutdown completion: keep called %t, sizes %d and %d", called, before, after)
			}
			wantShutdownCutoff(t, owner.recorded(), server, "when every wait for a fact gives up")
			restart := &fatalRecorder{TB: owner}
			testwait.Returns(t, "Restart to refuse config replacement before shutdown completion", func() {
				server.Restart(restart, "jetstream {}\nserver_name: changed-on-restart\n")
			})
			failures := owner.recorded()
			if len(failures) != 2 {
				t.Fatalf("Restart recorded %d failures, want 2 including CutStream: %q", len(failures), failures)
			}
			wantShutdownCutoff(t, failures[1:], server, "when every wait for a fact gives up")
			for _, file := range files {
				data, err := os.ReadFile(file.path)
				if err != nil || string(data) != string(file.data) {
					t.Fatalf("unfinished shutdown allowed mutation of %s: error %v, contents unchanged %t", file.path, err, string(data) == string(file.data))
				}
			}
			if cut.message != "" || restart.message != "" {
				t.Fatalf("the refused mutations reached a later fatal: CutStream %q, Restart %q", cut.message, restart.message)
			}
			if server.running() {
				t.Fatal("Restart launched before shutdown completion")
			}

			hold.release()
			testwait.Receive(t, "the held shutdown to return", returned)
			owner.setDeadline(time.Time{})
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
			if failures := owner.recorded(); len(failures) != 2 {
				t.Fatalf("cleanup after completion added a failure: %q", failures)
			}
		})
	}
}

type lifecycleOwner struct {
	*errorRecorder
	cleanups   []func()
	deadlineMu sync.Mutex
	deadline   time.Time
}

func (o *lifecycleOwner) Cleanup(clean func()) { o.cleanups = append(o.cleanups, clean) }

func (o *lifecycleOwner) Deadline() (time.Time, bool) {
	o.deadlineMu.Lock()
	defer o.deadlineMu.Unlock()
	if !o.deadline.IsZero() {
		return o.deadline, true
	}
	return o.errorRecorder.Deadline()
}

func (o *lifecycleOwner) setDeadline(deadline time.Time) {
	o.deadlineMu.Lock()
	defer o.deadlineMu.Unlock()
	o.deadline = deadline
}

func (o *lifecycleOwner) run() {
	for i := len(o.cleanups) - 1; i >= 0; i-- {
		o.cleanups[i]()
	}
}

type heldInstanceShutdown struct {
	shutdownServer
	phase   string
	reached chan struct{}
	gate    chan struct{}
	once    sync.Once
	stops   atomic.Int32
	waits   atomic.Int32
}

func (h *heldInstanceShutdown) hold(phase string) {
	if h.phase == phase {
		close(h.reached)
		<-h.gate
	}
}

func (h *heldInstanceShutdown) Shutdown() {
	h.stops.Add(1)
	h.hold("shutdown")
	h.shutdownServer.Shutdown()
}

func (h *heldInstanceShutdown) LameDuckShutdown() {
	h.stops.Add(1)
	h.hold("shutdown")
	h.shutdownServer.LameDuckShutdown()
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
	hold.shutdownServer = server.shutdown.srv
	server.shutdown.srv = hold
	server.mu.Unlock()
	returned := make(chan struct{})
	if mode == "lame-duck" {
		go func() {
			defer close(returned)
			_ = server.LameDuck()
		}()
	} else {
		down := server.beginShutdown(false)
		go func() {
			<-down
			close(returned)
		}()
	}
	testwait.Receive(t, "shutdown to reach the held "+phase+" phase", hold.reached)
	return hold, returned
}

func wantOwnedStore(t testing.TB, marker string) {
	t.Helper()
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "still owned" {
		t.Fatalf("the unfinished instance lost its store: data %q, error %v", data, err)
	}
}

func wantShutdownCutoff(t testing.TB, failures []string, server *Server, cutoff string) {
	t.Helper()
	if len(failures) != 1 {
		t.Fatalf("shutdown recorded %d failures, want 1: %q", len(failures), failures)
	}
	for _, fact := range []string{server.URL(), server.StoreDir(), "had not shut down", cutoff, "every goroutine:\ngoroutine "} {
		if !strings.Contains(failures[0], fact) {
			t.Fatalf("shutdown failure lacks %q: %s", fact, failures[0])
		}
	}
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
