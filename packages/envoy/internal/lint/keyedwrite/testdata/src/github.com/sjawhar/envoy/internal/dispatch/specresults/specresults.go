// Package specresults stands in for the writer of spec check results, which writes through the
// RowQueryer its caller passes.
package specresults

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// RowQueryer is what Insert writes a row through: a transaction, or a connection.
type RowQueryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Insert writes one result.
func Insert(ctx context.Context, q RowQueryer, id string) error {
	return q.QueryRow(ctx, "insert into spec_check_results (id) values ($1)", id).Scan() // allowed: its one caller passes a transaction, and the one RowQueryer a root resolves it to, horizontest's dialed connection, is a stop of keyedwrite.Stops
}
