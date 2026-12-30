package mergebotgithub

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const (
	ownCISettle      = 10 * time.Minute
	ownCIRecordsWait = 2 * time.Second
)

// WithOwnCIRecords has OwnCI keep the facts of finished attempts and the list of the runs at a pull
// request's head in records, so that a process that starts does not pay GitHub for them again.
//
// A pass is kept at once. Any other fact is kept only where its read began 10 minutes or more after
// the run ended, since GitHub can still complete a finished run's records, and an unread one never.
// Records that fail cost the reads of a process without them, and change no fact.
func (r Reads) WithOwnCIRecords(records mergebot.OwnCIRecords) Reads {
	r.records = records
	return r
}

func ownCISettled(fact mergebot.OwnCIAttemptFact, ended *time.Time, readAt time.Time) bool {
	switch fact.State {
	case mergebot.OwnCIPassed:
		return true
	case mergebot.OwnCIUnread:
		return false
	}
	return ended != nil && readAt.Sub(*ended) >= ownCISettle
}

func (r Reads) recordedFact(ctx context.Context, attempt mergebot.OwnCIAttempt) (fact mergebot.OwnCIAttemptFact, held bool) {
	r.withRecords(ctx, attempt.Repo, attempt.Number, "read a fact", func(ctx context.Context) (err error) {
		fact, held, err = r.records.AttemptFact(ctx, attempt, OwnCIRule)
		return err
	})
	return fact, held
}

func (r Reads) recordFact(ctx context.Context, attempt mergebot.OwnCIAttempt, fact mergebot.OwnCIAttemptFact) {
	r.withRecords(ctx, attempt.Repo, attempt.Number, "keep a fact", func(ctx context.Context) error {
		return r.records.KeepAttemptFact(ctx, attempt, OwnCIRule, fact)
	})
}

func (r Reads) keptRunList(repo string, number int, head string) *githubapp.KeptPage {
	if r.records == nil {
		return nil
	}
	return &githubapp.KeptPage{
		Held: func(ctx context.Context) (body []byte) {
			r.withRecords(ctx, repo, number, "read a run list", func(ctx context.Context) (err error) {
				body, err = r.records.RunList(ctx, repo, number, head)
				return err
			})
			return body
		},
		Keep: func(ctx context.Context, body []byte) {
			r.withRecords(ctx, repo, number, "keep a run list", func(ctx context.Context) error {
				return r.records.KeepRunList(ctx, repo, number, head, body)
			})
		},
	}
}

func (r Reads) withRecords(ctx context.Context, repo string, number int, step string, use func(context.Context) error) {
	if r.records == nil {
		return
	}
	bounded, cancel := r.clock.WithTimeout(ctx, ownCIRecordsWait)
	defer cancel()
	if err := use(bounded); err != nil && ctx.Err() == nil {
		r.logger().WarnContext(ctx, "dispatch: merge bot: the records of the pull request's own ci failed; GitHub is asked as without them",
			"step", step, "repo", repo, "number", number, "error", err)
	}
}

func (r Reads) logger() *slog.Logger {
	if r.log == nil {
		return slog.Default()
	}
	return r.log
}
