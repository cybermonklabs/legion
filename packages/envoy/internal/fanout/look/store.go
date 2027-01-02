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
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
)

// Info reads the stream's identity, bounds, settings, clock and lead at its leader.
func (s *StreamLeader) Info(ctx context.Context) (logread.Info, error) {
	return logread.ReadInfo(ctx, s.js, s.stream)
}

// AwaitInfo is Info for a slice's start, as logread's is.
func (s *StreamLeader) AwaitInfo(ctx context.Context) (logread.Info, error) {
	return logread.AwaitInfo(ctx, s.js, s.stream)
}

// Get reads a message by its exact number at the leader, without a consumer. The message names no log. It
// gives nats.ErrMsgNotFound only where the leader's state holds none at seq.
func (s *StreamLeader) Get(ctx context.Context, seq uint64) (route.Message, error) {
	return s.one(ctx, fmt.Sprintf("message %d", seq), func(ctx context.Context, reads nats.JetStreamContext) (*nats.RawStreamMsg, error) {
		return reads.GetMsg(s.stream, seq, nats.Context(ctx))
	}, func(m route.Message) bool { return m.Seq == seq }, func(ctx context.Context) (bool, error) { return bus.HoldsSequence(ctx, s.api(), s.stream, seq) })
}

// Since reads at the leader the number and stored time of the first message stored at or after at. It gives
// nats.ErrMsgNotFound only where the stream's last message is older, or gone, and bus.ErrOtherAnswer where the message
// before the one that it got is not older.
func (s *StreamLeader) Since(ctx context.Context, at time.Time) (route.Message, error) {
	what := "the first message from " + at.UTC().Format(time.RFC3339Nano)
	found, err := asked(ctx, s, what, func(ctx context.Context) (route.Message, error) {
		return s.stored(ctx, struct {
			StartTime time.Time `json:"start_time"`
		}{at})
	}, func(m route.Message) bool { return m.StoredAt >= at.UnixNano() }, func(ctx context.Context) (bool, error) {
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
	if err != nil {
		return route.Message{}, err
	}
	before, err := s.before(ctx, found.Seq)
	if err != nil {
		return route.Message{}, err
	}
	if before.Seq != 0 && before.StoredAt >= at.UnixNano() {
		return route.Message{}, fmt.Errorf("look: %w: the read of %s gave message %d, and message %d is not older", bus.ErrOtherAnswer, what, found.Seq, before.Seq)
	}
	return found, nil
}

// before is the last message below seq that the leader can read, and the zero message where there is none. It first asks
// which message is the first of all, since every number below that one can have ended by age.
func (s *StreamLeader) before(ctx context.Context, seq uint64) (route.Message, error) {
	read := func(request any) (route.Message, error) {
		return unanswered.Ask(ctx, s.js.Options().DefaultTimeout, func(ctx context.Context) (route.Message, error) {
			return s.stored(ctx, request)
		})
	}
	first, err := read(struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{1, ">"})
	if bus.LeaderReturnedNoMessage(err) {
		return route.Message{}, nil
	}
	if err != nil {
		return route.Message{}, err
	}
	for seq--; seq >= first.Seq; seq-- {
		m, err := read(struct {
			Seq uint64 `json:"seq"`
		}{seq})
		switch {
		case err == nil && m.Seq != seq:
			return route.Message{}, fmt.Errorf("look: %w: the read of message %d gave message %d", bus.ErrOtherAnswer, seq, m.Seq)
		case !bus.LeaderReturnedNoMessage(err):
			return m, err
		}
	}
	return route.Message{}, nil
}

// stored is the number and stored time of the message that request asks the leader for. Nobody decodes the header, which
// any client can write broken.
func (s *StreamLeader) stored(ctx context.Context, request any) (route.Message, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return route.Message{}, err
	}
	prefix := strings.TrimSuffix(cmp.Or(s.js.Options().APIPrefix, jetstream.DefaultAPIPrefix), ".")
	answer, err := s.js.Conn().RequestWithContext(ctx, prefix+".STREAM.MSG.GET."+s.stream, body)
	if err != nil {
		return route.Message{}, err
	}
	var found struct {
		Error   *jetstream.APIError `json:"error"`
		Message struct {
			Seq  uint64    `json:"seq"`
			Time time.Time `json:"time"`
		} `json:"message"`
	}
	if err := json.Unmarshal(answer.Data, &found); err != nil {
		return route.Message{}, err
	}
	if found.Error != nil {
		return route.Message{}, fmt.Errorf("look: read a message of %s: %w", s.stream, found.Error)
	}
	if found.Message.Seq == 0 {
		return route.Message{}, fmt.Errorf("look: %w: the answer about a message of %s names none", bus.ErrOtherAnswer, s.stream)
	}
	return route.Message{Seq: found.Message.Seq, StoredAt: found.Message.Time.UnixNano()}, nil
}
