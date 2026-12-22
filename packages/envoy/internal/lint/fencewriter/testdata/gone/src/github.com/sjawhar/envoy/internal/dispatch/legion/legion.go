package legion // want `^fencewriter: internal/dispatch/legion/fence\.go holds 0 writes of legion_fences that the fold can see, want 1`

// Read is all that is left of the package: the writer's file is gone.
func Read(query func(string, ...any)) {
	query(`select epoch from legion_fences`)
}
