// Package legion holds an exempt function into which new locks are planted.
package legion

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// writeSetting reads its setting's row under a row lock its exemption names.
func writeSetting(ctx context.Context, tx pgx.Tx, project string) error {
	_, _ = tx.Exec(ctx, "lock table legion_settings in exclusive mode")           // want `^lockwaits: internal/dispatch/legion/store\.go writeSetting takes a lock that waits, outside the lock-wait helpers, and no entry of its location in lockwaits\.Exemptions names it: lock table legion_settings in exclusive mode\. Take an advisory lock through its advisorystore row without Embed, send a row's or a table's lock through store\.ExecLockWait or WriteBatch\.QueueLockWait, or add an entry that names it with its reason$`
	_, _ = tx.Exec(ctx, "select pg_advisory_xact_lock(k) from (values (1)) v(k)") // want `^lockwaits: internal/dispatch/legion/store\.go writeSetting takes a lock that waits, outside the lock-wait helpers, and no entry of its location in lockwaits\.Exemptions names it: select pg_advisory_xact_lock\(k\) from \(values \(1\)\) v\(k\)\.`
	var before string
	return tx.QueryRow(ctx, `select state_url from legion_settings where project = $1 for update`, project).Scan(&before) // allowed: its entry names it
}
