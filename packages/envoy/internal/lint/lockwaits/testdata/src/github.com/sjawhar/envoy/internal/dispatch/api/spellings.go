package api

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// plantedBareTableLock takes a table lock spelled with no TABLE word, as Postgres also takes it.
func plantedBareTableLock(ctx context.Context, tx pgx.Tx) {
	_, _ = tx.Exec(ctx, `lock issue_facts_cursor in share row exclusive mode`)   // want `^lockwaits: internal/dispatch/api/spellings\.go plantedBareTableLock takes a lock that waits, outside the lock-wait helpers and on neither list: lock issue_facts_cursor in share row exclusive mode\.`
	_, _ = tx.Exec(ctx, `lock only issue_facts_cursor in access exclusive mode`) // want `^lockwaits: internal/dispatch/api/spellings\.go plantedBareTableLock takes a lock that waits, outside the lock-wait helpers and on neither list: lock only issue_facts_cursor in access exclusive mode\.`
}

// plantedRuntimeTableLock takes table locks whose name fmt.Sprintf fills at run time, one a
// semicolon ends, and one after another statement of the same text.
func plantedRuntimeTableLock(ctx context.Context, tx pgx.Tx, table string) {
	_, _ = tx.Exec(ctx, fmt.Sprintf("lock %s in exclusive mode", table))                    // want `^lockwaits: internal/dispatch/api/spellings\.go plantedRuntimeTableLock takes a lock that waits, outside the lock-wait helpers and on neither list: lock in exclusive mode\.`
	_, _ = tx.Exec(ctx, fmt.Sprintf("LOCK ONLY %s IN SHARE ROW EXCLUSIVE MODE", table))     // want `^lockwaits: internal/dispatch/api/spellings\.go plantedRuntimeTableLock takes a lock that waits, outside the lock-wait helpers and on neither list: lock only in share row exclusive mode\.`
	_, _ = tx.Exec(ctx, `lock issues;`)                                                     // want `^lockwaits: internal/dispatch/api/spellings\.go plantedRuntimeTableLock takes a lock that waits, outside the lock-wait helpers and on neither list: lock issues;\.`
	_, _ = tx.Exec(ctx, `set local statement_timeout = 0; lock table issues in share mode`) // want `^lockwaits: internal/dispatch/api/spellings\.go plantedRuntimeTableLock takes a lock that waits, outside the lock-wait helpers and on neither list: set local statement_timeout = 0; lock table issues in share mode\.`
}

// beyondReach holds the two spellings of a table lock beyond the rule's reach, and texts that take
// no table lock.
func beyondReach(ctx context.Context, tx pgx.Tx, name string) error {
	_, _ = tx.Exec(ctx, `lock issues`)                             // allowed: reads the same as English, and beyond the rule's reach
	_, _ = tx.Exec(ctx, "lock table "+name)                        // allowed: reads as pgmigrate's statement-kind text, and beyond the rule's reach
	_, _ = tx.Exec(ctx, `lock issues in access share mode nowait`) // allowed: nowait waits for nothing
	_, _ = tx.Exec(ctx, `select 1; lock table issues nowait`)      // allowed: nowait waits for nothing
	return fmt.Errorf("lock document room: %w", context.Canceled)  // allowed: English that starts with lock
}
