// Command listener is one of the programs of the census's -jsapi test module whose module path is
// Envoy's: it builds internal/store, internal/cistore and internal/bus.
package main

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/nats-io/nats.go"
)

func main() {
	js, err := (&nats.Conn{}).JetStream()
	if err != nil {
		panic(err)
	}
	store.Run(bus.KeyValue{JS: js})
	cistore.Run(&cistore.Store{KV: bus.KeyValue{JS: js}})
}
