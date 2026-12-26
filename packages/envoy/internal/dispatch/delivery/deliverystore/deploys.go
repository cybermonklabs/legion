package deliverystore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const deployColumns = `id, repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_at, recorded_by,
	generation, image_digest, config_fingerprint`

var currentDeploys = store.NewStatement("delivery.currentDeploys", `select distinct on (program) `+deployColumns+` from deploys
	where repo = $1 order by program, deployed_at desc, id desc`, store.Read)
var currentDeploy = store.NewStatement("delivery.currentDeploy", `select `+deployColumns+` from deploys
	where repo = $1 and program = $2 order by deployed_at desc, id desc limit 1`, store.Read)
var deployAtGeneration = store.NewStatement("delivery.deployAtGeneration", `select `+deployColumns+` from deploys
	where repo = $1 and program = $2 and generation = $3`, store.Read)
var newestDeployGeneration = store.NewStatement("delivery.newestDeployGeneration", `select max(generation) from deploys where repo = $1 and program = $2`, store.Read)
var repeatedDeployAtGeneration = store.NewStatement("delivery.repeatedDeployAtGeneration", `select `+deployColumns+` from deploys
	where repo = $1 and program = $2 and generation = $3 and commit_sha = $4`, store.Read)
var lockDeployProgram = store.NewStatement("delivery.lockDeployProgram", `select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`, store.Lock)
var notifyDeployFanOut = store.NewStatement("delivery.notifyDeployFanOut", `select pg_notify($1, '')`, store.Read)
var insertRouteDeploy = store.NewStatement("delivery.insertRouteDeploy", `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by,
		generation, image_digest, config_fingerprint, fanned_out_at)
	values ($1, $2, $3, $4, 'route', $5, $6, $7, $8, $9, null) returning `+deployColumns, store.Write)
var productionSettingsCurrent = store.NewStatement("delivery.productionSettingsCurrent", `select coalesce((select deploy_repo = $1 and production_job_names = $2::text[]
		and production_apply_step_name is not distinct from $3::text
	from delivery_settings where singleton for share), false)`, store.Lock)
var productionDeploysBoot = store.NewStatement("delivery.productionDeploysBoot", `select not exists(select 1 from deploys where repo = $1 and source = 'delivery_run')`, store.Read)
var productionDeployCandidates = store.NewStatement("delivery.productionDeployCandidates", `select r.run_id, r.head_sha, r.run_attempt, r.url, job.completed_at
	from delivery_runs r
	join lateral (select j.completed_at from delivery_run_jobs j
		where j.repo = r.repo and j.run_id = r.run_id and j.name = any($2)
			and j.conclusion in (`+passingJobConclusionsSQL+`) and j.completed_at is not null
			and ($3::text is null or j.apply_step is distinct from $3 or j.apply_step_conclusion in (`+passingJobConclusionsSQL+`))
		order by j.completed_at, j.name limit 1) job on true
	left join deploys d on d.source = 'delivery_run' and d.run_id = r.run_id
	where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main'
		and (d.id is null or (d.commit_sha, d.run_completed_at, d.run_attempt, d.url)
			is distinct from (r.head_sha, job.completed_at, r.run_attempt, r.url))
	order by job.completed_at, r.run_id`, store.Read)
var upsertProductionDeploy = store.NewStatement("delivery.upsertProductionDeploy", `insert into deploys
	(repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_by, run_completed_at, fanned_out_at)
	values ($1, 'delivery', $2, $3, 'delivery_run', $4, $5, $6, $7, $8, case when $9::bool then null else now() end)
	on conflict (source, run_id) where run_id is not null do update set
		commit_sha = excluded.commit_sha, deployed_at = excluded.deployed_at,
		run_attempt = excluded.run_attempt, url = excluded.url, run_completed_at = excluded.run_completed_at,
		fanned_out_at = case when $9::bool then null else deploys.fanned_out_at end,
		fan_out_cursor = case when $9::bool then null else deploys.fan_out_cursor end
	returning `+deployColumns, store.Write)

func scanDeploy(row pgx.Row, extra ...any) (deliverydata.Deploy, error) {
	var deploy deliverydata.Deploy
	destinations := [15]any{&deploy.ID, &deploy.Repo, &deploy.Program, &deploy.Commit, &deploy.DeployedAt,
		&deploy.Source, &deploy.RunID, &deploy.RunAttempt, &deploy.URL, &deploy.RecordedAt, &deploy.RecordedBy,
		&deploy.Generation, &deploy.ImageDigest, &deploy.ConfigFingerprint}
	err := row.Scan(append(destinations[:14], extra...)...)
	if err != nil {
		return deliverydata.Deploy{}, err
	}
	return deploy, nil
}

// CurrentDeploys returns the newest deployment of each program in program order.
func CurrentDeploys(ctx context.Context, db store.Queryer, repo string) ([]deliverydata.Deploy, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.Deploy, error) {
		rows, err := currentDeploys.Query(ctx, tx, repo)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.Deploy, error) {
			return scanDeploy(row)
		})
	})
}

// CurrentDeploy returns a zero deployment when the program has none.
func CurrentDeploy(ctx context.Context, db store.Queryer, repo, program string) (deliverydata.Deploy, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (deliverydata.Deploy, error) {
		deploy, err := scanDeploy(currentDeploy.QueryRow(ctx, tx, repo, program))
		if errors.Is(err, pgx.ErrNoRows) {
			return deliverydata.Deploy{}, nil
		}
		return deploy, err
	})
}

// DeployAtGeneration returns the stored deployment at generation when one exists.
func DeployAtGeneration(ctx context.Context, tx pgx.Tx, repo, program string, generation int64) (deliverydata.Deploy, bool, error) {
	deploy, err := scanDeploy(deployAtGeneration.QueryRow(ctx, tx, repo, program, generation))
	if errors.Is(err, pgx.ErrNoRows) {
		return deliverydata.Deploy{}, false, nil
	}
	return deploy, err == nil, err
}

// NewestDeployGeneration returns nil when the program has no recorded generation.
func NewestDeployGeneration(ctx context.Context, tx pgx.Tx, repo, program string) (*int64, error) {
	var newest *int64
	err := newestDeployGeneration.QueryRow(ctx, tx, repo, program).Scan(&newest)
	return newest, err
}

// RepeatedDeployAtGeneration reads a stored generation only when its commit also matches.
func RepeatedDeployAtGeneration(ctx context.Context, db store.Queryer, repo, program string, generation int64, commit string) (deliverydata.Deploy, bool, error) {
	type found struct {
		deploy deliverydata.Deploy
		ok     bool
	}
	result, err := WithTx(ctx, db, func(tx pgx.Tx) (found, error) {
		stored, err := scanDeploy(repeatedDeployAtGeneration.QueryRow(ctx, tx, repo, program, generation, commit))
		if errors.Is(err, pgx.ErrNoRows) {
			return found{}, nil
		}
		return found{deploy: stored, ok: err == nil}, err
	})
	return result.deploy, result.ok, err
}

// LockDeployProgram serializes deployment recording for one repository and program.
func LockDeployProgram(ctx context.Context, tx pgx.Tx, repo, program string) error {
	return lockDeployProgram.ExecLockWait(ctx, tx, repo, program)
}

// NotifyDeployFanOut wakes the deployment announcer when the transaction commits.
func NotifyDeployFanOut(ctx context.Context, tx pgx.Tx, channel string) error {
	_, err := notifyDeployFanOut.Exec(ctx, tx, channel)
	return err
}

// InsertRouteDeploy records a route deployment in the caller's transaction.
func InsertRouteDeploy(ctx context.Context, tx pgx.Tx, deploy deliverydata.Deploy) (deliverydata.Deploy, error) {
	return scanDeploy(insertRouteDeploy.QueryRow(ctx, tx, deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.URL,
		deploy.RecordedBy, deploy.Generation, deploy.ImageDigest, deploy.ConfigFingerprint))
}

// ProductionSettingsCurrent holds the settings row while comparing the production configuration.
func ProductionSettingsCurrent(ctx context.Context, tx pgx.Tx, repo string, production deliverydata.Production) (bool, error) {
	var current bool
	err := productionSettingsCurrent.QueryRow(ctx, tx, repo, production.JobNames, production.ApplyStep).Scan(&current)
	return current, err
}

// ProductionDeploysBoot reports whether the repository has no deployment imported from a run.
func ProductionDeploysBoot(ctx context.Context, tx pgx.Tx, repo string) (bool, error) {
	var boot bool
	err := productionDeploysBoot.QueryRow(ctx, tx, repo).Scan(&boot)
	return boot, err
}

// ProductionDeployCandidates returns production runs in completion-time and run-ID order.
func ProductionDeployCandidates(ctx context.Context, db store.Queryer, repo string, production deliverydata.Production) ([]deliverydata.ProductionDeployCandidate, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.ProductionDeployCandidate, error) {
		rows, err := productionDeployCandidates.Query(ctx, tx, repo, production.JobNames, production.ApplyStep)
		if err != nil {
			return nil, err
		}
		candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.ProductionDeployCandidate, error) {
			var candidate deliverydata.ProductionDeployCandidate
			err := row.Scan(&candidate.RunID, &candidate.Commit, &candidate.RunAttempt, &candidate.URL, &candidate.DeployedAt)
			return candidate, err
		})
		if len(candidates) == 0 {
			return nil, err
		}
		return candidates, err
	})
}

// UpsertProductionDeploy records a run's deployment and resets its fan-out cursor only when owed.
func UpsertProductionDeploy(ctx context.Context, tx pgx.Tx, deploy deliverydata.Deploy, completed time.Time, owes bool) (deliverydata.Deploy, error) {
	return scanDeploy(upsertProductionDeploy.QueryRow(ctx, tx, deploy.Repo, deploy.Commit, deploy.DeployedAt, deploy.RunID,
		deploy.RunAttempt, deploy.URL, deploy.RecordedBy, completed, owes))
}
