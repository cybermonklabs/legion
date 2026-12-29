package delivery

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestDispatchDurablesMoveToThreeCopiesWhenAStartRaisesTheStream(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	urls := cluster.URLs()
	bustest.ProvisionStream(t, urls, testnatsstream.Settings{Replicas: 1})
	client, err := bus.Connect(urls)
	if err != nil {
		t.Fatalf("connect NATS: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	js := client.JS()
	for _, config := range []natsgo.ConsumerConfig{deliveryConsumerConfig(tuningFor(t)), jobConsumerConfig(tuningFor(t))} {
		if _, err := js.AddConsumer(bus.Stream, &config); err != nil {
			t.Fatalf("create durable %s: %v", config.Durable, err)
		}
	}

	bustest.ProvisionStream(t, urls, testnatsstream.Settings{Replicas: 3})

	for _, durable := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable} {
		testnats.AwaitConsumerCopies(t, js, bus.Stream, durable, 3)
	}
}
