package storetest

import (
	"context"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

// StatementFailure is a pgx.QueryTracer (TracedStore, Traced) that, once armed (Arm), fails the
// next statement whose SQL is exactly sql and whose connection sends it outside any transaction,
// and lets every other statement through: a read a caller makes on the pool before it begins a
// transaction fails once, and every read and transaction after it work. It fails the statement
// before anything is sent, by starting it under a context already cancelled, so the caller meets
// context.Canceled and the connection stays as it was. A statement inside a transaction never
// fails, however its SQL reads, so a caller that makes the same read only inside its transaction
// is never failed. Fired reports whether it has failed one.
type StatementFailure struct {
	sql          string
	armed, fired atomic.Bool
}

// NewStatementFailure is a StatementFailure of sql, unarmed.
func NewStatementFailure(sql string) *StatementFailure {
	return &StatementFailure{sql: sql}
}

// Arm makes the next statement of the failure's SQL sent outside a transaction fail.
func (f *StatementFailure) Arm() { f.armed.Store(true) }

// Fired reports whether the failure has failed a statement.
func (f *StatementFailure) Fired() bool { return f.fired.Load() }

// TraceQueryStart implements pgx.QueryTracer.
func (f *StatementFailure) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != f.sql || conn.PgConn().TxStatus() != 'I' || !f.armed.Load() || !f.fired.CompareAndSwap(false, true) {
		return ctx
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	return cancelled
}

// TraceQueryEnd implements pgx.QueryTracer.
func (f *StatementFailure) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
