package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const TimelineProgram = "delivery"

const deployColumns = `id, repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_at, recorded_by,
	generation, image_digest, config_fingerprint`

func scanDeploy(row pgx.Row, extra ...any) (model.Deploy, error) {
	var deploy model.Deploy
	var actor []byte
	if err := row.Scan(append([]any{&deploy.ID, &deploy.Repo, &deploy.Program, &deploy.Commit, &deploy.DeployedAt,
		&deploy.Source, &deploy.RunID, &deploy.RunAttempt, &deploy.URL, &deploy.RecordedAt, &actor,
		&deploy.Generation, &deploy.ImageDigest, &deploy.ConfigFingerprint}, extra...)...); err != nil {
		return model.Deploy{}, err
	}
	if err := json.Unmarshal(actor, &deploy.RecordedBy); err != nil {
		return model.Deploy{}, err
	}
	return deploy, nil
}

func CurrentDeploys(ctx context.Context, q store.Queryer, repo string) ([]model.Deploy, error) {
	rows, err := q.Query(ctx, currentDeploysOfRepository, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deploys := []model.Deploy{}
	for rows.Next() {
		deploy, err := scanDeploy(rows)
		if err != nil {
			return nil, err
		}
		deploys = append(deploys, deploy)
	}
	return deploys, rows.Err()
}

func currentDeploy(ctx context.Context, q store.Queryer, repo, program string) (model.Deploy, error) {
	deploy, err := scanDeploy(q.QueryRow(ctx, `select `+deployColumns+` from deploys
		where id = (`+currentDeployOfPair+`)`, repo, program))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Deploy{}, nil
	}
	return deploy, err
}

type DeployNotNewest struct {
	Current          model.Deploy
	NewestGeneration *int64
}

func (e *DeployNotNewest) Error() string {
	if e.NewestGeneration != nil {
		return fmt.Sprintf("the newest generation of the program is %d", *e.NewestGeneration)
	}
	return fmt.Sprintf("the current deploy is %s at %s", e.Current.Commit, e.Current.DeployedAt.Format(time.RFC3339Nano))
}

func lockProgramSet(ctx context.Context, tx pgx.Tx, repo string, mode advisorystore.Mode) error {
	lock := store.AdvisoryLock{Key: `hashtextextended('deploy-program-set:' || $1, 0)`, Arg: repo}
	return store.LockRegistered(ctx, tx, lock, advisorystore.LockDeployProgramSet(repo, mode), mode)
}

func lockProgram(ctx context.Context, tx pgx.Tx, repo, program string, mode advisorystore.Mode) error {
	lock := store.AdvisoryLock{Key: `hashtextextended('deploy:' || $1, 0)`, Arg: repo + ":" + program}
	return store.LockRegistered(ctx, tx, lock, advisorystore.LockDeployProgram(repo, program, mode), mode)
}

func lockDeployProgram(ctx context.Context, tx pgx.Tx, repo, program string) error {
	if err := lockProgramSet(ctx, tx, repo, advisorystore.Shared); err != nil {
		return err
	}
	return lockProgram(ctx, tx, repo, program, advisorystore.Exclusive)
}

func beginDeployWrite(ctx context.Context, pool *store.Pool, broker *events.Broker, deploy model.Deploy) (tx pgx.Tx, projects []string, err error) {
	tx, err = pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		if err := lockDeployProgram(ctx, tx, deploy.Repo, deploy.Program); err != nil {
			return err
		}
		projects, err = broker.LockRepositoryProjects(ctx, tx, deploy.Repo)
		return err
	})
	return tx, projects, err
}

// LockCheckedDeploys excludes writers before the close compares current rows.
// Lock repositories and programs in sorted order, before any row or owner lock.
// An empty program list means selection depends on the whole repository's set.
func LockCheckedDeploys(ctx context.Context, tx pgx.Tx, repo string, programs []string) error {
	if len(programs) == 0 {
		return lockProgramSet(ctx, tx, repo, advisorystore.Exclusive)
	}
	for _, program := range programs {
		if err := lockProgram(ctx, tx, repo, program, advisorystore.Shared); err != nil {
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

func appendDeployWritten(ctx context.Context, tx pgx.Tx, broker *events.Broker, projects []string, current bool, deploys ...model.Deploy) ([]model.Event, error) {
	written := make([]model.Event, 0, len(projects)*len(deploys))
	for _, deploy := range deploys {
		payload := model.NewDeployWrittenEventPayload(deploy, current)
		appended, err := broker.AppendOnProjects(ctx, tx, projects, model.DeployWritten.New(model.Event{}, deploy.RecordedBy, payload))
		if err != nil {
			return nil, fmt.Errorf("deploy %d: %w", deploy.ID, err)
		}
		written = append(written, appended...)
	}
	return written, nil
}

func RecordDeploy(ctx context.Context, pool *store.Pool, broker *events.Broker, deploy model.Deploy) (model.Deploy, bool, error) {
	tx, projects, err := beginDeployWrite(ctx, pool, broker, deploy)
	if err != nil {
		return model.Deploy{}, false, err
	}
	defer tx.Rollback(ctx)
	if pointed, err := pointedDeploy(ctx, tx, deploy.Repo, deploy.Program); err != nil {
		return model.Deploy{}, false, err
	} else if pointed == 0 {
		if _, err := pointLatestDeploy(ctx, tx, deploy.Repo, deploy.Program); err != nil {
			return model.Deploy{}, false, err
		}
	}
	stored, repeated, err := RepeatedDeploy(ctx, tx, deploy)
	if err != nil {
		return model.Deploy{}, false, err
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
			return model.Deploy{}, false, err
		}
		var newest *int64
		if err := tx.QueryRow(ctx, `select max(generation) from deploys where repo = $1 and program = $2`,
			deploy.Repo, deploy.Program).Scan(&newest); err != nil {
			return model.Deploy{}, false, err
		}
		if newest != nil && *deploy.Generation < *newest {
			return model.Deploy{}, false, &DeployNotNewest{NewestGeneration: newest}
		}
	}
	current, err := currentDeploy(ctx, tx, deploy.Repo, deploy.Program)
	if err != nil {
		return model.Deploy{}, false, err
	}
	if current.ID != 0 && deploy.DeployedAt.Before(current.DeployedAt) {
		return model.Deploy{}, false, &DeployNotNewest{Current: current}
	}
	actor, err := json.Marshal(deploy.RecordedBy)
	if err != nil {
		return model.Deploy{}, false, err
	}
	deploy, err = scanDeploy(tx.QueryRow(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by,
			generation, image_digest, config_fingerprint, fanned_out_at)
		values ($1, $2, $3, $4, 'route', $5, $6, $7, $8, $9, null) returning `+deployColumns,
		deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.URL, actor,
		deploy.Generation, deploy.ImageDigest, deploy.ConfigFingerprint))
	if err != nil {
		return model.Deploy{}, false, err
	}
	promoted, err := keepRouteDeployPointer(ctx, tx, deploy)
	if err != nil {
		return model.Deploy{}, false, err
	}
	written, err := appendDeployWritten(ctx, tx, broker, projects, promoted, deploy)
	if err != nil {
		return model.Deploy{}, false, err
	}
	if promoted {
		if err := notifyDeployFanOut(ctx, tx); err != nil {
			return model.Deploy{}, false, err
		}
	} else {
		deploy.OrderOutcome = string(OrderUnresolved)
		if _, err := tx.Exec(ctx, `update deploys set fanned_out_at = now() where id = $1`, deploy.ID); err != nil {
			return model.Deploy{}, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return model.Deploy{}, false, err
	}
	broker.Publish(written...)
	return deploy, true, nil
}

func RepeatedDeploy(ctx context.Context, q store.Queryer, deploy model.Deploy) (model.Deploy, bool, error) {
	if deploy.Generation != nil {
		stored, err := scanDeploy(q.QueryRow(ctx, `select `+deployColumns+` from deploys
			where repo = $1 and program = $2 and generation = $3 and commit_sha = $4`,
			deploy.Repo, deploy.Program, *deploy.Generation, deploy.Commit))
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return model.Deploy{}, false, nil
		case err != nil:
			return model.Deploy{}, false, err
		}
		return stored, true, nil
	}
	current, err := currentDeploy(ctx, q, deploy.Repo, deploy.Program)
	if err != nil || current.ID == 0 || current.Commit != deploy.Commit {
		return model.Deploy{}, false, err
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

func productionDeployCandidates(ctx context.Context, q store.Queryer, settings DeliverySettings) ([]model.Deploy, error) {
	production := settings.Production()
	rows, err := q.Query(ctx, productionDeployCandidatesQuery, settings.DeployRepo, production.JobNames, production.ApplyStep)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Deploy, error) {
		deploy := model.Deploy{Repo: settings.DeployRepo, Program: TimelineProgram, Source: "delivery_run", RecordedBy: DeployedEventActor}
		err := row.Scan(&deploy.RunID, &deploy.Commit, &deploy.RunAttempt, &deploy.URL, &deploy.DeployedAt)
		return deploy, err
	})
}

func RecordProductionDeploys(ctx context.Context, pool *store.Pool, broker *events.Broker, settings DeliverySettings) (int, error) {
	var candidates []model.Deploy
	var projects []string
	var written []model.Event
	recorded := 0
	err := pool.InBackground(ctx, store.BackgroundStep{
		Name: "production-deploys", Subject: settings.DeployRepo,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			if err := lockDeployProgram(ctx, tx, settings.DeployRepo, TimelineProgram); err != nil {
				return err
			}
			if candidates, err = productionDeployCandidates(ctx, tx, settings); err != nil || len(candidates) == 0 {
				return err
			}
			projects, err = broker.LockRepositoryProjects(ctx, tx, settings.DeployRepo)
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			stores := false
			if len(candidates) > 0 {
				if written, stores, err = writeProductionDeploys(ctx, tx, broker, settings, projects, candidates); err != nil {
					return err
				}
			}
			if !stores {
				return tx.Rollback(ctx)
			}
			recorded = len(candidates)
			return nil
		},
	})
	if err != nil {
		return 0, err
	}
	broker.Publish(written...)
	return recorded, nil
}

func writeProductionDeploys(
	ctx context.Context, tx pgx.Tx, broker *events.Broker, settings DeliverySettings, projects []string, candidates []model.Deploy,
) (written []model.Event, stores bool, err error) {
	if err := duty.CheckFence(ctx, tx); err != nil {
		return nil, false, err
	}
	production := settings.Production()
	var current bool
	if err := tx.QueryRow(ctx, `select coalesce((select deploy_repo = $1 and production_job_names = $2::text[]
			and production_apply_step_name is not distinct from $3::text
		from delivery_settings where singleton for share), false)`,
		settings.DeployRepo, production.JobNames, production.ApplyStep).Scan(&current); err != nil {
		return nil, false, err
	}
	if !current {
		return nil, false, nil
	}
	if claimed, err := claimEffect(ctx, tx, effectDeployRecorded); err != nil || !claimed {
		return nil, false, err
	}
	var boot bool
	if err := tx.QueryRow(ctx, `select not exists(select 1 from deploys where repo = $1 and source = 'delivery_run')`, settings.DeployRepo).Scan(&boot); err != nil {
		return nil, false, err
	}
	actor, err := json.Marshal(DeployedEventActor)
	if err != nil {
		return nil, false, err
	}
	owed := false
	stored := make([]model.Deploy, 0, len(candidates))
	for _, deploy := range candidates {
		current, err := CurrentDeployByLatest(ctx, tx, deploy.Repo, deploy.Program)
		if err != nil {
			return nil, false, err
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
			return nil, false, err
		}
		stored = append(stored, row)
	}
	pointer, err := keepDeployPointer(ctx, tx, settings.DeployRepo, TimelineProgram)
	if err != nil {
		return nil, false, err
	}
	idle := make([]int64, 0, len(stored))
	for _, row := range stored {
		if row.ID != pointer {
			idle = append(idle, row.ID)
		}
	}
	if _, err := tx.Exec(ctx, `update deploys set fanned_out_at = now() where id = any($1) and fanned_out_at is null`, idle); err != nil {
		return nil, false, err
	}
	promoted := false
	for _, row := range stored {
		appended, err := appendDeployWritten(ctx, tx, broker, projects, row.ID == pointer, row)
		if err != nil {
			return nil, false, err
		}
		written = append(written, appended...)
		promoted = promoted || row.ID == pointer
	}
	if !promoted && pointer != 0 {
		row, err := scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+` from deploys where id = $1`, pointer))
		if err != nil {
			return nil, false, err
		}
		appended, err := appendDeployWritten(ctx, tx, broker, projects, true, row)
		if err != nil {
			return nil, false, err
		}
		written = append(written, appended...)
	}
	if owed && promoted {
		if err := notifyDeployFanOut(ctx, tx); err != nil {
			return nil, false, err
		}
	}
	return written, true, nil
}
