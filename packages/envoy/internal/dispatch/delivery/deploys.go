package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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
	NewestDeployID   int64
}

func (e *DeployNotNewest) Error() string {
	if e.NewestGeneration != nil {
		return fmt.Sprintf("the newest generation of the program is %d", *e.NewestGeneration)
	}
	return fmt.Sprintf("the current deploy is %s at %s", e.Current.Commit, e.Current.DeployedAt.Format(time.RFC3339Nano))
}

// BlockingDeployID is the stored deploy whose fields Error names.
func (e *DeployNotNewest) BlockingDeployID() int64 {
	if e.NewestGeneration != nil {
		return e.NewestDeployID
	}
	return e.Current.ID
}

func lockDeployProgram(ctx context.Context, tx pgx.Tx, repo, program string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`, repo, program)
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
	return RecordAdmittedDeploy(ctx, pool, broker, deploy, nil, nil)
}

// RecordAdmittedDeploy is RecordDeploy where admit, once the program's lock is held and before any
// stored deploy is compared, can refuse the write, and accept can refuse the row that it stored.
func RecordAdmittedDeploy(
	ctx context.Context, pool *store.Pool, broker *events.Broker, deploy displaymodel.Deploy,
	admit func(ctx context.Context, tx pgx.Tx) error, accept func(ctx context.Context, tx pgx.Tx, id int64) error,
) (displaymodel.Deploy, bool, error) {
	return recordDeploy(ctx, pool, broker, deploy, func(tx pgx.Tx, write func(tx pgx.Tx) error) error {
		if admit != nil {
			if err := admit(ctx, tx); err != nil {
				return err
			}
		}
		return write(tx)
	}, accept)
}

// RecordConfiguredDeploy is RecordDeploy as the tables' owner. Its caller has matched the writer to
// the configured recorder of the deploy's repository and program.
func RecordConfiguredDeploy(ctx context.Context, pool *store.Pool, broker *events.Broker, deploy displaymodel.Deploy) (displaymodel.Deploy, bool, error) {
	return recordDeploy(ctx, pool, broker, deploy, func(tx pgx.Tx, write func(tx pgx.Tx) error) error {
		return store.AsOwner(ctx, tx, store.OwnerRecordsConfiguredDeploy, write)
	}, nil)
}

func recordDeploy(
	ctx context.Context, pool *store.Pool, broker *events.Broker, deploy displaymodel.Deploy,
	run func(tx pgx.Tx, write func(tx pgx.Tx) error) error, accept func(ctx context.Context, tx pgx.Tx, id int64) error,
) (displaymodel.Deploy, bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	defer tx.Rollback(ctx)
	if err := lockDeployProgram(ctx, tx, deploy.Repo, deploy.Program); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	var stored displaymodel.Deploy
	var created bool
	var written []model.Event
	if err := run(tx, func(tx pgx.Tx) error {
		var err error
		stored, created, written, err = writeDeploy(ctx, tx, broker, deploy)
		return err
	}); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if !created {
		return stored, false, nil
	}
	if accept != nil {
		if err := accept(ctx, tx, stored.ID); err != nil {
			return displaymodel.Deploy{}, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	for _, event := range written {
		broker.Publish(event)
	}
	return stored, true, nil
}

func writeDeploy(ctx context.Context, tx pgx.Tx, broker *events.Broker, deploy displaymodel.Deploy) (stored displaymodel.Deploy, created bool, written []model.Event, err error) {
	stored, repeated, err := RepeatedDeploy(ctx, tx, deploy)
	if err != nil || repeated {
		return stored, false, nil, err
	}
	if deploy.Generation != nil {
		recorded, err := scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+` from deploys
			where repo = $1 and program = $2 and generation = $3`, deploy.Repo, deploy.Program, *deploy.Generation))
		switch {
		case err == nil:
			return recorded, false, nil, nil
		case !errors.Is(err, pgx.ErrNoRows):
			return displaymodel.Deploy{}, false, nil, err
		}
		var newestID, newest int64
		err = tx.QueryRow(ctx, `select id, generation from deploys
			where repo = $1 and program = $2 and generation is not null order by generation desc, id desc limit 1`,
			deploy.Repo, deploy.Program).Scan(&newestID, &newest)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return displaymodel.Deploy{}, false, nil, err
		}
		if err == nil && *deploy.Generation < newest {
			return displaymodel.Deploy{}, false, nil, &DeployNotNewest{NewestGeneration: &newest, NewestDeployID: newestID}
		}
	}
	current, err := currentDeploy(ctx, tx, deploy.Repo, deploy.Program)
	if err != nil {
		return displaymodel.Deploy{}, false, nil, err
	}
	if current.ID != 0 && deploy.DeployedAt.Before(current.DeployedAt) {
		return displaymodel.Deploy{}, false, nil, &DeployNotNewest{Current: current}
	}
	actor, err := json.Marshal(deploy.RecordedBy)
	if err != nil {
		return displaymodel.Deploy{}, false, nil, err
	}
	stored, err = scanDeploy(tx.QueryRow(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by,
			generation, image_digest, config_fingerprint, fanned_out_at)
		values ($1, $2, $3, $4, 'route', $5, $6, $7, $8, $9, null) returning `+deployColumns,
		deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.URL, actor,
		deploy.Generation, deploy.ImageDigest, deploy.ConfigFingerprint))
	if err != nil {
		return displaymodel.Deploy{}, false, nil, err
	}
	if err := store.AsOwner(ctx, tx, store.OwnerAppendsDeployWritten, func(tx pgx.Tx) error {
		projects, err := events.RepositoryProjects(ctx, tx, stored.Repo)
		if err != nil {
			return err
		}
		written, err = appendDeployWritten(ctx, tx, broker, projects, stored)
		return err
	}); err != nil {
		return displaymodel.Deploy{}, false, nil, err
	}
	if err := notifyDeployFanOut(ctx, tx); err != nil {
		return displaymodel.Deploy{}, false, nil, err
	}
	return stored, true, written, nil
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

var productionDeployCandidatesQuery = `select r.run_id, r.head_sha, r.run_attempt, r.url, job.completed_at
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

func productionDeployCandidates(ctx context.Context, tx pgx.Tx, settings DeliverySettings) ([]displaymodel.Deploy, error) {
	production := settings.Production()
	rows, err := tx.Query(ctx, productionDeployCandidatesQuery, settings.DeployRepo, production.JobNames, production.ApplyStep)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (displaymodel.Deploy, error) {
		deploy := displaymodel.Deploy{Repo: settings.DeployRepo, Program: "delivery", Source: "delivery_run", RecordedBy: DeployedEventActor}
		err := row.Scan(&deploy.RunID, &deploy.Commit, &deploy.RunAttempt, &deploy.URL, &deploy.DeployedAt)
		return deploy, err
	})
}

func RecordProductionDeploys(ctx context.Context, pool *store.Pool, broker *events.Broker, settings DeliverySettings) (int, error) {
	tx, err := pool.Begin(ctx)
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
	candidates, err := productionDeployCandidates(ctx, tx, settings)
	if err != nil || len(candidates) == 0 {
		return 0, err
	}
	projects, err := events.RepositoryProjects(ctx, tx, settings.DeployRepo)
	if err != nil {
		return 0, err
	}
	owners := make([]store.Owner, len(projects))
	for index, project := range projects {
		owners[index] = store.ProjectOwner(project)
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return 0, err
	}
	if candidates, err = productionDeployCandidates(ctx, tx, settings); err != nil || len(candidates) == 0 {
		return 0, err
	}
	actor, err := json.Marshal(DeployedEventActor)
	if err != nil {
		return 0, err
	}
	owed := false
	stored := make([]displaymodel.Deploy, 0, len(candidates))
	for _, deploy := range candidates {
		current, err := currentDeploy(ctx, tx, deploy.Repo, deploy.Program)
		if err != nil {
			return 0, err
		}
		completed := deploy.DeployedAt
		same := current.ID != 0 && current.Commit == deploy.Commit
		if same {
			deploy.DeployedAt = current.DeployedAt
		}
		owes := !boot && !same
		owed = owed || owes
		row, err := scanDeploy(tx.QueryRow(ctx, `insert into deploys
			(repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_by, run_completed_at, fanned_out_at)
			values ($1, 'delivery', $2, $3, 'delivery_run', $4, $5, $6, $7, $8, case when $9::bool then null else now() end)
			on conflict (source, run_id) where run_id is not null do update set
				commit_sha = excluded.commit_sha, deployed_at = excluded.deployed_at,
				run_attempt = excluded.run_attempt, url = excluded.url, run_completed_at = excluded.run_completed_at,
				fanned_out_at = case when $9::bool then null else deploys.fanned_out_at end,
				fan_out_cursor = case when $9::bool then null else deploys.fan_out_cursor end
			returning `+deployColumns,
			deploy.Repo, deploy.Commit, deploy.DeployedAt, deploy.RunID, deploy.RunAttempt, deploy.URL, actor, completed, owes))
		if err != nil {
			return 0, err
		}
		stored = append(stored, row)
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
