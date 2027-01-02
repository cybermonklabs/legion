package mergestate

import (
	"context"
	"slices"
	"strings"
)

type repositoryMoves interface {
	MovedRepository(PullRequest) (PullRequest, bool)
}

func repositoryIdentity(p PullRequest) string {
	return strings.ToLower(p.Owner + "/" + p.Repo + "#" + p.Number)
}

func (l *Listener) prepareMoves(ctx context.Context, followers func() (Followers, error), recs []Record) ([]Record, error) {
	moves, ok := l.Subscribers.(repositoryMoves)
	if !ok {
		return recs, nil
	}
	var targets map[string]PullRequest
	for _, source := range recs {
		if source.TopicOnly || source.MoveCommitted {
			continue
		}
		target, moving := moves.MovedRepository(source.PullRequest)
		if !moving {
			continue
		}
		if targets == nil {
			targets = make(map[string]PullRequest, len(recs))
			for _, r := range recs {
				if !r.TopicOnly {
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
		if !found {
			continue
		}
		if err := l.moveRecord(followers, frozen, destination); err != nil {
			return nil, err
		}
	}
	if targets == nil {
		return recs, nil
	}
	return records(ctx, l.Bucket, AllKeys, l.log())
}

func (l *Listener) moveRecord(followers func() (Followers, error), source Record, destination PullRequest) error {
	var sessions []string
	if source.Pending != nil {
		read, err := followers()
		if err != nil {
			return err
		}
		sessions = read.Sessions(destination)
	}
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
		original := func(event Event) Event {
			if event.Identity == nil {
				identity := source.PullRequest
				event.Identity = &identity
			}
			return event
		}
		for _, queued := range source.Queued {
			r.queue(original(queued.Event), queued.Session)
		}
		for _, session := range sessions {
			r.queue(original(*source.Pending), session)
		}
		if r.Standing != nil {
			r.Reached = append([]string(nil), r.Delivered[r.Standing.Head]...)
		}
		return nil
	})
	if err != nil {
		return err
	}
	_, _, err = update(l.Bucket, source.PullRequest, false, func(r *Record) error {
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
