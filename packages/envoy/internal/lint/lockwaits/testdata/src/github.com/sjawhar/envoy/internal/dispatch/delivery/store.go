package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// lockItems takes, in a file that no migration is written from, the row lock of settleMarksSQL.
func lockItems(ctx context.Context, tx pgx.Tx, repo string) error {
	_, err := tx.Exec(ctx, "select 1 from pull_request_items where repo = $1 for update", repo) // want `^lockwaits: internal/dispatch/delivery/store\.go lockItems takes a lock that waits, outside the lock-wait helpers and on neither list: select 1 from pull_request_items where repo = \$1 for update\.`
	return err
}
