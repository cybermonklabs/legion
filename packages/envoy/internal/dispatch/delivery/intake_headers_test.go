package delivery

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestThePushIntakesHandleStoredHeaders(t *testing.T) {
	t.Parallel()
	for _, consumer := range []string{consumernames.DispatchDeliveryDurable, consumernames.DispatchJobDurable, envoybustest.DispatchLegionStateDurable} {
		t.Run(consumer, func(t *testing.T) {
			t.Parallel()
			envoybustest.AddressedReader(t, natsgrant.Dispatch("example-reader", natslayout.StoreAccountWords()), consumer, func(client *envoybustest.Client, handler nats.MsgHandler) (func(), error) {
				config := nats.ConsumerConfig{Durable: consumer, DeliverSubject: client.Connection().NewInbox(), FilterSubject: "notifications.legion.example.state", AckPolicy: nats.AckExplicitPolicy}
				if _, err := client.JS().AddConsumer(testnatsstream.NotificationsStream, &config); err != nil {
					return nil, err
				}
				sub, err := subscribeDurable(client, config, config.DeliverSubject, handler)
				return func() { _ = sub.Unsubscribe() }, err
			})
		})
	}
}
