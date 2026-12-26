package deliverystore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Settings struct {
	DeployRepo              string
	DeployWorkflowPath      string
	ProductionJobNames      []string
	ProductionApplyStepName *string
	PRChecksWorkflowPath    string
	PopulationAuthors       []string
	ExcludedRepos           []string
	StagingE2EJobName       *string
	StagingApplyJobName     *string
	PRChecksRollupJobName   *string
	LastEventAt             *time.Time
	LastReconcileAt         *time.Time
	LastError               *string
	UpdatedBy               json.RawMessage
	UpdatedAt               time.Time
}

const SettingsColumns = `deploy_repo, deploy_workflow_path, production_job_names, production_apply_step_name, pr_checks_workflow_path, population_authors, excluded_repos, staging_e2e_job_name, staging_apply_job_name, pr_checks_rollup_job_name, last_event_at, last_reconcile_at, last_error, updated_by, updated_at`

var getSettings = store.NewStatement("delivery.getSettings", `select `+SettingsColumns+` from delivery_settings where singleton`, store.Read)
var putSettings = store.NewStatement("delivery.putSettings", `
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
	returning `+SettingsColumns, store.Write)
var recordEventAt = store.NewStatement("delivery.recordEventAt", `update delivery_settings set last_event_at = greatest(last_event_at, now()) where singleton`, store.Write)
var recordReconcileSuccess = store.NewStatement("delivery.recordReconcileSuccess", `update delivery_settings set last_reconcile_at = $1, last_error = null where singleton`, store.Write)
var recordReconcileError = store.NewStatement("delivery.recordReconcileError", `update delivery_settings set last_error = $1 where singleton`, store.Write)
var reconcileProgressThrough = store.NewStatement("delivery.reconcileProgressThrough", `select through from delivery_reconcile_progress where step = $1 and scope = $2`, store.Read)
var previousRunsProgress = store.NewStatement("delivery.previousRunsProgress", `select p.through, s.updated_at from delivery_reconcile_progress p cross join delivery_settings s where p.step = $1 and p.scope = $2 and s.singleton`, store.Read)
var recordReconcileProgress = store.NewStatement("delivery.recordReconcileProgress", `
	insert into delivery_reconcile_progress (step, scope, through)
	values ($1, $2, $3)
	on conflict (step) do update set scope = excluded.scope,
		through = case when delivery_reconcile_progress.scope = excluded.scope
			then greatest(delivery_reconcile_progress.through, excluded.through) else excluded.through end,
		updated_at = now()`, store.Write)
var backfillProgress = store.NewStatement("delivery.backfillProgress", `select through, began_at from delivery_reconcile_progress where step = $1 and scope = $2 and began_at is not null`, store.Read)
var startBackfillProgress = store.NewStatement("delivery.startBackfillProgress", `
	insert into delivery_reconcile_progress (step, scope, through, began_at) values ($1, $2, $3, $4)
	on conflict (step) do update set scope = excluded.scope, through = excluded.through, began_at = excluded.began_at, updated_at = now()
	where delivery_reconcile_progress.scope <> excluded.scope or delivery_reconcile_progress.began_at is null`, store.Write)
var advanceBackfillProgress = store.NewStatement("delivery.advanceBackfillProgress", `update delivery_reconcile_progress set through = greatest(through, $3), updated_at = now() where step = $1 and scope = $2 and began_at is not null`, store.Write)

func scanSettings(row pgx.Row) (Settings, error) {
	var s Settings
	err := row.Scan(&s.DeployRepo, &s.DeployWorkflowPath, &s.ProductionJobNames, &s.ProductionApplyStepName,
		&s.PRChecksWorkflowPath, &s.PopulationAuthors, &s.ExcludedRepos, &s.StagingE2EJobName,
		&s.StagingApplyJobName, &s.PRChecksRollupJobName, &s.LastEventAt, &s.LastReconcileAt,
		&s.LastError, &s.UpdatedBy, &s.UpdatedAt)
	return s, err
}

func GetSettings(ctx context.Context, db store.Queryer) (Settings, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (Settings, error) { return scanSettings(getSettings.QueryRow(ctx, tx)) })
}

func PutSettings(ctx context.Context, db *store.Pool, s Settings) (Settings, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (Settings, error) {
		return scanSettings(putSettings.QueryRow(ctx, tx, s.DeployRepo, s.DeployWorkflowPath, s.ProductionJobNames,
			s.ProductionApplyStepName, s.PRChecksWorkflowPath, nonNil(s.PopulationAuthors), nonNil(s.ExcludedRepos),
			s.StagingE2EJobName, s.StagingApplyJobName, s.PRChecksRollupJobName, s.UpdatedBy))
	})
}

func RecordEventAt(ctx context.Context, db *store.Pool) error {
	return Do(ctx, db, func(tx pgx.Tx) error { _, err := recordEventAt.Exec(ctx, tx); return err })
}

func RecordReconcileSuccess(ctx context.Context, db *store.Pool, at time.Time) error {
	return Do(ctx, db, func(tx pgx.Tx) error { _, err := recordReconcileSuccess.Exec(ctx, tx, at); return err })
}

func RecordReconcileError(ctx context.Context, db *store.Pool, message string) error {
	return Do(ctx, db, func(tx pgx.Tx) error { _, err := recordReconcileError.Exec(ctx, tx, message); return err })
}

func ReconcileProgressThrough(ctx context.Context, db *store.Pool, step, scope string) (time.Time, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (time.Time, error) {
		var through time.Time
		err := reconcileProgressThrough.QueryRow(ctx, tx, step, scope).Scan(&through)
		if errors.Is(err, pgx.ErrNoRows) {
			return time.Time{}, nil
		}
		return through, err
	})
}

func PreviousRunsProgress(ctx context.Context, db *store.Pool, step, scope string) (through, saved time.Time, err error) {
	type progress struct{ through, saved time.Time }
	p, err := WithTx(ctx, db, func(tx pgx.Tx) (progress, error) {
		var p progress
		err := previousRunsProgress.QueryRow(ctx, tx, step, scope).Scan(&p.through, &p.saved)
		if errors.Is(err, pgx.ErrNoRows) {
			return progress{}, nil
		}
		return p, err
	})
	return p.through, p.saved, err
}

func RecordReconcileProgress(ctx context.Context, db *store.Pool, step, scope string, through time.Time) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := recordReconcileProgress.Exec(ctx, tx, step, scope, through)
		return err
	})
}

type BackfillProgress struct {
	Through, BeganAt time.Time
	Found            bool
}

func ReadBackfillProgress(ctx context.Context, db *store.Pool, step, scope string) (BackfillProgress, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (BackfillProgress, error) {
		var p BackfillProgress
		err := backfillProgress.QueryRow(ctx, tx, step, scope).Scan(&p.Through, &p.BeganAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return BackfillProgress{}, nil
		}
		p.Found = err == nil
		return p, err
	})
}

func StartBackfillProgress(ctx context.Context, db *store.Pool, step, scope string, through, beganAt time.Time) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := startBackfillProgress.Exec(ctx, tx, step, scope, through, beganAt)
		return err
	})
}

func AdvanceBackfillProgress(ctx context.Context, db *store.Pool, step, scope string, through time.Time) error {
	return Do(ctx, db, func(tx pgx.Tx) error {
		_, err := advanceBackfillProgress.Exec(ctx, tx, step, scope, through)
		return err
	})
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}
