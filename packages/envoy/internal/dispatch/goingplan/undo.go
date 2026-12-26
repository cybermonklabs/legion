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
}

type UndoLine struct {
	Plan   int         `json:"plan"`
	Row    int         `json:"row"`
	Fields []UndoField `json:"fields"`
}

// Undo is the answer of a reversal. Unavailable counts the changes that it neither reversed nor shows,
// because their targets do not exist or are not available to the person who asked.
type Undo struct {
	Run         string     `json:"run"`
	Lines       []UndoLine `json:"lines"`
	Unavailable int        `json:"unavailable,omitempty"`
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
