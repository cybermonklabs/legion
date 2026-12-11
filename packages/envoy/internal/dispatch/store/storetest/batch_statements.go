package storetest

// batch_statements.go is a file of its own, importing nothing of this package, so a copy of an
// older commit can take it whole: legionfacts' main_pass_oracle_test.go records main's pass in such
// a copy with BatchStatementRecorder.

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
)

// BatchStatement is one statement a batch queued: its SQL, the arguments it was queued with, and
// Settings, the `set local` statements the batch queued right before it.
type BatchStatement struct {
	SQL       string
	Arguments []any
	Settings  []string
}

// BatchStatements is each statement batch queued, in its order, with its arguments, and with the
// `set local` statements queued right before it as its Settings rather than as statements of
// their own. pgx sends a batch in one implicit transaction, so such a setting changes only how the
// statements after it in the batch run, and a batch queues it for the statement it precedes; a
// setting queued after the batch's last statement precedes none and is left out.
func BatchStatements(batch *pgx.Batch) []BatchStatement {
	var statements []BatchStatement
	var settings []string
	for _, queued := range batch.QueuedQueries {
		if strings.HasPrefix(strings.ToLower(strings.Join(strings.Fields(queued.SQL), " ")), "set local ") {
			settings = append(settings, queued.SQL)
			continue
		}
		statements = append(statements, BatchStatement{SQL: queued.SQL, Arguments: slices.Clone(queued.Arguments), Settings: settings})
		settings = nil
	}
	return statements
}

// BatchStatementRecorder records every statement run on the pool it traces (Traced): each one sent
// on its own, as StatementRecorder does, and each one a batch sends, which pgx reports to a
// StatementRecorder as nothing at all (BatchStatements). A batch's `set local` is part of the
// statement it precedes, so a test that compares the statements a code path sent counts no
// setting as a statement of its own.
type BatchStatementRecorder struct {
	mu  sync.Mutex
	sql []string
}

func (r *BatchStatementRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	r.sql = append(r.sql, data.SQL)
	r.mu.Unlock()
	return ctx
}

func (r *BatchStatementRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *BatchStatementRecorder) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	r.mu.Lock()
	for _, statement := range BatchStatements(data.Batch) {
		r.sql = append(r.sql, statement.SQL)
	}
	r.mu.Unlock()
	return ctx
}

func (r *BatchStatementRecorder) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
}

func (r *BatchStatementRecorder) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// Statements is the SQL of every statement r has recorded, in the order they were sent.
func (r *BatchStatementRecorder) Statements() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.sql...)
}
