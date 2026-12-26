package typedstore

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var Lock = store.NewStatement("typed.lock", "select pg_advisory_xact_lock(71)", 1) // want Lock:"holds the lock of internal/dispatch/typedstore/typed.go Lock"
var rowRead = store.NewStatement("typed.read", "select id from issues for update", 1)
var badReason = store.NewStatement("typed.badReason", "select pg_advisory_xact_lock(72)", 1) // want `^lockwaits: internal/dispatch/typedstore/typed\.go badReason is in lockwaits\.Exemptions as a row lock whose answer its caller reads, but it returns no data:`
var notListed = store.NewStatement("typed.notListed", "select pg_advisory_xact_lock(73)", 1) // want `^lockwaits: internal/dispatch/typedstore/typed\.go notListed takes a lock that waits, outside the lock-wait helpers and on neither list:`
var template = store.NewStatement("typed.composed", "select 1 {{clause}}", 1)
var clause = store.NewFragment("clause", "for update")
var composed = template.Compose(clause)
var noLongerLocks = store.NewStatement("typed.noLongerLocks", "select 1", 0) // want `^lockwaits: internal/dispatch/typedstore/typed\.go noLongerLocks is in lockwaits\.HelperSites, but the rule finds no lock that waits there:`

func Helpers(ctx context.Context, tx pgx.Tx, batch *store.Batch, writes *store.WriteBatch) {
	Lock.ExecLockWait(ctx, tx)
	Lock.ExecLockWaitTag(ctx, tx)
	Lock.QueueLockWait(batch, "lock")
	Lock.QueueWriteLockWait(writes, "lock")
	store.Statement.ExecLockWait(Lock, ctx, tx)
	composed.ExecLockWait(ctx, tx)
	rowRead.QueryRow(ctx, tx)
}

func Raw(ctx context.Context, tx pgx.Tx, batch *store.Batch) {
	Lock.Exec(ctx, tx)     // want `^lockwaits: internal/dispatch/typedstore/typed\.go passes Lock, the lock of internal/dispatch/typedstore/typed\.go Lock, to Lock\.Exec, which is not a lock-wait helper$`
	Lock.Query(ctx, tx)    // want `^lockwaits: internal/dispatch/typedstore/typed\.go passes Lock, the lock of internal/dispatch/typedstore/typed\.go Lock, to Lock\.Query, which is not a lock-wait helper$`
	Lock.QueryRow(ctx, tx) // want `^lockwaits: internal/dispatch/typedstore/typed\.go passes Lock, the lock of internal/dispatch/typedstore/typed\.go Lock, to Lock\.QueryRow, which is not a lock-wait helper$`
	batch.Queue(Lock)      // want `^lockwaits: internal/dispatch/typedstore/typed\.go passes Lock, the lock of internal/dispatch/typedstore/typed\.go Lock, to batch\.Queue, which is not a lock-wait helper$`
}

type lockWaiter interface {
	ExecLockWaitStatement(context.Context, store.Statement, ...any)
}

func OnThePool(ctx context.Context, db *store.Pool, waiter lockWaiter) {
	db.ExecLockWaitStatement(ctx, Lock)
	db.QueryRowStatement(ctx, rowRead)
	db.Exec(ctx, "select pg_advisory_xact_lock(74)") // want `^lockwaits: internal/dispatch/typedstore/typed\.go OnThePool takes a lock that waits, outside the lock-wait helpers and on neither list:`
	db.ExecStatement(ctx, Lock)                      // want `^lockwaits: internal/dispatch/typedstore/typed\.go passes Lock, the lock of internal/dispatch/typedstore/typed\.go Lock, to db\.ExecStatement, which is not a lock-wait helper$`
	db.QueryStatement(ctx, Lock)                     // want `^lockwaits: internal/dispatch/typedstore/typed\.go passes Lock, the lock of internal/dispatch/typedstore/typed\.go Lock, to db\.QueryStatement, which is not a lock-wait helper$`
	db.QueryRowStatement(ctx, Lock)                  // want `^lockwaits: internal/dispatch/typedstore/typed\.go passes Lock, the lock of internal/dispatch/typedstore/typed\.go Lock, to db\.QueryRowStatement, which is not a lock-wait helper$`
	waiter.ExecLockWaitStatement(ctx, Lock)          // want `^lockwaits: internal/dispatch/typedstore/typed\.go passes Lock, the lock of internal/dispatch/typedstore/typed\.go Lock, to waiter\.ExecLockWaitStatement, which is not a lock-wait helper$`
}

func Escapes(ctx context.Context, tx pgx.Tx) {
	held := Lock // want `^lockwaits: internal/dispatch/typedstore/typed\.go uses Lock, the lock of internal/dispatch/typedstore/typed\.go Lock, outside a call that carries it, so the rule cannot see it reach a lock-wait helper$`
	held.Exec(ctx, tx)
	run := Lock.Exec // want `^lockwaits: internal/dispatch/typedstore/typed\.go uses Lock, the lock of internal/dispatch/typedstore/typed\.go Lock, outside a call that carries it, so the rule cannot see it reach a lock-wait helper$`
	run(ctx, tx)
	(Lock).Exec(ctx, tx) // want `^lockwaits: internal/dispatch/typedstore/typed\.go passes Lock, the lock of internal/dispatch/typedstore/typed\.go Lock, to \(Lock\)\.Exec, which is not a lock-wait helper$`
}

type ordinary struct{}

func (ordinary) ExecLockWait(any) {}

func Lookalike() {
	ordinary{}.ExecLockWait(Lock) // want `^lockwaits: internal/dispatch/typedstore/typed\.go passes Lock, the lock of internal/dispatch/typedstore/typed\.go Lock, to ordinary\{\}\.ExecLockWait, which is not a lock-wait helper$`
}
