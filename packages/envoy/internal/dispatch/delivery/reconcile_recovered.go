package delivery

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const recoveredBySearchMessage = "dispatch delivery: recovered_by_search"

func (r *Reconcile) logger() *slog.Logger {
	if r.log != nil {
		return r.log
	}
	return slog.Default()
}

func (r *Reconcile) logRecoveredPullRequest(repoFull string, number int, mergedAt, now time.Time) {
	r.logger().Info(recoveredBySearchMessage, "source", "merged-PR search", "repo", repoFull, "number", number,
		"recovered", "pull_request", "delivery", "pull_request closed",
		"event_at", mergedAt.UTC().Format(time.RFC3339), "age_seconds", int64(now.Sub(mergedAt)/time.Second))
}

func pullRequestStored(ctx context.Context, q store.Queryer, repo string, number int) (bool, error) {
	var stored bool
	err := q.QueryRow(ctx, `select exists (select 1 from delivery_pull_requests where repo = $1 and number = $2)`, repo, number).Scan(&stored)
	return stored, err
}

type storedRunState struct {
	concluded    bool
	attempt      *int
	jobsComplete bool
}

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

func fetchedRunIDs(runs []FetchedRun) []int64 {
	ids := make([]int64, len(runs))
	for i, run := range runs {
		ids[i] = run.RunID
	}
	return ids
}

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
		r.logger().Info(recoveredBySearchMessage, "source", "deploy-run listing", "repo", repoFull, "run_id", run.RunID,
			"run_attempt", attemptText(run.RunAttempt), "recovered", fact, "delivery", delivery,
			"event_at", at.UTC().Format(time.RFC3339), "age_seconds", int64(now.Sub(at)/time.Second))
	}
}
