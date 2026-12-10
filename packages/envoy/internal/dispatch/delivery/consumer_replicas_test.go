package delivery

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Dispatch's two durables, created with the policy their intakes stamp on them (which sets no
// replica count), follow the stream when a start raises it from one copy to the deployment's three:
// a durable left on one copy would lose its place with that one server.
func TestDispatchDurablesMoveToThreeCopiesWhenAStartRaisesTheStream(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	start := func(replicas int) *bus.Client {
		t.Helper()
		client, err := bustest.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(replicas))
		if err != nil {
			t.Fatalf("start the stream at %d copies: %v", replicas, err)
		}
		t.Cleanup(func() { bustest.Close(t, client) })
		return client
	}
	js := start(1).JS()
	for _, config := range []natsgo.ConsumerConfig{deliveryConsumerConfig(tuningFor(t)), jobConsumerConfig(tuningFor(t))} {
		if _, err := js.AddConsumer(bus.Stream, &config); err != nil {
			t.Fatalf("create durable %s: %v", config.Durable, err)
		}
	}

	// Any member can become the metadata leader and must be able to place all three copies, which
	// it can: StartCluster returned once every member held every member's JetStream statistics
	// (testnats.Cluster.AwaitReady, which runs AwaitStatistics).
	start(3)

	for _, durable := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable} {
		testnats.AwaitConsumerCopies(t, js, bus.Stream, durable, 3)
	}
}
