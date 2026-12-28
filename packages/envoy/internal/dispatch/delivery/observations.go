package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type stepEvidence struct {
	Conclusion *DeliveryJobConclusion `json:"conclusion"`
}

func stepsOf(job DeliveryRunJob) (string, bool, error) {
	steps := map[string]stepEvidence{}
	switch {
	case job.Steps != nil:
		for _, step := range job.Steps {
			if _, seen := steps[step.Name]; !seen {
				steps[step.Name] = stepEvidence{Conclusion: mapJobConclusion(step.Conclusion)}
			}
		}
	case job.ApplyStep != nil:
		steps[*job.ApplyStep] = stepEvidence{Conclusion: job.ApplyStepConclusion}
	}
	encoded, err := json.Marshal(steps)
	if err != nil {
		return "", false, fmt.Errorf("encode the steps of job %q: %w", job.Name, err)
	}
	return string(encoded), job.Steps != nil, nil
}

type jobObservations struct {
	ids                []*int64
	names, steps       []string
	attempts           []*int
	shas, conclusions  []*string
	started, completed []*time.Time
	listed             []bool
}

func observationsOf(jobs []DeliveryRunJob) (jobObservations, error) {
	type unnumbered struct {
		name    string
		attempt int
		started time.Time
		known   [2]bool
	}
	var o jobObservations
	index := map[unnumbered]int{}
	for _, job := range jobs {
		steps, listed, err := stepsOf(job)
		if err != nil {
			return jobObservations{}, err
		}
		var id *int64
		if job.JobID != 0 {
			id = new(job.JobID)
		} else {
			key := unnumbered{name: job.Name, known: [2]bool{job.RunAttempt != nil, job.StartedAt != nil}}
			if job.RunAttempt != nil {
				key.attempt = *job.RunAttempt
			}
			if job.StartedAt != nil {
				key.started = *job.StartedAt
			}
			if i, seen := index[key]; seen {
				if o.completed[i] == nil || job.CompletedAt != nil {
					o.shas[i], o.completed[i], o.conclusions[i] = nonEmpty(job.HeadSHA), job.CompletedAt, conclusionText(job.Conclusion)
					o.steps[i], o.listed[i] = steps, listed
				}
				continue
			}
			index[key] = len(o.names)
		}
		o.ids = append(o.ids, id)
		o.names = append(o.names, job.Name)
		o.attempts = append(o.attempts, job.RunAttempt)
		o.shas = append(o.shas, nonEmpty(job.HeadSHA))
		o.started = append(o.started, job.StartedAt)
		o.completed = append(o.completed, job.CompletedAt)
		o.conclusions = append(o.conclusions, conclusionText(job.Conclusion))
		o.steps = append(o.steps, steps)
		o.listed = append(o.listed, listed)
	}
	return o, nil
}

func conclusionText(conclusion *DeliveryJobConclusion) *string {
	if conclusion == nil {
		return nil
	}
	return new(string(*conclusion))
}

func (o jobObservations) arguments() []any {
	return []any{o.ids, o.names, o.attempts, o.shas, o.started, o.completed, o.conclusions, o.steps, o.listed}
}

const observationMerge = `
		listing_attempt = coalesce(o.listing_attempt, excluded.listing_attempt),
		head_sha = coalesce(o.head_sha, excluded.head_sha),
		started_at = case when o.completed_at is not null or o.conclusion is not null
			then coalesce(o.started_at, excluded.started_at) else coalesce(excluded.started_at, o.started_at) end,
		completed_at = case when o.completed_at is not null or o.conclusion is not null
			then coalesce(o.completed_at, excluded.completed_at) else excluded.completed_at end,
		conclusion = case when o.completed_at is not null or o.conclusion is not null
			then coalesce(o.conclusion, excluded.conclusion) else excluded.conclusion end,
		steps = case when o.completed_at is not null or o.conclusion is not null
			then excluded.steps || o.steps else o.steps || excluded.steps end,
		steps_listed = o.steps_listed or excluded.steps_listed
	where o.completed_at is null or o.conclusion is null or not o.steps_listed or o.head_sha is null
		or o.started_at is null or o.listing_attempt is null`

func observationWrites(p int) string {
	jobs := fmt.Sprintf(`unnest($%d::bigint[], $%d::text[], $%d::integer[], $%d::text[], $%d::timestamptz[], $%d::timestamptz[], $%d::text[], $%d::text[], $%d::boolean[])
			as job (id, name, attempt, sha, started_at, completed_at, conclusion, steps, listed)`, p, p+1, p+2, p+3, p+4, p+5, p+6, p+7, p+8)
	insert := `insert into delivery_job_observations as o
			(repo, run_id, github_job_id, name, listing_attempt, head_sha, started_at, completed_at, conclusion, steps, steps_listed)
			select locked.repo, locked.run_id, job.id, job.name, job.attempt, job.sha, job.started_at, job.completed_at, job.conclusion,
				job.steps::jsonb, job.listed
			from locked cross join ` + jobs
	return `numbered as (
			` + insert + `
			where locked.kind = 'deploy' and job.id is not null
			on conflict (repo, run_id, name, github_job_id) do update set` + observationMerge + `
		), unnumbered as (
			` + insert + `
			where locked.kind = 'deploy' and job.id is null
			on conflict (repo, run_id, name, listing_attempt, started_at) where github_job_id is null do update set` + observationMerge + `
		)`
}

func observeRunJobs(ctx context.Context, pool *store.Pool, repo string, runID int64, jobs []DeliveryRunJob, relisted relistedRows) error {
	observed, err := observationsOf(jobs)
	if err != nil {
		return fmt.Errorf("observe the jobs of run %d: %w", runID, err)
	}
	tx, err := beginWindowWrite(ctx, pool)
	if err != nil {
		return fmt.Errorf("begin observing the jobs of run %d: %w", runID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var found bool
	if err := tx.QueryRow(ctx, `
		with locked as materialized (
			select repo, run_id, kind from delivery_runs where repo = $1 and run_id = $2 for no key update
		), relisted as (
			insert into delivery_run_relists (repo, run_id, name, started_at, completed_at)
			select locked.repo, locked.run_id, listed.name, listed.started_at, listed.completed_at
			from locked cross join unnest($3::text[], $4::timestamptz[], $5::timestamptz[]) as listed (name, started_at, completed_at)
			on conflict (repo, run_id, name, started_at, completed_at) do nothing
		), `+observationWrites(6)+`
		select exists (select 1 from locked)
	`, append([]any{repo, runID, relisted.names, relisted.started, relisted.completed}, observed.arguments()...)...).Scan(&found); err != nil {
		return fmt.Errorf("observe the jobs of run %d: %w", runID, err)
	}
	if !found {
		return fmt.Errorf("observe the jobs of run %d of %s: %w", runID, repo, ErrRunGone)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the observed jobs of run %d: %w", runID, err)
	}
	return nil
}

// RecordAttemptRead records the answer of the read of attempt of run runID alone
// (FetchWorkflowRunAttempt): its start, nil where the attempt had not started or GitHub has no such
// attempt. A start it records is the attempt's whatever an answer for the run named before, and ends
// a conflict; the read is never made again.
func RecordAttemptRead(ctx context.Context, pool *store.Pool, repo string, runID int64, attempt int, startedAt *time.Time) error {
	_, err := duty.ExecFenced(ctx, pool, `insert into delivery_run_attempts as a (repo, run_id, attempt, started_at, read_at)
		values ($1, $2, $3, $4, now())
		on conflict (repo, run_id, attempt) do update set
			started_at = coalesce(excluded.started_at, a.started_at),
			conflicted = a.conflicted and excluded.started_at is null,
			read_at = excluded.read_at`, repo, runID, attempt, startedAt)
	if err != nil {
		return fmt.Errorf("record the read of attempt %d of run %d: %w", attempt, runID, err)
	}
	return nil
}
