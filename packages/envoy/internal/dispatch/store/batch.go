package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type statementDeclaration struct {
	statement Statement
	declared  bool
}

// Batch sends declared items together through one call to the transaction's SendBatch.
// Callbacks can consume results but cannot change an item's SQL or declaration.
// Its zero value is ready to queue. Sending validates every declaration before sending any item.
// Only store transactions and their savepoints are accepted.
type Batch struct {
	batch        pgx.Batch
	declarations []statementDeclaration
}

// Queue retains the statement's name and class without exposing mutable SQL through its result.
// Callbacks installed on the returned Queued consume this item's result during BatchResults.Close.
func (b *Batch) Queue(statement Statement, args ...any) Queued {
	query := b.batch.Queue(statement.sql, args...)
	b.declarations = append(b.declarations, statementDeclaration{statement: statement, declared: true})
	return Queued{query: query}
}

// Include appends the statements queued on undeclared, so a caller can read SQL that is not declared yet
// and declared statements in one round trip. Each keeps its callback, has no name, and takes the class
// that the transaction reads in its SQL.
func (b *Batch) Include(undeclared *pgx.Batch) {
	b.batch.QueuedQueries = append(b.batch.QueuedQueries, undeclared.QueuedQueries...)
	b.declarations = append(b.declarations, make([]statementDeclaration, undeclared.Len())...)
}

// Len counts all queued items, including timeout controls added by lock-wait helpers.
func (b *Batch) Len() int { return b.batch.Len() }

// Send returns the transaction's protected batch results, which the caller must close.
func (b *Batch) Send(ctx context.Context, tx pgx.Tx) pgx.BatchResults {
	classed, ok := tx.(*classedTx)
	if !ok || classed == nil {
		return errBatchResults{err: &RefusedMethodError{Method: "Batch.Send without a store transaction"}}
	}
	classed.declarations = b.declarations
	return classed.SendBatch(ctx, &b.batch)
}
