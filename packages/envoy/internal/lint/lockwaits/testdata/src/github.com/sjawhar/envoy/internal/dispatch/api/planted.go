package api

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func plantedAdvisoryLock(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", id) // want `^lockwaits: internal/dispatch/api/planted\.go plantedAdvisoryLock takes a lock that waits, outside the lock-wait helpers and on neither list: select pg_advisory_xact_lock\(\$1\)\. Take an advisory lock through its advisorystore row without Embed, send a row's or a table's lock through store\.ExecLockWait or WriteBatch\.QueueLockWait, or name it in lockwaits\.Exemptions with its reason$`
	return err
}

func plantedRowLock(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, "select 1 from messages where id = $1 for no key update", id) // want `^lockwaits: internal/dispatch/api/planted\.go plantedRowLock takes a lock that waits, outside the lock-wait helpers and on neither list: select 1 from messages where id = \$1 for no key update\.`
	return err
}

func plantedTableLock(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "lock table issue_facts_cursor in share row exclusive mode") // want `^lockwaits: internal/dispatch/api/planted\.go plantedTableLock takes a lock that waits, outside the lock-wait helpers and on neither list: lock table issue_facts_cursor in share row exclusive mode\.`
	return err
}

func plantedLockFunctionCall(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "select public.planted_lock()") // want `^lockwaits: internal/dispatch/api/planted\.go plantedLockFunctionCall takes a lock that waits, outside the lock-wait helpers and on neither list: select public\.planted_lock\(\)\.`
	return err
}

func plantedOwnerLock(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, "select owner_lock('exclusive', $1)", id) // want `^lockwaits: internal/dispatch/api/planted\.go plantedOwnerLock takes a lock that waits`
	return err
}

func plantedLocalRowLock(ctx context.Context, tx pgx.Tx, id string) error {
	locking := "for no key update"
	_, err := tx.Exec(ctx, "select 1 from messages where id = $1 "+locking, id) // want `^lockwaits: internal/dispatch/api/planted\.go plantedLocalRowLock takes a lock that waits, outside the lock-wait helpers and on neither list: select 1 from messages where id = \$1 for no key update\.`
	return err
}

// plantedLockConstant names a lock's constant, which holds that lock as a site of its own.
const plantedLockConstant = "select pg_advisory_xact_lock(14)" // want `^lockwaits: internal/dispatch/api/planted\.go plantedLockConstant takes a lock that waits, outside the lock-wait helpers and on neither list: select pg_advisory_xact_lock\(14\)\.`

// notLocks takes no lock that waits.
func notLocks(ctx context.Context, tx pgx.Tx, id string) {
	_, _ = tx.Exec(ctx, "select pg_try_advisory_xact_lock($1)", id)                            // allowed: a try waits for nothing
	_, _ = tx.Exec(ctx, "select id from messages where id = $1 for update skip locked", id)    // allowed: skip locked waits for nothing
	_, _ = tx.Exec(ctx, "select id from messages where id = $1 for no key update nowait", id)  // allowed: nowait waits for nothing
	_, _ = tx.Exec(ctx, "select owner_lock('try', $1)", id)                                    // allowed: an owner lock at a level that waits for nothing
	_, _ = tx.Exec(ctx, "select public.not_a_lock_function()")                                 // allowed: a function the migrations do not make a lock function
	_, _ = tx.Exec(ctx, "update messages set body = $2 where id = $1 -- for update later", id) // allowed: no select or perform beside the row lock's words
}
