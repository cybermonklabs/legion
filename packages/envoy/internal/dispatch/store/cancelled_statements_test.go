package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// onePool is a pool of one connection on store's configuration, so a connection its release keeps
// is the one the next acquire takes.
func onePool(t *testing.T, store *Store) *pgxpool.Pool {
	t.Helper()
	config := store.Pool.Config().Copy()
	config.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool of one connection on the store's configuration: %v", err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the pool of one connection to close", pool.Close) })
	return pool
}

// requireCancelled holds err to PostgreSQL's cancel of a statement at its statement_timeout.
func requireCancelled(t *testing.T, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "57014" || pgErr.Routine != "ProcessInterrupts" {
		t.Fatalf("the statement answered %v; want PostgreSQL's cancel at its statement_timeout (57014)", err)
	}
}

// A backend whose statement PostgreSQL cancelled while its transaction's transaction_timeout had
// passed too keeps that timeout pending and ends its session at its next interrupt, in whatever
// transaction it serves then, where that transaction's own transaction_timeout is positive
// (cancelledCloser). Here the statement waits on its write to a client that reads nothing until
// both timers have fired, as an HNSW insert run cold checks for no interrupt. The short
// transaction after it sets a transaction_timeout, as a role's default of 5 s gives every
// transaction, and while it is open a DROP DATABASE interrupts every backend of the server
// (PROCSIGNAL_BARRIER_SMGRRELEASE). The pool closes the cancelled statement's connection as it
// returns, so the short transaction runs on another backend and answers.
func TestAConnectionWhoseStatementPostgresCancelledIsClosedAtItsRelease(t *testing.T) {
	// Not parallel: both timers of the cancelled transaction, 4 s and 4.1 s, must fire while its backend waits on its write, which a loaded host's slower first rows could reorder.
	ctx := context.Background()
	store, _ := openedStore(t)
	pool := onePool(t, store)
	// Made before the transactions, so the 5 s of the short transaction cover only the drop: the
	// create's file copy forces two checkpoints.
	interrupted := "dispatch_test_interrupt_" + randomDatabaseSuffix(t)
	admin := adminDatabaseURL(t)
	adminExec(t, admin, "create database "+interrupted+" strategy file_copy")
	t.Cleanup(func() { adminExec(t, admin, "drop database if exists "+interrupted+" with (force)") })
	adminExec(t, admin, testdb.WithoutJIT(interrupted))

	first, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the pool's connection: %v", err)
	}
	cancelled := first.Conn().PgConn().PID()
	tx, err := first.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.Exec(ctx, "set local statement_timeout = 4000; set local transaction_timeout = 0; set local transaction_timeout = 4100"); err != nil {
		t.Fatalf("bound the transaction: %v", err)
	}
	rows, err := tx.Query(ctx, "select repeat('x', 100000) from generate_series(1, 1000)")
	if err != nil {
		t.Fatalf("send the statement: %v", err)
	}
	testwait.Span(t, 5*time.Second, "the statement runs past its 4 s statement_timeout while the client reads nothing, the stimulus the server's own timer cancels; nothing reports the cancel before the rows are read")
	for rows.Next() {
	}
	requireCancelled(t, rows.Err())
	_ = tx.Rollback(ctx)
	first.Release()

	second, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the pool's connection again: %v", err)
	}
	defer second.Release()
	short, err := second.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the short transaction: %v", err)
	}
	defer short.Rollback(ctx)
	if _, err := short.Exec(ctx, "set local transaction_timeout = 0; set local transaction_timeout = 5000"); err != nil {
		t.Fatalf("bound the short transaction: %v", err)
	}
	adminExec(t, admin, "drop database "+interrupted)
	var one int
	if err := short.QueryRow(ctx, "select 1").Scan(&one); err != nil {
		t.Errorf("the short transaction after the cancelled one answered %v; want its row", err)
	}
	if pid := second.Conn().PgConn().PID(); pid == cancelled {
		t.Errorf("the pool handed out backend %d again after PostgreSQL cancelled its statement", pid)
	}
}

// A statement PostgreSQL cancels in a transaction younger than cancelledTransactionAge, as a try
// that ends at its bound on a busy key is, leaves no transaction timeout pending, and its
// connection stays in its pool for the next acquire.
func TestAConnectionWhoseYoungTransactionPostgresCancelledStaysInItsPool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := openedStore(t)
	pool := onePool(t, store)

	first, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the pool's connection: %v", err)
	}
	tried := first.Conn().PgConn().PID()
	batch := &pgx.Batch{}
	batch.Queue(`select set_config('statement_timeout', '100', true)`)
	batch.Queue(`select pg_sleep(1)`)
	requireCancelled(t, first.SendBatch(ctx, batch).Close())
	first.Release()

	second, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the pool's connection again: %v", err)
	}
	defer second.Release()
	if pid := second.Conn().PgConn().PID(); pid != tried {
		t.Errorf("the pool handed out backend %d after the try on backend %d; want the try's connection kept", pid, tried)
	}
}
