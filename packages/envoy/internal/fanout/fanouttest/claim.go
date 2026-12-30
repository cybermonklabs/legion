package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
)

// writeTries bounds how often a write is sent that a server refuses, or that fails in a way that the
// slice does not know. A missing answer does not count.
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

// answered reads what the slice needs before it goes on, for as long as no server answers.
func answered[T any](ctx context.Context, s *sliceRun, what, session string, read func() (T, error)) (T, error) {
	wait := s.waiting(what, session)
	defer wait.End()
	for {
		sent := time.Now()
		got, err := read()
		if !unanswered.Is(err) {
			return got, err
		}
		if wait.Again(ctx, sent, err) != nil {
			return got, context.Cause(ctx)
		}
	}
}

// standing gives the slice's claim as it stands at the leader. It is lost only where another process
// stands there.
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

// stand sends a write until it stands. again comes before each further one that follows a refusal or a
// wait, and its error ends the write.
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

// underClaim sends a write under the owner's number until it stands. After a refusal the number is read
// again, which the slice itself can have changed. After a wait the owner's key is written anew: under its
// new number the write whose answer is missing can no longer land on a later one.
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
