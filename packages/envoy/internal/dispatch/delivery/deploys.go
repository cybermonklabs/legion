package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const deployColumns = `id, repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_at, recorded_by,
	generation, image_digest, config_fingerprint`

// scanDeploy reads one row of deployColumns, and of each column after them into extra.
func scanDeploy(row pgx.Row, extra ...any) (displaymodel.Deploy, error) {
	var deploy displaymodel.Deploy
	var actor []byte
	if err := row.Scan(append([]any{&deploy.ID, &deploy.Repo, &deploy.Program, &deploy.Commit, &deploy.DeployedAt,
		&deploy.Source, &deploy.RunID, &deploy.RunAttempt, &deploy.URL, &deploy.RecordedAt, &actor,
		&deploy.Generation, &deploy.ImageDigest, &deploy.ConfigFingerprint}, extra...)...); err != nil {
		return displaymodel.Deploy{}, err
	}
	if err := json.Unmarshal(actor, &deploy.RecordedBy); err != nil {
		return displaymodel.Deploy{}, err
	}
	return deploy, nil
}

func CurrentDeploys(ctx context.Context, q store.Queryer, repo string) ([]displaymodel.Deploy, error) {
	rows, err := q.Query(ctx, `select distinct on (program) `+deployColumns+` from deploys
		where repo = $1 order by program, deployed_at desc, id desc`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deploys := []displaymodel.Deploy{}
	for rows.Next() {
		deploy, err := scanDeploy(rows)
		if err != nil {
			return nil, err
		}
		deploys = append(deploys, deploy)
	}
	return deploys, rows.Err()
}

func currentDeploy(ctx context.Context, q store.Queryer, repo, program string) (displaymodel.Deploy, error) {
	deploy, err := scanDeploy(q.QueryRow(ctx, `select `+deployColumns+` from deploys
		where repo = $1 and program = $2 order by deployed_at desc, id desc limit 1`, repo, program))
	if errors.Is(err, pgx.ErrNoRows) {
		return displaymodel.Deploy{}, nil
	}
	return deploy, err
}

// DeployNotNewest refuses a deploy older than its program's current one: a deployed_at before the
// current deploy's, or, for a deploy that names a generation, a generation below the newest the
// program has recorded (NewestGeneration).
type DeployNotNewest struct {
	Current          displaymodel.Deploy
	NewestGeneration *int64
}

func (e *DeployNotNewest) Error() string {
	if e.NewestGeneration != nil {
		return fmt.Sprintf("the newest generation of the program is %d", *e.NewestGeneration)
	}
	return fmt.Sprintf("the current deploy is %s at %s", e.Current.Commit, e.Current.DeployedAt.Format(time.RFC3339Nano))
}

// lockDeployProgram takes, for the rest of tx, the lock that orders the deploy writes of one
// program of repo. Two programs of one repository record their deploys side by side.
func lockDeployProgram(ctx context.Context, tx pgx.Tx, repo, program string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`, repo, program)
	return err
}

// DeployFanOutChannel is the Postgres notification channel a deploy that owes its deploy.recorded
// events announces itself on, at the commit of the write that recorded it. Each process's fan-out
// worker listens on it (RunDeployFanOut).
const DeployFanOutChannel = "dispatch_deploy_fan_out"

func notifyDeployFanOut(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select pg_notify($1, '')`, DeployFanOutChannel)
	return err
}

// RecordDeploy records deploy as its program's deployed build and answers the deploy and whether it
// is new. It takes the lock of the deploy's repository and program alone, takes no issue-owner
// lock, and commits; the fan-out worker announces the deploy on each open issue with a live result
// later (FanOutDeploys).
//
// A deploy that names a generation is keyed by (repository, program, generation): the same
// generation again answers the stored row and records nothing; a generation below the program's
// newest, or a deployed_at before the current deploy's, is DeployNotNewest, so a new generation it
// records is the program's current deploy; and any other generation records a new deploy whatever
// its commit, so a roll of the same build with a new config opens a new observation window. A
// deploy with no generation keeps the rule of the senders deployed before generations: the current
// deploy's commit again records nothing, and a deployed_at before the current deploy's is
// DeployNotNewest.
func RecordDeploy(ctx context.Context, pool *store.Pool, deploy displaymodel.Deploy) (displaymodel.Deploy, bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	defer tx.Rollback(ctx)
	if err := lockDeployProgram(ctx, tx, deploy.Repo, deploy.Program); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if deploy.Generation != nil {
		recorded, err := scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+` from deploys
			where repo = $1 and program = $2 and generation = $3`, deploy.Repo, deploy.Program, *deploy.Generation))
		switch {
		case err == nil:
			return recorded, false, nil
		case !errors.Is(err, pgx.ErrNoRows):
			return displaymodel.Deploy{}, false, err
		}
		var newest *int64
		if err := tx.QueryRow(ctx, `select max(generation) from deploys where repo = $1 and program = $2`,
			deploy.Repo, deploy.Program).Scan(&newest); err != nil {
			return displaymodel.Deploy{}, false, err
		}
		if newest != nil && *deploy.Generation < *newest {
			return displaymodel.Deploy{}, false, &DeployNotNewest{NewestGeneration: newest}
		}
	}
	current, err := currentDeploy(ctx, tx, deploy.Repo, deploy.Program)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if deploy.Generation == nil && current.ID != 0 && current.Commit == deploy.Commit {
		return current, false, nil
	}
	if current.ID != 0 && deploy.DeployedAt.Before(current.DeployedAt) {
		return displaymodel.Deploy{}, false, &DeployNotNewest{Current: current}
	}
	actor, err := json.Marshal(deploy.RecordedBy)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	deploy, err = scanDeploy(tx.QueryRow(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by,
			generation, image_digest, config_fingerprint, fanned_out_at)
		values ($1, $2, $3, $4, 'route', $5, $6, $7, $8, $9, null) returning `+deployColumns,
		deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.URL, actor,
		deploy.Generation, deploy.ImageDigest, deploy.ConfigFingerprint))
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if err := notifyDeployFanOut(ctx, tx); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	return deploy, true, nil
}

// productionDeployCandidatesQuery selects, for each deploy run on main, the passing production job
// execution (delivery_job_executions) that names its deploy, by the same class-derived literal set
// as shippingJobs: of the latest attempt that ran one, the first to complete, the first by name
// among those completing together, as Production.Job takes a listing's. Where $3 names an apply
// step, an execution passes only where no listing of it was read for that step or one found the
// step passed, as Production.Conclusion reads a job. Executions are kept per start, so a later
// attempt's failed, skipped or running job, which replaces the run's job row, does not hide an
// earlier attempt's pass, and a job a re-run kept is the execution it kept. The attempt that ran an
// execution listed at lowest attempt n is n where it started once attempt n had started
// (delivery_run_attempts); otherwise it is attempt 1 for n of 2, and else the latest attempt before
// n that started before it, where every attempt before n has a known start; for n of 1 it is 1, and
// else it is unknown, and an execution of unknown attempt ranks after every known one. A run is a
// candidate while its deploy names another commit, completion or URL, or an attempt other than a
// known one of the job; an unknown attempt keeps the deploy's own for the same completion. A deploy
// never moves back to an earlier completion: it stays where the execution it names no longer passes
// the rule, or where an older attempt's execution ranks first because the previous release wrote a
// newer one with no attempt, since moving back would deploy the run's build a second time. The
// last column is the deploy's time where the deploy already names this job's commit and
// completion, so that the write only renames it.
var productionDeployCandidatesQuery = `select r.run_id, r.head_sha,
			coalesce(job.ran_attempt, case when d.run_completed_at = job.completed_at then d.run_attempt end),
			r.url, job.completed_at,
			case when d.commit_sha = r.head_sha and d.run_completed_at = job.completed_at then d.deployed_at end
		from delivery_runs r
		join lateral (select e.completed_at,
				case
					when e.listing_attempt = 1 then 1
					when listed.started_at is null then null
					when e.started_at >= listed.started_at then e.listing_attempt
					when e.listing_attempt = 2 then 1
					when (select count(*) from delivery_run_attempts a
						where a.repo = e.repo and a.run_id = e.run_id and a.attempt < e.listing_attempt) = e.listing_attempt - 1
					then (select max(a.attempt) from delivery_run_attempts a
						where a.repo = e.repo and a.run_id = e.run_id and a.attempt < e.listing_attempt and a.started_at <= e.started_at)
				end as ran_attempt
			from delivery_job_executions e
			left join delivery_run_attempts listed on listed.repo = e.repo and listed.run_id = e.run_id and listed.attempt = e.listing_attempt
			where e.repo = r.repo and e.run_id = r.run_id and e.name = any($2)
				and e.conclusion in (` + passingJobConclusionsSQL + `) and e.completed_at is not null
				and ($3::text is null or e.apply_step_conclusions -> $3 is null
					or e.apply_step_conclusions ->> $3 in (` + passingJobConclusionsSQL + `))
			order by ran_attempt desc nulls last, e.completed_at, e.name limit 1) job on true
		left join deploys d on d.source = 'delivery_run' and d.run_id = r.run_id
		where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main'
			and (d.id is null or (d.commit_sha, d.run_completed_at, d.url) is distinct from (r.head_sha, job.completed_at, r.url)
				or coalesce(job.ran_attempt, d.run_attempt) is distinct from d.run_attempt)
			and (d.run_completed_at is null or job.completed_at >= d.run_completed_at)
		order by job.completed_at, r.run_id`

// RecordProductionDeploys observes each successful production job in completion order, and names
// on each deploy the attempt of the run that ran that job. It judges the stored executions by the
// settings' production rule as they stand when it runs, so a listing read under an older rule hides
// no apply step conclusion that another listing read. A deploy it recorded stays when a later
// listing finds that its production job's apply step did not pass: its deploy.recorded events may
// be out already, and pull requests attributed to it (pull_request_deploys) hold its row.
// The source completion is stored separately from deployed_at: a rerun of the current build must
// be remembered without starting a new interval for its existing results. A deploy of a new build
// owes its deploy.recorded events (fanned_out_at null), which the fan-out worker appends after the
// commit; the first deploys a repository records, a rerun of the current build, and a deploy that
// only names its job's attempt anew, owe none.
func RecordProductionDeploys(ctx context.Context, pool *store.Pool, settings DeliverySettings) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockDeployProgram(ctx, tx, settings.DeployRepo, "delivery"); err != nil {
		return 0, err
	}
	if claimed, err := claimEffect(ctx, tx, effectDeployRecorded); err != nil || !claimed {
		return 0, err
	}
	var boot bool
	if err := tx.QueryRow(ctx, `select not exists(select 1 from deploys where repo = $1 and source = 'delivery_run')`, settings.DeployRepo).Scan(&boot); err != nil {
		return 0, err
	}
	production := settings.Production()
	// The latest attempt's first passing production execution; Production.Conclusion's rule
	// excludes one whose configured apply step a listing found did not succeed (model.go).
	rows, err := tx.Query(ctx, productionDeployCandidatesQuery, settings.DeployRepo, production.JobNames, production.ApplyStep)
	if err != nil {
		return 0, err
	}
	type candidate struct {
		deploy displaymodel.Deploy
		// renamed is the deployed_at of the run's deploy where it already names the job's commit
		// and completion, nil otherwise.
		renamed *time.Time
	}
	var candidates []candidate
	for rows.Next() {
		c := candidate{deploy: displaymodel.Deploy{Repo: settings.DeployRepo, Program: "delivery", Source: "delivery_run", RecordedBy: DeployedEventActor}}
		if err := rows.Scan(&c.deploy.RunID, &c.deploy.Commit, &c.deploy.RunAttempt, &c.deploy.URL, &c.deploy.DeployedAt, &c.renamed); err != nil {
			rows.Close()
			return 0, err
		}
		candidates = append(candidates, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	if len(candidates) == 0 {
		return 0, nil
	}
	actor, err := json.Marshal(DeployedEventActor)
	if err != nil {
		return 0, err
	}
	owed := false
	for _, c := range candidates {
		deploy := c.deploy
		current, err := currentDeploy(ctx, tx, deploy.Repo, deploy.Program)
		if err != nil {
			return 0, err
		}
		completed := deploy.DeployedAt
		same := current.ID != 0 && current.Commit == deploy.Commit
		switch {
		case c.renamed != nil:
			deploy.DeployedAt = *c.renamed
		case same:
			deploy.DeployedAt = current.DeployedAt
		}
		// A row that owes no events is written fanned out; a rerun that moves a row to a new
		// build owes them again from the first issue, and one that does not, or a write that only
		// renames the row's attempt or URL, keeps the row's fan-out as it stands.
		owes := !boot && !same && c.renamed == nil
		owed = owed || owes
		if _, err := tx.Exec(ctx, `insert into deploys
			(repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_by, run_completed_at, fanned_out_at)
			values ($1, 'delivery', $2, $3, 'delivery_run', $4, $5, $6, $7, $8, case when $9::bool then null else now() end)
			on conflict (source, run_id) where run_id is not null do update set
				commit_sha = excluded.commit_sha, deployed_at = excluded.deployed_at,
				run_attempt = excluded.run_attempt, url = excluded.url, run_completed_at = excluded.run_completed_at,
				fanned_out_at = case when $9::bool then null else deploys.fanned_out_at end,
				fan_out_cursor = case when $9::bool then null else deploys.fan_out_cursor end`,
			deploy.Repo, deploy.Commit, deploy.DeployedAt, deploy.RunID, deploy.RunAttempt, deploy.URL, actor, completed, owes); err != nil {
			return 0, err
		}
	}
	if owed {
		if err := notifyDeployFanOut(ctx, tx); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(candidates), nil
}
