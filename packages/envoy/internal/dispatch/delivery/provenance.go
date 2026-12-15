package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// deployProvenanceCaller is the caller kind of every call to GitHub the provenance repair makes
// (githubrate.WithCaller), which the rate reading and the GitHub series on /metrics count apart
// from the reconcile pass's own (githubreads.DeliveryReconcile): reads no event and no other pass
// makes, so their cost is told apart.
const deployProvenanceCaller = "deploy_provenance"

// provenanceRounds bounds the rounds of attempt reads one repair makes: each round reads, for each
// job whose attempt is not proved, the start of the attempt after the latest known to have started
// at or before it, so a job listed under attempt n is proved in at most n-1 rounds, and a job of a
// later attempt waits for the next pass.
const provenanceRounds = 8

// relistsDueQuery lists, for each deploy run of $1 on main, the production job names ($2) whose
// passing job row, completed after the cutover (delivery_deploy_cutover), no observation that names
// its listing's attempt and its start matches, with each row's start and completion, where the
// repair has not listed the run's jobs of every attempt for that row as it stands
// (delivery_run_relists): a row the release before this one wrote, which writes no observation, or
// one whose listing named no attempt or no start on the job.
var relistsDueQuery = `select j.run_id, array_agg(j.name order by j.name), array_agg(j.started_at order by j.name),
			array_agg(j.completed_at order by j.name)
		from delivery_run_jobs j
		join delivery_runs r on r.repo = j.repo and r.run_id = j.run_id
		where j.repo = $1 and j.name = any($2) and r.kind = 'deploy' and r.head_branch = 'main'
			and j.conclusion in (` + passingJobConclusionsSQL + `)
			and j.completed_at > coalesce((select completed_through from delivery_deploy_cutover), '-infinity')
			and not exists (select 1 from delivery_job_observations o
				where o.repo = j.repo and o.run_id = j.run_id and o.name = j.name and o.listing_attempt is not null
					and o.started_at = j.started_at and o.completed_at = j.completed_at and o.conclusion = j.conclusion)
			and not exists (select 1 from delivery_run_relists l where l.repo = j.repo and l.run_id = j.run_id and l.name = j.name
				and l.started_at is not distinct from j.started_at and l.completed_at = j.completed_at)
		group by j.run_id
		order by j.run_id`

// attemptsDueQuery lists the attempts whose start a deploy decision needs and the repair has not
// read: of a job observation whose known starts are consistent but do not prove its attempt, the
// attempt after the latest known to have started at or before it. Those observations are each
// passing production job of a deploy run of $1 on main completed after the cutover that can become
// the job its deploy names (productionCandidatesSQL): one listed under an attempt before the chosen
// job's ran in an attempt before it, and cannot. And, where a run's deploy would change for its
// chosen job but for an attempt not proved (deployDecisionSQL), whatever names the production rule
// holds now, they are the observation the deploy trusts, which this release recorded it from, where
// its known starts leave it an attempt no later than the chosen job's, or, for a deploy that trusts
// none, each job with the deploy's commit and completion. A job that
// completed at or before the cutover is read for only where such a change waits on it.
var attemptsDueQuery = `with ` + productionCandidatesSQL + `, ` + chosenSQL + `, decision as (
			select y.run_id, d.commit_sha, d.run_completed_at, s.id as source,
				s.id is not null and s.id <> y.id and s.attempt is null and coalesce(s.below, 1) <= y.attempt as needs_source,
				d.id is not null and s.id is null and (cut.at is null or y.completed_at > cut.at)
					and not (y.commit_sha = d.commit_sha and y.completed_at = d.run_completed_at)
					and not coalesce(y.attempt > 1 and d.run_completed_at < started.started_at, false)
					and own.attempt is null as needs_own
			` + deployDecisionSQL + `
		), needed as (
			select x.run_id, x.listing_attempt, x.started_at, x.below, x.above, x.attempt
			from candidate x
			left join chosen c on c.run_id = x.run_id
			where coalesce(x.completed_at > (select completed_through from delivery_deploy_cutover), true)
				and (c.attempt is null or x.listing_attempt >= c.attempt)
			union all
			select o.run_id, o.listing_attempt, o.started_at, b.below, b.above, ` + observationAttempt + `
			from decision p
			join delivery_job_observations o on o.repo = $1 and o.run_id = p.run_id
			join delivery_runs r on r.repo = o.repo and r.run_id = o.run_id
			` + observationBounds + `
			where (p.needs_source and o.id = p.source)
				or (p.needs_own and o.completed_at = p.run_completed_at and coalesce(o.head_sha, r.head_sha) = p.commit_sha)
		)
		select distinct x.run_id, coalesce(x.below, 1) + 1 as attempt
		from needed x
		where x.attempt is null and x.listing_attempt is not null and x.started_at is not null
			and (x.above is null or x.above > coalesce(x.below, 1)) and coalesce(x.below, 1) < x.listing_attempt
			and not exists (select 1 from delivery_run_attempts a where a.repo = $1 and a.run_id = x.run_id
				and a.attempt = coalesce(x.below, 1) + 1 and a.read_at is not null)
		order by 1, 2`

// RepairDeployProvenance reads, from GitHub, the facts that prove which attempt ran a passing
// production job of the deploy repository (repairDeployProvenance), under the settings as they
// stand; it does nothing where delivery is not configured.
func (r *Reconcile) RepairDeployProvenance(ctx context.Context) error {
	settings, err := GetSettings(ctx, r.pool)
	if errors.Is(err, ErrNoSettings) {
		return nil
	}
	if err != nil {
		return err
	}
	owner, repo, err := refs.SplitGitHubRepo(settings.DeployRepo)
	if err != nil {
		return err
	}
	return r.repairDeployProvenance(ctx, owner, repo, settings)
}

// repairDeployProvenance makes the reads a missed or older-release write leaves owed, before the
// pass records its deploys (RecordProductionDeploys):
//
//   - a passing production job row completed after the cutover that no observation naming its
//     listing's attempt matches, which the release before wrote, is read again in the listing of
//     the jobs of every attempt of its run (ListWorkflowRunJobsOfEveryAttempt), once for the row as
//     it stands (relistsDueQuery);
//   - an attempt whose start a deploy decision needs (attemptsDueQuery) is read alone
//     (FetchWorkflowRunAttempt), once.
//
// A read GitHub answered is recorded, and not made again, whatever it answered; a 404 or a
// repository the App no longer reaches is an answer too. Another failure is asked again by the next
// pass. A rate limit ends the repair. Every call it makes counts under deployProvenanceCaller.
func (r *Reconcile) repairDeployProvenance(ctx context.Context, owner, repo string, settings DeliverySettings) error {
	ctx = githubrate.WithCaller(ctx, deployProvenanceCaller)
	production := settings.Production()
	relists, err := relistsDue(ctx, r.pool, settings.DeployRepo, production)
	if err != nil {
		return err
	}
	var failures []error
	for _, due := range relists {
		fetched, err := ListWorkflowRunJobsOfEveryAttempt(ctx, r.clock, r.github, owner, repo, due.runID)
		if err != nil && !answeredGone(err) {
			failures = append(failures, fmt.Errorf("list the jobs of every attempt of run %d: %w", due.runID, err))
			if _, limited := githubapp.AsRateLimit(err); limited {
				return errors.Join(failures...)
			}
			continue
		}
		if err := observeRunJobs(ctx, r.pool, settings.DeployRepo, due.runID, RunJobs(settings.DeployRepo, due.runID, fetched, production), due.rows); err != nil {
			failures = append(failures, err)
		}
	}
	for range provenanceRounds {
		if len(failures) > 0 {
			break
		}
		attempts, err := attemptsDue(ctx, r.pool, settings.DeployRepo, production)
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		if len(attempts) == 0 {
			break
		}
		for _, due := range attempts {
			run, err := FetchWorkflowRunAttempt(ctx, r.clock, r.github, owner, repo, due.runID, due.attempt)
			if err != nil && !answeredGone(err) {
				failures = append(failures, fmt.Errorf("read attempt %d of run %d: %w", due.attempt, due.runID, err))
				if _, limited := githubapp.AsRateLimit(err); limited {
					return errors.Join(failures...)
				}
				continue
			}
			var started *time.Time
			if err == nil && run.RunAttempt != nil && *run.RunAttempt == due.attempt {
				started = run.AttemptStartedAt
			}
			if err := RecordAttemptRead(ctx, r.pool, settings.DeployRepo, due.runID, due.attempt, started); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

// answeredGone reports whether err is GitHub's answer that the run, or the App's reach of its
// repository, is gone: no later read answers otherwise, so the read is recorded as made.
func answeredGone(err error) bool {
	return errors.Is(err, ErrRunNotFound) || errors.Is(err, githubapp.ErrNoInstallation)
}

// relistDue is one run whose jobs of every attempt the repair is to list, and the production job
// rows that make it due, as they stood when it was listed due.
type relistDue struct {
	runID int64
	rows  relistedRows
}

// relistedRows is the name, start and completion of each job row a listing of every attempt's jobs
// was read for (delivery_run_relists), a column each.
type relistedRows struct {
	names     []string
	started   []*time.Time
	completed []time.Time
}

func relistsDue(ctx context.Context, q store.Queryer, repo string, production Production) ([]relistDue, error) {
	rows, err := q.Query(ctx, relistsDueQuery, repo, production.JobNames)
	if err != nil {
		return nil, fmt.Errorf("list the runs whose jobs of every attempt are owed: %w", err)
	}
	due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (relistDue, error) {
		var d relistDue
		return d, row.Scan(&d.runID, &d.rows.names, &d.rows.started, &d.rows.completed)
	})
	if err != nil {
		return nil, fmt.Errorf("list the runs whose jobs of every attempt are owed: %w", err)
	}
	return due, nil
}

// attemptDue is one attempt of a run whose start the repair is to read.
type attemptDue struct {
	runID   int64
	attempt int
}

func attemptsDue(ctx context.Context, q store.Queryer, repo string, production Production) ([]attemptDue, error) {
	rows, err := q.Query(ctx, attemptsDueQuery, repo, production.JobNames, production.ApplyStep)
	if err != nil {
		return nil, fmt.Errorf("list the attempt starts owed: %w", err)
	}
	due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (attemptDue, error) {
		var d attemptDue
		return d, row.Scan(&d.runID, &d.attempt)
	})
	if err != nil {
		return nil, fmt.Errorf("list the attempt starts owed: %w", err)
	}
	return due, nil
}
