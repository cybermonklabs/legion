package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type Queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Tx is a transaction, for a package that calls the functions of others in one and runs no
// statement of its own.
type Tx = pgx.Tx

// ReadBatch holds the reads that go to the database in one round trip, as WriteBatch holds the
// writes of a transaction. A package names it that hands a batch on and queues no statement itself.
type ReadBatch = pgx.Batch
