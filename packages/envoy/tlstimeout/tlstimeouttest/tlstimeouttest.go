// Package tlstimeouttest is the peer a test of a TLS handshake timeout dials: a TCP listener that
// takes every connection and never answers a TLS ClientHello, so a Go client whose transport sets
// a TLSHandshakeTimeout fails with net/http's own `net/http: TLS handshake timeout`, and curl waits
// for its --max-time (Silent, SilentDial). It also holds the TestMain body that keeps the Go probe
// of such a timeout's record off the network (RunBehindAClosingProxy). It is one body for both
// modules: packages/daemon imports it through its replace of packages/envoy, as it imports clitest.
package tlstimeouttest

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testport/testloopback"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Silent is the host and port of a listener at a loopback address of its own
// (testloopback.ListenLoopback) that accepts every connection, reads and drops whatever the client
// sends, a ClientHello among it, and writes nothing back. It closes the listener and every
// connection it took when the test ends.
func Silent(t testing.TB) string {
	t.Helper()
	listener, err := testloopback.ListenLoopback()
	if err != nil {
		t.Fatalf("tlstimeouttest: listen for a peer that never answers: %v", err)
	}
	var (
		mu    sync.Mutex
		taken []net.Conn
		done  bool
	)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			if done {
				mu.Unlock()
				_ = conn.Close()
				return
			}
			taken = append(taken, conn)
			mu.Unlock()
			go func() { _, _ = io.Copy(io.Discard, conn) }()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		done = true
		for _, conn := range taken {
			_ = conn.Close()
		}
	})
	return listener.Addr().String()
}

// SilentDial is a dial of host, a peer that never answers TLS (Silent), whatever address the
// transport asks for.
func SilentDial(host string) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, host)
	}
}

// RunBehindAClosingProxy runs m and answers the status its TestMain exits with
// (`func TestMain(m *testing.M) { os.Exit(tlstimeouttest.RunBehindAClosingProxy(m)) }`), and it
// governs every test in the package's binary: it keeps the Go probe of a TLS handshake timeout's
// record off the network. On a timeout the record GETs https://<host>/ itself, on a transport of
// its own whose Proxy is http.ProxyFromEnvironment (tlstimeout's probeGo), so for a call to a host
// on the network it would GET that host's real https://<host>/. So before any test runs,
// HTTPS_PROXY and https_proxy name a proxy of the binary's own, at a loopback address of its own
// (testloopback.ListenLoopback), that closes each connection it takes at once, and NO_PROXY and
// no_proxy, which a pod sets, are unset, so no entry of theirs sends the probe around that proxy.
// It is a TestMain's and not a test's because http.ProxyFromEnvironment reads the environment once
// in a process, at its first call, so a test's t.Setenv comes too late; and as a TestMain has no
// *testing.T, it sets them with os.Setenv and os.Unsetenv (fixtureenv.Unset says why).
// http.ProxyFromEnvironment never proxies a request to localhost or a loopback address, so the
// package's local fakes, each at a loopback address, are reached directly as before.
func RunBehindAClosingProxy(m *testing.M) int {
	proxy, err := testloopback.ListenLoopback()
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen for the proxy that keeps the tests off the network:", err)
		return 1
	}
	defer proxy.Close()
	go closeEach(proxy)
	for _, name := range []string{"HTTPS_PROXY", "https_proxy"} {
		if err := os.Setenv(name, "http://"+proxy.Addr().String()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		if err := os.Unsetenv(name); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return testwait.Run(m)
}

// closeEach closes each connection listener takes, at once, until the listener is closed.
func closeEach(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		_ = conn.Close()
	}
}
