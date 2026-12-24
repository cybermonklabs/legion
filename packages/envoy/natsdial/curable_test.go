//go:build natslive

package natsdial

import (
	"bufio"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A pass dials again only after a failure a later dial can cure: its bound, a lookup's failure, a
// failed call of the system's on the socket, the server's close and a time out. A TLS failure is
// never cured, an EOF beneath it included, and nor is a refusal the server sent, an error of the
// client's own, a URL nats.go cannot read, a protocol error or the caller's end: each of them the
// next dial meets again.
func TestOnlyAFailureADialCanCureIsDialledAgain(t *testing.T) {
	t.Parallel()
	dial := func(err error) error { return &net.OpError{Op: "dial", Net: "tcp", Err: err} }
	read := func(err error) error { return &net.OpError{Op: "read", Net: "tcp", Err: err} }
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"the dial's bound", ErrBound, true},
		{"a refusal of the TCP connection", errors.Join(dial(os.NewSyscallError("connect", syscall.ECONNREFUSED)), nats.ErrNoServers), true},
		{"a reset", read(os.NewSyscallError("read", syscall.ECONNRESET)), true},
		{"an unreachable network", dial(os.NewSyscallError("connect", syscall.ENETUNREACH)), true},
		{"a lookup's failure", dial(&net.DNSError{Err: "no such host", Name: "nats.natsdial.test", IsNotFound: true}), true},
		{"the server's close", io.EOF, true},
		{"a close in the middle of a line", io.ErrUnexpectedEOF, true},
		{"a time out", read(os.ErrDeadlineExceeded), true},
		{"a refused credential", nats.ErrAuthorization, false},
		{"an expired credential", nats.ErrAuthExpired, false},
		{"a TLS failure", fmt.Errorf("%w: %w", nats.ErrTLS, x509.UnknownAuthorityError{}), false},
		{"a close after the TLS handshake", fmt.Errorf("%w: connection closed by remote after TLS handshake: %w", nats.ErrTLS, io.EOF), false},
		{"a URL nats.go cannot read", &url.Error{Op: "parse", URL: "nats://user:pa/ss@host", Err: errors.New("invalid port")}, false},
		{"websocket and plain URLs mixed", nats.ErrMixingWebsocketSchemes, false},
		{"a protocol error", errors.New("nats: expected 'PONG', got 'HELLO'"), false},
		{"no INFO first", nats.ErrNoInfoReceived, false},
		{"the caller's end", context.Canceled, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := curable(tc.err); got != tc.want {
				t.Errorf("curable(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}

type reconnectRaceDialer struct {
	dials   int
	client  net.Conn
	second  net.Conn
	reached chan context.Context
	release <-chan struct{}
}

func (d *reconnectRaceDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d.dials++
	if d.dials == 1 {
		return d.client, nil
	}
	if d.reached != nil {
		d.reached <- ctx
	}
	if d.release != nil {
		<-d.release
	}
	if d.second != nil {
		return d.second, nil
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, network, address)
}

type readSignalConn struct {
	net.Conn
	once    sync.Once
	reading chan struct{}

	mu        sync.Mutex
	deadlines []string
}

func (c *readSignalConn) Read(p []byte) (int, error) {
	c.once.Do(func() { close(c.reading) })
	return c.Conn.Read(p)
}

func (c *readSignalConn) SetDeadline(at time.Time) error {
	c.record("SetDeadline", at)
	return c.Conn.SetDeadline(at)
}

func (c *readSignalConn) SetReadDeadline(at time.Time) error {
	c.record("SetReadDeadline", at)
	return c.Conn.SetReadDeadline(at)
}

func (c *readSignalConn) SetWriteDeadline(at time.Time) error {
	c.record("SetWriteDeadline", at)
	return c.Conn.SetWriteDeadline(at)
}

func (c *readSignalConn) record(call string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadlines = append(c.deadlines, fmt.Sprintf("%s(%s)", call, at.Format(time.RFC3339Nano)))
}

func (c *readSignalConn) recorded() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.deadlines)
}

func serveInitialHandshake(server net.Conn) {
	_, _ = io.WriteString(server, "INFO {\"server_id\":\"RACE\",\"version\":\"2.15.4\",\"proto\":1,\"max_payload\":1048576}\r\n")
	reader := bufio.NewReader(server)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		if line == "PING\r\n" {
			break
		}
	}
	_, _ = io.WriteString(server, "PONG\r\n")
	_, _ = io.Copy(io.Discard, server)
}

func TestConnectedCallbackForceReconnectKeepsTheDialInFlightBounded(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	t.Run("dial in flight across initial cleanup", func(t *testing.T) {
		t.Parallel()
		_, url := testnats.StartConfig(t, "", nil, true)
		fake := clocktest.New(t0)
		base, cancel := fake.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		dialRelease := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(dialRelease) }) }
		defer release()
		client, server := net.Pipe()
		t.Cleanup(func() { _ = server.Close() })
		first := make(chan struct{}, 1)
		dialer := &reconnectRaceDialer{client: client, reached: make(chan context.Context, 1), release: dialRelease}
		a := &attempt{ctx: base, clock: fake, bound: time.Minute, resolver: net.DefaultResolver, dialer: dialer}
		opts := nats.GetDefaultOptions()
		opts.Servers = []string{url}
		opts.NoRandomize = true
		opts.SkipHostLookup = true
		opts.CustomDialer = a
		opts.ReconnectWait = time.Hour
		opts.ReconnectJitter, opts.ReconnectJitterTLS = 0, 0
		opts.ConnectedCB = func(conn *nats.Conn) {
			first <- struct{}{}
			_ = conn.ForceReconnect()
		}
		go serveInitialHandshake(server)
		conn, err := a.connect(opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		testwait.Receive(t, "the connected callback", first)
		reconnectContext := testwait.Receive(t, "the callback's reconnect dial", dialer.reached)
		a.keep()
		cancel()
		if err := reconnectContext.Err(); err != nil {
			t.Fatalf("initial dial cleanup cancelled the callback's reconnect: %v", err)
		}
		release()
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("the callback's reconnect did not survive handoff: %v", err)
		}
		if armed := fake.Armed(); len(armed) != 0 {
			t.Fatalf("the completed reconnect still has handshake bounds armed: %v", armed)
		}
	})

	t.Run("handshake in flight across initial cleanup", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(t0)
		bound := time.Minute
		base, cancel := fake.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		client1, server1 := net.Pipe()
		t.Cleanup(func() { _ = server1.Close() })
		client2, server2 := net.Pipe()
		t.Cleanup(func() { _ = server2.Close() })
		reading := make(chan struct{})
		first := make(chan struct{}, 1)
		errs := make(chan error, 16)
		second := &readSignalConn{Conn: client2, reading: reading}
		dialer := &reconnectRaceDialer{client: client1, second: second}
		a := &attempt{ctx: base, clock: fake, bound: bound, resolver: net.DefaultResolver, dialer: dialer}
		opts := nats.GetDefaultOptions()
		opts.Servers = []string{"nats://127.0.0.1:4222"}
		opts.NoRandomize = true
		opts.SkipHostLookup = true
		opts.CustomDialer = a
		opts.ReconnectWait = time.Hour
		opts.ReconnectJitter, opts.ReconnectJitterTLS = 0, 0
		opts.ReconnectErrCB = func(_ *nats.Conn, err error) { errs <- err }
		opts.ConnectedCB = func(conn *nats.Conn) {
			first <- struct{}{}
			_ = conn.ForceReconnect()
		}
		go serveInitialHandshake(server1)
		conn, err := a.connect(opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		testwait.Receive(t, "the connected callback", first)
		testwait.Receive(t, "the callback reconnect handshake's first read, once nats.go has set its deadlines", reading)
		a.keep()
		cancel()
		if set := second.recorded(); len(set) != 0 {
			t.Errorf("deadlines reached the callback reconnect's socket during its handshake: %v; want none, so that only the injected clock ends it", set)
		}
		fake.AwaitArmedAt(t, "the callback reconnect handshake bound", t0.Add(bound))
		fake.Advance(bound)
		if err := testwait.Receive(t, "the callback reconnect's injected bound error", errs); !errors.Is(err, ErrBound) {
			t.Fatalf("callback reconnect returned %v, want ErrBound", err)
		}
	})
}
