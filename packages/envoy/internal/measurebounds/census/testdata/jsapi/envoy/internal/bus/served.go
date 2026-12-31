package bus

import (
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/eventline"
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
