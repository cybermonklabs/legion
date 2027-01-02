package integration

import (
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
)

type testEnv struct {
	client *bus.Client
}

func setupTestEnv(t *testing.T) *testEnv {
	t.Helper()
	uri := testnats.URL(t)

	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("failed to connect bus: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)

	return &testEnv{client: client}
}
