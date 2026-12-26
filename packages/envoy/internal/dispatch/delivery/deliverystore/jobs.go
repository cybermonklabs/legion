package deliverystore

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const JobColumns = `repo, run_id, name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion`
const runJobsDigest = `(select sha256(convert_to(jsonb_agg(jsonb_build_array(j.name, extract(epoch from j.started_at), extract(epoch from j.completed_at), j.conclusion, j.apply_step, j.apply_step_conclusion) order by j.name collate "C")::text, 'UTF8')) from delivery_run_jobs j where j.repo = r.repo and j.run_id = r.run_id)`
const runJobRowUnderOtherProduction = `select 1 from delivery_run_jobs j cross join delivery_settings s where s.singleton and j.repo = r.repo and j.run_id = r.run_id and j.apply_step is distinct from case when j.name = any(s.production_job_names) then s.production_apply_step_name end`

const passingJobConclusionsSQL = `'` + string(cievidence.ConclusionSuccess) + `'`
const failingJobConclusionsSQL = `'` + string(cievidence.ConclusionFailure) + `', '` + string(cievidence.ConclusionTimedOut) + `'`

var listRunJobs = store.NewStatement("delivery.listRunJobs", `select `+JobColumns+` from delivery_run_jobs where repo = $1 and run_id = $2`, store.Read)
var RunJobsNamedForRuns = store.NewStatement("delivery.runJobsNamedForRuns", `select `+JobColumns+` from delivery_run_jobs where repo = $1 and run_id = any($2) and name = any($3)`, store.Read)
var RunJobsFailedForRuns = store.NewStatement("delivery.runJobsFailedForRuns", `select `+JobColumns+` from delivery_run_jobs where repo = $1 and run_id = any($2) and conclusion in (`+failingJobConclusionsSQL+`) and name <> all($3)`, store.Read)
var EveryRunJobForRuns = store.NewStatement("delivery.everyRunJobForRuns", `select `+JobColumns+` from delivery_run_jobs where repo = $1 and run_id = any($2)`, store.Read)
var deployRunJobsOnMain = store.NewStatement("delivery.deployRunJobsOnMain", `select `+JobColumns+` from delivery_run_jobs where repo = $1 and name = any($2) and run_id in (select run_id `+deployRunsOnMain+`)`, store.Read)
var runIDsSkippingJobs = store.NewStatement("delivery.runIDsSkippingJobs", `select r.run_id
	from unnest($2::bigint[], $3::integer[]) as listed (run_id, attempt) join delivery_runs r on r.repo = $1 and r.run_id = listed.run_id
	where r.jobs_unfetchable_at is not null or (r.jobs_final_attempt = coalesce(listed.attempt, 0) and r.run_attempt is not distinct from listed.attempt
	and r.jobs_final_digest is not null and r.jobs_final_digest = `+runJobsDigest+` and not exists (`+runJobRowUnderOtherProduction+`))`, store.Read)
var storeRunJobs = store.NewStatement("delivery.storeRunJobs", `
	with locked as materialized (
		select repo, run_id, run_attempt, $12 and completed_at is not null and run_attempt is not distinct from $11::integer as proves
		from delivery_runs where repo = $1 and run_id = $2 for no key update
	), read_attempt as materialized (
		select repo, run_id, proves from locked where run_attempt is not distinct from $10::integer
	), run as (
		update delivery_runs r set jobs_unfetchable_at = null, jobs_unfetchable_reason = null, jobs_complete = r.jobs_complete or $9,
			jobs_complete_attempt = $10::integer,
			jobs_final_attempt = case when read_attempt.proves then coalesce($11::integer, 0) else r.jobs_final_attempt end
		from read_attempt where r.repo = read_attempt.repo and r.run_id = read_attempt.run_id
	), job_rows as (
		insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
		select read_attempt.repo, read_attempt.run_id, job.name, job.started_at, job.completed_at, job.conclusion, job.apply_step, job.apply_step_conclusion
		from read_attempt cross join unnest($3::text[], $4::timestamptz[], $5::timestamptz[], $6::text[], $7::text[], $8::text[])
			as job (name, started_at, completed_at, conclusion, apply_step, apply_step_conclusion)
		order by job.name collate "C" on conflict (repo, run_id, name) do update set started_at = excluded.started_at,
			completed_at = excluded.completed_at, conclusion = excluded.conclusion, apply_step = excluded.apply_step,
			apply_step_conclusion = excluded.apply_step_conclusion
		where delivery_run_jobs.completed_at is null or excluded.completed_at is not null
	)
	select exists (select 1 from locked), exists (select 1 from read_attempt), coalesce((select proves from read_attempt), false)`, store.Write)
var recordRunJobsDigest = store.NewStatement("delivery.recordRunJobsDigest", `update delivery_runs r set jobs_final_digest = `+runJobsDigest+` where r.repo = $1 and r.run_id = $2`, store.Write)

func ScanJob(row pgx.Row) (deliverydata.DeliveryRunJob, error) {
	var job deliverydata.DeliveryRunJob
	var conclusion, stepConclusion *string
	if err := row.Scan(&job.Repo, &job.RunID, &job.Name, &job.StartedAt, &job.CompletedAt, &conclusion, &job.ApplyStep, &stepConclusion); err != nil {
		return deliverydata.DeliveryRunJob{}, err
	}
	if conclusion != nil {
		job.Conclusion = new(deliverydata.DeliveryJobConclusion(*conclusion))
	}
	if stepConclusion != nil {
		job.ApplyStepConclusion = new(deliverydata.DeliveryJobConclusion(*stepConclusion))
	}
	return job, nil
}

func collectJobs(rows pgx.Rows, err error) ([]deliverydata.DeliveryRunJob, error) {
	if err != nil {
		return nil, err
	}
	jobs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.DeliveryRunJob, error) { return ScanJob(row) })
	if err != nil {
		return nil, err
	}
	if jobs == nil {
		jobs = []deliverydata.DeliveryRunJob{}
	}
	slices.SortFunc(jobs, deliverydata.CompareRunJobs)
	return jobs, nil
}

func ListRunJobs(ctx context.Context, db *store.Pool, repo string, runID int64) ([]deliverydata.DeliveryRunJob, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.DeliveryRunJob, error) {
		return collectJobs(listRunJobs.Query(ctx, tx, repo, runID))
	})
}

func collectJobsByRun(capacity int, rows pgx.Rows, err error) (map[int64][]deliverydata.DeliveryRunJob, error) {
	if err != nil {
		return nil, err
	}
	byRun := make(map[int64][]deliverydata.DeliveryRunJob, capacity)
	_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
		job, err := ScanJob(row)
		if err != nil {
			return struct{}{}, err
		}
		byRun[job.RunID] = append(byRun[job.RunID], job)
		return struct{}{}, nil
	})
	if err != nil {
		return nil, err
	}
	for _, jobs := range byRun {
		slices.SortFunc(jobs, deliverydata.CompareRunJobs)
	}
	return byRun, nil
}

func ListRunJobsForRuns(ctx context.Context, db store.Queryer, repo string, runIDs []int64, names []string) (map[int64][]deliverydata.DeliveryRunJob, error) {
	if len(names) == 0 || len(runIDs) == 0 {
		return make(map[int64][]deliverydata.DeliveryRunJob), nil
	}
	return WithTx(ctx, db, func(tx pgx.Tx) (map[int64][]deliverydata.DeliveryRunJob, error) {
		rows, err := RunJobsNamedForRuns.Query(ctx, tx, repo, runIDs, names)
		return collectJobsByRun(len(runIDs), rows, err)
	})
}

func ListRunJobsFailedForRuns(ctx context.Context, db *store.Pool, repo string, runIDs []int64, names []string) (map[int64][]deliverydata.DeliveryRunJob, error) {
	if len(runIDs) == 0 {
		return make(map[int64][]deliverydata.DeliveryRunJob), nil
	}
	return WithTx(ctx, db, func(tx pgx.Tx) (map[int64][]deliverydata.DeliveryRunJob, error) {
		rows, err := RunJobsFailedForRuns.Query(ctx, tx, repo, runIDs, nonNil(names))
		return collectJobsByRun(len(runIDs), rows, err)
	})
}

func ListEveryRunJobForRuns(ctx context.Context, db store.Queryer, repo string, runIDs []int64) (map[int64][]deliverydata.DeliveryRunJob, error) {
	if len(runIDs) == 0 {
		return make(map[int64][]deliverydata.DeliveryRunJob), nil
	}
	return WithTx(ctx, db, func(tx pgx.Tx) (map[int64][]deliverydata.DeliveryRunJob, error) {
		rows, err := EveryRunJobForRuns.Query(ctx, tx, repo, runIDs)
		return collectJobsByRun(len(runIDs), rows, err)
	})
}

func ListDeployRunJobsOnMain(ctx context.Context, db *store.Pool, repo string, names []string) (map[int64][]deliverydata.DeliveryRunJob, error) {
	if len(names) == 0 {
		return make(map[int64][]deliverydata.DeliveryRunJob), nil
	}
	return WithTx(ctx, db, func(tx pgx.Tx) (map[int64][]deliverydata.DeliveryRunJob, error) {
		rows, err := deployRunJobsOnMain.Query(ctx, tx, repo, names)
		return collectJobsByRun(0, rows, err)
	})
}

func RunIDsSkippingJobs(ctx context.Context, db *store.Pool, repo string, ids []int64, attempts []*int) (map[int64]bool, error) {
	if len(ids) == 0 {
		return make(map[int64]bool), nil
	}
	return WithTx(ctx, db, func(tx pgx.Tx) (map[int64]bool, error) {
		rows, err := runIDsSkippingJobs.Query(ctx, tx, repo, ids, attempts)
		if err != nil {
			return nil, err
		}
		skip := make(map[int64]bool, len(ids))
		_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
			var id int64
			err := row.Scan(&id)
			if err == nil {
				skip[id] = true
			}
			return struct{}{}, err
		})
		if err != nil {
			return nil, err
		}
		return skip, nil
	})
}

type JobWrite struct {
	Names                               []string
	Started, Completed                  []*time.Time
	Conclusions, Steps, StepConclusions []*string
	Complete                            bool
	Attempt, ListedAttempt              *int
	Final                               bool
}

func StoreRunJobs(ctx context.Context, tx pgx.Tx, repo string, runID int64, jobs JobWrite) (found, current, proved bool, err error) {
	err = storeRunJobs.QueryRow(ctx, tx, repo, runID, jobs.Names, jobs.Started, jobs.Completed, jobs.Conclusions, jobs.Steps,
		jobs.StepConclusions, jobs.Complete, jobs.Attempt, jobs.ListedAttempt, jobs.Final).Scan(&found, &current, &proved)
	if err != nil {
		err = fmt.Errorf("write the jobs of run %d: %w", runID, err)
	}
	return
}

func RecordRunJobsDigest(ctx context.Context, tx pgx.Tx, repo string, runID int64) error {
	_, err := recordRunJobsDigest.Exec(ctx, tx, repo, runID)
	if err != nil {
		return fmt.Errorf("record the digest of the jobs of run %d: %w", runID, err)
	}
	return nil
}
