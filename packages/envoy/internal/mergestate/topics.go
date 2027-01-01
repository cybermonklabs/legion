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
	r.resolveTopics(ctx, false)
}

func (r *Reader) resolveTopics(ctx context.Context, report bool) time.Time {
	now := r.now()
	soon := now.Add(PassInterval)
	var next time.Time
	b, err := r.Bucket()
	if err != nil {
		return soon
	}
	topics, err := records(ctx, b, topicKeys, r.log())
	if err != nil {
		r.log().Warn("merge state topics not listed", slog.String("error", err.Error()))
		return soon
	}
	if report || r.Wake != nil && len(topics) == 0 {
		r.logEnumeration("topics", topics, now)
	}
	var resolve RepositoryResolver
	lostThisPass := false
	tried := map[string]bool{}
	for len(topics) > 0 {
		woken := false
		for _, topic := range topics {
			if !validNumber(topic.Number) || r.NewResolver == nil || tried[Key(topic.PullRequest)] {
				continue
			}
			if !topic.Due(r.now()) {
				if at, ok := topic.dueAt(now); ok {
					next = earlierDeadline(next, at)
				}
				continue
			}
			tried[Key(topic.PullRequest)] = true
			if resolve == nil {
				resolve = r.NewResolver()
			}
			began := r.now()
			cause := resolveTopic(ctx, b, topic, resolve, r.now)
			if ctx.Err() != nil {
				return next
			}
			absent := errors.Is(cause, ErrNoInstalledRepository)
			if cause == nil || absent {
				if r.resolveLost >= probeAfter {
					woken = r.wakeTopics(b, topics) > 0 || woken
				}
				r.resolveLost = 0
			}
			if cause == nil {
				continue
			}
			r.log().Warn("merge state repository resolution failed", slog.String("repo", topic.Owner+"/"+topic.Repo), slog.String("error", cause.Error()))
			wait := LadderWait
			if absent {
				wait = UnresolvedWait
			} else if !lostThisPass {
				r.resolveLost++
				lostThisPass = true
			}
			t := r.now()
			at := t.Add(wait)
			kept, written, err := update(b, topic.PullRequest, false, func(current *Record) error {
				if current.Incarnation != topic.Incarnation || current.Resolved || absent && current.OwedSeq != topic.OwedSeq {
					return ErrUnchanged
				}
				if absent {
					current.NextReadAt = ms(at)
					current.Failed, current.ParkedAt = 0, 0
					return nil
				}
				if current.OwedSeq == topic.OwedSeq {
					current.NextReadAt = ms(at)
				}
				current.miss(t, topic.OwedSeq)
				current.keepWake(began, t)
				return nil
			})
			if err != nil {
				r.log().Warn("merge state topic not written", slog.String("error", err.Error()))
				return soon
			}
			if written {
				at = time.UnixMilli(kept.NextReadAt)
				r.logTopicPark(kept, cause)
			}
			next = earlierDeadline(next, at)
		}
		if !woken {
			break
		}
		if topics, err = records(ctx, b, topicKeys, r.log()); err != nil {
			r.log().Warn("merge state topics not listed after a wake", slog.String("error", err.Error()))
			return soon
		}
	}
	return next
}

func (r *Reader) resolveWhile(ctx context.Context) {
	report := r.Wake != nil
	for ctx.Err() == nil {
		woken := r.woken()
		next := r.resolveTopics(ctx, report)
		if r.Wake == nil {
			next = r.now().Add(PassInterval)
		}
		report = r.waitFor(ctx, next, woken)
	}
}

func resolveTopic(ctx context.Context, b Bucket, topic Record, resolve RepositoryResolver, now func() time.Time) error {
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
				current.oweAt("", now())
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
			current.Resolved, current.Failed, current.ParkedAt = true, 0, 0
		}
		return nil
	})
	return err
}
