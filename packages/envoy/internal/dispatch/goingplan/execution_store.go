package goingplan

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
)

// UpdateReview replaces only the server-validated review of the locked plan.
func UpdateReview(ctx context.Context, tx pgx.Tx, plan Plan) error {
	if _, err := tx.Exec(ctx, `update going_plans set state = $3, version = $4
		where run_id = $1::uuid and plan = $2`, plan.Run, plan.Number, plan.State, plan.Version); err != nil {
		return err
	}
	type saved struct {
		Row    int          `json:"row"`
		State  string       `json:"state"`
		Change storedChange `json:"change"`
		Shown  Observation  `json:"shown"`
	}
	rows := make([]saved, 0, len(plan.Rows))
	for _, row := range plan.Rows {
		rows = append(rows, saved{row.Number, row.State, storedChange{row.Tool, row.Class, row.Arguments}, row.Observation})
	}
	body, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `update going_plan_rows n set state = r.state, change = r.change, shown = r.shown
		from json_to_recordset($3::json) as r(row integer, state text, change json, shown json)
		where n.run_id = $1::uuid and n.plan = $2 and n.row = r.row`, plan.Run, plan.Number, body)
	return err
}

// Effect is written by the ordinary route under its target lock, not inferred
// from what a worker says happened or from a later read. Delivered names the agents and roles a
// comment's links sent it to, which no Undo calls back.
type Effect struct {
	Kind     string                     `json:"kind"`
	Item     string                     `json:"item"`
	Fields   []string                   `json:"fields"`
	Before   map[string]json.RawMessage `json:"before"`
	After    map[string]json.RawMessage `json:"after"`
	Sequence int                        `json:"sequence"`
	Artifact string                     `json:"artifact,omitempty"`
	Comment  string                     `json:"comment,omitempty"`
	// Person is the login a setting row named beside its project: the person it put on the
	// project's list or took off it.
	Person    string   `json:"person,omitempty"`
	Delivered []string `json:"delivered,omitempty"`
}

type Landing struct {
	Plan, Row, Step, Call int
	Answer                agentwire.CallAnswer
	Effect                *Effect
	Reversal              *UndoLine
}

func Landings(ctx context.Context, q planQueryer, run string) ([]Landing, error) {
	rows, err := q.Query(ctx, `select plan, row, step, call, answer, effect, reversal
		from going_plan_landings where run_id = $1::uuid order by plan, row`, run)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Landing, error) {
		var l Landing
		err := row.Scan(&l.Plan, &l.Row, &l.Step, &l.Call, &l.Answer, &l.Effect, &l.Reversal)
		return l, err
	})
}

// KeepLanding and the canonical route's write commit together. The caller
// holds the live run lock and has checked the approved row and its dependencies.
func KeepLanding(ctx context.Context, tx pgx.Tx, run string, landing Landing, state string) error {
	if _, err := tx.Exec(ctx, `insert into going_plan_landings (run_id, plan, row, step, call, answer, effect)
		values ($1::uuid, $2, $3, $4, $5, $6, $7)`, run, landing.Plan, landing.Row, landing.Step, landing.Call, landing.Answer, landing.Effect); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `update going_plan_rows set state = $4
		where run_id = $1::uuid and plan = $2 and row = $3 and state = 'approved'`, run, landing.Plan, landing.Row, state)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("the plan row is no longer approved")
	}
	_, err = tx.Exec(ctx, `update going_plans p set state = 'done'
		where p.run_id = $1::uuid and p.plan = $2 and p.state = 'approved'
		and not exists (select from going_plan_rows r where r.run_id = p.run_id and r.plan = p.plan and r.state = 'approved')`, run, landing.Plan)
	return err
}

func KeepReversal(ctx context.Context, tx pgx.Tx, run string, l Landing, line UndoLine) error {
	tag, err := tx.Exec(ctx, `update going_plan_landings set reversal = $4
		where run_id = $1::uuid and plan = $2 and row = $3 and reversal is null`, run, l.Plan, l.Row, line)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("the change already has a reversal")
	}
	return err
}
