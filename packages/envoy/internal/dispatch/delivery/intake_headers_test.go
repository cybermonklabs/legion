package delivery

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/addressedtest"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func TestThePushIntakesHandleStoredHeaders(t *testing.T) {
	t.Parallel()
	for _, consumer := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable, bus.DispatchLegionStateDurable} {
		t.Run(consumer, func(t *testing.T) {
			t.Parallel()
			addressedtest.Reader(t, natsgrant.Dispatch("example-reader", natslayout.StoreAccountWords()), consumer, func(client *bus.Client, handler nats.MsgHandler) (func(), error) {
				config := nats.ConsumerConfig{Durable: consumer, DeliverSubject: client.Connection().NewInbox(), FilterSubject: "notifications.legion.example.state", AckPolicy: nats.AckExplicitPolicy}
				if _, err := client.JS().AddConsumer(bus.Stream, &config); err != nil {
					return nil, err
				}
				sub, err := subscribeDurable(client, config, config.DeliverSubject, handler)
				return func() { _ = sub.Unsubscribe() }, err
			})
		})
	}
}
