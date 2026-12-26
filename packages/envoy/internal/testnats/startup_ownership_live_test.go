//go:build unix && natslive

package testnats

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACleanupCutoffRetainsAnUnpublishedStartupAndStore(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"construction", "before-start", "readiness"} {
		t.Run(phase, func(t *testing.T) {
			owner := &lifecycleOwner{errorRecorder: &errorRecorder{TB: t}}
			hold := &heldStartup{phase: phase, reached: make(chan startupObservation, 1), gate: make(chan struct{})}
			returned := make(chan struct{})
			attempt := &fatalRecorder{TB: owner}
			t.Cleanup(func() {
				hold.release()
				testwait.ReceiveInCleanup(t, "the held startup to return", returned)
				owner.run()
			})
			go func() {
				defer close(returned)
				startIn(attempt, "", "", []string{"-js"}, nil, startSettings{startupHook: hold.hook})
			}()
			observation := testwait.Receive(t, "startup to reach the held "+phase+" phase", hold.reached)
			server := observation.server
			identity := "not constructed"
			if observation.native != nil {
				identity = observation.native.ID()
			}
			t.Logf("startup held: phase=%s server=%s store=%s native=%s", phase, server.URL(), server.StoreDir(), identity)
			if phase == "readiness" {
				conn := Connect(t, observation.native.ClientURL())
				t.Cleanup(conn.Close)
				js, err := conn.JetStream(MaxWait(t))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := js.AddStream(&natsgo.StreamConfig{Name: "STARTUP_OWNED", Subjects: []string{"startup.owned"}, Storage: natsgo.FileStorage}); err != nil {
					t.Fatal(err)
				}
				if _, err := js.Publish("startup.owned", []byte("written before publication")); err != nil {
					t.Fatal(err)
				}
				conn.Close()
			}
			if err := os.MkdirAll(server.StoreDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(server.StoreDir(), "owned")
			if err := os.WriteFile(marker, []byte("still owned"), 0o600); err != nil {
				t.Fatal(err)
			}

			owner.setDeadline(time.Now().Add(testwait.CleanupShare()))
			t.Logf("cleanup entering: phase=%s store=%s native=%s", phase, server.StoreDir(), identity)
			owner.run()
			t.Logf("cleanup returned with startup held: phase=%s store=%s native=%s", phase, server.StoreDir(), identity)
			wantOwnedStore(t, marker)
			wantShutdownCutoff(t, owner.recorded(), server, "when its cleanup allowance ended")
			wantStartRefused(t, server)
			t.Logf("startup releasing: phase=%s store=%s native=%s", phase, server.StoreDir(), identity)
			hold.release()
			testwait.Receive(t, "the canceled startup to return", returned)
			t.Logf("startup returned after cleanup: phase=%s store=%s native=%s failure=%q", phase, server.StoreDir(), identity, attempt.message)
			if server.running() {
				t.Fatal("startup published a live instance after cleanup took ownership")
			}
			server.Stop(t)
			if observation.native != nil && observation.native.Running() {
				t.Fatal("native startup remained live after its shutdown was joined")
			}
			wantOwnedStore(t, marker)
			owner.run()
			if _, err := os.Stat(filepath.Dir(server.StoreDir())); !os.IsNotExist(err) {
				t.Fatalf("the joined startup's directory remains after cleanup: %v", err)
			}
			if failures := owner.recorded(); len(failures) != 1 {
				t.Fatalf("cleanup after startup completion added a failure: %q", failures)
			}
			t.Logf("cleanup removed joined startup: phase=%s store=%s native=%s", phase, server.StoreDir(), identity)
		})
	}
}

type startupObservation struct {
	server *Server
	native *natsserver.Server
}

type heldStartup struct {
	phase   string
	reached chan startupObservation
	gate    chan struct{}
	once    sync.Once
}

func (h *heldStartup) hook(phase string, server *Server, native *natsserver.Server) {
	if phase == h.phase {
		h.reached <- startupObservation{server: server, native: native}
		<-h.gate
	}
}

func (h *heldStartup) release() { h.once.Do(func() { close(h.gate) }) }
