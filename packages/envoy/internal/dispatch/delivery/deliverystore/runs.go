package deliverystore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const RunColumns = `repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event, run_attempt`
const runCreatedAt = `coalesce(r.created_at, r.started_at)`
const MaxRunsPerWindow = 50_000

var runByID = store.NewStatement("delivery.runByID", `select `+RunColumns+` from delivery_runs where repo = $1 and run_id = $2`, store.Read)
var upsertRun = store.NewStatement("delivery.upsertRun", `
	insert into delivery_runs (repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event, run_attempt)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
	on conflict (repo, run_id) do update set kind = excluded.kind, pr_number = excluded.pr_number,
		head_sha = excluded.head_sha, head_commit_at = excluded.head_commit_at, started_at = excluded.started_at,
		created_at = excluded.created_at, completed_at = excluded.completed_at, conclusion = excluded.conclusion,
		url = excluded.url, head_branch = excluded.head_branch, event = excluded.event, run_attempt = excluded.run_attempt,
		jobs_complete = delivery_runs.jobs_complete and delivery_runs.run_attempt is not distinct from excluded.run_attempt,
		jobs_complete_attempt = case when delivery_runs.run_attempt is not distinct from excluded.run_attempt then delivery_runs.jobs_complete_attempt end`, store.Write)
var runTracked = store.NewStatement("delivery.runTracked", `select exists(select 1 from delivery_runs where repo = $1 and run_id = $2)`, store.Read)
var storedRunAttempt = store.NewStatement("delivery.storedRunAttempt", `select run_attempt from delivery_runs where repo = $1 and run_id = $2`, store.Read)
var markRunJobsUnfetchable = store.NewStatement("delivery.markRunJobsUnfetchable", `update delivery_runs set jobs_unfetchable_at = now(), jobs_unfetchable_reason = $3 where repo = $1 and run_id = $2 and not exists (select 1 from delivery_run_jobs where repo = $1 and run_id = $2)`, store.Write)
var listRuns = store.NewStatement("delivery.listRuns", `select `+RunColumns+` from delivery_runs r where r.repo = $1 and r.kind = $2 and `+runCreatedAt+` >= $3 and ($4 = '' or r.head_branch = $4) order by `+runCreatedAt+`, r.run_id limit $5`, store.Read)
var listRunsStartedIn = store.NewStatement("delivery.listRunsStartedIn", `select `+RunColumns+` from delivery_runs where repo = $1 and kind = $2 and started_at >= $3 and started_at < $4 and ($5 = '' or head_branch = $5) and ($6 = '' or event = $6) order by started_at, run_id limit $7`, store.Read)
var recordRunWarning = store.NewStatement("delivery.recordRunWarning", `
	insert into delivery_run_warnings (repo, run_id, job_names, apply_step) values ($1, $2, $3, $4)
	on conflict do nothing
	returning true`, store.Write)

// RecordRunWarning claims a configuration warning across all processes.
func RecordRunWarning(ctx context.Context, db *store.Pool, repo string, runID int64, jobNames []string, applyStep string) (bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (bool, error) {
		var written bool
		err := recordRunWarning.QueryRow(ctx, tx, repo, runID, jobNames, applyStep).Scan(&written)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return written, err
	})
}

const deployRunsOnMain = `from delivery_runs where repo = $1 and kind = 'deploy' and head_branch = 'main'`

var listDeployRunsOnMain = store.NewStatement("delivery.listDeployRunsOnMain", `select `+RunColumns+` `+deployRunsOnMain+` order by started_at, run_id`, store.Read)
var previousRunsReplaced = store.NewStatement("delivery.previousRunsReplaced", `select exists (select 1 from delivery_runs r where r.repo = $1 and r.kind = $2 and `+runCreatedAt+` >= $3 and `+runCreatedAt+` < $4 and exists (`+runJobRowUnderOtherProduction+`))`, store.Read)

func ScanRun(row pgx.Row) (deliverydata.DeliveryRun, error) { return scanRun(row) }

func scanRun(row pgx.Row, extra ...any) (deliverydata.DeliveryRun, error) {
	var run deliverydata.DeliveryRun
	var kind string
	var conclusion *string
	var dest [14]any
	dest = [14]any{&run.Repo, &run.RunID, &kind, &run.PRNumber, &run.HeadSHA, &run.HeadCommitAt,
		&run.StartedAt, &run.CreatedAt, &run.CompletedAt, &conclusion, &run.URL, &run.HeadBranch, &run.Event, &run.RunAttempt}
	if err := row.Scan(append(dest[:], extra...)...); err != nil {
		return deliverydata.DeliveryRun{}, err
	}
	run.Kind = deliverydata.DeliveryRunKind(kind)
	if conclusion != nil {
		run.Conclusion = new(deliverydata.DeliveryRunConclusion(*conclusion))
	}
	return run, nil
}

func Run(ctx context.Context, db store.Queryer, repo string, runID int64) (deliverydata.DeliveryRun, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (deliverydata.DeliveryRun, error) {
		return ScanRun(runByID.QueryRow(ctx, tx, repo, runID))
	})
}

func UpsertRun(ctx context.Context, tx pgx.Tx, run deliverydata.DeliveryRun) error {
	var conclusion *string
	if run.Conclusion != nil {
		conclusion = new(string(*run.Conclusion))
	}
	_, err := upsertRun.Exec(ctx, tx, run.Repo, run.RunID, string(run.Kind), run.PRNumber, run.HeadSHA, run.HeadCommitAt,
		run.StartedAt, run.CreatedAt, run.CompletedAt, conclusion, run.URL, run.HeadBranch, run.Event, run.RunAttempt)
	return err
}

func RunTracked(ctx context.Context, db store.Queryer, repo string, runID int64) (bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (bool, error) {
		var tracked bool
		err := runTracked.QueryRow(ctx, tx, repo, runID).Scan(&tracked)
		return tracked, err
	})
}

var ErrRunGone = errors.New("the run is not stored")
var ErrRunAttemptMoved = errors.New("the run's stored attempt is not the attempt read")

func StoredRunAttempt(ctx context.Context, db store.Queryer, repo string, runID int64) (*int, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (*int, error) {
		var attempt *int
		err := storedRunAttempt.QueryRow(ctx, tx, repo, runID).Scan(&attempt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("read the attempt of run %d of %s: %w", runID, repo, ErrRunGone)
		}
		return attempt, err
	})
}

func MarkRunJobsUnfetchable(ctx context.Context, db *store.Pool, repo string, runID int64, reason string) error {
	return Do(ctx, db, func(tx pgx.Tx) error { _, err := markRunJobsUnfetchable.Exec(ctx, tx, repo, runID, reason); return err })
}

func collectRuns(rows pgx.Rows, err error) ([]deliverydata.DeliveryRun, error) {
	if err != nil {
		return nil, err
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.DeliveryRun, error) { return ScanRun(row) })
	if runs == nil && err == nil {
		runs = []deliverydata.DeliveryRun{}
	}
	return runs, err
}

func ListRuns(ctx context.Context, db store.Queryer, repo string, kind deliverydata.DeliveryRunKind, branch string, since time.Time) ([]deliverydata.DeliveryRun, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.DeliveryRun, error) {
		return collectRuns(listRuns.Query(ctx, tx, repo, string(kind), since, branch, MaxRunsPerWindow))
	})
}

func ListRunsStartedIn(ctx context.Context, db store.Queryer, repo string, kind deliverydata.DeliveryRunKind, branch, event string, from, to time.Time) ([]deliverydata.DeliveryRun, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.DeliveryRun, error) {
		return collectRuns(listRunsStartedIn.Query(ctx, tx, repo, string(kind), from, to, branch, event, MaxRunsPerWindow))
	})
}

func ListDeployRunsOnMain(ctx context.Context, db *store.Pool, repo string) ([]deliverydata.DeliveryRun, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.DeliveryRun, error) {
		return collectRuns(listDeployRunsOnMain.Query(ctx, tx, repo))
	})
}

func PreviousRunsReplaced(ctx context.Context, db *store.Pool, repo string, kind deliverydata.DeliveryRunKind, floor, since time.Time) (bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (bool, error) {
		var replaced bool
		err := previousRunsReplaced.QueryRow(ctx, tx, repo, string(kind), floor, since).Scan(&replaced)
		return replaced, err
	})
}

const shippingJobsBeforeNames = `from delivery_runs r
	join delivery_run_jobs j on j.repo = r.repo and j.run_id = r.run_id and j.name = any(`
const shippingJobsBeforeRepo = `)
	where r.repo = `
const shippingJobsBeforeStep = ` and r.kind = 'deploy' and r.head_branch = 'main' and j.conclusion in (` + passingJobConclusionsSQL + `)
	and (`
const shippingJobsBetweenSteps = `::text is null or j.apply_step is distinct from `
const shippingJobsAfterStep = ` or j.apply_step_conclusion in (` + passingJobConclusionsSQL + `))`
const windowShippingJobs = shippingJobsBeforeNames + `$4` + shippingJobsBeforeRepo + `$1` + shippingJobsBeforeStep +
	`$5` + shippingJobsBetweenSteps + `$5` + shippingJobsAfterStep
const firstShipCompletion = `select j.completed_at ` + windowShippingJobs + `
	and j.completed_at is not null and ` + runCreatedAt
const windowApplyRunsCreated = runCreatedAt + ` >= $2 and ` + runCreatedAt + ` <= coalesce((` +
	firstShipCompletion + ` >= $3 order by ` + runCreatedAt + ` limit 1), 'infinity')`
const daysApplyRunsCreated = runCreatedAt + ` >= d.from_at and ` + runCreatedAt + ` <= coalesce((` +
	firstShipCompletion + ` >= d.to_at order by ` + runCreatedAt + ` limit 1), 'infinity')`
const windowApplyRunsWhere = `r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main' and ` + windowApplyRunsCreated

var WindowApplyRuns = store.NewStatement("delivery.windowApplyRuns", `select `+RunColumns+`, true, false from delivery_runs r where `+windowApplyRunsWhere+` order by `+runCreatedAt+`, r.run_id limit $6`, store.Read)
var WindowRuns = store.NewStatement("delivery.windowRuns", `select `+RunColumns+`, applies, started from (
	select `+RunColumns+`, true as applies, r.started_at >= $2 and r.started_at < $3 as started from delivery_runs r where `+windowApplyRunsWhere+`
	union all select `+RunColumns+`, `+runCreatedAt+` >= $2, true from delivery_runs r
	where r.repo = $1 and r.kind = 'deploy' and r.head_branch = 'main' and r.started_at >= $2 and r.started_at < $3 and not (`+windowApplyRunsCreated+`)
	) r order by `+runCreatedAt+`, r.run_id limit $6`, store.Read)
var shippingRunIDs = store.NewStatement("delivery.shippingRunIDs", `select r.run_id `+
	shippingJobsBeforeNames+`$2`+shippingJobsBeforeRepo+`$1`+shippingJobsBeforeStep+
	`$3`+shippingJobsBetweenSteps+`$3`+shippingJobsAfterStep, store.Read)

type WindowRunList struct {
	Apply, Started []deliverydata.DeliveryRun
	IDs            []int64
}

func ListWindowRuns(ctx context.Context, db *store.Pool, repo string, production deliverydata.Production, from, to time.Time, started bool) (WindowRunList, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (WindowRunList, error) {
		var rows pgx.Rows
		var err error
		if started {
			rows, err = WindowRuns.Query(ctx, tx, repo, from, to, production.JobNames, production.ApplyStep, MaxRunsPerWindow)
		} else {
			rows, err = WindowApplyRuns.Query(ctx, tx, repo, from, to, production.JobNames, production.ApplyStep, MaxRunsPerWindow)
		}
		if err != nil {
			return WindowRunList{}, err
		}
		listed := WindowRunList{Apply: []deliverydata.DeliveryRun{}, Started: []deliverydata.DeliveryRun{}}
		_, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
			var applies, inWindow bool
			run, err := scanRun(row, &applies, &inWindow)
			if err != nil {
				return struct{}{}, err
			}
			listed.IDs = append(listed.IDs, run.RunID)
			if applies {
				listed.Apply = append(listed.Apply, run)
			}
			if inWindow {
				listed.Started = append(listed.Started, run)
			}
			return struct{}{}, nil
		})
		if err != nil {
			return WindowRunList{}, err
		}
		slices.SortFunc(listed.Started, func(a, b deliverydata.DeliveryRun) int {
			return cmp.Or(a.StartedAt.Compare(b.StartedAt), cmp.Compare(a.RunID, b.RunID))
		})
		return listed, nil
	})
}

// ShippingRunIDs reads the shipping-job membership used to bound production apply windows.
func ShippingRunIDs(ctx context.Context, db store.Queryer, repo string, production deliverydata.Production) ([]int64, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]int64, error) {
		rows, err := shippingRunIDs.Query(ctx, tx, repo, production.JobNames, production.ApplyStep)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[int64])
	})
}
