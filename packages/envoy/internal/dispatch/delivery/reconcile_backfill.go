package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// backfillWindowsPerPass bounds how many one-hour windows one pass's backfill walks. runOnce has
// no pass deadline, and walking every remaining hour of 28 days in one pass would hold the regular
// steps' five-minute catch-up for tens of minutes; at 24 windows a pass a backfill finishes in
// about 28 passes.
const backfillWindowsPerPass = 24

// backfillWindow is the backfill's unit of work: fixed, not a listing page, because GitHub lists
// a created=A..B window newest first, so progress taken from a page would sit near the window's
// newest edge and skip its older runs after a rate limit. An hour holds about 30 PR-check runs.
const backfillWindow = time.Hour

const checksBackfillStep = "backfill/runs/pr_checks"

// backfillChecksRuns walks older check runs once to fill facts such as the branch and triggering
// event on stored runs. Each hour's runs must be stored before progress moves to its end.
// After a rate limit the next pass lists the unfinished window again.
//
// Every failure is logged and the pass resumes next time, never returned: runOnce's health state
// (last_reconcile_at, last_error) describes the regular steps, which a backfill rate limit must
// not make look failed.
func (r *Reconcile) backfillChecksRuns(ctx context.Context, owner, repo string, settings DeliverySettings, now time.Time) {
	repoFull, workflowPath := settings.DeployRepo, settings.PRChecksWorkflowPath
	if sameWorkflow(workflowPath, settings.DeployWorkflowPath) {
		return
	}
	production := settings.Production()
	scope := runsProgressScope(repoFull, workflowPath)
	warn := func(message string, err error, args ...any) {
		slog.Warn("dispatch delivery: backfill PR-checks runs: "+message, append([]any{"error", err}, args...)...)
	}
	progress, err := readBackfillProgress(ctx, r.pool, checksBackfillStep, scope)
	if err != nil {
		warn("read progress", err)
		return
	}
	if !progress.found {
		if err := StartBackfillProgress(ctx, r.pool, checksBackfillStep, scope, now.Add(-BackfillWindow).Truncate(time.Second), now); err != nil {
			warn("start", err)
			return
		}
		// Read back rather than assume: another reconcile may have begun the same backfill first.
		if progress, err = readBackfillProgress(ctx, r.pool, checksBackfillStep, scope); err != nil || !progress.found {
			warn("read progress after starting", err)
			return
		}
	}
	for range backfillWindowsPerPass {
		if !progress.through.Before(progress.beganAt) {
			return
		}
		since := progress.through
		until := since.Add(backfillWindow)
		if progress.beganAt.Before(until) {
			until = progress.beganAt
		}
		if err := r.backfillCheckWindow(ctx, owner, repo, repoFull, workflowPath, production, since, until); err != nil {
			warn("window", err, "window_start", formatWindowBound(since), "window_end", formatWindowBound(until))
			return
		}
		if err := AdvanceBackfillProgress(ctx, r.pool, checksBackfillStep, scope, until); err != nil {
			warn("record progress", err, "through", formatWindowBound(until))
			return
		}
		progress.through = until
	}
}

// backfillCheckWindow lists every checks run created in [since, until) and only then stores them: a
// listing that fails part way writes nothing, and a store that fails part way leaves the window's
// progress unrecorded, so the next pass lists it again in full. GitHub's created qualifier is
// inclusive on both ends, so the window is asked for as since..until-1s, and the next window
// starts at until.
func (r *Reconcile) backfillCheckWindow(ctx context.Context, owner, repo, repoFull, workflowPath string, production Production, since, until time.Time) error {
	last := until.Add(-time.Second)
	if last.Before(since) {
		return nil
	}
	var runs []FetchedRun
	collect := func(_ time.Time, window []FetchedRun) error {
		runs = append(runs, window...)
		return nil
	}
	if err := ListWorkflowRuns(ctx, r.clock, r.github, owner, repo, workflowPath, since, last, githubResultCap, nil, collect); err != nil {
		return fmt.Errorf("list PR-checks workflow runs: %w", err)
	}
	skipJobs, err := ListRunIDsSkippingJobs(ctx, r.pool, repoFull, completedRunIDs(runs))
	if err != nil {
		return fmt.Errorf("list PR-checks runs whose jobs the backfill skips: %w", err)
	}
	for _, run := range runs {
		if err := r.storeListedCheckRun(ctx, owner, repo, repoFull, production, run, skipJobs); err != nil {
			return fmt.Errorf("run %d: %w", run.RunID, err)
		}
	}
	return nil
}
