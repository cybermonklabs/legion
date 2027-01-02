package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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
		order by job.completed_at, r.run_id limit $4`

func productionDeployCandidates(ctx context.Context, q store.Queryer, settings DeliverySettings, limit int) ([]model.Deploy, error) {
	production := settings.Production()
	rows, err := q.Query(ctx, productionDeployCandidatesQuery, settings.DeployRepo, production.JobNames, production.ApplyStep, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Deploy, error) {
		deploy := model.Deploy{Repo: settings.DeployRepo, Program: TimelineProgram, Source: "delivery_run", RecordedBy: DeployedEventActor}
		err := row.Scan(&deploy.RunID, &deploy.Commit, &deploy.RunAttempt, &deploy.URL, &deploy.DeployedAt)
		return deploy, err
	})
}

const productionDeploysOfAPart = 25

// RecordProductionDeploys stores each deploy of settings' repository that the runs show and no row holds
// as they do, the oldest first and in parts, each in a transaction of its own, and answers how many it
// stored. A pass that ends early keeps the parts that it stored. Where the current commit moved, one
// fan-out is owed after each part, for the deploy that is current then. The first pass, which finds no
// deploy from a run, owes none: it stores them all in one part, since a later pass cannot tell that the
// rest was old when Dispatch first saw it.
func RecordProductionDeploys(ctx context.Context, pool *store.Pool, broker *events.Broker, settings DeliverySettings) (int, error) {
	ctx = store.WithBackgroundPass(ctx)
	pass, recorded := productionDeployPass{settings: settings}, 0
	for {
		stored, more, err := pass.storePart(ctx, pool, broker)
		recorded += stored
		if err != nil || !more {
			return recorded, err
		}
	}
}

type productionDeployPass struct {
	settings        DeliverySettings
	started, boot   bool
	before          string
	moved, promoted bool
	owes            int64
}

type productionDeployPart struct {
	deploys  []model.Deploy
	projects []string
	more     bool
}

func (pass *productionDeployPass) storePart(ctx context.Context, pool *store.Pool, broker *events.Broker) (stored int, more bool, err error) {
	repo := pass.settings.DeployRepo
	var part productionDeployPart
	var written []model.Event
	after, stores := *pass, false
	err = pool.InBackground(ctx, store.BackgroundStep{
		Name: "production-deploys", Subject: repo,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			if err := lockDeployProgram(ctx, tx, repo, TimelineProgram); err != nil {
				return err
			}
			if !after.started {
				if err := tx.QueryRow(ctx, `select not exists(select 1 from deploys where repo = $1 and source = 'delivery_run')`, repo).Scan(&after.boot); err != nil {
					return err
				}
			}
			size := productionDeploysOfAPart
			if after.boot {
				size = math.MaxInt32
			}
			if part.deploys, err = productionDeployCandidates(ctx, tx, pass.settings, size); err != nil || len(part.deploys) == 0 {
				return err
			}
			part.more = len(part.deploys) == size
			part.projects, err = broker.LockRepositoryProjects(ctx, tx, repo)
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			if len(part.deploys) > 0 {
				if written, stores, err = after.write(ctx, tx, broker, part); err != nil {
					return err
				}
			}
			if !stores {
				return tx.Rollback(ctx)
			}
			return nil
		},
	})
	if err != nil || !stores {
		return 0, false, err
	}
	*pass = after
	broker.Publish(written...)
	return len(part.deploys), part.more, nil
}

func (pass *productionDeployPass) start(ctx context.Context, tx pgx.Tx) (starts bool, err error) {
	if claimed, err := claimEffect(ctx, tx, effectDeployRecorded); err != nil || !claimed {
		return false, err
	}
	current, err := CurrentDeployByLatest(ctx, tx, pass.settings.DeployRepo, TimelineProgram)
	pass.before, pass.started = current.Commit, true
	return true, err
}

func (pass *productionDeployPass) write(
	ctx context.Context, tx pgx.Tx, broker *events.Broker, part productionDeployPart,
) (written []model.Event, stores bool, err error) {
	if err := duty.CheckFence(ctx, tx); err != nil {
		return nil, false, err
	}
	production := pass.settings.Production()
	var current bool
	if err := tx.QueryRow(ctx, `select coalesce((select deploy_repo = $1 and production_job_names = $2::text[]
			and production_apply_step_name is not distinct from $3::text
		from delivery_settings where singleton for share), false)`,
		pass.settings.DeployRepo, production.JobNames, production.ApplyStep).Scan(&current); err != nil {
		return nil, false, err
	}
	if !current {
		return nil, false, nil
	}
	if !pass.started {
		if starts, err := pass.start(ctx, tx); err != nil || !starts {
			return nil, false, err
		}
	}
	actor, err := json.Marshal(DeployedEventActor)
	if err != nil {
		return nil, false, err
	}
	stored := make([]model.Deploy, 0, len(part.deploys))
	for _, deploy := range part.deploys {
		current, err := CurrentDeployByLatest(ctx, tx, deploy.Repo, deploy.Program)
		if err != nil {
			return nil, false, err
		}
		pass.moved = pass.moved || current.Commit != pass.before
		completed := deploy.DeployedAt
		if current.ID != 0 && current.Commit == deploy.Commit {
			deploy.DeployedAt = current.DeployedAt
		}
		row, err := scanDeploy(tx.QueryRow(ctx, `insert into deploys
			(repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_by, run_completed_at, fanned_out_at)
			values ($1, 'delivery', $2, $3, 'delivery_run', $4, $5, $6, $7, $8, now())
			on conflict (source, run_id) where run_id is not null do update set
				commit_sha = excluded.commit_sha, deployed_at = excluded.deployed_at,
				run_attempt = excluded.run_attempt, url = excluded.url, run_completed_at = excluded.run_completed_at
			returning `+deployColumns,
			deploy.Repo, deploy.Commit, deploy.DeployedAt, deploy.RunID, deploy.RunAttempt, deploy.URL, actor, completed))
		if err != nil {
			return nil, false, err
		}
		stored = append(stored, row)
	}
	pointer, err := keepDeployPointer(ctx, tx, pass.settings.DeployRepo, TimelineProgram)
	if err != nil {
		return nil, false, err
	}
	idle := make([]int64, 0, len(stored)+1)
	for _, row := range stored {
		if row.ID != pointer {
			idle = append(idle, row.ID)
		}
	}
	if pass.owes != pointer {
		idle = append(idle, pass.owes)
	}
	if _, err := tx.Exec(ctx, `update deploys set fanned_out_at = now() where id = any($1) and fanned_out_at is null`, idle); err != nil {
		return nil, false, err
	}
	head := ""
	for _, row := range stored {
		appended, err := appendDeployWritten(ctx, tx, broker, part.projects, row.ID == pointer, row)
		if err != nil {
			return nil, false, err
		}
		written = append(written, appended...)
		if row.ID == pointer {
			pass.promoted, head = true, row.Commit
		}
	}
	if head == "" && pointer != 0 {
		row, err := scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+` from deploys where id = $1`, pointer))
		if err != nil {
			return nil, false, err
		}
		appended, err := appendDeployWritten(ctx, tx, broker, part.projects, true, row)
		if err != nil {
			return nil, false, err
		}
		written, head = append(written, appended...), row.Commit
	}
	pass.moved = pass.moved || head != pass.before
	if !pass.boot && pass.promoted && pass.moved && pass.owes != pointer {
		if _, err := tx.Exec(ctx, `update deploys set fanned_out_at = null, fan_out_cursor = null where id = $1`, pointer); err != nil {
			return nil, false, err
		}
		if err := notifyDeployFanOut(ctx, tx); err != nil {
			return nil, false, err
		}
		pass.owes = pointer
	}
	return written, true, nil
}
