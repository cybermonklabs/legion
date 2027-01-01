package look

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/logread"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Leadership is one lead of a stream.
type Leadership = logread.Lead

// StreamLeader reads from a stream's leader what logread's Info leaves out. Each read ends at the client's own
// limit, so that one lost answer does not use up the time of a whole look.
type StreamLeader struct {
	js     jetstream.JetStream
	stream string
}

// NewStreamLeader reads the leader of an existing stream.
func NewStreamLeader(js jetstream.JetStream, stream string) *StreamLeader {
	return &StreamLeader{js: js, stream: stream}
}

// Leader names the stream's present lead.
func (s *StreamLeader) Leader(ctx context.Context) (Leadership, error) {
	info, err := s.Info(ctx)
	return info.Lead, err
}

// AnyEntry says whether a list, an end or a handover of any session stands in the stream.
func (s *StreamLeader) AnyEntry(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, s.js.Options().DefaultTimeout)
	defer cancel()
	_, err := s.Newest(ctx, native.SessionListPrefix+">")
	if errors.Is(err, nats.ErrMsgNotFound) {
		return false, nil
	}
	return err == nil, err
}
