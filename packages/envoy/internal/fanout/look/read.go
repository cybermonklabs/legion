package look

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
)

// Newest reads the newest message under filter at the leader, and gives nats.ErrMsgNotFound only where the
// leader lists no subject there.
func (s *StreamLeader) Newest(ctx context.Context, filter string) (route.Message, error) {
	return s.one(ctx, "the newest message on "+filter, func(ctx context.Context, reads nats.JetStreamContext) (*nats.RawStreamMsg, error) {
		return reads.GetLastMsg(s.stream, filter, nats.Context(ctx))
	}, func(m route.Message) bool { return bus.SubjectContains(filter, m.Subject) }, func(ctx context.Context) (bool, error) {
		subjects, err := bus.ListSubjects(ctx, s.api(), s.stream, filter)
		return len(subjects) > 0, err
	})
}

// Next reads at the leader the number of the first message under filter at or above from. It gives
// nats.ErrMsgNotFound only where the newest message there is a lower one, or none stands.
func (s *StreamLeader) Next(ctx context.Context, filter string, from uint64) (uint64, error) {
	return asked(ctx, s, fmt.Sprintf("the next message on %s from %d", filter, from), func(ctx context.Context) (uint64, error) {
		next, err := bus.NextValue(ctx, s.api(), s.stream, filter, from)
		if errors.Is(err, bus.ErrNoMessage) {
			err = nats.ErrMsgNotFound
		}
		return next.Seq, err
	}, func(uint64) bool { return true }, func(ctx context.Context) (bool, error) {
		newest, err := s.Newest(ctx, filter)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return false, nil
		}
		return newest.Seq >= from, err
	})
}

func (s *StreamLeader) api() bus.JetStreamAPI {
	return bus.JetStreamAPI{Requests: s.js.Conn(), Prefix: s.js.Options().APIPrefix}
}

func (s *StreamLeader) one(ctx context.Context, what string, get func(context.Context, nats.JetStreamContext) (*nats.RawStreamMsg, error), fits func(route.Message) bool, holds func(context.Context) (bool, error)) (route.Message, error) {
	reads, err := bus.JetStreamOn(s.js.Conn(), nats.APIPrefix(s.js.Options().APIPrefix))
	if err != nil {
		return route.Message{}, err
	}
	return asked(ctx, s, what, func(ctx context.Context) (route.Message, error) {
		raw, err := get(ctx, reads)
		if err != nil {
			return route.Message{}, err
		}
		return route.Message{Seq: raw.Sequence, StoredAt: raw.Time.UnixNano(), Subject: raw.Subject, Header: raw.Header, Data: raw.Data}, nil
	}, fits, holds)
}

func asked[T any](ctx context.Context, s *StreamLeader, what string, get func(context.Context) (T, error), fits func(T) bool, holds func(context.Context) (bool, error)) (T, error) {
	var none T
	limit := s.js.Options().DefaultTimeout
	for again := false; ; again = true {
		found, err := unanswered.Ask(ctx, limit, get)
		switch {
		case err == nil && fits(found):
			return found, nil
		case err == nil:
			return none, fmt.Errorf("look: %w: the read of %s", bus.ErrOtherAnswer, what)
		case !bus.LeaderReturnedNoMessage(err):
			return none, err
		}
		held, err := unanswered.Ask(ctx, limit, holds)
		switch {
		case err != nil:
			return none, err
		case !held:
			return none, nats.ErrMsgNotFound
		case again:
			return none, fmt.Errorf("look: the leader holds %s and cannot read it: %w", what, bus.ErrUnreadableSubject)
		}
	}
}
