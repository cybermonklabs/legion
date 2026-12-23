//go:build natslive

package publish

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCoordinatorCloseRemovesTheRegistryBeforeTheCallersHook(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn, err := nats.Connect(uri)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	held, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	conn.SetClosedHandler(func(*nats.Conn) { close(held); <-release })
	_, err = New(conn, Options{})
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	testwait.Receive(t, "the caller's close hook", held)
	connections.Lock()
	registered := connections.calls[conn] != nil
	connections.Unlock()
	if registered {
		t.Fatal("the closed connection remained in the coordinator registry")
	}
	closed, err := New(conn, Options{})
	if err != nil {
		t.Fatal(err)
	}
	connections.Lock()
	registered = connections.calls[conn] != nil
	connections.Unlock()
	if registered {
		t.Fatal("New registered an already-closed connection")
	}
	if _, err := closed.calls.begin(testwait.Context(t), "closed", func() {}); err == nil {
		t.Fatal("the closed connection began a publication")
	}
}
