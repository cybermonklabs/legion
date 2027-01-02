package look

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
)

// Newest reads the newest message under filter at the leader, and gives nats.ErrMsgNotFound only where the
// leader lists no subject there.
func (s *StreamLeader) Newest(ctx context.Context, filter string) (route.Message, error) {
	return s.asked(ctx, "the newest message on "+filter, struct {
		LastFor string `json:"last_by_subj"`
	}{filter}, func(m route.Message) bool { return bus.RefuseOutside(filter, m.Subject) == nil }, func(ctx context.Context) (bool, error) {
		subjects, err := bus.ListSubjects(ctx, s.api(), s.stream, filter)
		return len(subjects) > 0, err
	})
}

// Next reads at the leader the number of the first message under filter at or above from. It gives
// nats.ErrMsgNotFound only where the newest message there is a lower one, or none stands.
func (s *StreamLeader) Next(ctx context.Context, filter string, from uint64) (uint64, error) {
	next, err := s.asked(ctx, fmt.Sprintf("the next message on %s from %d", filter, from), struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{from, filter}, func(m route.Message) bool { return m.Seq >= from && bus.RefuseOutside(filter, m.Subject) == nil }, func(ctx context.Context) (bool, error) {
		newest, err := s.Newest(ctx, filter)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return false, nil
		}
		return newest.Seq >= from, err
	})
	return next.Seq, err
}

func (s *StreamLeader) api() bus.JetStreamAPI {
	return bus.JetStreamAPI{Requests: s.js.Conn(), Prefix: s.js.Options().APIPrefix}
}

func (s *StreamLeader) asked(ctx context.Context, what string, request any, fits func(route.Message) bool, holds func(context.Context) (bool, error)) (route.Message, error) {
	limit := cmp.Or(s.limit, s.js.Options().DefaultTimeout)
	for again := false; ; again = true {
		found, err := unanswered.Ask(ctx, limit, func(ctx context.Context) (route.Message, error) { return s.stored(ctx, request) })
		switch {
		case err == nil && fits(found):
			return found, nil
		case err == nil:
			return route.Message{}, fmt.Errorf("look: %w: the read of %s", bus.ErrOtherAnswer, what)
		case !bus.LeaderReturnedNoMessage(err):
			return route.Message{}, err
		}
		held, err := unanswered.Ask(ctx, limit, holds)
		switch {
		case err != nil:
			return route.Message{}, err
		case !held:
			return route.Message{}, nats.ErrMsgNotFound
		case again:
			return route.Message{}, fmt.Errorf("look: the leader holds %s and cannot read it: %w", what, bus.ErrUnreadableSubject)
		}
	}
}
