package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// lockCopiedRows sends its lock itself, from a file whose path begins as those of the installed text do.
func lockCopiedRows(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, "select 1 from messages where id = $1 for no key update", id) // want `^lockwaits: internal/dispatch/store/row_security_copy_refresh\.go lockCopiedRows takes a lock that waits, outside the lock-wait helpers and on neither list: select 1 from messages where id = \$1 for no key update\.`
	return err
}
