package delivery

import (
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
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
	for _, config := range []jetstream.ConsumerConfig{deliveryConsumerConfig(tuningFor(t)), olderBuildsJobConsumer()} {
		if _, err := addDurable(testwait.Context(t), client, config); err != nil {
			t.Fatalf("create durable %s: %v", config.Durable, err)
		}
	}

	envoybustest.ProvisionStream(t, urls, testnatsstream.Settings{Replicas: 3})

	for _, durable := range []string{consumernames.DispatchDeliveryDurable, consumernames.DispatchJobDurable} {
		testnats.AwaitConsumerCopies(t, js, testnatsstream.NotificationsStream, durable, 3)
	}
}
