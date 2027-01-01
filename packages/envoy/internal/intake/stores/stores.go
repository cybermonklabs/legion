package stores

import (
	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const Copies = topology.IntakeCopies

type Store struct {
	Stream    *nats.StreamConfig
	Consumers []nats.ConsumerConfig
	Object    *nats.ObjectStoreConfig
}

func Declared(copies int) []Store {
	rows := topology.Intake(copies)
	stores := make([]Store, len(rows))
	for i, row := range rows {
		store := Store{Stream: row.Stream, Object: row.Object}
		for _, consumer := range row.Consumers {
			store.Consumers = append(store.Consumers, consumer.Config)
		}
		stores[i] = store
	}
	return stores
}
