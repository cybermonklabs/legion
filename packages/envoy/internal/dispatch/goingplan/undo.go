package goingplan

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// UndoWriter is the actor recorded on the issue event that changed the field.
// It carries no credentials or acting marks.
type UndoWriter struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type UndoField struct {
	Field   string      `json:"field"`
	OK      bool        `json:"ok"`
	By      *UndoWriter `json:"by,omitempty"`
	Message string      `json:"message"`
	// Reached names the agents and roles that a deleted comment had already been sent to, as the
	// delete read its delivery attempts.
	Reached []string `json:"reached,omitempty"`
}

type UndoLine struct {
	Plan   int         `json:"plan"`
	Row    int         `json:"row"`
	Fields []UndoField `json:"fields"`
}

type Undo struct {
	Run   string     `json:"run"`
	Lines []UndoLine `json:"lines"`
}

// UndoOf reports whether the durable record holds any as-yet-unreversed effect.
func UndoOf(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, run string) (bool, error) {
	var available bool
	err := q.QueryRow(ctx, `select exists(select from going_plan_landings
		where run_id = $1::uuid and effect is not null and reversal is null)`, run).Scan(&available)
	return available, err
}
