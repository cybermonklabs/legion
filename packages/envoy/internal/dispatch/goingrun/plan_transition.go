package goingrun

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LockOwned obtains the same retained run lock used by Stop.
func LockOwned(ctx context.Context, tx pgx.Tx, id, login string) (string, time.Time, error) {
	var state string
	var until time.Time
	err := tx.QueryRow(ctx, `select r.state, statement_timestamp() + make_interval(secs =>
		greatest(`+workingBudgetMS+` - coalesce((r.budget_used->>'working_ms')::bigint, 0), 0) / 1000.0)
		from going_runs r where `+visibleRun+` for no key update`, id, login, kept.Seconds()).Scan(&state, &until)
	return state, until, err
}

// LockLease holds the same lease fence as a worker step through a route's commit.
func LockLease(ctx context.Context, tx pgx.Tx, id, token string) error {
	return lockLease(ctx, tx, id, token)
}

// PlanFrame announces a revision without putting reviewed values in the event stream.
// The caller holds the run row lock.
func PlanFrame(ctx context.Context, tx pgx.Tx, id string, number int, state string) error {
	body, err := json.Marshal(struct {
		Plan  int    `json:"plan"`
		State string `json:"state"`
	}{number, state})
	if err != nil {
		return err
	}
	_, err = appendFrames(ctx, tx, id, []Frame{{Name: framePlan, Data: body}})
	return err
}

// RowFrame announces what became of one approved change: done, failed or skipped
// when it was carried out, reversed or kept when an Undo reached it. Reason, when
// given, says in words why it was not made or not reversed. The caller holds the
// run row lock and stores the change's new state in the same transaction.
func RowFrame(ctx context.Context, tx pgx.Tx, id string, plan, row int, state, reason string) error {
	body, err := json.Marshal(struct {
		Plan   int    `json:"plan"`
		Row    int    `json:"row"`
		State  string `json:"state"`
		Reason string `json:"reason,omitempty"`
	}{plan, row, state, reason})
	if err != nil {
		return err
	}
	_, err = appendFrames(ctx, tx, id, []Frame{{Name: frameRow, Data: body}})
	return err
}

// ResumePlan releases the previous worker's lease and makes the original run
// claimable, or parks it for review. A claimable run starts its work with no crash of its
// planning counted. The caller holds the run row lock.
func ResumePlan(ctx context.Context, tx pgx.Tx, id, state string) error {
	if state != "queued" && state != "waiting" {
		return fmt.Errorf("invalid plan run state %q", state)
	}
	if _, err := tx.Exec(ctx, `update going_runs set state = $2, lease_owner = null,
		lease_token = null, lease_ends_at = null, kills = case when $2 = 'queued' then 0 else kills end
		where id = $1::uuid`, id, state); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `select pg_notify($1, $2)`, RunsChannel, id)
	return err
}

// ParkPlan accepts a worker's waiting result only when there is a waiting plan, and adds what the
// turn spent to the run's budget, as an end does. The run's first plan logs a bar-plan record after
// the commit: first_text_ms runs from the run's start to its plan frame.
func ParkPlan(ctx context.Context, pool *store.Pool, id, token string, used Used) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockLease(ctx, tx, id, token); err != nil {
		return err
	}
	var waiting bool
	if err := tx.QueryRow(ctx, `select coalesce((select state = 'waiting' from going_plans
		where run_id = $1::uuid order by plan desc limit 1), false)`, id).Scan(&waiting); err != nil {
		return err
	}
	if !waiting {
		return fmt.Errorf("the run has no waiting plan")
	}
	if _, err := tx.Exec(ctx, `update going_runs set budget_used = `+usedAdded(2)+` where id = $1::uuid`,
		id, used.Calls, used.WorkingMS, used.Tokens, used.ModelMS, used.PaceMS, used.ToolMS); err != nil {
		return err
	}
	if err := ResumePlan(ctx, tx, id, "waiting"); err != nil {
		return err
	}
	record := modelrun.Record{Aid: "bar-plan", Run: id, Outcome: "waiting"}
	var planned *time.Time
	var parked time.Time
	var plans int
	if err := tx.QueryRow(ctx, `select r.created_at,
		  (select min(e.created_at) from going_run_events e where e.run_id = r.id and e.name = $2),
		  statement_timestamp(), coalesce((r.budget_used->>'tokens')::int, 0),
		  (select count(*)::int from going_plans p where p.run_id = r.id)
		from going_runs r where r.id = $1::uuid`, id, framePlan).
		Scan(&record.Started, &planned, &parked, &record.OutputTokens, &plans); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if plans == 1 {
		if planned != nil {
			record.FirstText = planned.Sub(record.Started)
		}
		record.Whole = parked.Sub(record.Started)
		logRecord(ctx, record)
	}
	return nil
}

// FinishPlanReview finishes a rejected or empty approved plan under the run lock.
func FinishPlanReview(ctx context.Context, tx pgx.Tx, id string, rejected bool) error {
	end := End{State: "done"}
	if rejected {
		end = End{State: "stopped", Reason: "PLAN_REJECTED"}
	}
	_, err := endRun(ctx, tx, id, end)
	return err
}

// RecordPlanReview appends only the person's decision and plan number. The
// approved arguments stay in the protected plan rows, not in general history.
func RecordPlanReview(ctx context.Context, tx pgx.Tx, id string, plan int, decision string) error {
	_, err := tx.Exec(ctx, `insert into going_run_steps (run_id, step, kind, body, note)
		select $1::uuid, coalesce(max(step), 0) + 1, 'person', jsonb_build_object('plan', $2::int, 'decision', $3::text), ''
		from (select step from going_run_steps where run_id = $1::uuid
		  union all select step from going_plans where run_id = $1::uuid
		  union all select step from going_plan_landings where run_id = $1::uuid) prior`, id, plan, decision)
	return err
}
