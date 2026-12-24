//go:build natslive

package publish

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// registered is the coordinator the registry holds for conn, nil for none.
func registered(conn *nats.Conn) *coordinator {
	connections.Lock()
	defer connections.Unlock()
	return connections.calls[conn]
}

// The registry releases a connection's coordinator at the connection's close, however it closes:
// its owner's Close, also under NoCallbacksAfterClientClose, which skips the closed handler, and
// after its owner replaced the closed handler, as internal/bus does on a connection it discards;
// its owner's Drain, which ends in that Close; and nats.go's own close when its server goes away.
// The owner's closed handler is its own, and still runs. Catches: a registry released only from
// the connection's closed handler, which a close with callbacks off or after a replacement never
// runs, so the closed connection and its coordinator stay in the process-wide map for good.
func TestTheRegistryReleasesTheCoordinatorAtEveryClose(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		options []nats.Option
		close   func(t *testing.T, server *testnats.Server, conn *nats.Conn)
		hook    bool
	}{
		{"the owner's Close", nil, func(_ *testing.T, _ *testnats.Server, conn *nats.Conn) { conn.Close() }, true},
		{"the owner's Close with callbacks off", []nats.Option{nats.NoCallbacksAfterClientClose()},
			func(_ *testing.T, _ *testnats.Server, conn *nats.Conn) { conn.Close() }, false},
		{"the owner's Close after it replaced the closed handler", nil, func(_ *testing.T, _ *testnats.Server, conn *nats.Conn) {
			conn.SetClosedHandler(nil)
			conn.Close()
		}, false},
		{"the owner's Drain with callbacks off", []nats.Option{nats.NoCallbacksAfterClientClose()}, func(t *testing.T, _ *testnats.Server, conn *nats.Conn) {
			if err := conn.Drain(); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"the server's end", []nats.Option{nats.NoReconnect()}, func(t *testing.T, server *testnats.Server, _ *nats.Conn) { server.Stop(t) }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			server, uri := testnats.Start(t)
			hooked := make(chan struct{})
			conn, err := nats.Connect(uri, append(c.options, nats.Name("publish-"+t.Name()), nats.ClosedHandler(func(*nats.Conn) { close(hooked) }))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			if _, err := New(conn, Options{}); err != nil {
				t.Fatal(err)
			}
			if registered(conn) == nil {
				t.Fatal("New registered no coordinator for an open connection")
			}
			c.close(t, server, conn)
			testwait.Until(t, "the registry to release the connection's coordinator after "+c.name, func() (struct{}, bool) {
				return struct{}{}, registered(conn) == nil
			})
			if c.hook {
				testwait.Receive(t, "the owner's closed handler", hooked)
			}
		})
	}
}

// A connection closed before New is never registered, and its publisher begins nothing. Catches:
// a registry that stores a connection whose close came before the coordinator could watch it, and
// so is never released.
func TestNewRegistersNoClosedConnection(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn, err := nats.Connect(uri, nats.Name("publish-"+t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	closed, err := New(conn, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if registered(conn) != nil {
		t.Fatal("New registered an already-closed connection")
	}
	if _, err := closed.calls.begin(testwait.Context(t), "closed", func() {}); err == nil {
		t.Fatal("the closed connection began a publication")
	}
}

// A connection that reconnects is the same connection: its coordinator stays registered, and a
// publisher made after the reconnect shares it. Catches: a registry released at a reconnect, after
// which a second coordinator on the connection would take the error handler and lose the first
// one's subject ordering.
func TestTheRegistryKeepsTheCoordinatorOfAConnectionThatReconnects(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn, err := nats.Connect(uri, nats.Name("publish-"+t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	first, err := New(conn, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the connection to reconnect", func() (struct{}, bool) {
		return struct{}{}, conn.Stats().Reconnects == 1 && conn.IsConnected()
	})
	if registered(conn) != first.calls {
		t.Fatal("the registry released the coordinator of a connection that reconnected")
	}
	second, err := New(conn, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if second.calls != first.calls {
		t.Fatal("a publisher made after the reconnect has a coordinator of its own")
	}
}
