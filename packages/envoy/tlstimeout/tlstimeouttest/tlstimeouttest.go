package tlstimeouttest

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func Silent(t testing.TB) string {
	t.Helper()
	listener, err := testport.ListenLoopback()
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

func SilentDial(host string) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, host)
	}
}

func RunBehindAClosingProxy(m *testing.M) int {
	proxy, err := testport.ListenLoopback()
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

func closeEach(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		_ = conn.Close()
	}
}
