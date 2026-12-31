package look

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/route"
)

// Newest reads the newest message under filter at the leader, and gives nats.ErrMsgNotFound only where the
// leader lists no subject there.
func (s *StreamLeader) Newest(ctx context.Context, filter string) (route.Message, error) {
	return s.one(ctx, "the newest message on "+filter, func(reads nats.JetStreamContext) (*nats.RawStreamMsg, error) {
		return reads.GetLastMsg(s.stream, filter, nats.Context(ctx))
	}, func(m route.Message) bool { return bus.SubjectContains(filter, m.Subject) }, func() (bool, error) {
		subjects, err := bus.ListSubjects(ctx, s.api(), s.stream, filter)
		return len(subjects) > 0, err
	})
}

// Next reads at the leader the number of the first message under filter at or above from. It gives
// nats.ErrMsgNotFound only where the newest message there is a lower one, or none stands.
func (s *StreamLeader) Next(ctx context.Context, filter string, from uint64) (uint64, error) {
	return asked(fmt.Sprintf("the next message on %s from %d", filter, from), func() (uint64, error) {
		next, err := bus.NextValue(ctx, s.api(), s.stream, filter, from)
		if errors.Is(err, bus.ErrNoMessage) {
			err = nats.ErrMsgNotFound
		}
		return next.Seq, err
	}, func(uint64) bool { return true }, func() (bool, error) {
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

func (s *StreamLeader) one(ctx context.Context, what string, get func(nats.JetStreamContext) (*nats.RawStreamMsg, error), fits func(route.Message) bool, holds func() (bool, error)) (route.Message, error) {
	reads, err := bus.JetStreamOn(s.js.Conn(), nats.APIPrefix(s.js.Options().APIPrefix))
	if err != nil {
		return route.Message{}, err
	}
	return asked(what, func() (route.Message, error) {
		raw, err := get(reads)
		if err != nil {
			return route.Message{}, err
		}
		return route.Message{Seq: raw.Sequence, StoredAt: raw.Time.UnixNano(), Subject: raw.Subject, Header: raw.Header, Data: raw.Data}, nil
	}, fits, holds)
}

func asked[T any](what string, get func() (T, error), fits func(T) bool, holds func() (bool, error)) (T, error) {
	var none T
	for again := false; ; again = true {
		found, err := get()
		switch {
		case err == nil && fits(found):
			return found, nil
		case err == nil:
			return none, fmt.Errorf("look: %w: the read of %s", bus.ErrOtherAnswer, what)
		case !bus.LeaderReturnedNoMessage(err):
			return none, err
		}
		held, err := holds()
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
