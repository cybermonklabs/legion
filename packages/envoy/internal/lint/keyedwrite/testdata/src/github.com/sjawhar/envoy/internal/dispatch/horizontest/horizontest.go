// Package horizontest stands in for the test helper whose dialed connection implements
// specresults.RowQueryer, which keyedwrite.Stops names.
package horizontest

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Dialed is a connection of its own for each read.
func Dialed(databaseURL string) any { return dialed(databaseURL) }

type dialed string

func (d dialed) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	conn := new(pgx.Conn)
	return conn.QueryRow(ctx, sql, args...)
}
