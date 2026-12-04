// Package horizontest is the test helper whose dialed connection no longer implements
// specresults.RowQueryer: its QueryRow returns no pgx.Row.
package horizontest

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Dialed is a connection of its own for each read.
func Dialed(databaseURL string) any { return dialed(databaseURL) }

type dialed string

func (d dialed) QueryRow(ctx context.Context, sql string, args ...any) error {
	conn := new(pgx.Conn)
	return conn.QueryRow(ctx, sql, args...).Scan()
}
