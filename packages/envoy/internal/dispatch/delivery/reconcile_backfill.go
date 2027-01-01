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
		until := backfillWindowEnd(since, progress.beganAt)
		taken, carried := r.takeBackfillCarry(scope, since)
		var carry *backfillCarry
		if carried {
			carry = &taken
		}
		// keep puts back the carry this window took, so the next pass, whose backfill starts at
		// since again, reads the same runs from it rather than listing the window again: after a
		// window that fails, and after a window whose progress write fails, which leaves the
		// progress at since as a failed window does. A window listed afresh has no carry to put
		// back: after its progress write fails, the next pass lists it again, as main's next pass
		// does after its own failed write, unless the window held at since and left its carry there.
		keep := func() {
			if carried {
				taken.listedAt = r.clock.Now()
				r.backfillCarry = &taken
			}
		}
		through, held, err := r.backfillCheckWindow(ctx, owner, repo, repoFull, workflowPath, production, since, until, carry)
		if err != nil {
			keep()
			warn("window", err, "window_start", formatWindowBound(since), "window_end", formatWindowBound(until))
			return
		}
		if err := AdvanceBackfillProgress(ctx, r.pool, checksBackfillStep, scope, through); err != nil {
			keep()
			warn("record progress", err, "through", formatWindowBound(through))
			return
		}
		if held {
			return
		}
		progress.through = through
	}
}

// backfillWindowEnd answers the end of the backfill window that since falls in. The windows are
// main's: backfillWindow long from the backfill's start, which StartBackfillProgress records as
// beganAt less BackfillWindow, to the second, and the last ends at beganAt. A backfill that held
// inside a window (backfillCheckWindow) resumes at the run it held at, so the window it lists then
// is the rest of that window, and the windows after it stay main's. A since on the windows' bounds,
// or before the start, ends its window backfillWindow after it, as main's does.
func backfillWindowEnd(since, beganAt time.Time) time.Time {
	start := beganAt.Add(-BackfillWindow).Truncate(time.Second)
	until := since.Add(backfillWindow)
	if offset := since.Sub(start); offset > 0 && offset%backfillWindow != 0 {
		until = start.Add((offset/backfillWindow + 1) * backfillWindow)
	}
	if beganAt.Before(until) {
		until = beganAt
	}
	return until
}

// backfillCarry is the rest of a backfill window whose progress the backfill held
// (backfillCheckWindow): every copy the window's listing held of each run created at or after the
// run the backfill held at. The next pass of this Reconcile starts its backfill where it held
// (since), stores these runs in place of listing the window again, and records the window's end
// (until), so a held window costs main's one workflow-run listing. A pass that fails in the
// window after taking its carry, or whose progress write after the window fails, puts the carry
// back for the next pass (backfillChecksRuns).
//
// The carry lives in this process's memory alone, which is a named limit of INFRA-3663: only on
// the failure path (the ordinary listing's 500, or another answer that is not final) plus a
// takeover, a restart, or a gap over 10 minutes (backfillCarryLifetime) between passes while the
// backfill is held, the backfill lists that one-hour window again, from the run it held at to the
// window's end (backfillWindowEnd): at most 1 extra runs listing of that window (its pages) per
// held run per lost carry, on the repository's installation token. A pass lists at most one window
// at which it holds, and it ends its backfill there, so a pass adds at most one such listing. The
// hold repeats while the pass's workflow-run listing asks GitHub for the held run's jobs in each
// pass without a final answer; a pass that finds the carry lists nothing for it.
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
// store fails answers an error, and the backfill tries it again in its next pass, as main's does.
// carried, where it is not nil, is the carry of the window that starts at since
// (takeBackfillCarry): the window stores its runs, up to its end, in place of listing them. Its
// caller puts the carry back where the window fails or its progress write does
// (backfillChecksRuns), so the next pass reads the same runs again without listing the window.
func (r *Reconcile) backfillCheckWindow(ctx context.Context, owner, repo, repoFull, workflowPath string, production Production, since, until time.Time, carried *backfillCarry) (time.Time, bool, error) {
	scope := runsProgressScope(repoFull, workflowPath)
	var runs []FetchedRun
	if carried != nil {
		runs, until = carried.runs, carried.until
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
