package look

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/route"
)

// Info reads the stream's identity, bounds and settings at its leader.
func (s *StreamLeader) Info(ctx context.Context) (logread.Info, error) {
	stream, err := s.js.Stream(ctx, s.stream)
	if err != nil {
		return logread.Info{}, err
	}
	info := stream.CachedInfo()
	id := info.Config.Metadata[bus.StreamIDMetadataKey]
	if id == "" {
		return logread.Info{}, fmt.Errorf("look: %s has no %s", s.stream, bus.StreamIDMetadataKey)
	}
	return logread.Info{LogID: id, First: info.State.FirstSeq, Last: info.State.LastSeq, At: info.TimeStamp, Config: info.Config}, nil
}

// Get reads a message by its exact number at the leader, without a consumer. The message names no log.
func (s *StreamLeader) Get(ctx context.Context, seq uint64) (route.Message, error) {
	reads, err := bus.JetStreamOn(s.js.Conn())
	if err != nil {
		return route.Message{}, err
	}
	raw, err := reads.GetMsg(s.stream, seq, nats.Context(ctx))
	if err != nil {
		return route.Message{}, err
	}
	return route.Message{Seq: raw.Sequence, StoredAt: raw.Time.UnixNano(), Subject: raw.Subject, Header: raw.Header, Data: raw.Data}, nil
}

// Since reads at the leader the number and stored time of the first message stored at or after at, and
// nats.ErrMsgNotFound where there is none. It needs no right beside Get's.
func (s *StreamLeader) Since(ctx context.Context, at time.Time) (route.Message, error) {
	body, err := json.Marshal(struct {
		StartTime time.Time `json:"start_time"`
	}{at})
	if err != nil {
		return route.Message{}, err
	}
	prefix := s.js.Options().APIPrefix
	if prefix == "" {
		prefix = jetstream.DefaultAPIPrefix
	}
	answer, err := s.js.Conn().RequestWithContext(ctx, prefix+"STREAM.MSG.GET."+s.stream, body)
	if err != nil {
		return route.Message{}, err
	}
	var found struct {
		Error *struct {
			Code        int    `json:"code"`
			Description string `json:"description"`
		} `json:"error"`
		Message struct {
			Seq  uint64    `json:"seq"`
			Time time.Time `json:"time"`
		} `json:"message"`
	}
	if err := json.Unmarshal(answer.Data, &found); err != nil {
		return route.Message{}, err
	}
	switch {
	case found.Error != nil && found.Error.Code == 404:
		return route.Message{}, nats.ErrMsgNotFound
	case found.Error != nil:
		return route.Message{}, fmt.Errorf("look: read %s by time: %s", s.stream, found.Error.Description)
	}
	return route.Message{Seq: found.Message.Seq, StoredAt: found.Message.Time.UnixNano()}, nil
}
