//go:build unix

package testnats

import (
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testwait"
)

// heldAuthentication holds each client's authentication, once it has said so on entered, until
// release is closed, and then refuses the client.
type heldAuthentication struct {
	entered chan<- struct{}
	release <-chan struct{}
}

func (a heldAuthentication) Check(natsserver.ClientAuthentication) bool {
	a.entered <- struct{}{}
	<-a.release
	return false
}

// heldShutdown is a server one of whose clients is in its authentication, which holds until letGo
// is called: nats-server checks it on the client's read loop, and its Shutdown waits for that
// goroutine, so the server's shutdown cannot end before letGo. The row's end lets it go and shuts
// the server down, whatever the row found; letGo may be called more than once.
func heldShutdown(t *testing.T) (server *Server, srv *natsserver.Server, letGo func()) {
	t.Helper()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	srv, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoLog: true, NoSigs: true,
		CustomClientAuthentication: heldAuthentication{entered: entered, release: release},
	})
	if err != nil {
		t.Fatalf("create the server: %v", err)
	}
	letGo = sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() {
		letGo()
		srv.Shutdown()
	})
	go srv.Start()
	testwait.Until(t, "the server to accept connections", func() (bool, bool) {
		ready := srv.ReadyForConnections(100 * time.Millisecond)
		return ready, ready
	})
	conn, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("dial the server: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.Write([]byte("CONNECT {\"verbose\":false}\r\n")); err != nil {
		t.Fatalf("send CONNECT: %v", err)
	}
	testwait.Receive(t, "the client's authentication to begin", entered)
	server = &Server{srv: srv, name: "held-member", url: "nats://held-member.invalid:4222", store: "/held/store"}
	return server, srv, letGo
}

// A Stop whose server has not shut down within shutdownWait fails the test naming the server and
// its store, with every goroutine's stack, and returns, rather than holding the test to go test's
// alarm. Here a client's authentication never returns (heldShutdown).
func TestAStopWhoseServerDoesNotShutDownFailsNamingTheServer(t *testing.T) {
	t.Parallel()
	server, srv, letGo := heldShutdown(t)
	recorder := &errorRecorder{TB: t}
	began := time.Now()
	server.stop(recorder)
	if took := time.Since(began); took < shutdownWait {
		t.Errorf("the stop returned after %s, before its wait of %s had passed", took, shutdownWait)
	}
	failures := recorder.recorded()
	if len(failures) != 1 {
		t.Fatalf("the stop recorded %d failures, want 1: %q", len(failures), failures)
	}
	for _, want := range []string{
		"the NATS server held-member at nats://held-member.invalid:4222 (store /held/store) had not shut down " + shutdownWait.String(),
		"goroutine ",
		"heldAuthentication.Check(",
	} {
		if !strings.Contains(failures[0], want) {
			t.Errorf("the failure does not say %q:\n%s", want, failures[0])
		}
	}
	if server.running() {
		t.Error("the stop left the server attached")
	}
	letGo()
	testwait.Returns(t, "the server's shutdown once its client's authentication returned", srv.WaitForShutdown)
}

// A Stop whose server takes longer to shut down than testwait.CleanupShare, as a loaded machine
// makes a shutdown take, waits for that shutdown and fails nothing: the shutdown is the fact stop
// waits for, and the row's own give-up is far off. Here stop runs on a goroutine of its own, and
// the held authentication (heldShutdown) is let go slowShutdown after the row saw the stop take the
// server off, which is the stop's first step, before any wait of its own begins. So the shutdown
// cannot end sooner than slowShutdown after that step, however late the stop's goroutine first ran.
func TestAStopWaitsForAShutdownLongerThanTheCleanupShare(t *testing.T) {
	t.Parallel()
	const slowShutdown = testwait.CleanupShare + 2*time.Second
	server, _, letGo := heldShutdown(t)
	recorder := &errorRecorder{TB: t}
	returned := make(chan time.Time, 1)
	go func() {
		server.stop(recorder)
		returned <- time.Now()
	}()
	testwait.Until(t, "the stop to take the server off (the last read is whether it runs)", func() (bool, bool) {
		running := server.running()
		return running, !running
	})
	detached := time.Now()
	released := make(chan time.Time, 1)
	release := time.AfterFunc(slowShutdown, func() {
		released <- time.Now()
		letGo()
	})
	t.Cleanup(func() { release.Stop() })
	stopped := testwait.Receive(t, "the stop's return", returned)
	if took := stopped.Sub(detached); took < slowShutdown {
		t.Errorf("the stop returned %s after it took the server off, before the shutdown it waits for could end at %s", took, slowShutdown)
	}
	select {
	case at := <-released:
		if stopped.Before(at) {
			t.Errorf("the stop returned %s before the shutdown was let go", at.Sub(stopped))
		}
	default:
		t.Error("the stop returned before the shutdown was let go")
	}
	if failures := recorder.recorded(); len(failures) != 0 {
		t.Fatalf("the stop of a server that shut down %s after the stop took it off recorded %d failures, want none: %q", slowShutdown, len(failures), failures)
	}
}
