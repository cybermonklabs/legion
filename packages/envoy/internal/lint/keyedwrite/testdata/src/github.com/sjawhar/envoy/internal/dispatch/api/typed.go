package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	typedRead  = store.NewStatement("api.typedRead", "select title from notes where id = $1", 0)
	typedWrite = store.NewStatement("api.typedWrite", "update notes set typed = true where id = $1", 2)
	typedLock  = store.NewStatement("api.typedLock", "select pg_advisory_xact_lock(1)", 1)
)

type statementRunner interface {
	ExecStatement(ctx context.Context, statement store.Statement, args ...any) error
}

type transactionRunner interface {
	statementRunner
	Commit(ctx context.Context) error
}

// typedNotes sends one write by the pool's old call and by each typed entry.
func (s *server) typedNotes(ctx context.Context, tx transactionRunner, chosen []store.Statement) {
	_ = s.pool.Exec(ctx, "update notes set typed = true where id = $1")
	_ = s.pool.ExecStatement(ctx, typedWrite)
	_ = s.pool.QueryStatement(ctx, typedWrite)
	_ = s.pool.QueryRowStatement(ctx, typedWrite)
	_ = s.pool.ExecLockWaitStatement(ctx, typedWrite)
	_ = s.pool.ExecStatement(ctx, chosen[0])
	s.runTyped(ctx, typedWrite)
	runOn(ctx, s.pool, typedWrite)
	_ = s.pool.ExecStatement(ctx, typedRead)         // allowed: a declared read
	_ = s.pool.ExecLockWaitStatement(ctx, typedLock) // allowed: a declared lock
	s.runTyped(ctx, typedRead)                       // allowed: a read named for a function that runs its caller's statement
	runOn(ctx, tx, typedWrite)                       // allowed: a transaction runs it inside itself
	placeTyped(ctx, s.pool)
	placeTyped(ctx, tx) // allowed: a transaction runs it inside itself
}

func (s *server) runTyped(ctx context.Context, statement store.Statement) {
	_ = s.pool.ExecStatement(ctx, statement)
}

func placeTyped(ctx context.Context, db any) {
	_ = store.RunOn(db).ExecStatement(ctx, typedWrite)
}

func runOn(ctx context.Context, db statementRunner, statement store.Statement) {
	_ = db.ExecStatement(ctx, statement)
}
