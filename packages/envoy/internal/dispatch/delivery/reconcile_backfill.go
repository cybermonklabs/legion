package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

const backfillWindowsPerPass = 24

const backfillWindow = time.Hour

func backfillStep(kind DeliveryRunKind) string {
	return "backfill/runs/" + string(kind)
}

const createdAtBackfillStep = "backfill/created_at/" + string(DeliveryRunKindDeploy)

func (r *Reconcile) backfillRuns(ctx context.Context, step, owner, repo, repoFull, workflowPath string, kind DeliveryRunKind, production Production, now time.Time) {
	scope := runsProgressScope(repoFull, workflowPath)
	warn := func(message string, err error, args ...any) {
		slog.Warn("dispatch delivery: backfill runs: "+message, append([]any{"step", step, "error", err}, args...)...)
	}
	progress, err := readBackfillProgress(ctx, r.pool, step, scope)
	if err != nil {
		warn("read progress", err)
		return
	}
	if !progress.found {
		if err := StartBackfillProgress(ctx, r.pool, step, scope, now.Add(-BackfillWindow).Truncate(time.Second), now); err != nil {
			warn("start", err)
			return
		}
		if progress, err = readBackfillProgress(ctx, r.pool, step, scope); err != nil || !progress.found {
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
		if err := r.backfillWindow(ctx, owner, repo, repoFull, workflowPath, kind, production, since, until); err != nil {
			warn("window", err, "window_start", formatWindowBound(since), "window_end", formatWindowBound(until))
			return
		}
		if err := AdvanceBackfillProgress(ctx, r.pool, step, scope, until); err != nil {
			warn("record progress", err, "through", formatWindowBound(until))
			return
		}
		progress.through = until
	}
}

func (r *Reconcile) backfillWindow(ctx context.Context, owner, repo, repoFull, workflowPath string, kind DeliveryRunKind, production Production, since, until time.Time) error {
	last := until.Add(-time.Second)
	if last.Before(since) {
		return nil
	}
	var runs []FetchedRun
	collect := func(_ time.Time, window []FetchedRun) error {
		runs = append(runs, window...)
		return nil
	}
	if err := listWorkflowRuns(ctx, r.clock, r.github, owner, repo, workflowPath, since, last, githubResultCap, nil, collect, reconciledView(workflowPath)); err != nil {
		return fmt.Errorf("list %s workflow runs: %w", kind, err)
	}
	skipJobs, err := ListRunIDsSkippingJobs(ctx, r.pool, repoFull, completedRunIDs(runs))
	if err != nil {
		return fmt.Errorf("list %s runs whose jobs the backfill skips: %w", kind, err)
	}
	for _, run := range runs {
		if err := r.reconcileRun(ctx, owner, repo, repoFull, kind, production, run, skipJobs); err != nil {
			return fmt.Errorf("run %d: %w", run.RunID, err)
		}
	}
	return nil
}
