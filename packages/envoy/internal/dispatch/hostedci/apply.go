package hostedci

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

func statusRank(status string) int {
	switch status {
	case "in_progress":
		return 1
	case "completed":
		return 2
	}
	return 0
}

type storedState struct {
	status, conclusion, deliveryID string
}

type change int

const (
	unchanged change = iota
	refreshed
	advanced
	conflicted
)

func judge(stored storedState, status, conclusion, deliveryID string) change {
	switch {
	case stored.deliveryID == deliveryID:
		return unchanged
	case statusRank(status) > statusRank(stored.status):
		return advanced
	case status == "completed" && stored.status == "completed" && conclusion != stored.conclusion:
		return conflicted
	}
	return refreshed
}

func apply(ctx context.Context, tx pgx.Tx, d Delivery, r received) error {
	if d.Omitted {
		return errors.New("hostedci: an omitted body has no run or job to apply")
	}
	if d.Event == contracts.GithubWorkflowRun {
		return applyRun(ctx, tx, d, r)
	}
	return applyJob(ctx, tx, d, r)
}

func applyRun(ctx context.Context, tx pgx.Tx, d Delivery, r received) error {
	run := d.Run
	inserted, err := tx.Exec(ctx, `insert into hosted_ci_runs (repo, run_id, run_attempt, workflow_path, head_branch, head_sha, event,
		status, conclusion, run_started_at, github_updated_at, delivery_id, stream_seq, published_at, first_received_at, last_received_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $15)
		on conflict (repo, run_id, run_attempt) do nothing`,
		d.Repository, run.ID, run.Attempt, run.WorkflowPath, run.HeadBranch, run.HeadSHA, run.Event, run.Status, run.Conclusion,
		run.StartedAt, run.UpdatedAt, d.DeliveryID, int64(r.seq), r.published, r.at)
	if err != nil {
		return fmt.Errorf("hostedci: insert the run: %w", err)
	}
	if inserted.RowsAffected() == 1 {
		return nil
	}
	var stored storedState
	if err := tx.QueryRow(ctx, `select status, conclusion, delivery_id from hosted_ci_runs
		where repo = $1 and run_id = $2 and run_attempt = $3 for update`, d.Repository, run.ID, run.Attempt).
		Scan(&stored.status, &stored.conclusion, &stored.deliveryID); err != nil {
		return fmt.Errorf("hostedci: read the stored run: %w", err)
	}
	switch judge(stored, run.Status, run.Conclusion, d.DeliveryID) {
	case unchanged:
		return nil
	case advanced:
		_, err = tx.Exec(ctx, `update hosted_ci_runs set workflow_path = $4, head_branch = $5, head_sha = $6, event = $7, status = $8,
			conclusion = $9, run_started_at = coalesce($10, run_started_at), github_updated_at = coalesce($11, github_updated_at),
			delivery_id = $12, stream_seq = $13, published_at = $14, first_received_at = least(first_received_at, $15),
			last_received_at = greatest(last_received_at, $15)
			where repo = $1 and run_id = $2 and run_attempt = $3`,
			d.Repository, run.ID, run.Attempt, run.WorkflowPath, run.HeadBranch, run.HeadSHA, run.Event, run.Status, run.Conclusion,
			run.StartedAt, run.UpdatedAt, d.DeliveryID, int64(r.seq), r.published, r.at)
	case conflicted:
		_, err = tx.Exec(ctx, `update hosted_ci_runs set conflict = true, first_received_at = least(first_received_at, $4),
			last_received_at = greatest(last_received_at, $4) where repo = $1 and run_id = $2 and run_attempt = $3`,
			d.Repository, run.ID, run.Attempt, r.at)
	default:
		_, err = tx.Exec(ctx, `update hosted_ci_runs set first_received_at = least(first_received_at, $4),
			last_received_at = greatest(last_received_at, $4) where repo = $1 and run_id = $2 and run_attempt = $3`,
			d.Repository, run.ID, run.Attempt, r.at)
	}
	if err != nil {
		return fmt.Errorf("hostedci: update the run: %w", err)
	}
	return nil
}

func applyJob(ctx context.Context, tx pgx.Tx, d Delivery, r received) error {
	job := d.Job
	inserted, err := tx.Exec(ctx, `insert into hosted_ci_jobs (repo, run_id, run_attempt, job_id, name, head_sha, status, conclusion,
		started_at, completed_at, delivery_id, stream_seq, published_at, first_received_at, last_received_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $14)
		on conflict (repo, run_id, run_attempt, job_id) do nothing`,
		d.Repository, job.RunID, job.RunAttempt, job.ID, job.Name, job.HeadSHA, job.Status, job.Conclusion,
		job.StartedAt, job.CompletedAt, d.DeliveryID, int64(r.seq), r.published, r.at)
	if err != nil {
		return fmt.Errorf("hostedci: insert the job: %w", err)
	}
	if inserted.RowsAffected() == 1 {
		return nil
	}
	var stored storedState
	if err := tx.QueryRow(ctx, `select status, conclusion, delivery_id from hosted_ci_jobs
		where repo = $1 and run_id = $2 and run_attempt = $3 and job_id = $4 for update`, d.Repository, job.RunID, job.RunAttempt, job.ID).
		Scan(&stored.status, &stored.conclusion, &stored.deliveryID); err != nil {
		return fmt.Errorf("hostedci: read the stored job: %w", err)
	}
	switch judge(stored, job.Status, job.Conclusion, d.DeliveryID) {
	case unchanged:
		return nil
	case advanced:
		_, err = tx.Exec(ctx, `update hosted_ci_jobs set name = $5, head_sha = $6, status = $7, conclusion = $8,
			started_at = coalesce($9, started_at), completed_at = coalesce($10, completed_at), delivery_id = $11, stream_seq = $12,
			published_at = $13, first_received_at = least(first_received_at, $14), last_received_at = greatest(last_received_at, $14)
			where repo = $1 and run_id = $2 and run_attempt = $3 and job_id = $4`,
			d.Repository, job.RunID, job.RunAttempt, job.ID, job.Name, job.HeadSHA, job.Status, job.Conclusion,
			job.StartedAt, job.CompletedAt, d.DeliveryID, int64(r.seq), r.published, r.at)
	case conflicted:
		_, err = tx.Exec(ctx, `update hosted_ci_jobs set conflict = true, first_received_at = least(first_received_at, $5),
			last_received_at = greatest(last_received_at, $5) where repo = $1 and run_id = $2 and run_attempt = $3 and job_id = $4`,
			d.Repository, job.RunID, job.RunAttempt, job.ID, r.at)
	default:
		_, err = tx.Exec(ctx, `update hosted_ci_jobs set first_received_at = least(first_received_at, $5),
			last_received_at = greatest(last_received_at, $5) where repo = $1 and run_id = $2 and run_attempt = $3 and job_id = $4`,
			d.Repository, job.RunID, job.RunAttempt, job.ID, r.at)
	}
	if err != nil {
		return fmt.Errorf("hostedci: update the job: %w", err)
	}
	return nil
}
