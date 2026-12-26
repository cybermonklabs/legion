package main

import (
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/adapter"
	"github.com/sjawhar/envoy/internal/constrainedconsumer"
)

func main() {
	var js nats.JetStreamContext
	constrainedconsumer.RunAs[adapter.Opener](adapter.Opener{JS: js})
}
