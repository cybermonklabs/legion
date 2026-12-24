// Package pgmigrate takes a migration's first locks under its own lock timeout.
package pgmigrate

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

// takeFirstLocks locks a migration's tables, whose list it builds at run time.
func takeFirstLocks(ctx context.Context, tx pgx.Tx, tables []string) error {
	_, err := tx.Exec(ctx, "lock table "+strings.Join(tables, ", ")+" in share update exclusive mode") // allowed: a migration's lock wait under pgmigrate.LockTimeout
	return err
}
