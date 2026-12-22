//go:build unix

package testnats

import (
	"net"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testport"
)

// A server that logged a fatal error fails its start even once its client listener is up: nats-server
// v2.15.1 logs a profiler port it cannot bind as fatal and goes on starting (StartProfiler), and
// ReadyForConnections does not look at the profiler. The row holds the profiler's port at the address
// the profiler listens on, the server's own host (StartProfiler binds Options.Host), waits until the
// server both logged the fatal error and accepts connections, and only then asks awaitReady, so a wait
// that read the flag only while the server was not ready would pass it.
//
// The hold is a listener at that address, not on every address: whether a wildcard listener (0.0.0.0
// or [::]) keeps one address's bind off its port is the kernel's choice. Linux refuses that bind;
// gVisor's netstack takes it when both sockets set SO_REUSEADDR, as every net.Listen does, so under
// gVisor a wildcard hold let the profiler take the port, the server logged no fatal error, and the
// row failed on every run before it asked awaitReady. Linux and gVisor alike refuse a second listener
// on one address and port when neither sets SO_REUSEPORT, which net.Listen does not.
func TestAServerThatLoggedAFatalErrorFailsItsStartEvenOnceReady(t *testing.T) {
	t.Parallel()
	held, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("hold a port for the server's profiler: %v", err)
	}
	defer func() {
		if err := held.Close(); err != nil {
			t.Errorf("close the held profiler listener: %v", err)
		}
	}()
	at := held.Addr().(*net.TCPAddr)
	srv, err := natsserver.NewServer(&natsserver.Options{Host: at.IP.String(), Port: -1, ProfPort: at.Port, NoSigs: true})
	if err != nil {
		t.Fatalf("create the NATS server: %v", err)
	}
	log := &logCapture{}
	srv.SetLoggerV2(log, false, false, false)
	go srv.Start()
	t.Cleanup(func() { srv.Shutdown(); srv.WaitForShutdown() })
	until(t, boundOf(t), "the server to accept connections", func() (string, bool) {
		return log.String(), srv.ReadyForConnections(readyProbe)
	})
	if !log.fatalLogged() {
		t.Fatalf("the server accepts connections with no fatal error logged, so its profiler took the held port %s: %s", held.Addr(), log)
	}
	if err := awaitReady(t, srv, log); err == nil || !strings.Contains(err.Error(), "fatal error") {
		t.Fatalf("awaitReady of a server that accepts connections after logging a fatal error answered %v, want the fatal error: %s", err, log)
	}
}
