package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/logread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const writeTries = 20

var (
	errLost    = errors.New("another process owns the slice")
	errRefused = errors.New("refused")
)

func (s *sliceRun) note(session string, n unanswered.Note) {
	note := Note{Kind: n.Kind, What: n.What, Session: session, At: n.At.UnixNano() - s.times.started, Took: n.Took.Nanoseconds(), Tries: n.Tries}
	if n.Err != nil {
		note.Err = n.Err.Error()
	}
	s.noting.Lock()
	defer s.noting.Unlock()
	s.notes = append(s.notes, note)
}

func (s *sliceRun) waiting(what, session string) *unanswered.Wait {
	return &unanswered.Wait{What: what, Note: func(n unanswered.Note) { s.note(session, n) }}
}

func answered[T any](ctx context.Context, s *sliceRun, what, session string, read func() (T, error)) (T, error) {
	return outlast(ctx, s.waiting(what, session), read)
}

func outlast[T any](ctx context.Context, wait *unanswered.Wait, ask func() (T, error)) (T, error) {
	defer wait.End()
	for {
		sent := time.Now()
		got, err := ask()
		if !unanswered.Is(err) {
			return got, err
		}
		if wait.Again(ctx, sent, err) != nil {
			return got, fmt.Errorf("%w: %w", context.Cause(ctx), err)
		}
	}
}

func untilAnswered[T any](ctx context.Context, limit time.Duration, ask func(context.Context) (T, error)) (T, error) {
	return outlast(ctx, &unanswered.Wait{}, func() (T, error) { return unanswered.Ask(ctx, limit, ask) })
}

func openStream(ctx context.Context, js jetstream.JetStream, name string) (jetstream.Stream, error) {
	return untilAnswered(ctx, js.Options().DefaultTimeout, func(ctx context.Context) (jetstream.Stream, error) { return js.Stream(ctx, name) })
}

func openBucket(ctx context.Context, conn *nats.Conn, legacy nats.JetStreamContext) (bus.KeyValue, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return bus.KeyValue{}, err
	}
	return untilAnswered(ctx, js.Options().DefaultTimeout, func(ctx context.Context) (bus.KeyValue, error) {
		return bus.OpenKeyValue(ctx, conn, legacy, native.FanoutBucket)
	})
}

func beginSlice(ctx context.Context, states *state.State, js jetstream.JetStream, cfg ReplicaConfig, n int, opts ...logread.Option) (state.Owner, *logread.Reader, error) {
	owner, err := outlast(ctx, &unanswered.Wait{}, func() (state.Owner, error) {
		owner, answer, err := states.TakeOwner(ctx, n, cfg.Process, 0)
		if err == nil && answer.Outcome != state.Stored {
			err = fmt.Errorf("%w at %d", errRefused, answer.Seq)
		}
		return owner, err
	})
	if err != nil {
		return owner, nil, fmt.Errorf("take slice %d: %w", n, err)
	}
	reader, err := outlast(ctx, &unanswered.Wait{}, func() (*logread.Reader, error) {
		return logread.Open(ctx, js, bus.Stream, cfg.LogFirst, opts...)
	})
	if err != nil {
		return owner, nil, fmt.Errorf("open slice %d's log: %w", n, err)
	}
	return owner, reader, nil
}

func (s *sliceRun) standing(ctx context.Context) (state.Owner, error) {
	owner, err := answered(ctx, s, "owner", "", func() (state.Owner, error) {
		s.ownerReads.Add(1)
		return s.states.ReadOwner(ctx, s.n)
	})
	switch {
	case ctx.Err() != nil:
		return owner, context.Cause(ctx)
	case err != nil:
		return owner, fmt.Errorf("slice %d: read the owner's key at the leader: %w", s.n, err)
	case owner.Process != s.cfg.Process:
		return owner, fmt.Errorf("slice %d: %w: %s, since %d", s.n, errLost, owner.Process, owner.Revision)
	}
	return owner, nil
}

func (s *sliceRun) stand(ctx context.Context, what, session string, write func() (state.Answer, error), again func(refused bool) error) error {
	wait := s.waiting(what, session)
	defer wait.End()
	var last error
	for tries := 0; tries < writeTries; {
		sent := time.Now()
		answer, err := write()
		refused := answer.Outcome == state.Refused
		switch {
		case err == nil && answer.Outcome == state.Stored:
			return nil
		case ctx.Err() != nil:
			return context.Cause(ctx)
		case refused:
			tries++
			last = fmt.Errorf("%w at %d", errRefused, answer.Seq)
		case unanswered.Is(err):
			if wait.Again(ctx, sent, err) != nil {
				return context.Cause(ctx)
			}
		case errors.Is(err, state.ErrOwnerRenewalNeeded):
			tries++
			last = err
		default:
			tries++
			last = err
			continue
		}
		if err := again(refused); err != nil {
			return err
		}
	}
	return fmt.Errorf("slice %d: the %s of %q was not stored in %d writes: %w", s.n, what, session, writeTries, last)
}

func (s *sliceRun) underClaim(ctx context.Context, what, session string, write func(context.Context) (state.Answer, error)) error {
	return s.stand(ctx, what, session, func() (state.Answer, error) {
		s.claim.Lock()
		defer s.claim.Unlock()
		return write(ctx)
	}, func(refused bool) error {
		s.claim.Lock()
		defer s.claim.Unlock()
		if refused {
			return s.takeNumber(ctx)
		}
		return s.stand(ctx, "owner", "", func() (state.Answer, error) {
			owner, answer, err := s.states.TakeOwner(ctx, s.n, s.cfg.Process, s.owner.Revision)
			if answer.Outcome == state.Stored {
				s.owner = owner
			}
			return answer, err
		}, func(bool) error { return s.takeNumber(ctx) })
	})
}

func (s *sliceRun) takeNumber(ctx context.Context) error {
	owner, err := s.standing(ctx)
	if err == nil {
		s.owner = owner
	}
	return err
}
