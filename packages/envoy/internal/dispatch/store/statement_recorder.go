package store

import (
	"context"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
)

// StatementRecorder keeps the SQL text of every statement sent on a context that carries it
// (RecordStatements): each Query, QueryRow and Exec, each query of a batch, and each copy, through
// every pool opened from Open's configuration. requestTimer, the tracer Open installs, keeps
// them (withRequestTime), so the shared pool, every separate pool Pool opens from a copy of that
// configuration (Pool.separate, Pool.Leases, Pool.Listener's hijacked connections) and the process
// registry's pool (processes.Register) all record into it. A test pool that storetest.Traced opens
// replaces the tracer, so it records nothing.
//
// It keeps text alone and never an argument value: a statement's values travel as its parameters,
// which no recorder reads. A copy, which sends no text, is kept as the statement pgx sends for it,
// `copy <table> ( <columns> ) from stdin binary;` (copyStatement). A batch's queries are kept when
// the batch is sent, all of them, whether or not its caller reads each result.
//
// The recorder is the context's, not the pool's: a statement on a context that does not carry it,
// the server's lifetime or a background worker's, is not kept, and two contexts that carry two
// recorders keep their own statements apart however their statements interleave on the pools. A
// context derived from one that carries it keeps it, accesslog.Detached and context.WithoutCancel
// included, so work a request hands on past its answer records into the request's recorder for as
// long as the recorder records. Seal ends that.
//
// Without a recorder the tracer reads one more value of the context per statement, batch or copy,
// and allocates and copies nothing.
type StatementRecorder struct {
	mu         sync.Mutex
	statements []string
	sealed     bool
}

// statementRecorderKey carries a context's StatementRecorder (RecordStatements).
type statementRecorderKey struct{}

// RecordStatements is ctx carrying recorder: every statement sent on it, or on a context derived
// from it, is kept in recorder until recorder.Seal.
func RecordStatements(ctx context.Context, recorder *StatementRecorder) context.Context {
	return context.WithValue(ctx, statementRecorderKey{}, recorder)
}

// statementRecorderOf is the StatementRecorder ctx carries, and nil for none.
func statementRecorderOf(ctx context.Context) *StatementRecorder {
	recorder, _ := ctx.Value(statementRecorderKey{}).(*StatementRecorder)
	return recorder
}

// record keeps sql, unless the recorder is sealed.
func (r *StatementRecorder) record(sql string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.sealed {
		r.statements = append(r.statements, sql)
	}
}

// recordBatch keeps every query batch queues, in its order, unless the recorder is sealed.
func (r *StatementRecorder) recordBatch(batch *pgx.Batch) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sealed {
		return
	}
	for _, queued := range batch.QueuedQueries {
		r.statements = append(r.statements, queued.SQL)
	}
}

// Seal ends the recording and answers every statement kept, in the order each was sent, and an
// empty list for none: a statement sent after Seal is not kept. Seal may be called more than once,
// and answers the same statements each time.
func (r *StatementRecorder) Seal() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sealed = true
	return append([]string{}, r.statements...)
}

// copyStatement is the statement pgx sends for a copy into table of columns (pgx's copyFrom.run),
// for a recorder: the one text the copy's relation can be read from.
func copyStatement(table pgx.Identifier, columns []string) string {
	quoted := make([]string, len(columns))
	for index, column := range columns {
		quoted[index] = pgx.Identifier{column}.Sanitize()
	}
	return "copy " + table.Sanitize() + " ( " + strings.Join(quoted, ", ") + " ) from stdin binary;"
}
