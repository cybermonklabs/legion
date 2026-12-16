package delivery

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// recoveredBySearchMessage is the message of the line the reconcile writes for each fact its
// merged-PR search or its deploy-run listing stored that no delivery had brought. A delivery that
// reached Dispatch stored the fact before the pass read it, so each such line names a GitHub
// delivery that failed, or one the pass read ahead of, which age_seconds tells apart: the seconds
// from GitHub's event to the pass that found it. The lines are what shows whether the search and
// the listing still recover anything, before either is cut.
const recoveredBySearchMessage = "dispatch delivery: recovered_by_search"

// logger is where the pass writes its recovered_by_search lines.
func (r *Reconcile) logger() *slog.Logger {
	if r.log != nil {
		return r.log
	}
	return slog.Default()
}

// logRecoveredPullRequest is the line of a merged pull request the search stored with no row of
// it stored before: its pull_request closed delivery, at its merge, stored nothing.
func (r *Reconcile) logRecoveredPullRequest(repoFull string, number int, mergedAt, now time.Time) {
	r.logger().Info(recoveredBySearchMessage, "source", "merged-PR search", "repo", repoFull, "number", number,
		"recovered", "pull_request", "delivery", "pull_request closed",
		"event_at", mergedAt.UTC().Format(time.RFC3339), "age_seconds", int64(now.Sub(mergedAt)/time.Second))
}

// pullRequestStored reports whether repo's pull request number has a delivery row.
func pullRequestStored(ctx context.Context, q store.Queryer, repo string, number int) (bool, error) {
	var stored bool
	err := q.QueryRow(ctx, `select exists (select 1 from delivery_pull_requests where repo = $1 and number = $2)`, repo, number).Scan(&stored)
	return stored, err
}

// storedRunState is what the deploy-run listing reads of a run's row on each side of its writes:
// whether the row records the run's end, the attempt it names, and whether its jobs are complete.
type storedRunState struct {
	concluded    bool
	attempt      *int
	jobsComplete bool
}

// readStoredRunStates reads the storedRunState of each of runIDs that repo stores, in one query.
func readStoredRunStates(ctx context.Context, pool *store.Pool, repo string, runIDs []int64) (map[int64]storedRunState, error) {
	states := make(map[int64]storedRunState, len(runIDs))
	if len(runIDs) == 0 {
		return states, nil
	}
	rows, err := pool.Query(ctx, `
		select run_id, completed_at is not null, run_attempt, jobs_complete from delivery_runs
		where repo = $1 and run_id = any($2)
	`, repo, runIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var state storedRunState
		if err := rows.Scan(&id, &state.concluded, &state.attempt, &state.jobsComplete); err != nil {
			return nil, err
		}
		states[id] = state
	}
	return states, rows.Err()
}

// fetchedRunIDs is the ids of runs, in order.
func fetchedRunIDs(runs []FetchedRun) []int64 {
	ids := make([]int64, len(runs))
	for i, run := range runs {
		ids[i] = run.RunID
	}
	return ids
}

// recoveredRunFact is the first fact the pass wrote of a run that its row lacked, judged from the
// row before the pass's writes (before, absent where !wasStored) and after them (after, absent where
// !isStored): the run itself, where no row was stored; its attempt, where the row named another; its
// end; and its complete jobs, which the intake reads once the run ends. "" where the pass wrote
// none of them. Each names the workflow_run delivery that would have stored it and every fact after
// it.
func recoveredRunFact(before storedRunState, wasStored bool, after storedRunState, isStored bool) string {
	switch {
	case !isStored:
		return ""
	case !wasStored:
		return "run"
	case (before.attempt == nil) != (after.attempt == nil) || before.attempt != nil && *before.attempt != *after.attempt:
		return "attempt"
	case !before.concluded && after.concluded:
		return "conclusion"
	case !before.jobsComplete && after.jobsComplete:
		return "jobs"
	}
	return ""
}

// logRecoveredRuns writes the line of each run of runs whose row the deploy-run listing's writes
// gave a fact it lacked (recoveredRunFact), with before the rows as the pass read them ahead of
// those writes. It judges every run the pass wrote, a run whose jobs it then failed to read among
// them, since the next pass finds its row and so would never judge it. A failed read of the rows
// after the writes is logged at ERROR with the runs it leaves unjudged, so a reading of the lines
// does not take them for none.
func (r *Reconcile) logRecoveredRuns(ctx context.Context, repoFull string, runs []FetchedRun, before map[int64]storedRunState, now time.Time) {
	if len(runs) == 0 {
		return
	}
	after, err := readStoredRunStates(ctx, r.pool, repoFull, fetchedRunIDs(runs))
	if err != nil {
		r.logger().Error("dispatch delivery: recovered_by_search not judged", "source", "deploy-run listing", "repo", repoFull,
			"run_ids", fetchedRunIDs(runs), "error", err)
		return
	}
	for _, run := range runs {
		was, wasStored := before[run.RunID]
		is, isStored := after[run.RunID]
		fact := recoveredRunFact(was, wasStored, is, isStored)
		if fact == "" {
			continue
		}
		delivery, at := "workflow_run", run.CreatedAt
		if run.CompletedAt != nil {
			delivery, at = "workflow_run completed", *run.CompletedAt
		}
		attempt := "unknown"
		if run.RunAttempt != nil {
			attempt = strconv.Itoa(*run.RunAttempt)
		}
		r.logger().Info(recoveredBySearchMessage, "source", "deploy-run listing", "repo", repoFull, "run_id", run.RunID,
			"run_attempt", attempt, "recovered", fact, "delivery", delivery,
			"event_at", at.UTC().Format(time.RFC3339), "age_seconds", int64(now.Sub(at)/time.Second))
	}
}
