package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const deployColumns = `id, repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_at, recorded_by,
	generation, image_digest, config_fingerprint`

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

const deployProgramKey = `hashtextextended('deploy:' || $1 || ':' || $2, 0)`
const deployRepositoryKey = `hashtextextended('deploy-program-set:' || $1, 0)`

func lockDeployProgram(ctx context.Context, tx pgx.Tx, repo, program string) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock_shared(`+deployRepositoryKey+`)`, repo); err != nil {
		return err
	}
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(`+deployProgramKey+`)`, repo, program)
}

// LockCheckedDeploys excludes writers before the close compares current rows.
// Lock repositories and programs in sorted order, before any row or owner lock.
// An empty program list means selection depends on the whole repository's set.
func LockCheckedDeploys(ctx context.Context, tx pgx.Tx, repo string, programs []string) error {
	if len(programs) == 0 {
		return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(`+deployRepositoryKey+`)`, repo)
	}
	for _, program := range programs {
		if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock_shared(`+deployProgramKey+`)`, repo, program); err != nil {
			return err
		}
	}
	return nil
}

const DeployFanOutChannel = "dispatch_deploy_fan_out"

func notifyDeployFanOut(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select pg_notify($1, '')`, DeployFanOutChannel)
	return err
}

const DeployWrittenEventType = "deploy.written"

func appendDeployWritten(ctx context.Context, tx pgx.Tx, broker *events.Broker, projects []string, deploys ...displaymodel.Deploy) ([]model.Event, error) {
	written := make([]model.Event, 0, len(projects)*len(deploys))
	for _, deploy := range deploys {
		appended, err := broker.AppendOnProjects(ctx, tx, projects, model.Event{Type: DeployWrittenEventType, Actor: deploy.RecordedBy, Payload: deploy})
		if err != nil {
			return nil, fmt.Errorf("deploy %d: %w", deploy.ID, err)
		}
		written = append(written, appended...)
	}
	return written, nil
}

func RecordDeploy(ctx context.Context, pool *store.Pool, broker *events.Broker, deploy displaymodel.Deploy) (displaymodel.Deploy, bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	defer tx.Rollback(ctx)
	if err := lockDeployProgram(ctx, tx, deploy.Repo, deploy.Program); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	stored, repeated, err := RepeatedDeploy(ctx, tx, deploy)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if repeated {
		return stored, false, nil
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
	projects, err := events.RepositoryProjects(ctx, tx, deploy.Repo)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	written, err := appendDeployWritten(ctx, tx, broker, projects, deploy)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if err := notifyDeployFanOut(ctx, tx); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	for _, event := range written {
		broker.Publish(event)
	}
	return deploy, true, nil
}

func RepeatedDeploy(ctx context.Context, q store.Queryer, deploy displaymodel.Deploy) (displaymodel.Deploy, bool, error) {
	if deploy.Generation != nil {
		stored, err := scanDeploy(q.QueryRow(ctx, `select `+deployColumns+` from deploys
			where repo = $1 and program = $2 and generation = $3 and commit_sha = $4`,
			deploy.Repo, deploy.Program, *deploy.Generation, deploy.Commit))
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return displaymodel.Deploy{}, false, nil
		case err != nil:
			return displaymodel.Deploy{}, false, err
		}
		return stored, true, nil
	}
	current, err := currentDeploy(ctx, q, deploy.Repo, deploy.Program)
	if err != nil || current.ID == 0 || current.Commit != deploy.Commit {
		return displaymodel.Deploy{}, false, err
	}
	return current, true, nil
}

const observationBounds = `cross join lateral (
			select max(a.attempt) filter (where a.started_at <= o.started_at) as below,
				min(a.attempt) filter (where a.started_at > o.started_at) as above
			from delivery_run_attempts a
			where a.repo = o.repo and a.run_id = o.run_id and a.attempt <= o.listing_attempt
				and a.started_at is not null and not a.conflicted
		) b`

const observationAttempt = `case when o.listing_attempt is not null and o.started_at is not null
			and (b.above is null or b.above > coalesce(b.below, 1))
			and (coalesce(b.below, 1) = o.listing_attempt or b.above = coalesce(b.below, 1) + 1)
		then coalesce(b.below, 1) end`

var productionCandidatesSQL = `candidate as (
			select o.id, o.run_id, o.name, o.listing_attempt, o.github_job_id, o.started_at, o.completed_at,
				coalesce(o.head_sha, r.head_sha) as commit_sha, r.url, b.below, b.above, ` + observationAttempt + ` as attempt
			from delivery_runs r
			join delivery_job_observations o on o.repo = r.repo and o.run_id = r.run_id and o.name = any($2)
			` + observationBounds + `
			where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main'
				and o.conclusion in (` + passingJobConclusionsSQL + `) and o.completed_at is not null
				and ($3::text is null
					or case when o.steps ? $3 then o.steps -> $3 ->> 'conclusion' in (` + passingJobConclusionsSQL + `)
						else not o.steps_listed end)
		)`

const chosenSQL = `chosen as (
			select distinct on (run_id) * from candidate where attempt is not null
			order by run_id, attempt desc, completed_at, name, listing_attempt, github_job_id, id
		)`

const deployDecisionSQL = `from chosen y
			cross join (select (select completed_through from delivery_deploy_cutover) as at) cut
			left join deploys d on d.source = 'delivery_run' and d.run_id = y.run_id
			left join delivery_run_attempts started on started.repo = $1 and started.run_id = y.run_id and started.attempt = y.attempt
				and started.started_at is not null and not started.conflicted
			left join lateral (
				select o.id, b.below, ` + observationAttempt + ` as attempt
				from delivery_job_observations o
				join delivery_runs r on r.repo = o.repo and r.run_id = o.run_id
				` + observationBounds + `
				where o.id = d.source_job_observation and o.repo = $1 and o.run_id = d.run_id
					and coalesce(o.head_sha, r.head_sha) = d.commit_sha and o.completed_at = d.run_completed_at
			) s on true
			left join lateral (
				select case when count(*) = count(x.attempt) then max(x.attempt) end as attempt
				from (
					select ` + observationAttempt + ` as attempt
					from delivery_job_observations o
					join delivery_runs r on r.repo = o.repo and r.run_id = o.run_id
					` + observationBounds + `
					where o.repo = $1 and o.run_id = d.run_id and o.completed_at = d.run_completed_at
						and coalesce(o.head_sha, r.head_sha) = d.commit_sha
				) x
			) own on true`

var productionDeployCandidatesQuery = `with ` + productionCandidatesSQL + `, ` + chosenSQL + `, change as (
			select y.*, d.deployed_at, d.run_completed_at,
				case
					when d.id is null then case when cut.at is null or y.completed_at > cut.at then 'new' end
					when s.id is not null then
						case
							when s.id = y.id then case when d.run_attempt is distinct from y.attempt or d.url is distinct from y.url then 'rename' end
							when s.attempt is null or y.attempt < s.attempt then null
							when y.attempt > s.attempt then case when cut.at is null or y.completed_at > cut.at then 'move' end
							when y.commit_sha is distinct from d.commit_sha then 'move'
							when y.completed_at <> d.run_completed_at then 'correct'
						end
					when y.commit_sha = d.commit_sha and y.completed_at = d.run_completed_at then 'rename'
					when cut.at is not null and y.completed_at <= cut.at then null
					when y.attempt > 1 and d.run_completed_at < started.started_at then 'move'
					when own.attempt is null or y.attempt < own.attempt then null
					when y.attempt > own.attempt or y.commit_sha is distinct from d.commit_sha then 'move'
					else 'correct'
				end as action
			` + deployDecisionSQL + `
		)
		select run_id, commit_sha, url, id, completed_at, attempt, action, deployed_at, run_completed_at
		from change where action is not null
		order by completed_at, run_id`

func RecordProductionDeploys(ctx context.Context, pool *store.Pool, broker *events.Broker, settings DeliverySettings) (int, error) {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err := lockDeployProgram(ctx, tx, settings.DeployRepo, "delivery"); err != nil {
		return 0, err
	}
	production := settings.Production()
	var current bool
	if err := tx.QueryRow(ctx, `select coalesce((select deploy_repo = $1 and production_job_names = $2::text[]
			and production_apply_step_name is not distinct from $3::text
		from delivery_settings where singleton for share), false)`,
		settings.DeployRepo, production.JobNames, production.ApplyStep).Scan(&current); err != nil {
		return 0, err
	}
	if !current {
		return 0, nil
	}
	if claimed, err := claimEffect(ctx, tx, effectDeployRecorded); err != nil || !claimed {
		return 0, err
	}
	var boot bool
	if err := tx.QueryRow(ctx, `select not exists(select 1 from deploys where repo = $1 and source = 'delivery_run')`, settings.DeployRepo).Scan(&boot); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, productionDeployCandidatesQuery, settings.DeployRepo, production.JobNames, production.ApplyStep)
	if err != nil {
		return 0, err
	}
	type candidate struct {
		deploy                  displaymodel.Deploy
		observation             int64
		action                  string
		deployedAt, completedAt *time.Time
	}
	var candidates []candidate
	for rows.Next() {
		c := candidate{deploy: displaymodel.Deploy{Repo: settings.DeployRepo, Program: "delivery", Source: "delivery_run", RecordedBy: DeployedEventActor}}
		if err := rows.Scan(&c.deploy.RunID, &c.deploy.Commit, &c.deploy.URL, &c.observation, &c.deploy.DeployedAt,
			&c.deploy.RunAttempt, &c.action, &c.deployedAt, &c.completedAt); err != nil {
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
	stored := make([]displaymodel.Deploy, 0, len(candidates))
	for _, c := range candidates {
		deploy := c.deploy
		current, err := currentDeploy(ctx, tx, deploy.Repo, deploy.Program)
		if err != nil {
			return 0, err
		}
		completed := deploy.DeployedAt
		owes := false
		switch c.action {
		case "rename":
			deploy.DeployedAt = *c.deployedAt
		case "correct":
			if !c.deployedAt.Equal(*c.completedAt) {
				deploy.DeployedAt = *c.deployedAt
			}
		default:
			same := current.ID != 0 && current.Commit == deploy.Commit
			if same {
				deploy.DeployedAt = current.DeployedAt
			}
			owes = !boot && !same
		}
		owed = owed || owes
		row, err := scanDeploy(tx.QueryRow(ctx, `insert into deploys
			(repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_by, run_completed_at,
				source_job_observation, fanned_out_at)
			values ($1, 'delivery', $2, $3, 'delivery_run', $4, $5, $6, $7, $8, $9, case when $10::bool then null else now() end)
			on conflict (source, run_id) where run_id is not null do update set
				commit_sha = excluded.commit_sha, deployed_at = excluded.deployed_at,
				run_attempt = excluded.run_attempt, url = excluded.url, run_completed_at = excluded.run_completed_at,
				source_job_observation = excluded.source_job_observation,
				fanned_out_at = case when $10::bool then null else deploys.fanned_out_at end,
				fan_out_cursor = case when $10::bool then null else deploys.fan_out_cursor end
			returning `+deployColumns,
			deploy.Repo, deploy.Commit, deploy.DeployedAt, deploy.RunID, deploy.RunAttempt, deploy.URL, actor, completed,
			c.observation, owes))
		if err != nil {
			return 0, err
		}
		stored = append(stored, row)
	}
	projects, err := events.RepositoryProjects(ctx, tx, settings.DeployRepo)
	if err != nil {
		return 0, err
	}
	written, err := appendDeployWritten(ctx, tx, broker, projects, stored...)
	if err != nil {
		return 0, err
	}
	if owed {
		if err := notifyDeployFanOut(ctx, tx); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	for _, event := range written {
		broker.Publish(event)
	}
	return len(candidates), nil
}
