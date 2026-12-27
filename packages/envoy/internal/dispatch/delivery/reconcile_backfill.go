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

// CheckHistoryRequestsPerPass is the budget of GitHub requests one reconcile pass spends on the
// PR-checks history import, apart from the catch-up's CheckCatchupRequestsPerPass. The limit of 24
// hours a pass bounds windows, not requests: one busy hour can cost hundreds of listing and jobs
// pages. An hour the budget cuts short stays due, and the next pass lists it again from its last
// stored part.
const CheckHistoryRequestsPerPass = 200

const backfillWindow = time.Hour

const backfillWindowRuns = 500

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
	ctx = githubreads.WithBudget(ctx, CheckHistoryRequestsPerPass)
	production := settings.Production()
	recordThrough := func(until time.Time) error {
		return r.pool.QueryRow(ctx, `
			update delivery_check_history set through = greatest(through, $5)
			where repo = $1 and workflow_path = $2 and starts_at = $3 and ends_at = $4
			returning through
		`, queuedRepo, queuedPath, start, end, until).Scan(&through)
	}
	for i := 0; i < backfillWindowsPerPass && through.Before(end); i++ {
		until := through.Add(backfillWindow)
		if end.Before(until) {
			until = end
		}
		if err := r.backfillCheckWindow(ctx, owner, repo, repoFull, workflowPath, production, through, until, recordThrough); err != nil {
			if errors.Is(err, githubreads.ErrBudgetSpent) {
				slog.Info("dispatch delivery: import PR-checks history: request budget spent", "repo", queuedRepo, "through", formatWindowBound(through), "requests", githubreads.Spent(ctx))
				return nil
			}
			warn("window", err, "window_start", formatWindowBound(through), "window_end", formatWindowBound(until))
			githubreads.NoteFailuref(ctx, "import PR-checks history: %w", err)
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

func (r *Reconcile) backfillCheckWindow(ctx context.Context, owner, repo, repoFull, workflowPath string, production Production, since, until time.Time, advance func(time.Time) error) error {
	if truncated := since.Truncate(time.Second); !since.Equal(truncated) {
		since = truncated.Add(time.Second)
	}
	last := until.Add(-time.Nanosecond).Truncate(time.Second)
	if last.Before(since) {
		if advance != nil {
			return advance(until)
		}
		return nil
	}
	return r.listCheckRuns(ctx, owner, repo, workflowPath, since, last, backfillWindowRuns, nil,
		func(_, through time.Time, runs []FetchedRun, _ int) error {
			skipJobs, err := ListRunIDsSkippingJobs(ctx, r.pool, repoFull, runs)
			if err != nil {
				return fmt.Errorf("list PR-checks runs whose jobs the import skips: %w", err)
			}
			for _, run := range runs {
				if err := r.storeListedCheckRun(ctx, owner, repo, repoFull, production, run, skipJobs); err != nil {
					return fmt.Errorf("run %d: %w", run.RunID, err)
				}
			}
			if advance != nil {
				next := through.Add(time.Second)
				if next.After(until) {
					next = until
				}
				if err := advance(next); err != nil {
					return fmt.Errorf("record PR-checks history progress: %w", err)
				}
			}
			return nil
		})
}
