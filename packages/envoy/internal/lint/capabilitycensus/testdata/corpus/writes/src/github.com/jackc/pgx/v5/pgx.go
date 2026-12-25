// Package pgx stands in for pgx: the not-found error a read answers, a row, rows, a connection
// and a transaction, whose statement methods the census reads at their call sites, and the data a
// tracer is handed.
package pgx

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// ErrNoRows is the error a read answers where it finds no row.
var ErrNoRows = errors.New("no rows in result set")

// A scan runs a destination's Scan where it is a sql.Scanner, and a statement an argument's Value
// where it is a driver.Valuer, as pgx's type map does.
var (
	_ sql.Scanner
	_ driver.Valuer
)

// TraceQueryStartData is what a tracer's TraceQueryStart is handed.
type TraceQueryStartData struct {
	SQL  string
	Args []any
}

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

// Tx is a transaction: it has a Commit, and the connection it runs on.
type Tx interface {
	Exec(ctx context.Context, sql string, args ...any) (CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) Row
	CopyFrom(ctx context.Context, tableName Identifier, columnNames []string, rowSrc CopyFromSource) (int64, error)
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
	Conn() *Conn
}

// Identifier is a table's name a copy writes, its schema's coming first.
type Identifier []string

// CopyFromSource is the rows a copy writes.
type CopyFromSource interface {
	Next() bool
	Values() ([]any, error)
	Err() error
}

// Conn is a connection: its PgConn is the connection beneath it.
type Conn struct{ pgConn *pgconn.PgConn }

func (c *Conn) PgConn() *pgconn.PgConn { return c.pgConn }

// Batch queues statements that SendBatch sends together.
type Batch struct{ queued []string }

func (b *Batch) Queue(query string, arguments ...any) { b.queued = append(b.queued, query) }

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
