package store

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const ruleProjectActingNotice = "dispatch: rule project acting"

var ruleProjectAttempts sync.Map

func observeRuleProjectNotices(config *pgx.ConnConfig) {
	previous := config.OnNotice
	config.OnNotice = func(connection *pgconn.PgConn, notice *pgconn.Notice) {
		if notice.Message == ruleProjectActingNotice {
			if attempt, ok := ruleProjectAttempts.Load(connection); ok {
				attempt.(*atomic.Bool).Store(true)
			}
		}
		if previous != nil {
			previous(connection, notice)
		}
	}
}

// RetryDeadlock retries only deadlocks of attempts whose connection observed the
// copy-writing notice. fn must keep external effects after its successful commit.
// A ledger may commit inside fn; otherwise RetryDeadlock commits its transaction.
func RetryDeadlock(ctx context.Context, pool *Pool, writer string, fn func(pgx.Tx) error) error {
	ctx = WithTransactionTracking(ctx)
	started := time.Now()
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		pin := &pinnedDeadlockTransaction{}
		tx, err := pool.Begin(context.WithValue(ctx, pinnedDeadlockKey{}, pin))
		if err != nil {
			return err
		}
		acted := &atomic.Bool{}
		connection := tx.Conn().PgConn()
		ruleProjectAttempts.Store(connection, acted)
		finish := sync.OnceFunc(func() {
			ruleProjectAttempts.CompareAndDelete(connection, acted)
			pin.release()
		})
		current := &deadlockAttemptTx{Tx: tx, acted: acted, finish: finish}
		err = func() error {
			defer func() {
				rollbackBounded(ctx, tx)
				finish()
			}()
			if err := fn(current); err != nil {
				return err
			}
			if current.ended {
				return nil
			}
			return current.Commit(ctx)
		}()
		var refused *pgconn.PgError
		if current.committed || !acted.Load() || !errors.As(err, &refused) || refused.Code != "40P01" {
			return err
		}
		slog.InfoContext(ctx, "dispatch: a deadlock was retried", "writer", writer, "try", attempt, "elapsed", time.Since(started))
		wait := time.NewTimer(time.Duration(10+rand.IntN(41)) * time.Millisecond)
		select {
		case <-ctx.Done():
			wait.Stop()
			return ctx.Err()
		case <-wait.C:
		}
	}
}

type deadlockAttemptTx struct {
	pgx.Tx
	committed bool
	ended     bool
	acted     *atomic.Bool
	finish    func()
}

func (t *deadlockAttemptTx) Commit(ctx context.Context) error {
	err := t.Tx.Commit(ctx)
	t.committed = err == nil
	t.ended = true
	t.finish()
	return err
}

func (t *deadlockAttemptTx) Rollback(ctx context.Context) error {
	t.ended = true
	err := t.Tx.Rollback(ctx)
	t.finish()
	return err
}

// DeadlockRetryable distinguishes a known rollback from an uncertain commit when
// a document writer must retain its private repairs for the next attempt.
func DeadlockRetryable(tx pgx.Tx, err error) bool {
	var refused *pgconn.PgError
	if tx == nil || !errors.As(err, &refused) || refused.Code != "40P01" {
		return false
	}
	attempt, ok := tx.(*deadlockAttemptTx)
	return ok && !attempt.committed && attempt.acted.Load()
}

type pinnedDeadlockKey struct{}

// The notice observer must be detached before the physical connection can serve
// another transaction, including one begun while writing is off.
type pinnedDeadlockTransaction struct{ release func() }
