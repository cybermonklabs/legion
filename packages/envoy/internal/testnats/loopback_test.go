//go:build unix

package testnats

import (
	"net"
	"net/url"
	"runtime"
	"testing"
	"time"
)

// A client another test left dialing its own server's old address, 127.0.0.1 and a port the
// kernel has since given a listener here, does not reach this test's server through a handshake
// hold's proxy (StartProxy), the hold's own relay between that proxy and the server
// (StartHandshakeHold), a gate (StartGate), or a relay that leaves one subject's requests unanswered
// (StartUnansweredRelayOn).
// Each listens on a loopback address of its own (testport.LoopbackIP). A container's
// published port (StartImageConfig) is chosen by testport.LoopbackPorts and is no row here: this
// package's untagged tests start no container. The stray client dials as a leftover bus client
// does, every 200 ms; each listener's control is the same client at the listener's own address,
// which reaches the server.
func TestAClientDialingThisServersPortOnTheSharedLoopbackDoesNotReachIt(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("only Linux routes the whole of 127.0.0.0/8 to the loopback; elsewhere every server here listens on 127.0.0.1")
	}
	srv, uri := Start(t)
	own, err := ConnectSeed(t, uri, "")
	if err != nil {
		t.Fatalf("connect to the server: %v", err)
	}
	server := own.ConnectedServerId()
	own.Close()
	// strayReaches dials address the way a leftover client does and answers how many of its five
	// dials, 200 ms apart, reached this server.
	strayReaches := func(t *testing.T, address string) int {
		reached := 0
		for range 5 {
			if nc, err := ConnectSeed(t, "nats://"+address, ""); err == nil {
				if nc.ConnectedServerId() == server {
					reached++
				}
				nc.Close()
			}
			time.Sleep(200 * time.Millisecond)
		}
		return reached
	}
	hold := StartHandshakeHold(t, uri)
	listeners := []struct {
		name    string
		address string
	}{
		{"a handshake hold's proxy", urlHost(t, hold.URL())},
		{"the handshake hold's own relay", hold.listener.Addr().String()},
		{"a gate", urlHost(t, StartGate(t, srv).URL())},
		{"a relay that leaves a subject unanswered", urlHost(t, StartUnansweredRelayOn(t, uri, "loopback.unanswered").URL())},
	}
	for _, listener := range listeners {
		t.Run(listener.name, func(t *testing.T) {
			if reached := strayReaches(t, listener.address); reached != 5 {
				t.Fatalf("control: the client reached the server at %s, %s, on %d of 5 dials, so it cannot be used to check isolation", listener.address, listener.name, reached)
			}
			_, port, err := net.SplitHostPort(listener.address)
			if err != nil {
				t.Fatalf("read the port of %q: %v", listener.address, err)
			}
			shared := net.JoinHostPort("127.0.0.1", port)
			if reached := strayReaches(t, shared); reached != 0 {
				t.Fatalf("a client dialing %s, the port of %s at %s, reached the server on %d of 5 dials", shared, listener.name, listener.address, reached)
			}
		})
	}
}

// urlHost is the host and port of the NATS URL uri.
func urlHost(t *testing.T, uri string) string {
	t.Helper()
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Host == "" {
		t.Fatalf("parse the NATS URL %q: %v", uri, err)
	}
	return parsed.Host
}
