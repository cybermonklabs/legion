// Package pgx stands in for pgx: a transaction that runs a statement, and a pool whose copy names
// its table by an Identifier.
package pgx

import "context"

// Identifier is a table's name, its schema first where it names one.
type Identifier []string

// Tx is a transaction.
type Tx interface {
	Exec(ctx context.Context, sql string, args ...any) error
	CopyFrom(ctx context.Context, table Identifier, columns []string, rows [][]any) (int64, error)
}

// Pool is a pool of connections.
type Pool struct{}

func (*Pool) CopyFrom(ctx context.Context, table Identifier, columns []string, rows [][]any) (int64, error) {
	return 0, nil
}
