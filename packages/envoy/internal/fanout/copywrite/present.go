package copywrite

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

type entryReads interface {
	messageAt(ctx context.Context, stream string, seq uint64) (*jetstream.RawStreamMsg, error)
	newestMessage(ctx context.Context, stream, filter string) (*jetstream.RawStreamMsg, error)
}

// present asks over the connection that js has at each request, since a writer outlives its connections. A
// connection that has closed gives no answer, and the next one may give it.
type present struct {
	js jetstream.JetStream
}

func (p present) api() bus.JetStreamAPI {
	return bus.JetStreamAPI{Requests: p, Prefix: p.js.Options().APIPrefix}
}

func (p present) messageAt(ctx context.Context, stream string, seq uint64) (*jetstream.RawStreamMsg, error) {
	return bus.MessageAt(ctx, p.api(), stream, seq)
}

func (p present) newestMessage(ctx context.Context, stream, filter string) (*jetstream.RawStreamMsg, error) {
	return bus.NewestMessage(ctx, p.api(), stream, filter)
}

func (p present) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	answer, err := p.js.Conn().RequestWithContext(ctx, subject, data)
	if errors.Is(err, nats.ErrConnectionClosed) {
		return nil, fmt.Errorf("the connection closed before its answer: %w", nats.ErrDisconnected)
	}
	return answer, err
}
