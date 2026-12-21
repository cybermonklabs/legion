// Package dutytest holds the doubles of a hold's pool (duty.Takes) that the tests of more than one
// package use: a take whose commit lands with its answer lost, a first cleanup lapse that fails, and
// a take whose transaction PostgreSQL ends for idling. It also says in one place how a double tells
// a hold's statements apart (IsTake, IsUnansweredLapse), so that match follows duty's SQL in one
// file; duty's tests check it against the statements themselves.
package dutytest

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// ErrLostAnswer is what a double's take commit answers once the commit has landed (LostAnswers, or
// a double of a test's own that holds the take): the row is committed and the caller is told it is
// not, the one way a take leaves a row that no hold renews.
var ErrLostAnswer = errors.New("the take's commit answer never reached this process")

// ErrFailedLapse is what a double answers for the unanswered lapse a FirstLapse fails.
var ErrFailedLapse = errors.New("the first cleanup lapse failed")

// IsTake reports whether sql is a hold's take: duty's insert or take-over of the hold's row.
func IsTake(sql string) bool { return strings.HasPrefix(sql, "insert into duty_holds") }

// IsTakeBegin reports whether opts begins a hold's take transaction: duty sends each take in a
// transaction of its own whose begin query sets the take's idle bound (duty.TryHold). A double that
// must hold a take before its transaction starts, and so before the transaction's now() is read,
// picks the take out here.
func IsTakeBegin(opts pgx.TxOptions) bool {
	return strings.HasPrefix(opts.BeginQuery, "begin; set local idle_in_transaction_session_timeout")
}

// IsUnansweredLapse reports whether sql is the lapse of a take whose commit answer was lost
// (duty.LapseHeldBy), which inserts a lapsed row where none was committed. Hold.Lapse's statement
// also begins "with lapsed as" but only updates the row, so it is not one.
func IsUnansweredLapse(sql string) bool {
	return strings.HasPrefix(sql, "with lapsed as") && strings.Contains(sql, "insert into duty_holds")
}

// lostAnswerTx is a take's transaction whose Commit commits, on a context the caller's end cannot
// cancel, and then answers ErrLostAnswer.
type lostAnswerTx struct{ pgx.Tx }

func (tx lostAnswerTx) Commit(ctx context.Context) error {
	if err := tx.Tx.Commit(context.WithoutCancel(ctx)); err != nil {
		return err
	}
	return ErrLostAnswer
}

// FirstLapse fails the first unanswered lapse (IsUnansweredLapse) a double is asked to send and
// lets every later one through. Its zero value is ready to use.
type FirstLapse struct{ failed atomic.Bool }

// Fails reports whether sql is the first unanswered lapse, which the double must answer with
// ErrFailedLapse instead of sending it.
func (f *FirstLapse) Fails(sql string) bool {
	return IsUnansweredLapse(sql) && f.failed.CompareAndSwap(false, true)
}

// Failed reports whether the first unanswered lapse has been failed.
func (f *FirstLapse) Failed() bool { return f.failed.Load() }

// LostAnswers is a take pool each of whose takes commits with its answer lost (lostAnswerTx). The
// take then lapses its row (duty.LapseHeldBy); with FailFirstLapse set, the first such lapse fails
// (Lapse), so the take returns duty.ErrTakeUnsettled and leaves a committed row that no hold renews
// or frees until a retry of the lapse.
type LostAnswers struct {
	duty.Takes
	FailFirstLapse bool
	Lapse          FirstLapse
}

func (l *LostAnswers) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := l.Takes.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return lostAnswerTx{Tx: tx}, nil
}

func (l *LostAnswers) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if l.FailFirstLapse && l.Lapse.Fails(sql) {
		return pgconn.CommandTag{}, ErrFailedLapse
	}
	return l.Takes.Exec(ctx, sql, args...)
}

// PausedTakeTx is a take's transaction that, once the take's insert has run, stops answering as a
// paused process would until PostgreSQL ends the transaction for idling. It reads the take's backend
// through Observer, which must reach the database on another connection, until that backend has
// left 'idle in transaction', so the test turns on the server acting and not on a span of wall-clock
// time. With FailOther it sends a statement that fails with division by zero (SQLSTATE 22012)
// instead, an unrelated database error. Reached, when set, runs once the take's insert has run.
type PausedTakeTx struct {
	pgx.Tx
	Observer  duty.Holds
	FailOther bool
	Reached   func()
}

func (tx *PausedTakeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := tx.Tx.Exec(ctx, sql, args...)
	if err != nil || !IsTake(sql) {
		return tag, err
	}
	if tx.Reached != nil {
		tx.Reached()
	}
	if tx.FailOther {
		_, other := tx.Tx.Exec(ctx, `select 1 / 0`)
		return tag, other
	}
	var pid int32
	if err := tx.Tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		return tag, err
	}
	for {
		var idle bool
		if err := tx.Observer.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where pid = $1 and state = 'idle in transaction')`, pid).Scan(&idle); err != nil {
			return tag, err
		}
		if !idle {
			return tag, nil
		}
	}
}

// PausedTakes is a take pool whose takes' transactions are PausedTakeTx, observed through the pool
// itself, which must hold more than one connection.
type PausedTakes struct {
	duty.Takes
	FailOther bool
}

func (p *PausedTakes) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.Takes.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &PausedTakeTx{Tx: tx, Observer: p.Takes, FailOther: p.FailOther}, nil
}
