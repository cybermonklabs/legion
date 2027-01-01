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
		through, held, err := r.backfillCheckWindow(ctx, owner, repo, repoFull, workflowPath, production, since, until)
		if err != nil {
			warn("window", err, "window_start", formatWindowBound(since), "window_end", formatWindowBound(until))
			return
		}
		if err := AdvanceBackfillProgress(ctx, r.pool, checksBackfillStep, scope, through); err != nil {
			warn("record progress", err, "through", formatWindowBound(through))
			return
		}
		if held {
			return
		}
		progress.through = through
	}
}

// backfillCarry is the rest of a backfill window whose progress the backfill held
// (backfillCheckWindow): every copy the window's listing held of each run created at or after the
// run the backfill held at. The next pass of this Reconcile starts its backfill where it held
// (since), stores these runs in place of listing the window again, and records the window's end
// (until), so a held window costs main's one workflow-run listing. A pass of another process, or
// one after backfillCarryLifetime, finds no carry and lists the window from since again: one
// listing more than main for that window.
type backfillCarry struct {
	scope        string
	since, until time.Time
	listedAt     time.Time
	runs         []FetchedRun
}

// backfillCarryLifetime is how long a carry stands in for its window's listing: the next pass and
// one missed tick.
func (r *Reconcile) backfillCarryLifetime() time.Duration {
	return 2 * r.tickInterval()
}

// takeBackfillCarry answers the carry of the window that starts at since, and drops any carry.
func (r *Reconcile) takeBackfillCarry(scope string, since time.Time) (backfillCarry, bool) {
	carry := r.backfillCarry
	r.backfillCarry = nil
	if carry == nil || carry.scope != scope || !carry.since.Equal(since) || r.clock.Now().Sub(carry.listedAt) > r.backfillCarryLifetime() {
		return backfillCarry{}, false
	}
	return *carry, true
}

// backfillCheckWindow stores each run created in [since, until) and lists the jobs of each completed
// one its skip list (ListRunIDsSkippingJobs, read from every copy) does not skip, as main's does,
// and answers how far it stored them. It lists no jobs of a run whose jobs the pass's reconcile
// listing already listed (passJobsListings): there it holds, storing only the runs created before
// that run, and answers that run's creation (or since, where the listing put the run before it),
// with held true. The pass ends its backfill there, and the next pass starts at that run and lists
// its jobs, unless its own reconcile listing lists them first, in which case it holds again. So a
// pass lists a run's jobs once, and no run of the window is passed over: a run the reconcile
// listing failed on, or answered with no jobs, near the floor of that listing's range, is listed by
// a later backfill as main's backfill lists it in the same pass. A window whose listing or whose
// store fails answers an error, and the backfill lists it again in its next pass, as main's does.
func (r *Reconcile) backfillCheckWindow(ctx context.Context, owner, repo, repoFull, workflowPath string, production Production, since, until time.Time) (time.Time, bool, error) {
	scope := runsProgressScope(repoFull, workflowPath)
	var runs []FetchedRun
	if carry, ok := r.takeBackfillCarry(scope, since); ok {
		runs, until = carry.runs, carry.until
	} else {
		last := until.Add(-time.Second)
		if last.Before(since) {
			return until, false, nil
		}
		collect := func(_ time.Time, window []FetchedRun) error {
			runs = append(runs, window...)
			return nil
		}
		if err := ListWorkflowRuns(ctx, r.clock, r.github, owner, repo, workflowPath, since, last, githubResultCap, githubapp.WorkflowRunsPageSize, nil, collect); err != nil {
			return since, false, fmt.Errorf("list PR-checks workflow runs: %w", err)
		}
	}
	skipJobs, err := ListRunIDsSkippingJobs(ctx, r.pool, repoFull, runs)
	if err != nil {
		return since, false, fmt.Errorf("list PR-checks runs whose jobs the backfill skips: %w", err)
	}
	kept := oneCopyPerRun(runs)
	heldAt, held := runListedThisPass(ctx, kept, skipJobs)
	for _, run := range kept {
		if held && !run.CreatedAt.Before(heldAt) {
			continue
		}
		if err := r.storeListedCheckRun(ctx, owner, repo, repoFull, production, run, skipJobs, nil); err != nil {
			return since, false, fmt.Errorf("run %d: %w", run.RunID, err)
		}
	}
	if !held {
		return until, false, nil
	}
	through := since
	if heldAt.After(since) {
		through = heldAt
	}
	carry := &backfillCarry{scope: scope, since: through, until: until, listedAt: r.clock.Now()}
	for _, run := range runs {
		if !run.CreatedAt.Before(heldAt) {
			carry.runs = append(carry.runs, run)
		}
	}
	r.backfillCarry = carry
	return through, true, nil
}

// runListedThisPass answers the creation of the earliest of runs whose jobs the backfill would list
// (completed, and not in skipJobs) and whose jobs the pass's reconcile listing already listed
// (passJobsListings), and whether there is one.
func runListedThisPass(ctx context.Context, runs []FetchedRun, skipJobs map[int64]bool) (time.Time, bool) {
	listed := passJobsListingsOf(ctx)
	var at time.Time
	found := false
	for _, run := range runs {
		if run.CompletedAt == nil || skipJobs[run.RunID] || !listed.has(run.RunID) {
			continue
		}
		if !found || run.CreatedAt.Before(at) {
			at, found = run.CreatedAt, true
		}
	}
	return at, found
}
