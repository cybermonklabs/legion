//go:build twobuild

package textversions

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func plantedTesterTwobuildLock(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "select pg_advisory_xact_lock($1)", int64(7287))
	return err
}
