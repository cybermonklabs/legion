// Package legion holds legion.RaiseFence, the one writer, outside tests, of a row of legion_fences.
package legion

import "github.com/jackc/pgx/v5"

// raiseWrite is the raise's one write, which moves an existing fence through its on conflict arm.
const raiseWrite = `
	insert into legion_fences (project_key, epoch, raised_by) values ($1, $2, $3)
	on conflict (project_key) do update set epoch = excluded.epoch
		where legion_fences.epoch < excluded.epoch` // allowed: the writer's one write

// RaiseFence raises a project's fence.
func RaiseFence(query func(string, ...any)) {
	query(`select epoch from legion_fences where project_key = $1`) // allowed: a read
	query(raiseWrite)
}

// fenceRows names the table for a copy, which the writer's file may.
var fenceRows = pgx.Identifier{"legion_fences"} // allowed: the writer's own file
