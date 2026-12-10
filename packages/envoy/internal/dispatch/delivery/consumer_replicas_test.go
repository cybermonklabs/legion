package delivery

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Dispatch's two durables, created with the policy their intakes stamp on them (which sets no
// replica count), follow the stream when the provisioning step raises it from one copy to the
// deployment's three: a durable left on one copy would lose its place with that one server. The
// table is applied at one copy first (testnats.Provisioned, testnats.WithReplicas), the durables
// are made on it through a client that makes no store, and the table is then applied again at
// three copies, which raises every store's copies.
func TestDispatchDurablesMoveToThreeCopiesWhenTheProvisioningRaisesTheStream(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	testnats.Provisioned(t, cluster.URL(), testnats.WithReplicas(1), testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect(cluster.URLs())
	if err != nil {
		t.Fatalf("connect to the one-copy stream: %v", err)
	}
	t.Cleanup(client.Close)
	js := client.JS()
	for _, config := range []natsgo.ConsumerConfig{deliveryConsumerConfig(tuningFor(t)), jobConsumerConfig(tuningFor(t))} {
		if _, err := js.AddConsumer(bus.Stream, &config); err != nil {
			t.Fatalf("create durable %s: %v", config.Durable, err)
		}
	}

	// Any member can become the metadata leader and must be able to place all three copies, which
	// it can: StartCluster returned once every member held every member's JetStream statistics
	// (testnats.Cluster.AwaitReady, which runs AwaitStatistics).
	testnats.Provisioned(t, cluster.URL(), testnats.WithReplicas(3), testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))

	for _, durable := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable} {
		testnats.AwaitConsumerCopies(t, js, bus.Stream, durable, 3)
	}
}
