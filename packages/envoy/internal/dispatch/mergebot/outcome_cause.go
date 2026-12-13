package mergebot

import (
	"context"
	"errors"
	"slices"
)

func (b *Bot) recordCause(ctx context.Context, repo, group string, run GroupRun, members []QueueEntry, state *outcomeState) error {
	key := runKey{run.ID, max(1, run.Attempt)}
	if _, held := state.causes[key]; held {
		return nil
	}
	cause, err := b.cause(ctx, repo, run, members, state)
	if err != nil {
		if errors.Is(err, errOutcomeReadBudget) || ctx.Err() != nil || b.now().Before(run.CompletedAt.Add(OutcomeReach)) {
			return err
		}
		cause.Unknown = "a cause read still failed when the recovery reach ended"
		cause.Complete = false
	}
	verdict, named := cause.Verdict()
	record := RunCause{Repo: repo, Run: run.ID, Attempt: key.attempt, GroupSHA: group, At: run.CompletedAt, Verdict: string(verdict), Named: named, Cancelled: cause.Cancelled}
	if cause.Unknown != "" {
		record.Verdict, record.Named = "unknown", nil
	}
	for _, target := range cause.Targets {
		record.Tests = append(record.Tests, target.Label)
		if record.Verdict == string(CauseSplits) {
			record.Named = append(record.Named, target.Members...)
		}
	}
	slices.Sort(record.Named)
	record.Named = slices.Compact(record.Named)
	slices.Sort(record.Tests)
	record.Tests = slices.Compact(record.Tests)
	if _, err := b.Store.RecordRunCause(ctx, record); err != nil {
		return err
	}
	if cause.Unknown != "" {
		b.log().Warn("dispatch: merge bot: a failed run's cause is unknown", "repo", repo, "run", run.ID, "attempt", key.attempt, "reason", cause.Unknown)
	}
	state.causes[key] = cause
	delete(state.failures, key)
	return nil
}
