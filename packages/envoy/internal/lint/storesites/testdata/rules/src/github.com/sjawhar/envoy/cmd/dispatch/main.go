package main

import (
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

func main() {
	var js nats.JetStreamContext
	bus.StreamExists(js)
	var w bus.Watcher
	w.Read()
}
