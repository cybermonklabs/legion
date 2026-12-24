package delivery

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	urls := cluster.URLs()
	bustest.ProvisionStream(t, urls, testnatsstream.Settings{Replicas: 1})
	client, err := bus.Connect(urls)
	if err != nil {
		t.Fatalf("connect NATS: %v", err)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	start := func(replicas int) *bus.Client {
		t.Helper()
		client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(replicas))
		if err != nil {
			t.Fatalf("start the stream at %d copies: %v", replicas, err)
		}
		t.Cleanup(func() { bustest.Close(t, client) })
		return client
=======
	testnats.Provisioned(t, cluster.URL(), testnats.WithReplicas(1), testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect(cluster.URLs())
	if err != nil {
		t.Fatalf("connect to the one-copy stream: %v", err)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	t.Cleanup(func() { bustest.Close(t, client) })
	js := client.JS()
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	js := start(1).JS()
=======
	t.Cleanup(client.Close)
	js := client.JS()
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	for _, config := range []natsgo.ConsumerConfig{deliveryConsumerConfig(tuningFor(t)), jobConsumerConfig(tuningFor(t))} {
		if _, err := js.AddConsumer(bus.Stream, &config); err != nil {
			t.Fatalf("create durable %s: %v", config.Durable, err)
		}
	}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	bustest.ProvisionStream(t, urls, testnatsstream.Settings{Replicas: 3})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	// Any member can become the metadata leader and must be able to place all three copies, which
	// it can: StartCluster returned once every member held every member's JetStream statistics
	// (testnats.Cluster.AwaitReady, which runs AwaitStatistics).
	start(3)
=======
	// Any member can become the metadata leader and must be able to place all three copies, which
	// it can: StartCluster returned once every member held every member's JetStream statistics
	// (testnats.Cluster.AwaitReady, which runs AwaitStatistics).
	testnats.Provisioned(t, cluster.URL(), testnats.WithReplicas(3), testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

	for _, durable := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable} {
		testnats.AwaitConsumerCopies(t, js, bus.Stream, durable, 3)
	}
}
