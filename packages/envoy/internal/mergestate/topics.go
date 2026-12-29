package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"
)

// ResolveTopics looks once for the pull requests of each topic that is due, and owes each a read.
func (r *Reader) ResolveTopics(ctx context.Context) {
	r.resolveTopics(ctx)
}

// resolveTopics is ResolveTopics, and answers when to look again: after PassInterval for a reader
// that no write wakes, and for one that Wake wakes, when the first topic falls due by the clock
// alone, at the latest after IdleInterval.
func (r *Reader) resolveTopics(ctx context.Context) time.Time {
	now := r.now()
	soon := now.Add(PassInterval)
	next := soon
	if r.Wake != nil {
		next = now.Add(IdleInterval)
	}
	sooner := func(at time.Time) {
		if r.Wake != nil && at.Before(next) {
			next = at
		}
	}
	b, err := r.Bucket()
	if err != nil {
		return soon
	}
	topics, err := records(ctx, b, topicKeys, r.log())
	if err != nil {
		r.log().Warn("merge state topics not listed", slog.String("error", err.Error()))
		return soon
	}
	var resolve RepositoryResolver
	for _, topic := range topics {
		if !validNumber(topic.Number) || r.NewResolver == nil {
			continue
		}
		if !topic.Due(r.now()) {
			if at, ok := topic.dueAt(now); ok {
				sooner(at)
			}
			continue
		}
		if resolve == nil {
			resolve = r.NewResolver()
		}
		cause := resolveTopic(ctx, b, topic, resolve)
		if ctx.Err() != nil {
			return next
		}
		if cause == nil {
			continue
		}
		r.log().Warn("merge state repository resolution failed", slog.String("repo", topic.Owner+"/"+topic.Repo), slog.String("error", cause.Error()))
		wait := LadderWait
		if errors.Is(cause, ErrNoInstalledRepository) {
			wait = UnresolvedWait
		}
		_, _, err := update(b, topic.PullRequest, false, func(current *Record) error {
			if current.OwedSeq != topic.OwedSeq || current.Incarnation != topic.Incarnation || current.Resolved {
				return ErrUnchanged
			}
			current.NextReadAt = ms(r.now().Add(wait))
			return nil
		})
		if err != nil {
			r.log().Warn("merge state topic not written", slog.String("error", err.Error()))
			return soon
		}
		sooner(r.now().Add(wait))
	}
	return next
}

func (r *Reader) resolveWhile(ctx context.Context) {
	for ctx.Err() == nil {
		woken := r.woken()
		next := r.resolveTopics(ctx)
		if r.Wake == nil {
			next = r.now().Add(PassInterval)
		}
		r.waitFor(ctx, next, woken)
	}
}

func resolveTopic(ctx context.Context, b Bucket, topic Record, resolve RepositoryResolver) error {
	canonicals, err := resolve(ctx, topic.PullRequest)
	if err != nil {
		return err
	}
	if len(canonicals) == 0 {
		return fmt.Errorf("%w: merge-state topic resolves to no canonical repositories", ErrNoInstalledRepository)
	}
	for _, canonical := range canonicals {
		canonical.TopicOnly = false
		_, _, err := update(b, canonical, true, func(current *Record) error {
			if current.Merged {
				return nil
			}
			if current.Standing == nil {
				current.Owe("")
			}
			current.InterestUntil = max(current.InterestUntil, topic.InterestUntil)
			for _, session := range topic.Observed {
				if !slices.Contains(current.Observed, session) {
					current.Observed = append(current.Observed, session)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	// A topic record that a scan removed and made again starts its OwedSeq at 1 again: only its
	// incarnation tells it from the record whose catalog this discovery read.
	_, _, err = update(b, topic.PullRequest, false, func(current *Record) error {
		if current.OwedSeq == topic.OwedSeq && current.Incarnation == topic.Incarnation {
			current.Resolved = true
		}
		return nil
	})
	return err
}
