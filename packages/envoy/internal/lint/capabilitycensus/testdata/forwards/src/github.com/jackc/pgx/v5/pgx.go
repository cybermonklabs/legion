// Package pgx stands in for pgx: the not-found error a read answers, a row, rows and a
// transaction, whose statement methods the census reads at their call sites.
package pgx

import (
	"context"
	"errors"
)

// ErrNoRows is the error a read answers where it finds no row.
var ErrNoRows = errors.New("no rows in result set")

type Row interface{ Scan(dest ...any) error }

type Rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
	Close()
}

// CollectableRow is a row a collector hands its callback.
type CollectableRow interface{ Scan(dest ...any) error }

// RowToFunc reads one collected row.
type RowToFunc[T any] func(row CollectableRow) (T, error)

// CollectRows reads every row of rows through fn.
func CollectRows[T any](rows Rows, fn RowToFunc[T]) ([]T, error) { return nil, nil }

type CommandTag struct{}

type IsoLevel string

type AccessMode string

const (
	RepeatableRead IsoLevel   = "repeatable read"
	ReadOnly       AccessMode = "read only"
)

type TxOptions struct {
	IsoLevel   IsoLevel
	AccessMode AccessMode
}

// Tx is a transaction: it has a Commit.
type Tx interface {
	Exec(ctx context.Context, sql string, args ...any) (CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) Row
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}
