package goingrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LockOwned obtains the same retained run lock used by Stop. The time it answers is the latest
// a period that starts now can still write, which is what the run's authority is weighed against
// now that a run has no total time budget.
func LockOwned(ctx context.Context, tx pgx.Tx, id, login string) (string, time.Time, error) {
	var state string
	var until time.Time
	err := tx.QueryRow(ctx, `select r.state, `+periodEnds+`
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

// ParkPlan accepts a worker's waiting result only when there is a waiting plan.
func ParkPlan(ctx context.Context, pool *store.Pool, id, token string) error {
	return parkPlan(ctx, pool, id, token, nil)
}

// ParkPlanUsed is ParkPlan that also saves what the period spent, the way an end does: a run
// that stops to wait for its person has still worked, and budget_used is what the run has spent
// in all its periods.
//
// A route that parks the run itself, when a row's target changed after approval, has already
// taken the lease away before its worker reports. So the use is saved against a run that is
// parked and waiting with no lease as well as under a live lease. A run another worker now
// holds is not one of those, and its stale worker's figures are refused.
func ParkPlanUsed(ctx context.Context, pool *store.Pool, id, token string, used Used) error {
	return parkPlan(ctx, pool, id, token, &used)
}

func parkPlan(ctx context.Context, pool *store.Pool, id, token string, used *Used) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	parked := false
	switch err := lockLease(ctx, tx, id, token); {
	case errors.Is(err, pgx.ErrNoRows) && used != nil:
		if err := lockParked(ctx, tx, id); err != nil {
			return err
		}
		parked = true
	case err != nil:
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
	if !parked {
		if err := ResumePlan(ctx, tx, id, "waiting"); err != nil {
			return err
		}
	}
	if used != nil {
		if err := addUsed(ctx, tx, id, *used); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// lockParked takes the row of a run a route has already parked for its person. A run in any
// other state, or one a worker holds, answers pgx.ErrNoRows as a lost lease does.
func lockParked(ctx context.Context, tx pgx.Tx, id string) error {
	var found bool
	err := tx.QueryRow(ctx, `select true from going_runs
		where id = $1::uuid and state = 'waiting' and lease_token is null for no key update`, id).Scan(&found)
	return err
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
