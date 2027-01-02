package rolestore

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

type notices struct {
	storer
	calls *nats.Conn
}

type storer interface {
	Store(ctx context.Context, subject, id string, body []byte) error
}

type log struct{ js jetstream.JetStream }

// Store names the stream that has to take the message. Without that, a stream that keeps it for a shorter
// time could acknowledge it.
func (l log) Store(ctx context.Context, subject, id string, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, storeLimit)
	defer cancel()
	stored, err := l.js.PublishMsg(ctx, &nats.Msg{Subject: subject, Data: body},
		jetstream.WithMsgID(id), jetstream.WithExpectStream(bus.Stream), jetstream.WithRetryAttempts(0))
	if err == nil {
		err = bus.RefuseCrossedAck(stored, bus.Stream, 0)
	}
	if err != nil {
		return fmt.Errorf("store a notice on %s: %w", subject, err)
	}
	return nil
}

func (n notices) Push(_ context.Context, subject string, body []byte) error {
	return n.calls.Publish(subject, body)
}
