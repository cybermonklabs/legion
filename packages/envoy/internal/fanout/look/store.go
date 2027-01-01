package look

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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

// Get reads a message by its exact number at the leader, without a consumer. The message names no log. It
// gives nats.ErrMsgNotFound only where the leader's state holds none at seq.
func (s *StreamLeader) Get(ctx context.Context, seq uint64) (route.Message, error) {
	return s.one(ctx, fmt.Sprintf("message %d", seq), func(reads nats.JetStreamContext) (*nats.RawStreamMsg, error) {
		return reads.GetMsg(s.stream, seq, nats.Context(ctx))
	}, func(m route.Message) bool { return m.Seq == seq }, func() (bool, error) { return bus.HoldsSequence(ctx, s.api(), s.stream, seq) })
}

// Since reads at the leader the number and stored time of the first message stored at or after at. It gives
// nats.ErrMsgNotFound only where the stream's last message is older, or gone.
func (s *StreamLeader) Since(ctx context.Context, at time.Time) (route.Message, error) {
	return asked("the first message from "+at.UTC().Format(time.RFC3339Nano), func() (route.Message, error) {
		return s.since(ctx, at)
	}, func(m route.Message) bool { return m.StoredAt >= at.UnixNano() }, func() (bool, error) {
		info, err := s.Info(ctx)
		if err != nil || info.Last == 0 {
			return false, err
		}
		last, err := s.Get(ctx, info.Last)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return false, nil
		}
		return last.StoredAt >= at.UnixNano(), err
	})
}

func (s *StreamLeader) since(ctx context.Context, at time.Time) (route.Message, error) {
	body, err := json.Marshal(struct {
		StartTime time.Time `json:"start_time"`
	}{at})
	if err != nil {
		return route.Message{}, err
	}
	prefix := strings.TrimSuffix(cmp.Or(s.js.Options().APIPrefix, jetstream.DefaultAPIPrefix), ".")
	answer, err := s.js.Conn().RequestWithContext(ctx, prefix+".STREAM.MSG.GET."+s.stream, body)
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
