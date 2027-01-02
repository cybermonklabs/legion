package goingplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

type planQueryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// PlanOf returns the owner's latest saved plan, or nil if no plan is visible to them.
// The public route also checks the run's retention window through goingrun.Read.
func PlanOf(ctx context.Context, q planQueryer, run, login string) (*Plan, error) {
	return readGoingPlan(ctx, q, run, login, nil)
}

func planOfStep(ctx context.Context, q planQueryer, run, login string, step int) (*Plan, error) {
	return readGoingPlan(ctx, q, run, login, &step)
}

func readGoingPlan(ctx context.Context, q planQueryer, run, login string, step *int) (*Plan, error) {
	rows, err := q.Query(ctx, `
		with latest as (
			select p.plan, p.state, p.summary, p.version, coalesce(r.mode, 'ask') as mode
			from going_plans p join going_runs r on r.id = p.run_id
			where p.run_id = $1::uuid and r.author_login = $2 and ($3::integer is null or p.step = $3)
			order by p.plan desc limit 1
		)
		select p.plan, p.state, p.summary, p.version, p.mode, n.row, n.state, n.change, n.needs, n.shown, n.review, n.tries
		from latest p join going_plan_rows n on n.run_id = $1::uuid and n.plan = p.plan
		order by n.row`, run, login, step)
	if err != nil {
		return nil, fmt.Errorf("read plan rows: %w", err)
	}
	defer rows.Close()
	var plan Plan
	plan.Run = run
	for rows.Next() {
		row, err := scanGoingPlanRow(rows, &plan)
		if err != nil {
			return nil, fmt.Errorf("decode saved plan row: %w", err)
		}
		plan.Rows = append(plan.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read plan rows: %w", err)
	}
	if len(plan.Rows) == 0 {
		return nil, nil
	}
	return &plan, nil
}

type storedChange struct {
	Tool      string                `json:"tool"`
	Class     goingtools.WriteClass `json:"class"`
	Arguments json.RawMessage       `json:"arguments"`
	Unknown   bool                  `json:"outcome_unknown,omitempty"`
	Changed   bool                  `json:"changed_since_approval,omitempty"`
	Key       string                `json:"call_key,omitempty"`
}

func changeOf(row Row) storedChange {
	return storedChange{row.Tool, row.Class, row.Arguments, row.OutcomeUnknown, row.ChangedSinceApproval, row.CallKey}
}

func scanGoingPlanRow(row pgx.Row, plan *Plan) (Row, error) {
	var r Row
	var change storedChange
	err := row.Scan(&plan.Number, &plan.State, &plan.Summary, &plan.Version, &plan.Mode,
		&r.Number, &r.State, &change, &r.Needs, &r.Observation, &r.Review, &r.Tries)
	r.Tool, r.Class, r.Arguments = change.Tool, change.Class, change.Arguments
	r.OutcomeUnknown, r.ChangedSinceApproval, r.CallKey = change.Unknown, change.Changed, change.Key
	return r, err
}

// ApprovedPlanWaits reports whether the newest plan of run is approved, so that its rows must run first.
func ApprovedPlanWaits(ctx context.Context, q planQueryer, run string) (approved bool, err error) {
	err = q.QueryRow(ctx, `select coalesce((select state = 'approved' from going_plans
		where run_id = $1::uuid order by plan desc limit 1), false)`, run).Scan(&approved)
	return approved, err
}

// KeepPlan replays the original proposal or builds and inserts a new one. The caller
// holds the live lease and grant and rechecks saved rows' visibility before release.
func KeepPlan(ctx context.Context, tx pgx.Tx, run, login string, step int, proposal agentwire.PlanProposal, build func() (Plan, error)) (plan *Plan, inserted bool, err error) {
	input, err := json.Marshal(proposal)
	if err != nil {
		return nil, false, err
	}
	var same bool
	err = tx.QueryRow(ctx, `select proposal = $3::jsonb from going_plans where run_id = $1::uuid and step = $2`, run, step, input).Scan(&same)
	switch {
	case err == nil:
		if !same {
			return nil, false, refusal("this step already saved a different proposal")
		}
		saved, err := planOfStep(ctx, tx, run, login, step)
		if err == nil && saved == nil {
			err = errors.New("saved plan has no rows")
		}
		return saved, false, err
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, false, err
	}
	pending, err := ApprovedPlanWaits(ctx, tx, run)
	if err != nil {
		return nil, false, err
	}
	if pending {
		return nil, false, refusal("the approved rows must run before a new plan")
	}
	built, err := build()
	if err != nil {
		return nil, false, err
	}
	if err := insertPlan(ctx, tx, step, input, &built); err != nil {
		return nil, false, err
	}
	return &built, true, nil
}

func insertPlan(ctx context.Context, tx pgx.Tx, step int, input []byte, plan *Plan) error {
	if err := tx.QueryRow(ctx, `
		insert into going_plans (run_id, plan, state, step, summary, version, proposal)
		select $1::uuid, coalesce(max(plan), 0) + 1, $2, $3, $4, $5, $6::jsonb
		from going_plans where run_id = $1::uuid returning plan`, plan.Run, plan.State, step, plan.Summary, plan.Version, input).Scan(&plan.Number); err != nil {
		return fmt.Errorf("store the plan: %w", err)
	}
	type storedRow struct {
		Row    int          `json:"row"`
		Change storedChange `json:"change"`
		Needs  []int        `json:"needs"`
		State  string       `json:"state"`
		Shown  Observation  `json:"shown"`
	}
	rows := make([]storedRow, 0, len(plan.Rows))
	for _, row := range plan.Rows {
		rows = append(rows, storedRow{row.Number, changeOf(row), row.Needs, row.State, row.Observation})
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		insert into going_plan_rows (run_id, plan, row, change, needs, state, shown)
		select $1::uuid, $2, row, change, needs, state, shown
		from json_to_recordset($3::json) as n(row integer, change json, needs integer[], state text, shown json)`, plan.Run, plan.Number, encoded); err != nil {
		return fmt.Errorf("store the plan's rows: %w", err)
	}
	return nil
}
