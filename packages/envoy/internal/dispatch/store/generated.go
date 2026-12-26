package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Generated implements pgx.Tx only because sqlc's stock WithTx takes that interface.
// Only exact declared SQL can execute; transaction control and raw capabilities are refused.
// sqlc New and WithTx must receive this adapter, not its underlying store or raw transaction.
type Generated struct {
	tx         pgx.Tx
	statements map[string]Statement
	err        error
}

// NewGenerated binds only the supplied SQL declarations, matched byte for byte.
// It neither opens nor commits tx. Execution refuses duplicate SQL declarations and raw transactions.
func NewGenerated(tx pgx.Tx, statements ...Statement) *Generated {
	generated := &Generated{tx: tx, statements: make(map[string]Statement, len(statements))}
	for _, statement := range statements {
		if _, exists := generated.statements[statement.sql]; exists {
			generated.err = fmt.Errorf("store: generated SQL is declared more than once, including %q", statement.name)
		}
		generated.statements[statement.sql] = statement
	}
	return generated
}

// WithTx binds the same declarations to tx for a call to sqlc's WithTx.
// Pass the returned adapter, not tx, to sqlc; execution still refuses a raw underlying transaction.
// The caller owns the store transaction's commit and rollback.
func (g *Generated) WithTx(tx pgx.Tx) *Generated {
	return &Generated{tx: tx, statements: g.statements, err: g.err}
}

func (g *Generated) statement(sql string) (Statement, error) {
	if g.err != nil {
		return Statement{}, g.err
	}
	statement, declared := g.statements[sql]
	if !declared {
		return Statement{}, fmt.Errorf("store: generated SQL has no declared statement: %q", sql)
	}
	return statement, nil
}

// Exec refuses undeclared SQL and executes a matching declaration through its store transaction.
func (g *Generated) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	statement, err := g.statement(sql)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return statement.Exec(ctx, g.tx, args...)
}

// Query applies the same exact-declaration boundary as Exec and returns protected transaction rows.
func (g *Generated) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	statement, err := g.statement(sql)
	if err != nil {
		return nil, err
	}
	return statement.Query(ctx, g.tx, args...)
}

// QueryRow reports undeclared SQL and transaction refusals from the returned row's Scan.
func (g *Generated) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	statement, err := g.statement(sql)
	if err != nil {
		return errRow{err: err}
	}
	return statement.QueryRow(ctx, g.tx, args...)
}

// Begin is refused; generated code cannot open transactions through this adapter.
func (g *Generated) Begin(context.Context) (pgx.Tx, error) {
	return nil, &RefusedMethodError{Method: "Generated.Begin"}
}

// Commit is refused; the caller must commit the underlying store transaction.
func (g *Generated) Commit(context.Context) error {
	return &RefusedMethodError{Method: "Generated.Commit"}
}

// Rollback is refused; the caller must roll back the underlying store transaction.
func (g *Generated) Rollback(context.Context) error {
	return &RefusedMethodError{Method: "Generated.Rollback"}
}

// CopyFrom is refused because it cannot select an exact declared SQL statement.
func (g *Generated) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	return 0, &RefusedMethodError{Method: "Generated.CopyFrom"}
}

// SendBatch is refused because a raw pgx batch does not preserve the declared-statement boundary.
func (g *Generated) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return errBatchResults{err: &RefusedMethodError{Method: "Generated.SendBatch"}}
}

// Prepare is refused because a prepared-statement name could bypass exact SQL lookup.
func (g *Generated) Prepare(context.Context, string, string) (*pgconn.StatementDescription, error) {
	return nil, &RefusedMethodError{Method: "Generated.Prepare"}
}

// Conn panics with RefusedMethodError rather than expose a connection that bypasses declarations.
func (g *Generated) Conn() *pgx.Conn {
	panic(&RefusedMethodError{Method: "Generated.Conn"})
}

// LargeObjects panics with RefusedMethodError rather than expose undeclared database operations.
func (g *Generated) LargeObjects() pgx.LargeObjects {
	panic(&RefusedMethodError{Method: "Generated.LargeObjects"})
}

var _ pgx.Tx = (*Generated)(nil)
