package natsversion

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestConnectedRefusalWaitsOutAReconnect(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	disconnected := make(chan struct{})
	markDisconnected := sync.OnceFunc(func() { close(disconnected) })
	conn, err := nats.Connect(uri, nats.Name(t.Name()), nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond),
		nats.DisconnectErrHandler(func(*nats.Conn, error) { markDisconnected() }))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)

	server.Stop(t)
	testwait.Receive(t, "the connection to disconnect after its server stopped", disconnected)
	if version := conn.ConnectedServerVersion(); version != "" {
		t.Fatalf("a reconnecting connection reports version %q, want none: this test needs the reading the boot met", version)
	}

	t.Run("a reconnect within the wait reads the server it reached", func(t *testing.T) {
		ctx := testwait.Context(t)
		looked := make(chan struct{})
		looking := &lookingConn{Conn: conn, looked: func() { close(looked) }}
		answered := make(chan error, 1)
		go func() { answered <- connectedRefusal(ctx, looking, FixedReleases, Refusal) }()
		testwait.Receive(t, "ConnectedRefusal's first look at the reconnecting connection", looked)
		server.Start(t)
		if err := testwait.Receive(t, "ConnectedRefusal's answer across the reconnect", answered); err != nil {
			t.Fatalf("ConnectedRefusal across a reconnect = %v, want nil for the in-process server", err)
		}
	})

	t.Run("no reconnect within the wait is refused as a lost connection, not as a version", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
			defer cancel()
			err := connectedRefusal(ctx, &reconnectBetweenReads{}, FixedReleases, Refusal)
			if !errors.Is(err, ErrNotConnected) || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("connectedRefusal with no version = %v, want ErrNotConnected on the context deadline", err)
			}
		})
	})
}

func TestConnectedRefusalDecidesOnlyOnAVersionItRead(t *testing.T) {
	t.Parallel()
	reconnecting := &reconnectBetweenReads{version: "2.15.1"}
	if err := connectedRefusal(testwait.Context(t), reconnecting, FixedReleases, Refusal); err != nil {
		t.Fatalf("connectedRefusal over a reconnect between its reads = %v, want nil for v2.15.1", err)
	}
	if reads := reconnecting.reads(); reads < 2 {
		t.Fatalf("connectedRefusal looked at the version %d time(s), want it to look again after the empty reading", reads)
	}
}

// A connection that is closed is answered at once, with an error that says so and wraps
// nats.ErrConnectionClosed, and ConnectedRefusal's error wraps it too. The Envoy listener's start
// makes this read in its ensure of the stream (internal/bus connectedDefaultsAnUnsetCap) and tries
// a closed connection again (cmd/listener natsConnectionError), which it can only do when the
// error carries nats.go's own; an error of bare text would end the start.
func TestAClosedConnectionIsAnsweredWithNATSClosedConnectionError(t *testing.T) {
	t.Parallel()
	_, err := connectedVersion(context.Background(), closedConn{})
	if !errors.Is(err, nats.ErrConnectionClosed) || !strings.Contains(err.Error(), "closed and not connected") {
		t.Fatalf("connectedVersion of a closed connection = %v, want an error that says it is closed and wraps nats.ErrConnectionClosed", err)
	}
	if err := connectedRefusal(context.Background(), closedConn{}, FixedReleases, Refusal); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("connectedRefusal of a closed connection = %v, want an error that wraps nats.ErrConnectionClosed", err)
	}
}

type closedConn struct{}

func (closedConn) ConnectedServerVersion() string { return "" }

func (closedConn) IsClosed() bool { return true }

func TestConnectedRefusalDoesNotReadADrainingConnectionAsAVersion(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn, err := nats.Connect(uri, nats.Name(t.Name()), nats.DrainTimeout(30*time.Second))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	release := make(chan struct{})
	defer close(release)
	handling := make(chan struct{}, 1)
	if _, err := conn.Subscribe("natsversion.drain", func(*nats.Msg) {
		handling <- struct{}{}
		<-release
	}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := conn.Publish("natsversion.drain", nil); err != nil {
		t.Fatalf("publish: %v", err)
	}
	testwait.Receive(t, "the subscription's handler to start", handling)
	if err := conn.Drain(); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if !conn.IsDraining() || !conn.IsConnected() || conn.ConnectedServerVersion() != "" {
		t.Fatalf("draining %v connected %v version %q, want a draining connection that is connected for IsConnected and reports no version: this test needs that reading",
			conn.IsDraining(), conn.IsConnected(), conn.ConnectedServerVersion())
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = connectedRefusal(ctx, &lookingConn{Conn: conn, looked: cancel}, FixedReleases, Refusal)
	if !errors.Is(err, ErrNotConnected) || !errors.Is(err, context.Canceled) {
		t.Fatalf("connectedRefusal of a draining connection = %v, want ErrNotConnected after reading no version", err)
	}
}

type lookingConn struct {
	*nats.Conn
	once   sync.Once
	looked func()
}

func (c *lookingConn) ConnectedServerVersion() string {
	version := c.Conn.ConnectedServerVersion()
	if version == "" {
		c.once.Do(c.looked)
	}
	return version
}

type reconnectBetweenReads struct {
	mu      sync.Mutex
	looks   int
	version string
}

func (c *reconnectBetweenReads) ConnectedServerVersion() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.looks++
	if c.looks == 1 {
		return ""
	}
	return c.version
}

func (c *reconnectBetweenReads) IsConnected() bool { return true }

func (c *reconnectBetweenReads) IsClosed() bool { return false }

func (c *reconnectBetweenReads) reads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.looks
}
