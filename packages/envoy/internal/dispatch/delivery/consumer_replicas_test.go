package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/publishertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestDispatchDurablesMoveToThreeCopiesWhenAStartRaisesTheStream(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	urls := cluster.URLs()
	publishertest.ProvisionStream(t, urls, testnatsstream.Settings{Replicas: 1})
	client, err := publishertest.Dial(urls)
	if err != nil {
		t.Fatalf("connect NATS: %v", err)
	}
	t.Cleanup(func() { publishertest.Close(t, client) })
	for _, config := range []envoybus.ConsumerConfig{deliveryConsumerConfig(tuningFor(t)), jobConsumerConfig(tuningFor(t))} {
		config.DeliverSubject = client.DeliveryConsumer().NewInbox()
		if _, err := publishertest.AddConsumer(client, config); err != nil {
			t.Fatalf("create durable %s: %v", config.Durable, err)
		}
	}

	publishertest.ProvisionStream(t, urls, testnatsstream.Settings{Replicas: 3})

	js := cluster.JetStream(t)
	for _, durable := range []string{envoybus.DispatchDeliveryDurable, envoybus.DispatchJobDurable} {
		testnats.AwaitConsumerCopies(t, js, envoybus.Stream, durable, 3)
	}
}
