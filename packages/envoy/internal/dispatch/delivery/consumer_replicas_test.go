package delivery

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestDispatchDurablesMoveToThreeCopiesWhenAStartRaisesTheStream(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	urls := cluster.URLs()
	envoybustest.ProvisionStream(t, urls, testnatsstream.Settings{Replicas: 1})
	client, err := envoybustest.Connect(urls)
	if err != nil {
		t.Fatalf("connect NATS: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	js := client.JS()
	for _, config := range []natsgo.ConsumerConfig{deliveryConsumerConfig(tuningFor(t)), jobConsumerConfig(tuningFor(t))} {
		if _, err := js.AddConsumer(testnatsstream.NotificationsStream, &config); err != nil {
			t.Fatalf("create durable %s: %v", config.Durable, err)
		}
	}

	envoybustest.ProvisionStream(t, urls, testnatsstream.Settings{Replicas: 3})

	for _, durable := range []string{consumernames.DispatchDeliveryDurable, consumernames.DispatchJobDurable} {
		testnats.AwaitConsumerCopies(t, js, testnatsstream.NotificationsStream, durable, 3)
	}
}
