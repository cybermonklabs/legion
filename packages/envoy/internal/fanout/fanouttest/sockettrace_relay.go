//go:build unix

package fanouttest

import (
	"io"
	"net"
	"net/url"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
)

// RelaySocketTrace relays unchanged TCP bytes to target and records requests and
// their server replies. Unlike a CustomDialer option, it also observes bus dials
// without replacing the bus's severable dialer, silent-cut checks or connection
// lifecycle. Its timestamps are relay observations, not client socket times.
func RelaySocketTrace(t testing.TB, target string) (string, *SocketTrace) {
	t.Helper()
	upstream, err := url.Parse(target)
	if err != nil || upstream.Scheme != "nats" || upstream.Host == "" {
		t.Fatalf("socket trace requires a plain fixture NATS URL, got %q: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the socket trace relay: %v", err)
	}
	trace := &SocketTrace{}
	var mu sync.Mutex
	var closed bool
	connections := map[net.Conn]struct{}{}
	track := func(conn net.Conn) bool {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			_ = conn.Close()
			return false
		}
		connections[conn] = struct{}{}
		return true
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			if !track(client) {
				return
			}
			go func() {
				defer func() {
					_ = client.Close()
					mu.Lock()
					delete(connections, client)
					mu.Unlock()
				}()
				server, err := trace.Dial("tcp", upstream.Host)
				if err != nil || !track(server) {
					return
				}
				defer func() {
					_ = server.Close()
					mu.Lock()
					delete(connections, server)
					mu.Unlock()
				}()
				sent := make(chan struct{})
				go func() {
					_, _ = io.Copy(server, client)
					_ = server.Close()
					close(sent)
				}()
				_, _ = io.Copy(client, server)
				_ = client.Close()
				<-sent
			}()
		}
	}()
	t.Cleanup(func() {
		mu.Lock()
		closed = true
		_ = listener.Close()
		for conn := range connections {
			_ = conn.Close()
		}
		mu.Unlock()
	})
	endpoint := *upstream
	endpoint.Host = listener.Addr().String()
	return endpoint.String(), trace
}
