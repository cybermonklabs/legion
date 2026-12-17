package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The keys cancelledCloser keeps in a connection's CustomData: when the transaction open on it
// began, and that PostgreSQL cancelled a statement of a transaction at least
// cancelledTransactionAge old.
const (
	transactionStartKey = "dispatch.store.transactionStart"
	cancelledKey        = "dispatch.store.cancelled"
)

// cancelledTransactionAge is the age below which no transaction timeout of Dispatch's can have
// fired: the shortest transaction_timeout Dispatch's transactions run under, the task progress
// batch's 4 s, every other bound Dispatch sets being 4.5 s, and a deployment's default 0 or the
// 5 s every transaction keeps. A cancel in a younger transaction leaves nothing pending, so its
// connection stays in its pool: a try of SessionLockTry that ends at its bound on a busy key goes
// on on the connection it waits on.
const cancelledTransactionAge = 4 * time.Second

// cancelledCloseTimeout bounds the close of a marked connection, which its releasing caller waits
// for.
const cancelledCloseTimeout = time.Second

// cancelledCloser closes a connection on which PostgreSQL cancelled a statement, at its
// statement_timeout, its lock_timeout or a cancel request, of a transaction at least
// cancelledTransactionAge old, as the connection returns to its pool, so the pool opens another
// rather than hand that backend out again.
//
// It works around ProcessInterrupts of PostgreSQL 18 (src/backend/tcop/postgres.c at
// REL_18_STABLE):
// https://github.com/postgres/postgres/blob/463cf78adb09bf1a2dfb54b5aa87d9f0e914e11a/src/backend/tcop/postgres.c#L3303-L3506
// It clears InterruptPending as it enters, and its QueryCancelPending branch raises the cancel's
// ERROR before its TransactionTimeoutPending branch runs, so a transaction timeout that fired too
// stays pending; the end of the transaction stops the timer (xact.c's disable_timeout) and leaves
// the flag set. Both are pending where a statement passes its statement_timeout and its
// transaction's transaction_timeout while it checks for no interrupt, as a pgvector HNSW insert
// does (embedqueue.statementBound), or while its backend waits on a write to its client.
// The next interrupt of any kind on that backend, a parallel worker's message or the idle
// statistics timer, then ends the session with FATAL 25P04 in whatever transaction it serves, a
// request's of a few milliseconds among them. Nothing tells the client whether the transaction
// timeout fired, so the age the transaction had reached decides (the store's README, "A connection
// whose statement PostgreSQL cancelled is closed at its release").
//
// The age runs from the start of the first statement or batch sent while no transaction was open,
// which is no later than the transaction's begin on the server. An error ProcessInterrupts raised
// is the cancel (PgError.Routine): a lock or statement timeout or a cancel request, and no NOWAIT
// refusal. It is a pgxpool.ReleaseTracer for the reason argumentReleaser is one.
type cancelledCloser struct{}

func withCancelledClose(tracer pgx.QueryTracer) pgx.QueryTracer {
	if tracer == nil {
		return cancelledCloser{}
	}
	return multitracer.New(tracer, cancelledCloser{})
}

func (cancelledCloser) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	markTransactionStart(conn)
	return ctx
}

func (cancelledCloser) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	markCancelled(conn, data.Err)
}

func (cancelledCloser) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	markTransactionStart(conn)
	return ctx
}

func (cancelledCloser) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	markCancelled(conn, data.Err)
}

func (cancelledCloser) TraceBatchEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	markCancelled(conn, data.Err)
}

func (cancelledCloser) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	custom := data.Conn.PgConn().CustomData()
	if _, marked := custom[cancelledKey]; !marked {
		return
	}
	delete(custom, cancelledKey)
	ctx, cancel := context.WithTimeout(context.Background(), cancelledCloseTimeout)
	defer cancel()
	// Release destroys a closed connection (pgxpool/conn.go:32-38).
	_ = data.Conn.Close(ctx)
}

func markTransactionStart(conn *pgx.Conn) {
	if pg := conn.PgConn(); pg.TxStatus() == 'I' {
		pg.CustomData()[transactionStartKey] = time.Now()
	}
}

func markCancelled(conn *pgx.Conn, err error) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Routine != "ProcessInterrupts" {
		return
	}
	custom := conn.PgConn().CustomData()
	if began, ok := custom[transactionStartKey].(time.Time); ok && time.Since(began) >= cancelledTransactionAge {
		custom[cancelledKey] = true
	}
}
