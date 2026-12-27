package main

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/siterecord"
	"github.com/sjawhar/envoy/internal/tagged"
)

type opener interface {
	Open(bucket string) error
}

func main() {
	var js nats.JetStreamContext
	twice(js)
	bus.EnsureKeyValue(context.Background(), js, &nats.KeyValueConfig{Bucket: "envoy_b"})
	var o opener = bus.Opener{JS: js}
	o.Open("envoy_o")
	siterecord.Record(js)
	tagged.Read(js)
}

func twice(js nats.JetStreamContext) {
	js.StreamInfo("T")
	js.StreamInfo("T")
}
