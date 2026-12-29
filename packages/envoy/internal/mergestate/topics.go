package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
)

// ResolveTopics looks once for the pull requests of each topic that is due, and owes each a read.
func (r *Reader) ResolveTopics(ctx context.Context) {
	b, err := r.Bucket()
	if err != nil {
		return
	}
	topics, err := records(ctx, b, topicKeys, r.log())
	if err != nil {
		r.log().Warn("merge state topics not listed", slog.String("error", err.Error()))
		return
	}
	var resolve RepositoryResolver
	for _, topic := range topics {
		if !validNumber(topic.Number) || r.NewResolver == nil || !topic.Due(r.now()) {
			continue
		}
		if resolve == nil {
			resolve = r.NewResolver()
		}
		cause := resolveTopic(ctx, b, topic, resolve)
		if ctx.Err() != nil {
			return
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
			return
		}
	}
}

func (r *Reader) resolveWhile(ctx context.Context) {
	for ctx.Err() == nil {
		r.ResolveTopics(ctx)
		pause(ctx, PassInterval)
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
			// An existing record's sessions and lease belong to the listener's scans, which owe the
			// reads its sessions need: discovery changes neither, so a session it saw that no scan
			// wrote to the record yet is still new to the next scan, which owes its read. A topic
			// record can also still hold sessions that left. Discovery initializes both on a record
			// it creates, and owes that record its read.
			if current.Merged || current.OwedSeq != 0 {
				return ErrUnchanged
			}
			current.Observed = slices.Clone(topic.Observed)
			current.InterestUntil = topic.InterestUntil
			current.Owe("")
			return nil
		})
		if err != nil {
			return err
		}
	}
	// A scan that removed the topic record and made it again started its OwedSeq again at 1: only
	// the incarnation tells this discovery's record from the new one, whose catalog it did not read.
	_, _, err = update(b, topic.PullRequest, false, func(current *Record) error {
		if current.OwedSeq == topic.OwedSeq && current.Incarnation == topic.Incarnation {
			current.Resolved = true
		}
		return nil
	})
	return err
}
