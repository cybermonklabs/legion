package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	previousUpsertRun = `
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
			run_attempt = excluded.run_attempt
	`
	previousUpsertRunJobs = `
		with locked as materialized (
			select repo, run_id from delivery_runs where repo = $1 and run_id = $2 for no key update
		), run as (
			update delivery_runs r
			set jobs_unfetchable_at = null, jobs_unfetchable_reason = null, jobs_complete = r.jobs_complete or $9
			from locked
			where r.repo = locked.repo and r.run_id = locked.run_id
		), job_rows as (
			insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
			select locked.repo, locked.run_id, job.name, job.started_at, job.completed_at, job.conclusion, job.apply_step, job.apply_step_conclusion
			from locked cross join unnest($3::text[], $4::timestamptz[], $5::timestamptz[], $6::text[], $7::text[], $8::text[])
				as job (name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
			order by job.name collate "C"
			on conflict (repo, run_id, name) do update set
				started_at = excluded.started_at,
				completed_at = excluded.completed_at,
				conclusion = excluded.conclusion,
				apply_step = excluded.apply_step,
				apply_step_conclusion = excluded.apply_step_conclusion
			where delivery_run_jobs.completed_at is null or excluded.completed_at is not null
		)
		select exists (select 1 from locked)
	`
	previousDeployLock    = `select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`
	previousCurrentDeploy = `select commit_sha, deployed_at from deploys
		where repo = $1 and program = $2 order by deployed_at desc, id desc limit 1`
	previousDeployUpsert = `insert into deploys
			(repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_by, run_completed_at, fanned_out_at)
			values ($1, 'delivery', $2, $3, 'delivery_run', $4, $5, $6, $7, $8, case when $9::bool then null else now() end)
			on conflict (source, run_id) where run_id is not null do update set
				commit_sha = excluded.commit_sha, deployed_at = excluded.deployed_at,
				run_attempt = excluded.run_attempt, url = excluded.url, run_completed_at = excluded.run_completed_at,
				fanned_out_at = case when $9::bool then null else deploys.fanned_out_at end,
				fan_out_cursor = case when $9::bool then null else deploys.fan_out_cursor end`
	previousPutSettings = `
		with cleared as (delete from delivery_reconcile_progress)
		insert into delivery_settings (
			singleton, deploy_repo, deploy_workflow_path, production_job_names, production_apply_step_name,
			pr_checks_workflow_path, population_authors, excluded_repos,
			staging_e2e_job_name, staging_apply_job_name, pr_checks_rollup_job_name, updated_by
		)
		values (true, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		on conflict (singleton) do update set
			deploy_repo = excluded.deploy_repo,
			deploy_workflow_path = excluded.deploy_workflow_path,
			production_job_names = excluded.production_job_names,
			production_apply_step_name = excluded.production_apply_step_name,
			pr_checks_workflow_path = excluded.pr_checks_workflow_path,
			population_authors = excluded.population_authors,
			excluded_repos = excluded.excluded_repos,
			staging_e2e_job_name = excluded.staging_e2e_job_name,
			staging_apply_job_name = excluded.staging_apply_job_name,
			pr_checks_rollup_job_name = excluded.pr_checks_rollup_job_name,
			last_event_at = null,
			last_reconcile_at = null,
			last_error = null,
			updated_by = excluded.updated_by,
			updated_at = now()
		returning ` + SettingsColumns
)

var previousDeployCandidates = `select r.run_id, r.head_sha, r.run_attempt, r.url, job.completed_at
		from delivery_runs r
		join lateral (select j.completed_at from delivery_run_jobs j
			where j.repo = r.repo and j.run_id = r.run_id and j.name = any($2)
				and j.conclusion in (` + passingJobConclusionsSQL + `) and j.completed_at is not null
				and ($3::text is null or j.apply_step is distinct from $3 or j.apply_step_conclusion in (` + passingJobConclusionsSQL + `))
			order by j.completed_at, j.name limit 1) job on true
		left join deploys d on d.source = 'delivery_run' and d.run_id = r.run_id
		where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main'
			and (d.id is null or (d.commit_sha, d.run_completed_at, d.run_attempt, d.url)
				is distinct from (r.head_sha, job.completed_at, r.run_attempt, r.url))
		order by job.completed_at, r.run_id`

type previousRelease struct {
	t    *testing.T
	ctx  context.Context
	pool *store.Pool
}

func (p previousRelease) run(run DeliveryRun) {
	p.t.Helper()
	var conclusion *string
	if run.Conclusion != nil {
		c := string(*run.Conclusion)
		conclusion = &c
	}
	if _, err := p.pool.Exec(p.ctx, previousUpsertRun, run.Repo, run.RunID, string(run.Kind), run.PRNumber, run.HeadSHA, run.HeadCommitAt,
		run.StartedAt, run.CreatedAt, run.CompletedAt, conclusion, run.URL, run.HeadBranch, run.Event, run.RunAttempt); err != nil {
		p.t.Fatalf("the previous release's run write of run %d: %v", run.RunID, err)
	}
}

func (p previousRelease) jobs(repo string, runID int64, jobs []DeliveryRunJob) {
	p.t.Helper()
	type folded struct {
		name                                       string
		startedAt, completedAt                     *time.Time
		conclusion, applyStep, applyStepConclusion *string
	}
	index := map[string]int{}
	var rows []folded
	for _, job := range jobs {
		row := folded{name: job.Name, startedAt: job.StartedAt, completedAt: job.CompletedAt, applyStep: job.ApplyStep}
		if job.Conclusion != nil {
			row.conclusion = new(string(*job.Conclusion))
		}
		if job.ApplyStepConclusion != nil {
			row.applyStepConclusion = new(string(*job.ApplyStepConclusion))
		}
		i, seen := index[job.Name]
		if !seen {
			index[job.Name] = len(rows)
			rows = append(rows, row)
			continue
		}
		if rows[i].completedAt == nil || row.completedAt != nil {
			rows[i] = row
		}
	}
	slices.SortFunc(rows, func(a, b folded) int { return strings.Compare(a.name, b.name) })
	names := make([]string, len(rows))
	started := make([]*time.Time, len(rows))
	completed := make([]*time.Time, len(rows))
	conclusions := make([]*string, len(rows))
	steps := make([]*string, len(rows))
	stepConclusions := make([]*string, len(rows))
	for i, row := range rows {
		names[i], started[i], completed[i], conclusions[i], steps[i], stepConclusions[i] =
			row.name, row.startedAt, row.completedAt, row.conclusion, row.applyStep, row.applyStepConclusion
	}
	var found bool
	if err := p.pool.QueryRow(p.ctx, previousUpsertRunJobs, repo, runID, names, started, completed, conclusions, steps, stepConclusions,
		jobsComplete(jobs)).Scan(&found); err != nil || !found {
		p.t.Fatalf("the previous release's jobs write of run %d = found %v, %v", runID, found, err)
	}
}

func (p previousRelease) settings(settings DeliverySettings) DeliverySettings {
	p.t.Helper()
	saved, err := ScanSettings(p.pool.QueryRow(p.ctx, previousPutSettings,
		settings.DeployRepo, settings.DeployWorkflowPath, settings.ProductionJobNames, settings.ProductionApplyStepName,
		settings.PRChecksWorkflowPath, settings.PopulationAuthors, settings.ExcludedRepos,
		settings.StagingE2EJobName, settings.StagingApplyJobName, settings.PRChecksRollupJobName,
		[]byte(`{"kind":"system","id":"delivery-test"}`)))
	if err != nil {
		p.t.Fatalf("the previous release's settings write: %v", err)
	}
	return saved
}

func (p previousRelease) deploys(settings DeliverySettings) int {
	p.t.Helper()
	tx, err := p.pool.Begin(p.ctx)
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(p.ctx) }()
	if _, err := tx.Exec(p.ctx, previousDeployLock, settings.DeployRepo, "delivery"); err != nil {
		p.t.Fatalf("the previous release's deploy lock: %v", err)
	}
	var boot bool
	if err := tx.QueryRow(p.ctx, `select not exists(select 1 from deploys where repo = $1 and source = 'delivery_run')`, settings.DeployRepo).Scan(&boot); err != nil {
		p.t.Fatal(err)
	}
	type candidate struct {
		runID     int64
		commit    string
		attempt   *int
		url       string
		completed time.Time
	}
	rows, err := tx.Query(p.ctx, previousDeployCandidates, settings.DeployRepo, settings.ProductionJobNames, settings.ProductionApplyStepName)
	if err != nil {
		p.t.Fatalf("the previous release's deploy candidates: %v", err)
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.runID, &c.commit, &c.attempt, &c.url, &c.completed); err != nil {
			p.t.Fatal(err)
		}
		candidates = append(candidates, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		p.t.Fatal(err)
	}
	actor, err := json.Marshal(DeployedEventActor)
	if err != nil {
		p.t.Fatal(err)
	}
	for _, c := range candidates {
		var currentCommit *string
		var currentAt *time.Time
		if err := tx.QueryRow(p.ctx, previousCurrentDeploy, settings.DeployRepo, "delivery").Scan(&currentCommit, &currentAt); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			p.t.Fatal(err)
		}
		deployedAt := c.completed
		same := currentCommit != nil && *currentCommit == c.commit
		if same {
			deployedAt = *currentAt
		}
		if _, err := tx.Exec(p.ctx, previousDeployUpsert, settings.DeployRepo, c.commit, deployedAt, c.runID, c.attempt, c.url, actor,
			c.completed, !boot && !same); err != nil {
			p.t.Fatalf("the previous release's deploy write of run %d: %v", c.runID, err)
		}
	}
	if err := tx.Commit(p.ctx); err != nil {
		p.t.Fatal(err)
	}
	return len(candidates)
}
