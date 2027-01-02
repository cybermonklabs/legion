package parttest

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ConnectOwning connects as the listener's main connection does, which makes the notification stream.
func ConnectOwning(t *testing.T, uri string, opts ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{uri}, append([]bus.ConnectOption{bus.WithReplicas(1)}, opts...)...)
	if err != nil {
		t.Fatalf("connect the listener's bus: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	return client
}

// OwningClient is ConnectOwning on a server of the test's own.
func OwningClient(t *testing.T) *bus.Client {
	t.Helper()
	_, uri := testnats.Start(t)
	return ConnectOwning(t, uri)
}

// ConnectOn connects with the bus's own bounds, and makes nothing on the server.
func ConnectOn(t *testing.T, uri string, logger *logging.Logger) *bus.Client {
	t.Helper()
	client, err := bus.Connect([]string{uri}, bus.WithName("start-replaced"), bus.WithLogger(logger.Slog()))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

// ReplaceConnection closes the client's connection, and returns once the client has another and has run
// its reconnect hooks.
func ReplaceConnection(t *testing.T, client *bus.Client) {
	t.Helper()
	closed, hooked := client.Connection(), client.HookedConnectionEvents()
	closed.Close()
	testwait.Until(t, "the client to replace its closed connection and run its reconnect hooks", func() (string, bool) {
		current, runs := client.ConnectedConn(), client.HookedConnectionEvents()
		return fmt.Sprintf("%p after hook run %d", current, runs), current != nil && current != closed && runs > hooked
	})
}
