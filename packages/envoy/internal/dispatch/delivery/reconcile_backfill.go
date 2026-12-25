package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

const backfillWindowsPerPass = 24

const backfillWindow = time.Hour

// backfillChecksRuns imports one pass's windows of the oldest ended range of PR-checks history that
// is left (delivery_check_history), after it queues the range of a configured repository that holds
// none: PutSettings queues one at a repository's first save, and the migration enrolled every
// repository configured before it, so a repository left with no range was saved by a pod of a
// release before this one, during the roll or after an image rollback.
func (r *Reconcile) backfillChecksRuns(ctx context.Context, owner, repo string, settings DeliverySettings, now time.Time) error {
	repoFull, workflowPath := settings.DeployRepo, settings.PRChecksWorkflowPath
	if sameWorkflow(workflowPath, settings.DeployWorkflowPath) {
		return nil
	}
	if err := r.enrollCheckHistory(ctx); err != nil {
		return err
	}
	var start, end, through time.Time
	var queuedRepo, queuedPath string
	err := r.pool.QueryRow(ctx, `
		select repo, workflow_path, starts_at, ends_at, through
		from delivery_check_history
		where lower(repo) = lower($1) and through < ends_at and ends_at <= $3
			and (workflow_path = $2
				or (strpos($2, '/') = 0 and workflow_path = '.github/workflows/' || $2)
				or (strpos(workflow_path, '/') = 0 and $2 = '.github/workflows/' || workflow_path))
		order by starts_at, ends_at, repo, workflow_path limit 1
	`, repoFull, workflowPath, now).Scan(&queuedRepo, &queuedPath, &start, &end, &through)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read queued PR-checks history: %w", err)
	}
	warn := func(message string, err error, args ...any) {
		slog.Warn("dispatch delivery: import PR-checks history: "+message,
			append([]any{"error", err, "repo", queuedRepo, "workflow", queuedPath}, args...)...)
	}
	production := settings.Production()
	for i := 0; i < backfillWindowsPerPass && through.Before(end); i++ {
		until := through.Add(backfillWindow)
		if end.Before(until) {
			until = end
		}
		if err := r.backfillCheckWindow(ctx, owner, repo, repoFull, workflowPath, production, through, until); err != nil {
			warn("window", err, "window_start", formatWindowBound(through), "window_end", formatWindowBound(until))
			githubreads.NoteFailuref(ctx, "import PR-checks history: %w", err)
			return nil
		}
		if err := r.pool.QueryRow(ctx, `
			update delivery_check_history set through = greatest(through, $5)
			where repo = $1 and workflow_path = $2 and starts_at = $3 and ends_at = $4
			returning through
		`, queuedRepo, queuedPath, start, end, until).Scan(&through); err != nil {
			warn("record progress", err, "through", formatWindowBound(until))
			return nil
		}
	}
	return nil
}

func (r *Reconcile) enrollCheckHistory(ctx context.Context) error {
	var repo, workflowPath string
	var start, end time.Time
	err := r.pool.QueryRow(ctx, `
		insert into delivery_check_history (repo, workflow_path, starts_at, ends_at, through, automatic)
		select deploy_repo, pr_checks_workflow_path,
			date_trunc('second', updated_at) - $1::interval, date_trunc('second', updated_at),
			date_trunc('second', updated_at) - $1::interval, true
		from delivery_settings settings
		where singleton and not exists (
			select 1 from delivery_check_history history
			where history.automatic and lower(history.repo) = lower(settings.deploy_repo))
		on conflict do nothing
		returning repo, workflow_path, starts_at, ends_at
	`, BackfillWindow).Scan(&repo, &workflowPath, &start, &end)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("queue the PR-checks history of a repository saved with no range: %w", err)
	}
	slog.Info("dispatch delivery: import PR-checks history: queued the range of a repository a release before this one saved",
		"repo", repo, "workflow", workflowPath, "starts_at", formatWindowBound(start), "ends_at", formatWindowBound(end))
	return nil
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
	if err := ListWorkflowRuns(ctx, r.clock, r.github, owner, repo, workflowPath, since, last, githubResultCap, nil, collect); err != nil {
		return fmt.Errorf("list PR-checks workflow runs: %w", err)
	}
	skipJobs, err := ListRunIDsSkippingJobs(ctx, r.pool, repoFull, runs)
	if err != nil {
		return fmt.Errorf("list PR-checks runs whose jobs the import skips: %w", err)
	}
	for _, run := range runs {
		if err := r.storeListedCheckRun(ctx, owner, repo, repoFull, production, run, skipJobs); err != nil {
			return fmt.Errorf("run %d: %w", run.RunID, err)
		}
	}
	return nil
}
