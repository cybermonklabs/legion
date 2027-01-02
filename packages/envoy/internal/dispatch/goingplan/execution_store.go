package goingplan

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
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
		Review *RowReview   `json:"review"`
	}
	rows := make([]saved, 0, len(plan.Rows))
	for _, row := range plan.Rows {
		rows = append(rows, saved{row.Number, row.State, changeOf(row), row.Observation, row.Review})
	}
	body, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `update going_plan_rows n set state = r.state, change = r.change, shown = r.shown, review = r.review
		from json_to_recordset($3::json) as r(row integer, state text, change json, shown json, review jsonb)
		where n.run_id = $1::uuid and n.plan = $2 and n.row = r.row`, plan.Run, plan.Number, body)
	return err
}

// Effect is written by the ordinary route under its target lock, not inferred
// from what a worker says happened or from a later read. Leaves says, for a call that had no Undo,
// what its route says an Undo of the run leaves behind of it. Document alone is read once the write
// landed: where the document of a call row that writes one then stood (DocumentAgain), for the rows
// after it on that document (DocumentLeft).
type Effect struct {
	Kind     string                     `json:"kind"`
	Item     string                     `json:"item"`
	Fields   []string                   `json:"fields"`
	Before   map[string]json.RawMessage `json:"before"`
	After    map[string]json.RawMessage `json:"after"`
	Sequence int                        `json:"sequence"`
	Artifact string                     `json:"artifact,omitempty"`
	Comment  string                     `json:"comment,omitempty"`
	Undo     *goingapi.Call             `json:"undo,omitempty"`
	Read     string                     `json:"read,omitempty"`
	Compare  []string                   `json:"compare,omitempty"`
	Beside   *Beside                    `json:"beside,omitempty"`
	Leaves   goingapi.Leaves            `json:"leaves,omitempty"`
	Document *DocumentAt                `json:"document,omitempty"`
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

// KeepLanding and the canonical route's write commit together, with the row
// event that tells the run's reader what became of the change. The event holds
// no reason: a refusal can name an issue that a reader of the run cannot see,
// so the reader takes the reason from the plan read, which filters it on each
// read. The caller holds the live run lock and has checked the approved row and
// its dependencies.
func KeepLanding(ctx context.Context, tx pgx.Tx, run string, landing Landing, state string) error {
	if _, err := tx.Exec(ctx, `insert into going_plan_landings (run_id, plan, row, step, call, answer, effect)
		values ($1::uuid, $2, $3, $4, $5, $6, $7)`, run, landing.Plan, landing.Row, landing.Step, landing.Call, landing.Answer, landing.Effect); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `update going_plan_rows set state = $4
		where run_id = $1::uuid and plan = $2 and row = $3 and state in ('approved', 'unknown')`, run, landing.Plan, landing.Row, state)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("the plan row is no longer approved")
	}
	if _, err = tx.Exec(ctx, `update going_plans p set state = case when exists (select from going_plan_rows w
			where w.run_id = p.run_id and w.plan = p.plan and w.state = 'waiting') then 'waiting' else 'done' end
		where p.run_id = $1::uuid and p.plan = $2 and p.state = 'approved'
		and not exists (select from going_plan_rows r where r.run_id = p.run_id and r.plan = p.plan and (r.state = 'approved'
			or r.state = 'unknown' and not exists (select from going_plan_landings l
				where l.run_id = r.run_id and l.plan = r.plan and l.row = r.row)))`, run, landing.Plan); err != nil {
		return err
	}
	return goingrun.RowFrame(ctx, tx, run, landing.Plan, landing.Row, state, "")
}

// RowApproved reports whether a plan row still reads approved: no call of it was sent and no
// outcome of it was kept. The caller holds the run row lock.
func RowApproved(ctx context.Context, tx pgx.Tx, run string, plan, row int) (bool, error) {
	var approved bool
	err := tx.QueryRow(ctx, `select state = 'approved' from going_plan_rows
		where run_id = $1::uuid and plan = $2 and row = $3`, run, plan, row).Scan(&approved)
	return approved, err
}

// MarkSent records, before a call whose route keeps no answer under a request key is sent, that
// its outcome is unknown until its landing is kept. A crash between the route's write and the
// landing then leaves the row unknown, never approved, so the call is not sent again. The caller
// commits it before sending and holds the live run lock.
func MarkSent(ctx context.Context, tx pgx.Tx, run string, plan, row int) error {
	tag, err := tx.Exec(ctx, `update going_plan_rows set state = 'unknown'
		where run_id = $1::uuid and plan = $2 and row = $3 and state = 'approved'`, run, plan, row)
	if err == nil && tag.RowsAffected() != 1 {
		err = errors.New("the plan row is no longer approved")
	}
	return err
}

// ErrNoTryLeft is CountTry's refusal of a try past the last of a change that is not done.
var ErrNoTryLeft = errors.New("the change had its tries")

// CountTry counts one more try of a plan row's change that is approved, whose outcome is unknown, or
// that is done and sent again for the route of the issue it filed, and answers its tries with this one. The
// caller commits it before the change is sent, so a try that a crash cut off still counts and a later
// claim goes on from there. A try after the first of a change not yet done tells the run's reader,
// whose person sees that Dispatch tries the change again. A change not done that had its
// agentwire.RowTries tries is not counted again: CountTry answers ErrNoTryLeft, and the change is not
// sent. A send of another tool or other arguments than the row's is no try of its change: CountTry
// counts nothing and answers 0, and the send is refused as not approved. The caller holds the live
// run lock.
func CountTry(ctx context.Context, tx pgx.Tx, run string, plan, row int, tool string, arguments json.RawMessage) (int, error) {
	var change storedChange
	if err := tx.QueryRow(ctx, `select change from going_plan_rows
		where run_id = $1::uuid and plan = $2 and row = $3`, run, plan, row).Scan(&change); err != nil {
		return 0, err
	}
	if change.Tool != tool || !SameValue(change.Arguments, arguments) {
		return 0, nil
	}
	var tries int
	var state string
	err := tx.QueryRow(ctx, `update going_plan_rows set tries = tries + 1
		where run_id = $1::uuid and plan = $2 and row = $3 and (state = 'done' or state in ('approved', 'unknown') and tries < $4)
		returning tries, state`, run, plan, row, agentwire.RowTries).Scan(&tries, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `select tries from going_plan_rows
			where run_id = $1::uuid and plan = $2 and row = $3 and state in ('approved', 'unknown')`, run, plan, row).Scan(&tries)
		if err == nil {
			err = ErrNoTryLeft
		}
		return tries, err
	}
	if err != nil || tries < 2 || state == "done" {
		return tries, err
	}
	return tries, goingrun.RowFrame(ctx, tx, run, plan, row, state, "")
}

// ReturnSent puts a row MarkSent marked back to approved once its route has refused the call in
// words that say nothing was written, so it may be sent again.
func ReturnSent(ctx context.Context, tx pgx.Tx, run string, plan, row int) error {
	tag, err := tx.Exec(ctx, `update going_plan_rows set state = 'approved'
		where run_id = $1::uuid and plan = $2 and row = $3 and state = 'unknown'
		and not exists (select from going_plan_landings l where l.run_id = $1::uuid and l.plan = $2 and l.row = $3)`, run, plan, row)
	if err == nil && tag.RowsAffected() != 1 {
		err = errors.New("the plan row is not waiting for its outcome")
	}
	return err
}

// UnknownRow is a row of one of a run's plans whose outcome is unknown.
type UnknownRow struct {
	Plan int
	Row  Row
}

// UnknownRows answers the rows of every plan of run whose outcome is unknown: their change may have
// been made, and no landing of them holds an effect, so an Undo cannot reverse them. The newest plan
// comes first, and in each plan the last row first, in the order an Undo reverses the changes.
func UnknownRows(ctx context.Context, q planQueryer, run string) ([]UnknownRow, error) {
	rows, err := q.Query(ctx, `select n.plan, n.row, n.change, n.shown from going_plan_rows n
		where n.run_id = $1::uuid and n.state = 'unknown' order by n.plan desc, n.row desc`, run)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (UnknownRow, error) {
		var unknown UnknownRow
		var change storedChange
		err := row.Scan(&unknown.Plan, &unknown.Row.Number, &change, &unknown.Row.Observation)
		unknown.Row.State, unknown.Row.Tool, unknown.Row.Class, unknown.Row.Arguments = "unknown", change.Tool, change.Class, change.Arguments
		return unknown, err
	})
}

// KeepReversal stores what an Undo did to one change and announces it. Reason
// says why the change was kept, and is empty when every field went back. The
// event is stored for every later reader of the run, so reason must be fixed
// words that name no issue and no project: a refusal's own words belong in line
// alone, which each Undo gives out only after it checks its reader. The caller
// holds the run row lock.
func KeepReversal(ctx context.Context, tx pgx.Tx, run string, l Landing, line UndoLine, reason string) error {
	tag, err := tx.Exec(ctx, `update going_plan_landings set reversal = $4
		where run_id = $1::uuid and plan = $2 and row = $3 and reversal is null`, run, l.Plan, l.Row, line)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("the change already has a reversal")
	}
	if err != nil {
		return err
	}
	state := "reversed"
	if reason != "" {
		state = "kept"
	}
	return goingrun.RowFrame(ctx, tx, run, l.Plan, l.Row, state, reason)
}
