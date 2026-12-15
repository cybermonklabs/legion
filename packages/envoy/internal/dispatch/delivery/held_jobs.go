package delivery

// held_jobs.go holds the jobs the CI intake took from their deliveries before the run's row held
// their attempt (delivery_held_jobs, migration 20261215200141): GitHub's deliveries arrive out of
// order, so a re-run's jobs can come before its workflow_run, and a job is written only while the
// run's row holds its attempt and commit (upsertRunJobs, held). A write of the run applies the jobs
// held for the attempt it stores (upsertRun), and the delivery reconcile's repair drops a held job
// no write applied within BackfillWindow, once no owed read of its run can apply it
// (Reconcile.dropExpiredHeldJobs).

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// holdRunJob holds job, of the attempt job.RunAttempt names at commit headSHA, held at at. A job
// held again of the same run, attempt and name replaces the one held, unless the one held has
// finished and job has not, as a write of a run's jobs keeps the finished one within an attempt
// (replacesJob). The new row, or the replaced one, takes a new revision. The statement locks the
// run's row as a write of the run does (upsertRun), so a write that ran beside it either reads the
// held job in its own transaction, or commits before the caller's applyHeldJobs reads the row.
func holdRunJob(ctx context.Context, pool *store.Pool, job DeliveryRunJob, headSHA string, at time.Time) error {
	var conclusion, stepConclusion *string
	if job.Conclusion != nil {
		c := string(*job.Conclusion)
		conclusion = &c
	}
	if job.ApplyStepConclusion != nil {
		c := string(*job.ApplyStepConclusion)
		stepConclusion = &c
	}
	_, err := pool.Exec(ctx, `
		with locked as materialized (
			select repo, run_id from delivery_runs where repo = $1 and run_id = $2 for no key update
		)
		insert into delivery_held_jobs as h (repo, run_id, run_attempt, name, head_sha, started_at, completed_at, conclusion,
			apply_step, apply_step_conclusion, held_at)
		select locked.repo, locked.run_id, $3::bigint, $4::text, $5::text, $6::timestamptz, $7::timestamptz, $8::text, $9::text, $10::text,
			$11::timestamptz
		from locked
		on conflict (repo, run_id, run_attempt, name) do update set
			head_sha = excluded.head_sha, started_at = excluded.started_at, completed_at = excluded.completed_at,
			conclusion = excluded.conclusion, apply_step = excluded.apply_step, apply_step_conclusion = excluded.apply_step_conclusion,
			held_at = excluded.held_at, revision = excluded.revision
		where h.completed_at is null or excluded.completed_at is not null`,
		job.Repo, job.RunID, job.RunAttempt, job.Name, headSHA, job.StartedAt, job.CompletedAt, conclusion,
		job.ApplyStep, stepConclusion, at)
	return err
}

// applyHeldJobs writes the jobs held for repo's run runID of the attempt and commit its row holds
// (upsertRunJobs, held), for no delivery, and deletes them once written, with every job held of an
// earlier attempt, or of that attempt at another commit, which no write takes. A job held again
// while they were written has a new revision, and stays held for the next write of the run; so do
// the jobs a row that moved on meanwhile did not take.
func applyHeldJobs(ctx context.Context, pool *store.Pool, repo string, runID int64) error {
	rows, err := pool.Query(ctx, `
		select h.revision, coalesce(h.run_attempt = r.run_attempt and h.head_sha = r.head_sha, false), h.run_attempt, h.head_sha,
			h.name, h.started_at, h.completed_at, h.conclusion, h.apply_step, h.apply_step_conclusion
		from delivery_held_jobs h join delivery_runs r on r.repo = h.repo and r.run_id = h.run_id
		where h.repo = $1 and h.run_id = $2 and h.run_attempt <= r.run_attempt`, repo, runID)
	if err != nil {
		return fmt.Errorf("read the jobs held for run %d of %s: %w", runID, repo, err)
	}
	defer rows.Close()
	var (
		applied, stale []int64
		jobs           []DeliveryRunJob
		head           runHead
	)
	for rows.Next() {
		var (
			revision                   int64
			applies                    bool
			attempt                    int
			sha                        string
			conclusion, stepConclusion *string
		)
		job := DeliveryRunJob{Repo: repo, RunID: runID, RunAttempt: &attempt}
		if err := rows.Scan(&revision, &applies, &attempt, &sha, &job.Name, &job.StartedAt, &job.CompletedAt, &conclusion,
			&job.ApplyStep, &stepConclusion); err != nil {
			return fmt.Errorf("read a job held for run %d of %s: %w", runID, repo, err)
		}
		if !applies {
			stale = append(stale, revision)
			continue
		}
		if conclusion != nil {
			c := DeliveryJobConclusion(*conclusion)
			job.Conclusion = &c
		}
		if stepConclusion != nil {
			c := DeliveryJobConclusion(*stepConclusion)
			job.ApplyStepConclusion = &c
		}
		jobs, applied, head = append(jobs, job), append(applied, revision), runHead{attempt: attempt, sha: sha}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the jobs held for run %d of %s: %w", runID, repo, err)
	}
	if len(jobs) > 0 {
		err := upsertRunJobs(withoutDeliveryID(ctx), pool, repo, runID, jobs, false, nil, "", &head)
		switch {
		case errors.Is(err, ErrRunGone):
			applied = nil
		case err != nil:
			return fmt.Errorf("write the jobs held for run %d of %s: %w", runID, repo, err)
		}
	}
	done := append(stale, applied...)
	if len(done) == 0 {
		return nil
	}
	if _, err := pool.Exec(ctx, `delete from delivery_held_jobs where repo = $1 and run_id = $2 and revision = any($3)`, repo, runID, done); err != nil {
		return fmt.Errorf("delete the jobs held for run %d of %s that its row took: %w", runID, repo, err)
	}
	return nil
}

// heldJobsDropped is the jobs of one run attempt dropHeldJobsBefore deleted: the run, the attempt
// and how many jobs.
type heldJobsDropped struct {
	repo                 string
	runID, attempt, jobs int64
}

// heldRunsBefore is each run a job held before floor is of that its row can take now: the row holds
// that job's attempt or a later one, so applyHeldJobs writes or deletes it. A job of a later attempt
// than its row's waits for a write of the run, and costs the repair's pass nothing meanwhile.
func heldRunsBefore(ctx context.Context, pool *store.Pool, floor time.Time) ([]runKey, error) {
	rows, err := pool.Query(ctx, `
		select distinct h.repo, h.run_id from delivery_held_jobs h
		join delivery_runs r on r.repo = h.repo and r.run_id = h.run_id
		where h.held_at < $1 and h.run_attempt <= r.run_attempt
		order by h.repo, h.run_id`, floor)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (runKey, error) {
		var run runKey
		err := row.Scan(&run.repo, &run.runID)
		return run, err
	})
}

// dropHeldJobsBefore deletes every job held before floor of a run no read is owed of: any owed read
// of the run, at any attempt, stores the attempt GitHub reports, whose write applies the job, or
// deletes it as an earlier attempt's (applyHeldJobs). It answers what it deleted of each run
// attempt.
func dropHeldJobsBefore(ctx context.Context, pool *store.Pool, floor time.Time) ([]heldJobsDropped, error) {
	rows, err := pool.Query(ctx, `
		with dropped as (
			delete from delivery_held_jobs h where h.held_at < $1 and not exists (
				select 1 from delivery_reads_owed o where o.repo = h.repo and o.subject = 'run' and o.number = h.run_id)
			returning h.repo, h.run_id, h.run_attempt)
		select repo, run_id, run_attempt, count(*) from dropped group by repo, run_id, run_attempt order by repo, run_id, run_attempt`, floor)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (heldJobsDropped, error) {
		var held heldJobsDropped
		err := row.Scan(&held.repo, &held.runID, &held.attempt, &held.jobs)
		return held, err
	})
}
