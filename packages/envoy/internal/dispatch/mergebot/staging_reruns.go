package mergebot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cievidence"
)

// gitHubSecondRun is what runs once more at the staging commit after the listed checks of push, a
// push of a GitHub-tested staging, failed with cause, before the bot judges it (spec R5): the failed
// jobs of evidence, the Actions run and attempt behind each failed check, each in its own run. Where
// a failed status or a failed check run of another App is among the failures (foreign), or no
// Actions run is behind them, no rerun of a job retests them: the same commit is pushed to a new
// test branch, and that run of the full list decides. Nothing runs once more while second runs are
// off (Bot.Reruns), after a push that is or follows a second run, or for a failure that gave no
// result. A failure that no member can have caused runs once more too: R5 reruns before it judges a
// cause, and GitHub's failed-test files name no failure of the base.
func (b *Bot) gitHubSecondRun(s Staging, push StagingPush, cause Cause, evidence []GroupRun, foreign bool) SecondRunPlan {
	if b.Reruns == nil || slices.ContainsFunc(s.Pushes, func(p StagingPush) bool { return p.N <= push.N && (p.NamedOf > 0 || len(p.Reruns) > 0) }) {
		return SecondRunPlan{}
	}
	if foreign {
		return SecondRunPlan{Full: true}
	}
	if verdict, _ := cause.Verdict(); verdict == CauseRunsAgain {
		return SecondRunPlan{}
	}
	var runs []GroupRun
	for _, run := range evidence {
		if run.ID > 0 && !slices.ContainsFunc(runs, func(kept GroupRun) bool { return kept.ID == run.ID }) {
			runs = append(runs, GroupRun{ID: run.ID, Attempt: max(run.Attempt, 1)})
		}
	}
	if len(runs) == 0 {
		return SecondRunPlan{Full: true}
	}
	slices.SortFunc(runs, func(x, y GroupRun) int { return cmp.Compare(x.ID, y.ID) })
	return SecondRunPlan{Reruns: runs}
}

// rerunWork is the lost work of a rerun that did not end within the run limit.
func rerunWork(rerun StagingRerun) string {
	return fmt.Sprintf("the rerun of the failed jobs of Actions run %d attempt %d", rerun.Run, rerun.Attempt)
}

// stepReruns moves a GitHub-tested push whose failed checks' Actions runs run their failed jobs
// once more (spec R5, StagingPush.Reruns). GitHub's rerun takes a run and no attempt, so the bot
// reads each run again right before it asks: it asks only while the run's newest attempt is the one
// it journaled and that attempt has ended, and it reads a newer attempt that GitHub already holds
// without asking (Advanced). Once each newer attempt has ended, the checks of the list at the
// staging commit decide as after the first run, with the Actions run and attempt behind each failed
// check, and with no further second run; both waits for a check run from the last of those ends.
// A rerun that has not ended at the run limit (StagingRunLimit) after its journal gives the push no
// result, as a run whose check never ended (spec, what must pass on a test branch).
func (b *Bot) stepReruns(ctx context.Context, s Staging, push StagingPush, dbNow time.Time, cache *causeCache) (bool, error) {
	var lost []string
	for _, rerun := range push.Reruns {
		if rerun.CompletedAt.IsZero() && dbNow.Sub(rerun.IntendedAt) >= StagingRunLimit {
			lost = append(lost, rerunWork(rerun))
		}
	}
	if len(lost) > 0 {
		return b.cancelledOutside(ctx, s, push, lost, []int{})
	}
	var last time.Time
	var readErr error
	ended := true
	for _, rerun := range push.Reruns {
		if !rerun.CompletedAt.IsZero() {
			if rerun.CompletedAt.After(last) {
				last = rerun.CompletedAt
			}
			continue
		}
		ended = false
		run, err := b.Reruns.ActionsRun(ctx, s.Repo, rerun.Run)
		if err != nil {
			readErr = errors.Join(readErr, fmt.Errorf("read Actions run %d again: %w", rerun.Run, err))
			continue
		}
		asked := !rerun.RequestedAt.IsZero() || rerun.Advanced
		switch {
		case !asked && run.Attempt > rerun.Attempt:
			return stagingCAS(b.Stagings.MarkRerunAdvanced(ctx, s.Repo, s.ID, push.N, rerun.Run, run.Attempt))
		case !asked && run.Completed:
			if err := b.Reruns.RerunFailedJobs(ctx, s.Repo, rerun.Run); err != nil {
				readErr = errors.Join(readErr, fmt.Errorf("rerun the failed jobs of Actions run %d: %w", rerun.Run, err))
				continue
			}
			return stagingCAS(b.Stagings.MarkRerunRequested(ctx, s.Repo, s.ID, push.N, rerun.Run))
		case asked && run.Attempt > rerun.Attempt && run.Completed:
			return stagingCAS(b.Stagings.RecordRerunCompletion(ctx, s.Repo, s.ID, push.N, rerun.Run, run.Attempt, run.Conclusion))
		}
	}
	if !ended {
		return false, readErr
	}
	waitEnded := dbNow.Sub(last) >= b.checkWaits()
	checks, listed, err := b.readStagingChecks(ctx, b.StagingGitHub, s, push)
	if err != nil || !listed {
		if waitEnded {
			return b.cancelledOutside(ctx, s, push, []string{unreadChecksWork}, []int{})
		}
		return false, err
	}
	return b.judgeStagingChecksRun(ctx, s, push, checks, nil, nil, false, waitEnded, dbNow, cache)
}

// rerunStallReason is why push, whose failed checks' runs ran their failed jobs once more, stalls:
// a rerun that has not ended 30 minutes past its run limit, which its step gives no result at, or
// no verdict 30 minutes after the last rerun ended.
func rerunStallReason(push StagingPush, now time.Time) string {
	var last time.Time
	pending := false
	for _, rerun := range push.Reruns {
		if rerun.CompletedAt.IsZero() {
			if now.Sub(rerun.IntendedAt) >= StagingRunLimit+StagingStallAfter {
				return "a rerun of the failed jobs did not end within 30 minutes after its 6-hour limit"
			}
			pending = true
		} else if rerun.CompletedAt.After(last) {
			last = rerun.CompletedAt
		}
	}
	if !pending && now.Sub(last) >= StagingStallAfter {
		return "the reruns of the failed jobs had no verdict within 30 minutes of their completion observation"
	}
	return ""
}

// RerunFlakes is a rerun of a GitHub-tested staging's failed jobs whose newer attempt ended, in a
// staging that ended: Batch is the flaky batch of the failed attempt (MainFailureBatch.Actions), and
// Rerun the newer attempt, with GitHub's conclusion of it.
type RerunFlakes struct {
	Batch MainFailureBatch
	Rerun GroupRun
}

// rerunFlakeRecords reads the reruns whose flaky tests main's failure document still owes, and
// records once that it holds them.
type rerunFlakeRecords interface {
	PendingRerunFlakes(ctx context.Context, repo string, limit int) ([]RerunFlakes, error)
	AcknowledgeRerunFlakes(ctx context.Context, repo string, id uuid.UUID, n int, run int64) error
}

// recordRerunFlakes writes the flaky tests of each ended rerun of repo's GitHub-tested stagings
// that main's failure document still owes (spec R5): each test that failed at the attempt behind
// the failed check and not at the rerun, with that failed attempt as its evidence.
func (b *Bot) recordRerunFlakes(ctx context.Context, store LandStore, repo string) error {
	records, ok := store.(rerunFlakeRecords)
	if !ok || b.StagingGitHub == nil {
		return nil
	}
	owed, err := records.PendingRerunFlakes(ctx, repo, 100)
	if err != nil {
		return err
	}
	var pending error
	for _, flakes := range owed {
		if err := b.writeRerunFlakes(ctx, store, records, repo, flakes); err != nil {
			batch := flakes.Batch
			pending = errors.Join(pending, fmt.Errorf("write the flaky tests of Actions run %d attempt %d from staging %s push %d: %w",
				batch.Actions.ID, batch.Actions.Attempt, batch.Run.Staging, batch.Run.Push, err))
		}
		if ctx.Err() != nil {
			break
		}
	}
	return pending
}

func (b *Bot) writeRerunFlakes(ctx context.Context, store LandStore, records rerunFlakeRecords, repo string, flakes RerunFlakes) error {
	batch := flakes.Batch
	first, err := b.StagingGitHub.FailedTargets(ctx, repo, GroupRun{ID: batch.Actions.ID, Attempt: batch.Actions.Attempt, HeadSHA: batch.Commit, BaseSHA: batch.BaseSHA})
	if err != nil {
		return err
	}
	var again []string
	if cievidence.Conclusion(flakes.Rerun.Conclusion) != cievidence.ConclusionSuccess {
		second, err := b.StagingGitHub.FailedTargets(ctx, repo, GroupRun{ID: flakes.Rerun.ID, Attempt: flakes.Rerun.Attempt, HeadSHA: batch.Commit, BaseSHA: batch.BaseSHA})
		if err != nil {
			return err
		}
		for _, job := range second.Jobs {
			again = append(again, job.failedTests()...)
		}
	}
	evidence := fmt.Sprintf("https://github.com/%s/actions/runs/%d/attempts/%d", repo, batch.Actions.ID, batch.Actions.Attempt)
	failures := map[string]string{}
	for _, job := range first.Jobs {
		for _, label := range job.failedTests() {
			if !slices.Contains(again, label) {
				failures[label] = evidence
			}
		}
	}
	if len(failures) > 0 {
		if err := store.RecordMainFailures(ctx, repo, batch, failures); err != nil {
			return err
		}
	}
	return records.AcknowledgeRerunFlakes(ctx, repo, batch.Run.Staging, batch.Run.Push, batch.Actions.ID)
}
