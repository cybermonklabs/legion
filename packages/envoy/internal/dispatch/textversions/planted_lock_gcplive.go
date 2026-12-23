//go:build gcplive

package textversions

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func plantedTesterGcpliveLock(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "lock table issue_facts_cursor in share row exclusive mode")
	return err
}
