// Package pgx stands in for pgx: the not-found error a read answers, a row, rows and a
// transaction, whose statement methods the census reads at their call sites.
package pgx

import (
	"context"
	"database/sql"
	"errors"
)

// ErrNoRows is the error a read answers where it finds no row.
var ErrNoRows = errors.New("no rows in result set")

// A scan runs a destination's Scan where it is a sql.Scanner, as pgx's type map does: a row's
// Scan, which scans into what it is handed, is none.
var _ sql.Scanner

type Row interface{ Scan(dest ...any) error }

type Rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
	Close()
}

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

// Batch queues statements that SendBatch sends together.
type Batch struct{ queued []*QueuedQuery }

// Queue queues query, and answers it queued, whose methods register the function that reads its
// result once the batch is sent.
func (b *Batch) Queue(query string, arguments ...any) *QueuedQuery {
	queued := &QueuedQuery{SQL: query}
	b.queued = append(b.queued, queued)
	return queued
}

// QueuedQuery is a statement a batch holds.
type QueuedQuery struct {
	SQL  string
	read func(Rows) error
}

func (q *QueuedQuery) Query(fn func(rows Rows) error) { q.read = fn }

func (q *QueuedQuery) QueryRow(fn func(row Row) error) {}

func (q *QueuedQuery) Exec(fn func(ct CommandTag) error) {}

// BatchResults answers each queued statement in turn.
type BatchResults interface {
	Exec() (CommandTag, error)
	Query() (Rows, error)
	QueryRow() Row
	Close() error
}

// BeginTxFunc runs fn in a transaction it begins on db, and answers fn's error, or the error of
// the begin or the commit.
func BeginTxFunc(ctx context.Context, db interface {
	BeginTx(ctx context.Context, options TxOptions) (Tx, error)
}, options TxOptions, fn func(Tx) error) error {
	tx, err := db.BeginTx(ctx, options)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	return tx.Commit(ctx)
}

// CollectableRow is the row a RowToFunc reads.
type CollectableRow interface{ Scan(dest ...any) error }

// RowToFunc reads one row into a T.
type RowToFunc[T any] func(row CollectableRow) (T, error)

// CollectRows reads each row with fn, and answers the first error fn or the rows return.
func CollectRows[T any](rows Rows, fn RowToFunc[T]) ([]T, error) {
	defer rows.Close()
	var values []T
	for rows.Next() {
		value, err := fn(rows)
		if err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}
