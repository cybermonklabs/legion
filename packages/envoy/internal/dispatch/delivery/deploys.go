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
	rows, err := q.Query(ctx, currentDeploysOfRepository, repo)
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
		where id = (`+currentDeployOfPair+`)`, repo, program))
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

// DeployWritten is the payload of deploy.written: the deploy row as the write left it, and the
// selection fact, whether the pair's current build is this row after the write.
type DeployWritten struct {
	displaymodel.Deploy
	Current bool `json:"current"`
}

func appendDeployWritten(ctx context.Context, tx pgx.Tx, broker *events.Broker, projects []string, current bool, deploys ...displaymodel.Deploy) ([]model.Event, error) {
	written := make([]model.Event, 0, len(projects)*len(deploys))
	for _, deploy := range deploys {
		appended, err := broker.AppendOnProjects(ctx, tx, projects, model.Event{
			Type: DeployWrittenEventType, Actor: deploy.RecordedBy, Payload: DeployWritten{Deploy: deploy, Current: current},
		})
		if err != nil {
			return nil, fmt.Errorf("deploy %d: %w", deploy.ID, err)
		}
		written = append(written, appended...)
	}
	return written, nil
}

func publishAppended(broker *events.Broker, written []model.Event) {
	for _, event := range written {
		broker.Publish(event)
	}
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
	promoted, err := keepRouteDeployPointer(ctx, tx, deploy)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	projects, err := events.RepositoryProjects(ctx, tx, deploy.Repo)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	written, err := appendDeployWritten(ctx, tx, broker, projects, promoted, deploy)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if promoted {
		if err := notifyDeployFanOut(ctx, tx); err != nil {
			return displaymodel.Deploy{}, false, err
		}
	} else {
		deploy.OrderOutcome = string(OrderUnresolved)
		if _, err := tx.Exec(ctx, `update deploys set fanned_out_at = now() where id = $1`, deploy.ID); err != nil {
			return displaymodel.Deploy{}, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return displaymodel.Deploy{}, false, err
	}
	publishAppended(broker, written)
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
	var candidates []displaymodel.Deploy
	for rows.Next() {
		deploy := displaymodel.Deploy{Repo: settings.DeployRepo, Program: "delivery", Source: "delivery_run", RecordedBy: DeployedEventActor}
		if err := rows.Scan(&deploy.RunID, &deploy.Commit, &deploy.RunAttempt, &deploy.URL, &deploy.DeployedAt); err != nil {
			rows.Close()
			return 0, err
		}
		candidates = append(candidates, deploy)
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
	for _, deploy := range candidates {
		current, err := CurrentDeployByLatest(ctx, tx, deploy.Repo, deploy.Program)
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
	pointer, err := keepDeployPointer(ctx, tx, settings.DeployRepo, "delivery")
	if err != nil {
		return 0, err
	}
	projects, err := events.RepositoryProjects(ctx, tx, settings.DeployRepo)
	if err != nil {
		return 0, err
	}
	idle := make([]int64, 0, len(stored))
	for _, row := range stored {
		if row.ID != pointer {
			idle = append(idle, row.ID)
		}
	}
	if _, err := tx.Exec(ctx, `update deploys set fanned_out_at = now() where id = any($1) and fanned_out_at is null`, idle); err != nil {
		return 0, err
	}
	var written []model.Event
	promoted := false
	for _, row := range stored {
		appended, err := appendDeployWritten(ctx, tx, broker, projects, row.ID == pointer, row)
		if err != nil {
			return 0, err
		}
		written = append(written, appended...)
		promoted = promoted || row.ID == pointer
	}
	if !promoted && pointer != 0 {
		row, err := scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+` from deploys where id = $1`, pointer))
		if err != nil {
			return 0, err
		}
		appended, err := appendDeployWritten(ctx, tx, broker, projects, true, row)
		if err != nil {
			return 0, err
		}
		written = append(written, appended...)
	}
	if owed && promoted {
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
