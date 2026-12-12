package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Queryer is Dispatch's shared read interface so a reader can use a pool,
// connection, or existing transaction without taking write or transaction methods. It is also
// what a rule read as the owner sends its statements through (AsOwnerIn): a pool's statements
// and a transaction's alike.
type Queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}
