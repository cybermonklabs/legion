package rolestore

import (
	"context"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

type notices struct {
	js    jetstream.JetStream
	calls *nats.Conn
}

// Store names the stream that has to take the message. Without that, a stream that keeps it for a shorter
// time could acknowledge it.
func (n notices) Store(ctx context.Context, subject, id string, body []byte) error {
	stream := bus.Stream
	if strings.HasPrefix(subject, topology.KeptNoticesSubjectPrefix) {
		stream = topology.KeptNoticesStream
	}
	ctx, cancel := context.WithTimeout(ctx, storeLimit)
	defer cancel()
	_, err := n.js.PublishMsg(ctx, &nats.Msg{Subject: subject, Data: body},
		jetstream.WithMsgID(id), jetstream.WithExpectStream(stream), jetstream.WithRetryAttempts(0))
	if err != nil {
		return fmt.Errorf("store a notice on %s: %w", subject, err)
	}
	return nil
}

func (n notices) Push(_ context.Context, subject string, body []byte) error {
	return n.calls.Publish(subject, body)
}
