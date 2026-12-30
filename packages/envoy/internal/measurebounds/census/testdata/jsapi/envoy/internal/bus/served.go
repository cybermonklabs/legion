package bus

import (
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/eventline"
)

func readServedStream(js nats.JetStreamContext, stream string) error {
	_, err := js.StreamInfo(stream)
	return err
}

func keepStream(js nats.JetStreamContext) error {
	err := readServedStream(js, "STREAM")
	eventline.APIError("keepStream", "STREAM.INFO", err)
	return err
}

func gate(js nats.JetStreamContext) error {
	return readServedStream(js, "STREAM")
}
