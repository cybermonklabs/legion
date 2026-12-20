package docs // want `^reviewwrite: internal/dispatch/docs/approval_review\.go holds 0 inserts and 0 updates of artifact_reviews that the fold can see, want 1 insert and 2 updates`

// Read is all that is left of the package: the writer's file is gone.
func Read(query func(string, ...any)) {
	query(`select id from artifact_reviews`)
}
