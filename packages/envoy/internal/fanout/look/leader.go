package look

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Leadership is one lead of a stream: the server that leads it and since when, in nanoseconds since
// 1970, so a server that lost the lead and took it back has another one.
type Leadership struct {
	Server string
	Since  int64
}

// StreamLeader reads from a stream's leader what logread's Info leaves out.
type StreamLeader struct {
	js     jetstream.JetStream
	stream string
}

// NewStreamLeader reads the leader of an existing stream.
func NewStreamLeader(js jetstream.JetStream, stream string) *StreamLeader {
	return &StreamLeader{js: js, stream: stream}
}

// Leader names the stream's present lead; a server that runs alone has the zero one.
func (s *StreamLeader) Leader(ctx context.Context) (Leadership, error) {
	stream, err := s.js.Stream(ctx, s.stream)
	if err != nil {
		return Leadership{}, err
	}
	cluster := stream.CachedInfo().Cluster
	if cluster == nil {
		return Leadership{}, nil
	}
	if cluster.Leader == "" {
		return Leadership{}, fmt.Errorf("look: %s names no leader", s.stream)
	}
	led := Leadership{Server: cluster.Leader}
	if cluster.LeaderSince != nil {
		led.Since = cluster.LeaderSince.UnixNano()
	}
	return led, nil
}

// AnyEntry says whether a list, an end or a handover of any session stands in the stream.
func (s *StreamLeader) AnyEntry(ctx context.Context) (bool, error) {
	reads, err := bus.JetStreamOn(s.js.Conn())
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.js.Options().DefaultTimeout)
	defer cancel()
	_, err = reads.GetLastMsg(s.stream, native.SessionListPrefix+">", nats.Context(ctx))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return false, nil
	}
	return err == nil, err
}
