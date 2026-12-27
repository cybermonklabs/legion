package main

import (
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/adapter"
	"github.com/sjawhar/envoy/internal/privateconsumer"
)

func main() {
	var js nats.JetStreamContext
	privateconsumer.Run(adapter.Opener{JS: js})
}
