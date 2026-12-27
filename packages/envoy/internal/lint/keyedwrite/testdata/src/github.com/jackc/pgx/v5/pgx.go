// Package pgx stands in for pgx, whose connection's statement methods the rule reads at their
// call sites, and whose transaction runs a statement inside itself.
package pgx

import "context"

// Row is a row a QueryRow returns.
type Row interface{ Scan(dest ...any) error }

// Conn is one connection.
type Conn struct{}

func (*Conn) QueryRow(ctx context.Context, sql string, args ...any) Row { return nil }
func (*Conn) Exec(ctx context.Context, sql string, args ...any) error   { return nil }

// Tx is a transaction: it has a Commit.
type Tx interface {
	QueryRow(ctx context.Context, sql string, args ...any) Row
	Commit(ctx context.Context) error
}

// Batch is statements queued to be sent together.
type Batch struct{}

// QueuedQuery is one statement of a Batch, whose callback reads its result.
type QueuedQuery struct{}

func (*Batch) Queue(sql string, args ...any) *QueuedQuery { return &QueuedQuery{} }
func (*QueuedQuery) QueryRow(fn func(row Row) error)      {}

type QueryRewriter interface {
	RewriteQuery(context.Context, *Conn, string, []any) (string, []any, error)
}

type NamedArgs map[string]any

func (NamedArgs) RewriteQuery(ctx context.Context, conn *Conn, sql string, args []any) (string, []any, error) {
	return sql, args, nil
}

type StrictNamedArgs map[string]any

func (StrictNamedArgs) RewriteQuery(ctx context.Context, conn *Conn, sql string, args []any) (string, []any, error) {
	return sql, args, nil
}

type QueryExecMode int

const QueryExecModeExec QueryExecMode = 0

type QueryResultFormats []int16
