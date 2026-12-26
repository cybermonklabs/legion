package main

import (
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contract"
	"github.com/sjawhar/envoy/internal/genericadapter"
)

func main() {
	var js nats.JetStreamContext
	var opener contract.Opener = genericadapter.Opener[int]{JS: js}
	opener.Open("envoy_b")
}
