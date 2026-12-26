package store

import "context"

// StatementRunner runs a declared statement where RunOn placed it.
type StatementRunner interface {
	ExecStatement(ctx context.Context, statement Statement, args ...any) error
}

// RunOn places statements in a caller's transaction or on the pool.
func RunOn(db any) StatementRunner {
	runner, _ := db.(StatementRunner)
	return runner
}
