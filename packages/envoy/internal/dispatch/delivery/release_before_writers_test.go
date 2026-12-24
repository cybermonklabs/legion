package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	releaseBeforeUpsertRun = `
		insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event, run_attempt)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		on conflict (repo, run_id) do update set
			kind = excluded.kind,
			pr_number = excluded.pr_number,
			head_sha = excluded.head_sha,
			head_commit_at = excluded.head_commit_at,
			started_at = excluded.started_at,
			created_at = excluded.created_at,
			completed_at = excluded.completed_at,
			conclusion = excluded.conclusion,
			url = excluded.url,
			head_branch = excluded.head_branch,
			event = excluded.event,
			run_attempt = excluded.run_attempt,
			jobs_complete = delivery_runs.jobs_complete and delivery_runs.run_attempt is not distinct from excluded.run_attempt,
			jobs_complete_attempt = case when delivery_runs.run_attempt is not distinct from excluded.run_attempt
				then delivery_runs.jobs_complete_attempt end
	`
	releaseBeforeRunAttempt = `insert into delivery_run_attempts as a (repo, run_id, attempt, started_at) values ($1, $2, $3, $4)
			on conflict (repo, run_id, attempt) do update set
				started_at = coalesce(a.started_at, excluded.started_at),
				conflicted = a.conflicted or (a.read_at is null and a.started_at is not null)
			where a.started_at is distinct from excluded.started_at`
	releaseBeforeRunJobsDigest = `(select sha256(convert_to(jsonb_agg(jsonb_build_array(
		j.name, extract(epoch from j.started_at), extract(epoch from j.completed_at),
		j.conclusion, j.apply_step, j.apply_step_conclusion) order by j.name collate "C")::text, 'UTF8'))
	from delivery_run_jobs j where j.repo = r.repo and j.run_id = r.run_id)`
	releaseBeforeJobsDigest = `update delivery_runs r set jobs_final_digest = ` + releaseBeforeRunJobsDigest + `
				where r.repo = $1 and r.run_id = $2`
	releaseBeforeMarkRunJobsUnfetchable = `
		update delivery_runs
		set jobs_unfetchable_at = now(), jobs_unfetchable_reason = $3
		where repo = $1 and run_id = $2
			and not exists (select 1 from delivery_run_jobs where repo = $1 and run_id = $2)
	`
	releaseBeforeRunJobRowUnderOtherProduction = `select 1 from delivery_run_jobs j cross join delivery_settings s
	where s.singleton and j.repo = r.repo and j.run_id = r.run_id
		and j.apply_step is distinct from case when j.name = any(s.production_job_names) then s.production_apply_step_name end`
	releaseBeforeRunIDsSkippingJobs = `
		select r.run_id
		from unnest($2::bigint[], $3::integer[]) as listed (run_id, attempt)
		join delivery_runs r on r.repo = $1 and r.run_id = listed.run_id
		where r.jobs_unfetchable_at is not null
			or (r.jobs_final_attempt = coalesce(listed.attempt, 0) and r.run_attempt is not distinct from listed.attempt
				and r.jobs_final_digest is not null and r.jobs_final_digest = ` + releaseBeforeRunJobsDigest + `
				and not exists (` + releaseBeforeRunJobRowUnderOtherProduction + `))
	`
)

var releaseBeforeUpsertRunJobs = `
		with locked as materialized (
			select repo, run_id, kind, run_attempt,
				$12 and completed_at is not null and run_attempt is not distinct from $11::integer as proves
			from delivery_runs where repo = $1 and run_id = $2 for no key update
		), read_attempt as materialized (
			select repo, run_id, proves from locked where run_attempt is not distinct from $10::integer
		), run as (
			update delivery_runs r
			set jobs_unfetchable_at = null, jobs_unfetchable_reason = null, jobs_complete = r.jobs_complete or $9,
				jobs_complete_attempt = $10::integer,
				jobs_final_attempt = case when read_attempt.proves then coalesce($11::integer, 0) else r.jobs_final_attempt end
			from read_attempt
			where r.repo = read_attempt.repo and r.run_id = read_attempt.run_id
		), job_rows as (
			insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
			select read_attempt.repo, read_attempt.run_id, job.name, job.started_at, job.completed_at, job.conclusion, job.apply_step, job.apply_step_conclusion
			from read_attempt cross join unnest($3::text[], $4::timestamptz[], $5::timestamptz[], $6::text[], $7::text[], $8::text[])
				as job (name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
			order by job.name collate "C"
			on conflict (repo, run_id, name) do update set
				started_at = excluded.started_at,
				completed_at = excluded.completed_at,
				conclusion = excluded.conclusion,
				apply_step = excluded.apply_step,
				apply_step_conclusion = excluded.apply_step_conclusion
			where delivery_run_jobs.completed_at is null or excluded.completed_at is not null
		), ` + observationWrites(13) + `
		select exists (select 1 from locked), exists (select 1 from read_attempt), coalesce((select proves from read_attempt), false)
	`

type releaseBefore struct {
	pool     *store.Pool
	github   *githubapp.Client
	clock    pageClock
	settings DeliverySettings
}

func (p releaseBefore) upsertRun(ctx context.Context, run DeliveryRun) error {
	var conclusion *string
	if run.Conclusion != nil {
		c := string(*run.Conclusion)
		conclusion = &c
	}
	return appliedOnce(ctx, p.pool, effectRun, func(q dbWriter) error {
		_, err := q.Exec(ctx, releaseBeforeUpsertRun, run.Repo, run.RunID, string(run.Kind), run.PRNumber, run.HeadSHA, run.HeadCommitAt, run.StartedAt, run.CreatedAt, run.CompletedAt, conclusion, run.URL, run.HeadBranch, run.Event, run.RunAttempt)
		if err != nil || run.RunAttempt == nil || run.AttemptStartedAt == nil {
			return err
		}
		_, err = q.Exec(ctx, releaseBeforeRunAttempt, run.Repo, run.RunID, *run.RunAttempt, *run.AttemptStartedAt)
		return err
	})
}

func (p releaseBefore) upsertRunJobs(ctx context.Context, repo string, runID int64, attempt *int, jobs []DeliveryRunJob, whole bool) error {
	complete := jobsComplete(jobs)
	final := whole && complete
	observed, err := observationsOf(jobs)
	if err != nil {
		return fmt.Errorf("write the jobs of run %d: %w", runID, err)
	}
	type foldedJob struct {
		name                                       string
		startedAt, completedAt                     *time.Time
		conclusion, applyStep, applyStepConclusion *string
	}
	index := make(map[string]int, len(jobs))
	folded := make([]foldedJob, 0, len(jobs))
	for _, job := range jobs {
		row := foldedJob{name: job.Name, startedAt: job.StartedAt, completedAt: job.CompletedAt, applyStep: job.ApplyStep}
		if job.Conclusion != nil {
			c := string(*job.Conclusion)
			row.conclusion = &c
		}
		if job.ApplyStepConclusion != nil {
			c := string(*job.ApplyStepConclusion)
			row.applyStepConclusion = &c
		}
		i, seen := index[job.Name]
		if !seen {
			index[job.Name] = len(folded)
			folded = append(folded, row)
			continue
		}
		if folded[i].completedAt == nil || row.completedAt != nil {
			folded[i] = row
		}
	}
	slices.SortFunc(folded, func(a, b foldedJob) int { return strings.Compare(a.name, b.name) })
	names := make([]string, len(folded))
	started := make([]*time.Time, len(folded))
	completed := make([]*time.Time, len(folded))
	conclusions := make([]*string, len(folded))
	steps := make([]*string, len(folded))
	stepConclusions := make([]*string, len(folded))
	for i, row := range folded {
		names[i], started[i], completed[i], conclusions[i], steps[i], stepConclusions[i] =
			row.name, row.startedAt, row.completedAt, row.conclusion, row.applyStep, row.applyStepConclusion
	}
	current, proved := true, false
	write := func(q dbWriter) error {
		var found bool
		if err := q.QueryRow(ctx, releaseBeforeUpsertRunJobs,
			append([]any{repo, runID, names, started, completed, conclusions, steps, stepConclusions, complete, attempt, attempt, final}, observed.arguments()...)...).Scan(&found, &current, &proved); err != nil {
			return fmt.Errorf("write the jobs of run %d: %w", runID, err)
		}
		if !found {
			return fmt.Errorf("write the jobs of run %d of %s: %w", runID, repo, ErrRunGone)
		}
		return nil
	}
	if !final {
		err = appliedOnce(ctx, p.pool, effectRunJobs, write)
	} else {
		err = appliedInTx(ctx, p.pool, effectRunJobs, func(q dbWriter) error {
			if err := write(q); err != nil || !proved {
				return err
			}
			if _, err := q.Exec(ctx, releaseBeforeJobsDigest, repo, runID); err != nil {
				return fmt.Errorf("record the digest of the jobs of run %d: %w", runID, err)
			}
			return nil
		})
	}
	if err != nil {
		return err
	}
	if !current {
		return fmt.Errorf("write the jobs of attempt %s of run %d of %s: %w", attemptText(attempt), runID, repo, ErrRunAttemptMoved)
	}
	return nil
}

func (p releaseBefore) markRunJobsUnfetchable(ctx context.Context, repo string, runID int64, reason string) error {
	_, err := p.pool.Exec(ctx, releaseBeforeMarkRunJobsUnfetchable, repo, runID, reason)
	return err
}

func (p releaseBefore) runIDsSkippingJobs(ctx context.Context, repo string, runs []FetchedRun) (map[int64]bool, error) {
	ids := make([]int64, 0, len(runs))
	attempts := make([]*int, 0, len(runs))
	for _, run := range runs {
		if run.CompletedAt != nil {
			ids, attempts = append(ids, run.RunID), append(attempts, run.RunAttempt)
		}
	}
	skip := make(map[int64]bool, len(ids))
	if len(ids) == 0 {
		return skip, nil
	}
	rows, err := p.pool.Query(ctx, releaseBeforeRunIDsSkippingJobs, repo, ids, attempts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		skip[id] = true
	}
	return skip, rows.Err()
}

func (p releaseBefore) storeWorkflowDelivery(ctx context.Context, payload map[string]string) (bool, error) {
	if payload["kind"] != "workflow" {
		return false, nil
	}
	repoFull := p.settings.DeployRepo
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return false, err
	}
	runID, err := strconv.ParseInt(payload["run_id"], 10, 64)
	if err != nil {
		return false, fmt.Errorf("%w %q: %w", errWorkflowRunID, payload["run_id"], err)
	}
	fetched, err := FetchWorkflowRun(ctx, p.clock, p.github, owner, repo, runID)
	if err != nil {
		return false, fmt.Errorf("verify run %d against GitHub: %w", runID, err)
	}
	if err := p.upsertRun(ctx, StoredRun(repoFull, DeliveryRunKindPRChecks, fetched)); err != nil {
		return false, fmt.Errorf("upsert run %d: %w", runID, err)
	}
	if fetched.CompletedAt == nil {
		return true, nil
	}
	fetchedJobs, whole, err := ListWorkflowRunJobs(ctx, p.clock, p.github, owner, repo, runID)
	if err != nil {
		return true, fmt.Errorf("fetch jobs of run %d: %w", runID, err)
	}
	jobs := RunJobs(repoFull, runID, fetchedJobs, p.settings.Production())
	return true, p.upsertRunJobs(ctx, repoFull, runID, fetched.RunAttempt, jobs, whole)
}

func (p releaseBefore) storeListedCheckRun(ctx context.Context, run FetchedRun, skipJobs map[int64]bool) error {
	repoFull := p.settings.DeployRepo
	owner, repo, err := refs.SplitGitHubRepo(repoFull)
	if err != nil {
		return err
	}
	if err := p.upsertRun(ctx, StoredRun(repoFull, DeliveryRunKindPRChecks, run)); err != nil {
		return fmt.Errorf("upsert run: %w", err)
	}
	if run.CompletedAt == nil {
		return nil
	}
	if skipJobs[run.RunID] {
		return nil
	}
	fetchedJobs, whole, err := ListWorkflowRunJobs(ctx, p.clock, p.github, owner, repo, run.RunID)
	if err != nil {
		if errors.Is(err, ErrRunNotFound) || errors.Is(err, githubapp.ErrNoInstallation) {
			return p.markRunJobsUnfetchable(ctx, repoFull, run.RunID, err.Error())
		}
		return fmt.Errorf("list jobs: %w", err)
	}
	jobs := RunJobs(repoFull, run.RunID, fetchedJobs, p.settings.Production())
	return p.upsertRunJobs(ctx, repoFull, run.RunID, run.RunAttempt, jobs, whole)
}
