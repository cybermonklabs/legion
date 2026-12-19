package store

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/poolguard"
)

// countingLimiter is a write limiter that counts the slots taken of it and the slots held now,
// and refuses every Take with refusal where that is set.
type countingLimiter struct {
	taken, held atomic.Int32
	refusal     error
}

func (l *countingLimiter) Take(context.Context) (func(), error) {
	if l.refusal != nil {
		return nil, l.refusal
	}
	l.taken.Add(1)
	l.held.Add(1)
	return func() { l.held.Add(-1) }, nil
}

// requireSlots fails unless l has had taken slots taken of it and holds held of them now.
func requireSlots(t *testing.T, l *countingLimiter, when string, taken, held int32) {
	t.Helper()
	if got, now := l.taken.Load(), l.held.Load(); got != taken || now != held {
		t.Fatalf("%s: the limiter had %d slots taken and holds %d, want %d taken and %d held", when, got, now, taken, held)
	}
}

// The pool is the write limit's one door (WithWriteLimiter). A transaction that may write, begun on
// a caller's context - the request's hold mark, the caller's mark and the write limiter on it -
// takes a slot before its connection and gives it back once as it ends, whether it commits and
// then runs the deferred rollback every handler runs, or rolls back; pgx.BeginTxFunc goes through
// the same door. A connection Acquire hands out on that context holds a slot until its release,
// and a transaction begun on that connection takes no second one; AcquireFunc's holds one until fn
// has returned. A connection that is hijacked gives its slot back first (ReleaseWriteSlot), and
// holds none once it is closed. A begin or an acquire whose request holds a slot already takes
// none, nor does one with the caller's mark taken off, the server's own work
// (WithoutCallerWriteDeadline), nor a read-only transaction, which is a reader's. A refusal of the
// slot is the begin's and the acquire's error as the limiter gave it. Each row runs on a limiter
// and a request of its own.
func TestAPoolTransactionOnACallersContextHoldsAWriteSlot(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	caller := func(limiter WriteLimiter) context.Context {
		marked := WithCallerWriteDeadline(poolguard.WithTransactionTracking(context.Background()), time.Now().Add(time.Minute))
		return WithWriteLimiter(marked, limiter)
	}
	refused := errors.New("every slot of the write limit is held")
	for _, row := range []struct {
		name string
		run  func(t *testing.T, limiter *countingLimiter, ctx context.Context)
	}{
		{"a begin on a caller's context takes a slot and gives it back once as it commits", func(t *testing.T, limiter *countingLimiter, ctx context.Context) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			requireSlots(t, limiter, "while the transaction is open", 1, 1)
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			if err := tx.Rollback(ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatalf("the deferred rollback after the commit: %v", err)
			}
			requireSlots(t, limiter, "once the transaction has committed and been rolled back", 1, 0)
		}},
		{"a transaction pgx.BeginTxFunc opens on a caller's context takes a slot and gives it back as it ends", func(t *testing.T, limiter *countingLimiter, ctx context.Context) {
			if err := pgx.BeginTxFunc(ctx, database.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(pgx.Tx) error {
				requireSlots(t, limiter, "inside the transaction", 1, 1)
				return nil
			}); err != nil {
				t.Fatalf("the transaction: %v", err)
			}
			requireSlots(t, limiter, "once the transaction has committed", 1, 0)
		}},
		{"a begin whose request holds a slot already takes none", func(t *testing.T, limiter *countingLimiter, ctx context.Context) {
			if err := database.Pool.AcquireFunc(ctx, func(*pgxpool.Conn) error {
				requireSlots(t, limiter, "once the request holds its slot", 1, 1)
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer tx.Rollback(ctx)
				requireSlots(t, limiter, "while a transaction under the request's slot is open", 1, 1)
				return nil
			}); err != nil {
				t.Fatalf("acquire: %v", err)
			}
			requireSlots(t, limiter, "once fn has returned", 1, 0)
		}},
		{"a begin with the caller's mark taken off takes none", func(t *testing.T, limiter *countingLimiter, ctx context.Context) {
			own := WithoutCallerWriteDeadline(ctx)
			tx, err := database.Pool.Begin(own)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(own)
			requireSlots(t, limiter, "while the server's own transaction is open", 0, 0)
		}},
		{"a read-only begin on a caller's context takes none", func(t *testing.T, limiter *countingLimiter, ctx context.Context) {
			tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			requireSlots(t, limiter, "while the read-only transaction is open", 0, 0)
		}},
		{"an acquire on a caller's context takes a slot and gives it back at its release", func(t *testing.T, limiter *countingLimiter, ctx context.Context) {
			conn, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			defer conn.Release()
			requireSlots(t, limiter, "while the connection is held", 1, 1)
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatalf("begin on the acquired connection: %v", err)
			}
			defer tx.Rollback(ctx)
			requireSlots(t, limiter, "while a transaction on the acquired connection is open", 1, 1)
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("roll back: %v", err)
			}
			conn.Release()
			requireSlots(t, limiter, "once the connection is released", 1, 0)
		}},
		{"an AcquireFunc on a caller's context holds a slot until fn has returned", func(t *testing.T, limiter *countingLimiter, ctx context.Context) {
			if err := database.Pool.AcquireFunc(ctx, func(*pgxpool.Conn) error {
				requireSlots(t, limiter, "inside fn", 1, 1)
				return nil
			}); err != nil {
				t.Fatalf("acquire: %v", err)
			}
			requireSlots(t, limiter, "once fn has returned", 1, 0)
		}},
		{"an acquire whose request holds a slot already takes none", func(t *testing.T, limiter *countingLimiter, ctx context.Context) {
			if err := database.Pool.AcquireFunc(ctx, func(*pgxpool.Conn) error {
				conn, err := database.Pool.Acquire(ctx)
				if err != nil {
					t.Fatalf("acquire under the request's slot: %v", err)
				}
				defer conn.Release()
				requireSlots(t, limiter, "while a connection under the request's slot is held", 1, 1)
				conn.Release()
				requireSlots(t, limiter, "once that connection is released, the request's slot still held", 1, 1)
				return nil
			}); err != nil {
				t.Fatalf("acquire: %v", err)
			}
			requireSlots(t, limiter, "once fn has returned", 1, 0)
		}},
		{"an acquire whose connection is hijacked after ReleaseWriteSlot holds no slot", func(t *testing.T, limiter *countingLimiter, ctx context.Context) {
			conn, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			defer conn.Release()
			requireSlots(t, limiter, "while the connection is held", 1, 1)
			ReleaseWriteSlot(conn.Conn())
			requireSlots(t, limiter, "once its slot is given back ahead of the hijack", 1, 0)
			hijacked := conn.Hijack()
			if err := hijacked.Close(context.Background()); err != nil {
				t.Fatalf("close the hijacked connection: %v", err)
			}
			ReleaseWriteSlot(hijacked)
			requireSlots(t, limiter, "once the hijacked connection is closed and its slot asked for again", 1, 0)
		}},
		{"an acquire with the caller's mark taken off takes none", func(t *testing.T, limiter *countingLimiter, ctx context.Context) {
			conn, err := database.Pool.Acquire(WithoutCallerWriteDeadline(ctx))
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			defer conn.Release()
			requireSlots(t, limiter, "while the server's own connection is held", 0, 0)
		}},
		{"a refusal of the slot is the begin's and the acquire's error as the limiter gave it", func(t *testing.T, limiter *countingLimiter, ctx context.Context) {
			limiter.refusal = refused
			tx, err := database.Pool.Begin(ctx)
			if err == nil {
				_ = tx.Rollback(ctx)
			}
			if err != refused {
				t.Fatalf("a begin the limiter refused answered %v, want the limiter's refusal as it is", err)
			}
			conn, err := database.Pool.Acquire(ctx)
			if err == nil {
				conn.Release()
			}
			if err != refused {
				t.Fatalf("an acquire the limiter refused answered %v, want the limiter's refusal as it is", err)
			}
			if poolguard.HoldsPooledConnection(ctx) {
				t.Fatal("the refused request is marked as holding a connection")
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			limiter := &countingLimiter{}
			row.run(t, limiter, caller(limiter))
		})
	}
}
