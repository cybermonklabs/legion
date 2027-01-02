package parttest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// OwningClient is ConnectOwning on a server of the test's own.
func OwningClient(t *testing.T) *bus.Client {
	t.Helper()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	bustest.Fixture(client.Conn)
	return client
}
