// Package advisorystore stands in for the advisory lock registry: rows whose statements take a
// lock and write nothing, and a take that sends its statement through an interface.
package advisorystore

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Statement is a row's statement.
type Statement struct {
	Mode  int
	Scope int
	sql   string
}

const specTermsSQL = `select pg_advisory_xact_lock(hashtext('spec-terms:' || $1))`

// Row is one advisory lock and the statements of its takes.
type Row struct{ Statements []Statement }

// SpecTerms is a spec root's terms lock.
var SpecTerms = Row{Statements: []Statement{{1, 1, specTermsSQL}, {Mode: 2, sql: "select pg_try_advisory_xact_lock(hashtext('spec-terms:' || $1))"}}}

// RowSender sends one statement and answers its row: a transaction, or the pool.
type RowSender interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Take is one take of a row's lock.
type Take struct {
	statement Statement
	args      []any
}

// LockSpecTerms is the take of root's terms lock.
func LockSpecTerms(root string) Take {
	return Take{statement: SpecTerms.Statements[0], args: []any{root}}
}

// Embed gives the take a statement of the caller's that embeds its row's statement.
func (t Take) Embed(sql string, args ...any) Take {
	t.statement.sql, t.args = sql, args
	return t
}

// Scan sends the take on q and reads its row.
func (t Take) Scan(ctx context.Context, q RowSender, dest ...any) error {
	return q.QueryRow(ctx, t.statement.sql, t.args...).Scan(dest...)
}
