package legion // want `^fencewriter: internal/dispatch/legion/fence\.go holds 2 writes of legion_fences that the fold can see, want 1`

// RaiseFence raises a project's fence; a second write of the table sits beside the raise's.
func RaiseFence(query func(string, ...any)) {
	query(`insert into legion_fences (project_key, epoch) values ($1, $2)`)
	query(`delete from legion_fences where project_key = $1`)
}
