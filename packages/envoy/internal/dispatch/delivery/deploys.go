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

// productionDeployCandidatesQuery selects, for each deploy run on main with a passing production
// job execution (delivery_job_executions), the execution its deploy is to name and the change that
// makes to the deploy, by the same class-derived literal set as shippingJobs. An execution passes
// where its job passed and, where $3 names an apply step, no listing of it was read for that step
// or one found the step passed, as Production.Conclusion reads a job. Executions are kept per
// start, so a later attempt's failed, skipped or running job, which replaces the run's job row,
// does not hide an earlier attempt's pass, and a job a re-run kept is the execution it kept.
//
// The attempt that ran an execution listed at lowest attempt n is 1 for n of 1, n where it started
// once attempt n had started (delivery_run_attempts), and else, where every attempt between 1 and n
// has a known start, the latest attempt before n that started before it, attempt 1 starting with
// the run; otherwise it is unknown, as for an execution no listing named. An execution ranks by its
// attempt, or where that is unknown by the latest attempt known to have started before it, which
// no attempt it ran in precedes: the deploy names the first execution to pass of the latest-ranked
// attempt, the first by name among those completing together, as Production.Job takes a listing's.
//
// The change is new for a run with no deploy. For a deploy that names that execution already, or
// whose execution is the one its completion names where it was recorded before it named one, it is
// a rename where the run's URL or the execution's known attempt is not the deploy's, and a move
// where the run's commit is not. Otherwise it is a move to an execution of a later-ranked attempt
// than the deploy's own, a correction to one of the same attempt (an earlier pass a listing showed
// late, or the next to pass where the deploy's no longer does), and nothing for an earlier attempt:
// the deploy names an attempt that already deployed the build. A deploy recorded before it named an
// execution changes only for an execution stored after the first its run had: one a re-run ran
// since, not history its run held, which the migration copied with one time. The deploy's attempt
// is the execution's, unknown where it is, except that a rename keeps the deploy's own.
var productionDeployCandidatesQuery = `with execution as (
			select e.run_id, e.name, e.started_at, e.completed_at, e.first_stored_at,
				e.conclusion in (` + passingJobConclusionsSQL + `) and e.completed_at is not null
					and ($3::text is null or e.apply_step_conclusions -> $3 is null
						or e.apply_step_conclusions ->> $3 in (` + passingJobConclusionsSQL + `)) as passes,
				case
					when e.listing_attempt = 1 then 1
					when listed.started_at is null then null
					when e.started_at >= listed.started_at then e.listing_attempt
					when (select count(*) from delivery_run_attempts a where a.repo = e.repo and a.run_id = e.run_id
							and a.attempt > 1 and a.attempt < e.listing_attempt) = e.listing_attempt - 2
						then coalesce((select max(a.attempt) from delivery_run_attempts a where a.repo = e.repo and a.run_id = e.run_id
							and a.attempt > 1 and a.attempt < e.listing_attempt and a.started_at <= e.started_at), 1)
				end as ran_attempt,
				coalesce((select max(a.attempt) from delivery_run_attempts a where a.repo = e.repo and a.run_id = e.run_id
					and a.started_at <= e.started_at and (e.listing_attempt is null or a.attempt <= e.listing_attempt)), 1) as attempt_floor
			from delivery_runs r
			join delivery_job_executions e on e.repo = r.repo and e.run_id = r.run_id and e.name = any($2)
			left join delivery_run_attempts listed on listed.repo = e.repo and listed.run_id = e.run_id and listed.attempt = e.listing_attempt
			where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main'
		), ranked as (
			select x.*, coalesce(x.ran_attempt, x.attempt_floor) as rank_attempt from execution x
		), chosen as (
			select distinct on (run_id) * from ranked where passes order by run_id, rank_attempt desc, completed_at, name
		), first_stored as (
			select run_id, min(first_stored_at) as at from ranked group by run_id
		), named as (
			select distinct on (x.run_id) x.run_id, x.name, x.started_at, x.rank_attempt
			from ranked x join deploys d on d.source = 'delivery_run' and d.run_id = x.run_id
			where (d.run_job_name is not null and x.name = d.run_job_name and x.started_at = d.run_job_started_at)
				or (d.run_job_name is null and x.completed_at = d.run_completed_at)
			order by x.run_id, x.name
		), change as (
			select y.run_id, r.head_sha, r.url, y.name, y.started_at, y.completed_at,
				coalesce(y.ran_attempt, case when n.name = y.name and n.started_at = y.started_at then d.run_attempt end) as attempt,
				case
					when d.id is null then 'new'
					when n.name = y.name and n.started_at = y.started_at then
						case
							when d.commit_sha is distinct from r.head_sha then 'move'
							when d.url is distinct from r.url or coalesce(y.ran_attempt, d.run_attempt) is distinct from d.run_attempt then 'rename'
						end
					when d.run_job_name is null and y.first_stored_at <= f.at then null
					when n.run_id is null or y.rank_attempt > n.rank_attempt then 'move'
					when y.rank_attempt = n.rank_attempt then 'correct'
				end as action,
				d.deployed_at, d.run_completed_at, d.run_job_name, d.run_job_started_at
			from chosen y
			join delivery_runs r on r.repo = $1 and r.run_id = y.run_id
			join first_stored f on f.run_id = y.run_id
			left join deploys d on d.source = 'delivery_run' and d.run_id = y.run_id
			left join named n on n.run_id = y.run_id
		)
		select run_id, head_sha, url, name, started_at, completed_at, attempt, action, deployed_at, run_completed_at,
			run_job_name, run_job_started_at
		from change where action is not null
		order by completed_at, run_id`

// RecordProductionDeploys observes each successful production job in completion order, and names
// on each deploy the execution of it and the attempt that ran it (productionDeployCandidatesQuery).
// It judges the stored executions by the settings' production rule as they stand when it runs, so
// a listing read under an older rule hides no apply step conclusion that another listing read. A
// job no listing read for the configured apply step counts by its own conclusion, as
// Production.Conclusion and every other reader count it. A deploy it recorded stays where no
// execution of its run passes any more: its deploy.recorded events may be out already, and pull
// requests attributed to it (pull_request_deploys) hold its row.
// The source completion is stored separately from deployed_at: a rerun of the current build must
// be remembered without starting a new interval for its existing results. A deploy of a new build
// owes its deploy.recorded events (fanned_out_at null), which the fan-out worker appends after the
// commit; the first deploys a repository records, a rerun of the current build, a rename and a
// correction owe none. A rename keeps the deploy's time, and a correction moves it only where it
// was the completion of the execution the deploy named.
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
	rows, err := tx.Query(ctx, productionDeployCandidatesQuery, settings.DeployRepo, production.JobNames, production.ApplyStep)
	if err != nil {
		return 0, err
	}
	type candidate struct {
		deploy displaymodel.Deploy
		// job is the execution the deploy is to name; action is new, move, correct or rename.
		jobName    *string
		jobStarted *time.Time
		action     string
		// deployedAt, completedAt, namedJob and namedStarted are the run's deploy as it stands, nil
		// where it has none or names no execution.
		deployedAt, completedAt *time.Time
		namedJob                *string
		namedStarted            *time.Time
	}
	var candidates []candidate
	for rows.Next() {
		c := candidate{deploy: displaymodel.Deploy{Repo: settings.DeployRepo, Program: "delivery", Source: "delivery_run", RecordedBy: DeployedEventActor}}
		if err := rows.Scan(&c.deploy.RunID, &c.deploy.Commit, &c.deploy.URL, &c.jobName, &c.jobStarted, &c.deploy.DeployedAt,
			&c.deploy.RunAttempt, &c.action, &c.deployedAt, &c.completedAt, &c.namedJob, &c.namedStarted); err != nil {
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
		jobName, jobStarted := c.jobName, c.jobStarted
		owes := false
		switch c.action {
		case "rename":
			deploy.DeployedAt = *c.deployedAt
			jobName, jobStarted = c.namedJob, c.namedStarted
		case "correct":
			if c.completedAt == nil || !c.deployedAt.Equal(*c.completedAt) {
				deploy.DeployedAt = *c.deployedAt
			}
		default:
			if same {
				deploy.DeployedAt = current.DeployedAt
			}
			owes = !boot && !same
		}
		// A row that owes no events is written fanned out; a rerun that moves a row to a new
		// build owes them again from the first issue, and one that does not, a correction or a
		// rename keeps the row's fan-out as it stands.
		owed = owed || owes
		if _, err := tx.Exec(ctx, `insert into deploys
			(repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_by, run_completed_at,
				run_job_name, run_job_started_at, fanned_out_at)
			values ($1, 'delivery', $2, $3, 'delivery_run', $4, $5, $6, $7, $8, $9, $10, case when $11::bool then null else now() end)
			on conflict (source, run_id) where run_id is not null do update set
				commit_sha = excluded.commit_sha, deployed_at = excluded.deployed_at,
				run_attempt = excluded.run_attempt, url = excluded.url, run_completed_at = excluded.run_completed_at,
				run_job_name = excluded.run_job_name, run_job_started_at = excluded.run_job_started_at,
				fanned_out_at = case when $11::bool then null else deploys.fanned_out_at end,
				fan_out_cursor = case when $11::bool then null else deploys.fan_out_cursor end`,
			deploy.Repo, deploy.Commit, deploy.DeployedAt, deploy.RunID, deploy.RunAttempt, deploy.URL, actor, completed,
			jobName, jobStarted, owes); err != nil {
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
