package copywrite

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
)

// present asks over the connection that js has at each request, since a writer outlives its connections. A
// connection that has closed gives no answer, and the next one may give it. It has the reads that Mailboxes
// needs, and another method panics.
type present struct {
	nats.JetStreamContext
	js     jetstream.JetStream
	prefix string
}

func (p present) reads() (nats.JetStreamContext, error) {
	return bus.JetStreamOn(p.js.Conn(), nats.APIPrefix(p.prefix))
}

func (p present) GetMsg(stream string, seq uint64, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	return onPresent(p, func(reads nats.JetStreamContext) (*nats.RawStreamMsg, error) {
		return reads.GetMsg(stream, seq, opts...)
	})
}

func (p present) GetLastMsg(stream, subject string, opts ...nats.JSOpt) (*nats.RawStreamMsg, error) {
	return onPresent(p, func(reads nats.JetStreamContext) (*nats.RawStreamMsg, error) {
		return reads.GetLastMsg(stream, subject, opts...)
	})
}

func (p present) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return onPresent(p, func(nats.JetStreamContext) (*nats.Msg, error) {
		return p.js.Conn().RequestWithContext(ctx, subject, data)
	})
}

func onPresent[T any](p present, ask func(nats.JetStreamContext) (*T, error)) (*T, error) {
	reads, err := p.reads()
	if err != nil {
		return nil, err
	}
	answer, err := ask(reads)
	if errors.Is(err, nats.ErrConnectionClosed) {
		return nil, fmt.Errorf("the connection closed before its answer: %w", nats.ErrDisconnected)
	}
	return answer, err
}
