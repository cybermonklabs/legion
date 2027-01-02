package delivery

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func TestThePushIntakesHandleStoredHeaders(t *testing.T) {
	t.Parallel()
	for _, consumer := range []string{consumernames.DispatchDeliveryDurable, consumernames.DispatchJobDurable, envoybustest.DispatchLegionStateDurable} {
		t.Run(consumer, func(t *testing.T) {
			t.Parallel()
			envoybustest.AddressedReader(t, natsgrant.Dispatch("example-reader", natslayout.StoreAccountWords()), consumer, func(client *envoybustest.Client, handler nats.MsgHandler) (func(), error) {
				config := jetstream.ConsumerConfig{Durable: consumer, DeliverSubject: client.Connection().NewInbox(), FilterSubject: "notifications.legion.example.state", AckPolicy: jetstream.AckExplicitPolicy}
				if _, err := addDurable(testwait.Context(t), client, config); err != nil {
					return nil, err
				}
				sub, err := subscribeDurable(client, config, config.DeliverSubject, handler)
				return func() { _ = sub.Unsubscribe() }, err
			})
		})
	}
}
