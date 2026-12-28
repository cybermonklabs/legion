package mergestate

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

func repositoryIdentity(p PullRequest) string {
	return strings.ToLower(p.Owner + "/" + p.Repo + "#" + p.Number)
}

// prepareMoves moves each pull request record that is not under its canonical identity (Canonical)
// there: a record under a configured former name, and a record an earlier release kept under
// another letter case of its repository.
func (l *Listener) prepareMoves(ctx context.Context, recs []Record) ([]Record, error) {
	moves, _ := l.Subscribers.(RepositoryMoves)
	var targets map[string]PullRequest
	for _, source := range recs {
		if source.TopicOnly || source.MoveCommitted {
			continue
		}
		target := Canonical(source.PullRequest, moves)
		if target == source.PullRequest {
			continue
		}
		if targets == nil {
			targets = make(map[string]PullRequest, len(recs))
			for _, r := range recs {
				if !r.TopicOnly && r.PullRequest == Canonical(r.PullRequest, moves) {
					targets[repositoryIdentity(r.PullRequest)] = r.PullRequest
				}
			}
		}
		frozen, _, err := update(l.Bucket, source.PullRequest, false, func(r *Record) error {
			if r.MovedTo != nil {
				return ErrUnchanged
			}
			r.MovedTo = &target
			return nil
		})
		if err != nil {
			return nil, err
		}
		destination, found := targets[repositoryIdentity(target)]
		switch {
		case found:
			err = l.moveRecord(frozen, destination)
		case frozen.MovedTo != nil && repositoryIdentity(target) == repositoryIdentity(source.PullRequest):
			err = l.respellRecord(frozen, target)
		}
		if err != nil {
			return nil, err
		}
	}
	if targets == nil {
		return recs, nil
	}
	return records(ctx, l.Bucket, AllKeys, l.log())
}

func (l *Listener) moveRecord(source Record, destination PullRequest) error {
	_, _, err := update(l.Bucket, destination, false, func(r *Record) error {
		if r.MovedTo != nil {
			r.MovedTo, r.MoveCommitted = nil, false
			r.Claim, r.First = nil, nil
			r.Owe("")
		}
		for _, head := range source.Told {
			if !slices.Contains(r.Told, head) {
				r.Told = append(r.Told, head)
			}
		}
		for head, sessions := range source.Delivered {
			for _, session := range sessions {
				if !slices.Contains(r.Delivered[head], session) {
					r.recordDelivery(head, session)
				}
			}
		}
		original := func(event Event) Event { return sentUnder(source.PullRequest, event) }
		for _, queued := range source.Queued {
			r.queue(original(queued.Event), queued.Session)
		}
		if source.Pending != nil {
			for _, session := range l.Subscribers.Sessions(destination) {
				r.queue(original(*source.Pending), session)
			}
		}
		if r.Standing != nil {
			r.Reached = append([]string(nil), r.Delivered[r.Standing.Head]...)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return l.commitMove(source.PullRequest, destination)
}

// respellRecord moves a record an earlier release kept under another letter case of its
// repository to target, its canonical key, whole: its owed read, its confirmation and its
// standing conflict carry over, so the move costs no read and no notice. A pending or queued copy
// keeps the identity it was first keyed under, so its stream key does not change. When target's
// record exists by now, the move merges into it as a rename does.
func (l *Listener) respellRecord(source Record, target PullRequest) error {
	moved := source
	moved.PullRequest = target
	moved.MovedTo, moved.MoveCommitted, moved.Claim = nil, false, nil
	if source.Pending != nil {
		pending := sentUnder(source.PullRequest, *source.Pending)
		moved.Pending = &pending
	}
	moved.Queued = nil
	for _, queued := range source.Queued {
		moved.Queued = append(moved.Queued, Delivery{Event: sentUnder(source.PullRequest, queued.Event), Session: queued.Session})
	}
	value, err := encode(moved)
	if err != nil {
		return err
	}
	if _, err := l.Bucket.Create(Key(target), value); bus.IsCASConflict(err) || errors.Is(err, nats.ErrKeyExists) {
		return l.moveRecord(source, target)
	} else if err != nil {
		return err
	}
	return l.commitMove(source.PullRequest, target)
}

// commitMove leaves the record of source as the address of destination, which now holds its
// state.
func (l *Listener) commitMove(source, destination PullRequest) error {
	_, _, err := update(l.Bucket, source, false, func(r *Record) error {
		r.MovedTo = &destination
		r.MoveCommitted = true
		r.Pending = nil
		r.Standing = nil
		r.Queued = nil
		r.Claim = nil
		r.Owed = false
		r.First = nil
		return nil
	})
	return err
}

// sentUnder is event with the identity its copies were first keyed under: identity, unless the
// event names one already.
func sentUnder(identity PullRequest, event Event) Event {
	if event.Identity == nil {
		event.Identity = &identity
	}
	return event
}
