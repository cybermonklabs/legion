package bus

import (
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/nats-io/nats.go"
)

func readStreamServed(js nats.JetStreamContext, stream string) error {
	_, err := js.StreamInfo(stream)
	return err
}

func keepStream(js nats.JetStreamContext) error {
	err := readStreamServed(js, "STREAM")
	eventline.APIError("keepStream", "STREAM.INFO", err)
	return err
}

func gate(js nats.JetStreamContext) error {
	return readStreamServed(js, "STREAM")
}
