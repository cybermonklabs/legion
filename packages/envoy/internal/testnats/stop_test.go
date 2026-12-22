//go:build unix

package testnats

import (
	"fmt"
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

// errorRecorder is t with each Errorf recorded rather than failing t.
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

func (r *errorRecorder) Deadline() (time.Time, bool) {
	if timed, ok := r.TB.(interface{ Deadline() (time.Time, bool) }); ok {
		return timed.Deadline()
	}
	return time.Time{}, false
}

func (r *errorRecorder) recorded() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.errors...)
}

// A Stop whose server has not shut down within shutdownWait fails the test naming the server and
// its store, with every goroutine's stack, and returns, rather than holding the test to go test's
// alarm. Here a client's authentication never returns: nats-server checks it on the client's read
// loop, and its Shutdown waits for that goroutine.
func TestAStopWhoseServerDoesNotShutDownFailsNamingTheServer(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	srv, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoLog: true, NoSigs: true,
		CustomClientAuthentication: heldAuthentication{entered: entered, release: release},
	})
	if err != nil {
		t.Fatalf("create the server: %v", err)
	}
	// Whatever the row finds, its end lets the authentication go and shuts the server down.
	letGo := sync.OnceFunc(func() { close(release) })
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

	server := &Server{srv: srv, name: "held-member", url: "nats://held-member.invalid:4222", store: "/held/store"}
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
