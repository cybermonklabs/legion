// Package pgx stands in for github.com/jackc/pgx/v5: a transaction and a batch.
package pgx

import "context"

// CommandTag is what a statement answers.
type CommandTag struct{}

// Row is one row a statement answers.
type Row interface {
	Scan(dest ...any) error
}

// Tx is a transaction.
type Tx interface {
	Exec(ctx context.Context, sql string, args ...any) (CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) Row
}

// QueuedQuery is one statement of a batch.
type QueuedQuery struct {
	SQL string
}

// Batch is a pipeline of statements.
type Batch struct {
	QueuedQueries []*QueuedQuery
}

// Queue adds a statement to the batch.
func (b *Batch) Queue(sql string, args ...any) *QueuedQuery {
	queued := &QueuedQuery{SQL: sql}
	b.QueuedQueries = append(b.QueuedQueries, queued)
	return queued
}
