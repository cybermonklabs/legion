package main

import (
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/adapter"
	"github.com/sjawhar/envoy/internal/contract"
	"github.com/sjawhar/envoy/internal/privateconsumer"
)

func main() {
	var js nats.JetStreamContext
	var opener contract.Opener = adapter.Opener{JS: js}
	opener.Open("envoy_direct")
	privateconsumer.Run(opener)
}
