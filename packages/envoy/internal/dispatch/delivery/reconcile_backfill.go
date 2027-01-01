package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const backfillWindowsPerPass = 24

const backfillWindow = time.Hour

const checksBackfillStep = "backfill/runs/pr_checks"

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
	if err := ListWorkflowRuns(ctx, r.clock, r.github, owner, repo, workflowPath, since, last, githubResultCap, githubapp.WorkflowRunsPageSize, nil, collect); err != nil {
		return fmt.Errorf("list PR-checks workflow runs: %w", err)
	}
	skipJobs, err := ListRunIDsSkippingJobs(ctx, r.pool, repoFull, runs)
	if err != nil {
		return fmt.Errorf("list PR-checks runs whose jobs the backfill skips: %w", err)
	}
	failed := failedJobsListingsOf(ctx)
	for _, run := range oneCopyPerRun(runs) {
		if failed.has(run) {
			skipJobs[run.RunID] = true
		}
		if err := r.storeListedCheckRun(ctx, owner, repo, repoFull, production, run, skipJobs, nil); err != nil {
			return fmt.Errorf("run %d: %w", run.RunID, err)
		}
	}
	return nil
}
