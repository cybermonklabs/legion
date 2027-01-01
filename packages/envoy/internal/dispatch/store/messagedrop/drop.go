package messagedrop

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

var (
	// ErrOlderBuild says that a live process serves another build, which can still run a function that goes.
	ErrOlderBuild = errors.New("a live process serves another build")
	// ErrElsewhere says that another process works on the drop.
	ErrElsewhere = errors.New("another process works on the drop")
	// ErrHeld says that a lock could not be had for as long as a try lasts.
	ErrHeld = errors.New("a lock that the drop needs stayed held")
	// ErrDiffers names each message that its comment does not hold whole.
	ErrDiffers = errors.New("a message differs from its comment")
	// ErrNamed names what else names a message table.
	ErrNamed = errors.New("something that stays names a message table")

	errTakenOut = errors.New("a message is stored and nothing holds the key fill, so this release has been taken out")
)

//go:embed free.sql
var freeSQL string

//go:embed drop.sql
var dropSQL string

//go:embed validate.sql
var validateSQL string

const deleteMessageRows = `
	delete from public.post_body_history where comment_id is null;
	delete from public.going_request_posts where comment_id is null;
	delete from public.item_person_mentions where message_id is not null;
	set constraints all immediate`

const stateOfTables = `
	select exists (select from pg_catalog.pg_class where relnamespace = 'public'::regnamespace and relname = 'messages'),
		exists (select from pg_catalog.pg_trigger where tgname = '` + holdOfFill + `'),
		exists (` + "%s" + `)`

// limits bound a try. Its last transaction lasts for try at most. Within that it asks for the tables of other requests again
// and again, holds them for locks at most each time, and leaves them alone for rest in between.
type limits struct{ try, locks, rest time.Duration }

// A request that waits behind the step for less than the deadlock_timeout of a second is never the one that PostgreSQL ends.
var served = limits{try: time.Minute, locks: store.MovedPostsLockBound, rest: 2 * time.Second}

// Drop is one try. With no error, the tables are gone.
func Drop(ctx context.Context, database *store.Store, commit string) (Comparison, error) {
	done, err := served.drop(ctx, database, commit)
	return done.compared, err
}

type outcome struct {
	compared Comparison
	dropped  bool
}

type dropping struct {
	limits
	conn   *pgxpool.Conn
	commit string
}

func (l limits) drop(ctx context.Context, database *store.Store, commit string) (done outcome, err error) {
	if stands, err := standing(ctx, database.Pool); err != nil || stands == gone {
		return outcome{}, err
	}
	if err := servesAlone(ctx, database.Pool, commit); err != nil {
		return outcome{}, err
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		return outcome{}, failed("take a connection", err)
	}
	lock := advisorystore.LockMessageDrop()
	if held, err := lock.Try(ctx, conn); err != nil {
		err = duty.CloseSession(conn.Conn(), failed("take the drop's lock", err))
		conn.Release()
		return outcome{}, err
	} else if !held {
		conn.Release()
		return outcome{}, ErrElsewhere
	}
	defer func() {
		if freeErr := duty.FreeSessionUnlock(conn, lock.Unlock()); freeErr != nil {
			err = errors.Join(err, failed("free the drop's lock", freeErr))
		}
	}()
	d := dropping{limits: l, conn: conn, commit: commit}
	stands, err := standing(ctx, conn)
	if err != nil {
		return outcome{}, err
	}
	switch stands {
	case gone:
		return outcome{}, nil
	case takenOut:
		return outcome{}, errTakenOut
	case whole:
		if done, err = d.compareAndDrop(ctx); err != nil {
			return done, err
		}
	}
	return done, d.validate(ctx)
}

type state int

const (
	gone state = iota
	unvalidated
	whole
	takenOut
)

func standing(ctx context.Context, q store.Queryer) (state, error) {
	var tables, held, unseen bool
	if err := q.QueryRow(ctx, fmt.Sprintf(stateOfTables, validateSQL)).Scan(&tables, &held, &unseen); err != nil {
		return gone, failed("read whether the message tables stand", err)
	}
	switch {
	case !tables && unseen:
		return unvalidated, nil
	case !tables:
		return gone, nil
	case held:
		return whole, nil
	}
	var stored bool
	if err := q.QueryRow(ctx, `select exists (select from public.messages)`).Scan(&stored); err != nil {
		return gone, failed("read whether a message is stored", err)
	}
	if stored {
		return takenOut, nil
	}
	return whole, nil
}

func servesAlone(ctx context.Context, q store.Queryer, commit string) error {
	alone, err := processes.EveryLiveServes(ctx, q, commit)
	if err != nil {
		return failed("read which builds serve", err)
	}
	if !alone {
		return ErrOlderBuild
	}
	return nil
}

func (d dropping) compareAndDrop(ctx context.Context) (done outcome, err error) {
	if err := d.transaction(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := bound(ctx, tx, d.try); err != nil {
			return err
		}
		done.compared, err = compare(ctx, tx)
		return err
	}); err != nil {
		return done, err
	}
	if err := d.free(ctx); err != nil {
		return done, err
	}
	until := time.Now().Add(d.try)
	err = d.transaction(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		for _, table := range tables {
			if err := boundUntil(ctx, tx, until); err != nil {
				return err
			}
			if err := store.ExecLockWait(ctx, tx, "lock table public."+table+" in access exclusive mode"); err != nil {
				return heldOr(ctx, "lock "+table, err)
			}
		}
		if err := servesAlone(ctx, tx, d.commit); err != nil {
			return err
		}
		if err := boundUntil(ctx, tx, until); err != nil {
			return err
		}
		if done.compared, err = compare(ctx, tx); err != nil {
			return err
		}
		objects, err := named(ctx, tx)
		if err != nil {
			return failed("read what names a message table", err)
		}
		if left := slices.DeleteFunc(objects, catalogObject.goes); len(left) != 0 {
			return fmt.Errorf("%w: %s", ErrNamed, strings.Join(sorted(left), ", "))
		}
		for statement := range strings.SplitSeq(deleteMessageRows, ";") {
			if err := boundUntil(ctx, tx, until); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, statement); err != nil {
				return heldOr(ctx, "delete the rows that name only a message", err)
			}
		}
		return d.rounds(ctx, until, "drop the message tables", func() error { return d.dropWithin(ctx, tx) })
	})
	done.dropped = err == nil
	return done, err
}

func compare(ctx context.Context, tx pgx.Tx) (Comparison, error) {
	compared, err := Compare(ctx, tx)
	if err != nil {
		const comparison = "compare the messages with their comments"
		if store.ReadSQLState(err).PgError() == nil {
			return compared, fmt.Errorf(comparison+": %w", err)
		}
		return compared, failed(comparison, err)
	}
	if len(compared.Differences) == 0 {
		return compared, nil
	}
	differ := make([]string, len(compared.Differences))
	for index, difference := range compared.Differences {
		differ[index] = difference.Message + " (" + difference.Reason + ")"
	}
	return compared, fmt.Errorf("%w: %s", ErrDiffers, strings.Join(differ, ", "))
}

func (d dropping) free(ctx context.Context) error {
	statements, err := d.statements(ctx, "read what ties a table to a message table", freeSQL)
	if err != nil {
		return err
	}
	until := time.Now().Add(d.try)
	for _, statement := range statements {
		if err := d.rounds(ctx, until, statement, func() error {
			return d.transaction(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
				return d.within(ctx, tx, statement, statement)
			})
		}); err != nil {
			return err
		}
	}
	return nil
}

// dropWithin takes every table that a request uses and runs drop.sql in one statement, so one limit holds for the waits and the
// work together. Where it ends the statement, or the process stands still with the locks, all of them go.
func (d dropping) dropWithin(ctx context.Context, tx pgx.Tx) error {
	point, err := tx.Begin(ctx)
	if err != nil {
		return failed("set a savepoint", err)
	}
	defer func() { _ = point.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := point.Exec(ctx, "set local idle_in_transaction_session_timeout = "+milliseconds(d.rest)); err != nil {
		return failed("bound an idle transaction", err)
	}
	if err := d.within(ctx, point, "drop the message tables", "do $drop$ begin lock table public."+strings.Join(append([]string{"key_fill_control"}, holders...), ", public.")+
		" in access exclusive mode;\n"+dropSQL+"end $drop$"); err != nil {
		return err
	}
	if err := point.Commit(ctx); err != nil {
		return failed("release the savepoint", err)
	}
	return nil
}

func (d dropping) within(ctx context.Context, tx pgx.Tx, name, statement string) error {
	batch := &pgx.Batch{}
	restore := store.QueueStatementTimeout(batch, d.locks)
	batch.Queue(statement)
	restore()
	err := tx.SendBatch(ctx, batch).Close()
	if err == nil {
		return nil
	}
	if waited(ctx, err) {
		return store.ErrLockBound
	}
	return failed(name, err)
}

// rounds runs work until it has its locks. Each round that reaches its limit has given all of its locks back.
func (d dropping) rounds(ctx context.Context, until time.Time, name string, work func() error) error {
	for first := true; ; first = false {
		err := work()
		if !errors.Is(err, store.ErrLockBound) {
			return err
		}
		if !time.Now().Add(d.rest).Before(until) {
			return ErrHeld
		}
		if first {
			slog.Info("dispatch: the drop of the message tables met its limit, gave its locks back and tries again", "statement", name, "limit", d.locks.String(), "rest", d.rest.String())
		}
		if err := clock.Real().Sleep(ctx, d.rest); err != nil {
			return err
		}
	}
}

func (d dropping) validate(ctx context.Context) error {
	statements, err := d.statements(ctx, "read which checks have not been validated", validateSQL)
	if err != nil {
		return err
	}
	for _, statement := range statements {
		if err := d.transaction(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
			if err := bound(ctx, tx, d.try); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, statement); err != nil {
				return heldOr(ctx, statement, err)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func (d dropping) statements(ctx context.Context, name, query string) ([]string, error) {
	rows, err := d.conn.Query(ctx, query)
	if err != nil {
		return nil, failed(name, err)
	}
	statements, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, failed(name, err)
	}
	return statements, nil
}

func (d dropping) transaction(ctx context.Context, options pgx.TxOptions, work func(pgx.Tx) error) error {
	tx, err := d.conn.BeginTx(ctx, options)
	if err != nil {
		return failed("begin", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `set local row_security = off`); err != nil {
		return failed("set row_security off", err)
	}
	if err := work(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return failed("commit", err)
	}
	return nil
}

func boundUntil(ctx context.Context, tx pgx.Tx, until time.Time) error {
	left := time.Until(until)
	if left <= 0 {
		return ErrHeld
	}
	return bound(ctx, tx, left)
}

func bound(ctx context.Context, tx pgx.Tx, limit time.Duration) error {
	if _, err := tx.Exec(ctx, "set local lock_timeout = "+milliseconds(limit)+"; set local statement_timeout = "+milliseconds(limit), pgx.QueryExecModeSimpleProtocol); err != nil {
		return failed("bound a statement", err)
	}
	return nil
}

func milliseconds(d time.Duration) string { return strconv.FormatInt(store.AtLeastMilliseconds(d), 10) }

func waited(ctx context.Context, err error) bool {
	return store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable, pgerrcode.DeadlockDetected) || store.ReadCancellation(ctx, err) == store.TimedOut
}

func heldOr(ctx context.Context, name string, err error) error {
	if waited(ctx, err) {
		return ErrHeld
	}
	return failed(name, err)
}

type failure struct {
	statement string
	cause     error
}

// failed names the statement and the SQLSTATE of err, and leaves its message out: PostgreSQL can quote a row there, and a row
// holds the words of a post.
func failed(statement string, err error) error {
	if known := (*failure)(nil); errors.As(err, &known) {
		return err
	}
	return &failure{statement, err}
}

func (f *failure) Error() string {
	if fault := store.ReadSQLState(f.cause).PgError(); fault != nil {
		return f.statement + ": SQLSTATE " + fault.Code
	}
	for _, known := range []error{context.Canceled, context.DeadlineExceeded, pgx.ErrTxClosed, duty.ErrSessionClosed} {
		if errors.Is(f.cause, known) {
			return f.statement + ": " + known.Error()
		}
	}
	return fmt.Sprintf("%s: %T", f.statement, f.cause)
}

func (f *failure) Unwrap() error {
	return f.cause
}
