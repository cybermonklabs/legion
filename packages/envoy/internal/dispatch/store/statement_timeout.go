package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// RoleStatementTimeout is the default statement_timeout that migration
// 20261224031500_role_statement_timeout gives the role it runs as, the server's role, in the
// database it runs in (alter role … in database … set), so that every session of that role there,
// of every process, starts with it, except a connection that sends its own at startup (the display
// tree fill's pool and dispatch-seed's): a statement that runs or waits past it is ended with
// SQLSTATE 57014 and fails its caller, unless its transaction or session sets a bound of its own
// or clears it (StatementTimeoutSetting), its migration declares one (-- pgmigrate:statement-timeout),
// or it is a lock-only wait that a lock-wait helper sends (ExecLockWait). A concurrent index build
// clears its session's bound. The migration writes the value in its own text, which cannot read
// this constant, and TestTheServersRoleStartsEverySessionAtAThirtySecondStatementTimeout holds the
// two equal.
// storetest gives each database it makes the same default, since a copy of a database keeps none
// of its role settings, so each test that takes its store there runs under production's bound.
const RoleStatementTimeout = 30 * time.Second

func StatementTimeout(d time.Duration) time.Duration {
	return time.Duration(max(d.Milliseconds(), 1)) * time.Millisecond
}

func AtLeastMilliseconds(d time.Duration) int64 {
	return int64((d + time.Millisecond - 1) / time.Millisecond)
}

func StatementTimeoutSetting(d time.Duration) string {
	return "set local statement_timeout = " + strconv.FormatInt(StatementTimeout(d).Milliseconds(), 10)
}

// StatementTimeoutConfig is StatementTimeoutSetting as set_config writes it, transaction-local as
// `set local` is. It is the form a pipeline sends: a pipeline that opens no transaction block runs
// its statements in one implicit transaction, where `set local` takes effect but draws Postgres's
// warning on every run (SET LOCAL can only be used in transaction blocks), and set_config does not.
func StatementTimeoutConfig(d time.Duration) string {
	return "select pg_catalog.set_config('statement_timeout', '" + strconv.FormatInt(StatementTimeout(d).Milliseconds(), 10) + "', true)"
}

// ReadOnlyConfig is the set_config that makes the transaction it runs in read-only,
// transaction-local as `set transaction read only` is. Postgres takes a move to read-only at any
// point of a transaction, the implicit one of a pipeline included.
const ReadOnlyConfig = `select pg_catalog.set_config('transaction_read_only', 'on', true)`

// QueueBoundedRead queues on b, ahead of the read the caller queues next, the statements that make
// the transaction b is sent in read-only (ReadOnlyConfig) and bound its later statements to a
// statement_timeout of d (StatementTimeoutConfig). Sent on a pool's connection, b runs in one
// implicit transaction of its own, which ends with it: a read that ran bare on the pool gets a
// read-only transaction of its own under its bound in the one round trip it cost alone, and the
// pooled connection carries neither setting further.
func QueueBoundedRead(b *pgx.Batch, d time.Duration) {
	b.Queue(ReadOnlyConfig)
	b.Queue(StatementTimeoutConfig(d))
}

// ErrLockBound ends a transaction whose locks together took longer than it may wait for them
// (PastLockBound).
var ErrLockBound = errors.New("the time for all its locks together has passed")

// PastLockBound is err, an ErrLockBound where the statement_timeout that bounded the locks ended the
// statement.
func PastLockBound(ctx context.Context, err error) error {
	if ReadCancellation(ctx, err) != TimedOut {
		return err
	}
	return fmt.Errorf("%w: %w", ErrLockBound, err)
}

// BackgroundLockBound is how long a transaction of background work may wait for all its locks
// together, since a write to a row it has locked waits for the rest of them too. The server ends
// the transaction there (ErrLockBound).
const BackgroundLockBound = 500 * time.Millisecond

const (
	lockBoundBatchLockTimeout = "500ms"
	lockBoundBatchPatience    = time.Minute
	lockBoundBatchPause       = 20 * time.Millisecond
	lockBoundBatchPauseMax    = time.Second
)

// InLockBoundBatch runs batch in a transaction that it commits. A wait for a lock past half a
// second, a deadlock, or ErrLockBound from batch gives back every lock the transaction holds and
// runs batch again in a new one, for a minute at most. batch takes its locks within
// BackgroundLockBound. of names what the batch is a part of, for the log and the error.
func InLockBoundBatch(ctx context.Context, pool *Pool, of string, batch func(tx pgx.Tx) error) error {
	return retryLockBoundBatch(ctx, of, func() error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, lockBoundBatchLockTimeout); err != nil {
			return fmt.Errorf("bound the lock waits of a batch of %s: %w", of, err)
		}
		if err := batch(tx); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
}

func retryLockBoundBatch(ctx context.Context, of string, try func() error) error {
	began, pause := time.Now(), lockBoundBatchPause
	for attempt := 1; ; attempt++ {
		err := try()
		if err == nil {
			return nil
		}
		state := ReadSQLState(err)
		if !errors.Is(err, ErrLockBound) && !state.Is(pgerrcode.LockNotAvailable) && !state.Is(pgerrcode.DeadlockDetected) {
			return err
		}
		if stood := time.Since(began); stood >= lockBoundBatchPatience {
			return fmt.Errorf("a batch of %s met a held lock or ran past half a second %d times in %s: %w", of, attempt, stood.Round(time.Second), err)
		}
		slog.Info("dispatch: a batch met a held lock or ran past half a second; it runs again", "of", of, "error", err, "attempt", attempt, "pause", pause)
		if err := clock.Real().Sleep(ctx, pause); err != nil {
			return err
		}
		pause = min(2*pause, lockBoundBatchPauseMax)
	}
}

const defaultStatementTimeout = advisorystore.DefaultStatementTimeout

// RecordDefaultStatementTimeoutQuery keeps the statement_timeout in force in
// defaultStatementTimeout, session-level (set_config(…, false)), as current_setting shows it. A
// test that counts what a request sends on the wire (storetest.SentStore) sees it as the first
// statement of each connection a pool opens (storetest.SentStatement.ConnectionFirst), whichever
// request opens it, and leaves that one out of the request's count.
const RecordDefaultStatementTimeoutQuery = `select pg_catalog.set_config('` + defaultStatementTimeout + `', pg_catalog.current_setting('statement_timeout'), false)`

func recordDefaultStatementTimeout(ctx context.Context, conn *pgconn.PgConn) error {
	if _, err := conn.Exec(ctx, RecordDefaultStatementTimeoutQuery).ReadAll(); err != nil {
		return fmt.Errorf("record the session's default statement_timeout: %w", err)
	}
	return nil
}

// LiftDefaultStatementTimeout is the set_config, transaction-local, that a lock wait sends before
// its lock (queueLiftDefaultStatementTimeout): it lifts the statement_timeout in force where that
// is the session's default, and sets a bound the transaction or the session set of its own again.
// It is the registry's lift (advisorystore.LiftDefaultStatementTimeout). A take that waits in a
// timed batch sends the same set_config with the server's clock beside it.
//
// Queue it by itself, with no restore after it, only on a connection that holds no transaction: in a
// transaction the lift can last until the transaction ends.
const LiftDefaultStatementTimeout = advisorystore.LiftDefaultStatementTimeout

const (
	// SaveStatementTimeout keeps the statement_timeout in force in a setting of the transaction's
	// own, transaction-local, for RestoreStatementTimeout (QueueStatementTimeout): the registry's
	// save (advisorystore.SaveStatementTimeout).
	SaveStatementTimeout = advisorystore.SaveStatementTimeout
	// RestoreStatementTimeout sets the statement_timeout SaveStatementTimeout kept,
	// transaction-local: the registry's restore (advisorystore.RestoreStatementTimeout).
	RestoreStatementTimeout = advisorystore.RestoreStatementTimeout
)

// QueueStatementTimeout queues on b the statements that hold the statement b queues next to a
// statement_timeout of d, and answers restore, which the caller calls once that statement is
// queued: it queues the statement that gives the statements after it the statement_timeout in
// force before. Postgres arms a statement's statement_timeout as the statement starts, from the
// setting then, so the bound is set by a statement of its own before the one it bounds and holds
// for it alone. The statements run in the transaction b is sent in: the caller's, whose other
// statements keep the bound they had, or the implicit transaction of a pipeline sent on a pool's
// connection, which ends at the pipeline's end. Every setting is transaction-local
// (set_config(…, true)), so no pooled connection carries one out of its transaction, and the one
// in force before is kept in a setting of the transaction's own (SaveStatementTimeout) and set
// again from there (RestoreStatementTimeout), since b's statements are sent before any of them
// answers. In a pipeline the three cost no round trip. They do not nest: nothing queued between
// a save and its restore queues another save.
func QueueStatementTimeout(b *pgx.Batch, d time.Duration) (restore func()) {
	return queueAround(func(sql string) { b.Queue(sql) }, StatementTimeoutConfig(d))
}

func queueLiftDefaultStatementTimeout(b *pgx.Batch) (restore func()) {
	return queueAround(func(sql string) { b.Queue(sql) }, LiftDefaultStatementTimeout)
}

// ExecLockWait runs sql with args in tx, a statement whose only work is to take a lock, with the
// session's default statement_timeout lifted for that statement alone
// (queueLiftDefaultStatementTimeout). Known relation-free SQL, which has one of the first two forms
// that ExecSessionLockWait takes, needs one round trip; other SQL needs two where its part began
// without a lift (SendBatch). The save (SaveStatementTimeout) and lift
// (LiftDefaultStatementTimeout) then run before its prepare. Both restore the saved bound
// (RestoreStatementTimeout) after sql runs. A lock keeps the function names that earlier builds
// write, such as hashtext with no schema: search_path resolves them, so the same call pinned to
// pg_catalog can take another key while two builds run. The lock's holder may
// rightly hold it past the role's default (RoleStatementTimeout) - a statement that writes a whole
// document version has a longer bound of its own - and a wait that default cut would fail a
// write that succeeds once the holder lets go. The holder's own statements keep their bounds. A
// transaction that set a bound of its own keeps it for the wait, which that bound ends with
// SQLSTATE 57014 as it ends any of the transaction's statements. The wait still ends with ctx,
// whose end cancels the statement, and under any lock_timeout in force. The statements after it in
// tx run under the statement_timeout in force before it.
//
// In a transaction, send a statement whose only work is to take a lock through a lock-wait helper
// such as `ExecLockWait` or `QueueLockWait`, unless a `lock_timeout` of its own bounds it.
// An advisory lock whose key has a row in the registry goes through its take in `advisorystore`
// instead, on a transaction and on a session alike, except the callers that still take through
// store's helpers until they move to the registry: the take lifts the default by itself.
// Send any other lock of a session, on a connection that holds no transaction, through
// `ExecSessionLockWait`.
// The move of the delivery changes (`DrainPending` in `internal/dispatch/delivery`) queues its lock
// wait itself, in a pipeline that runs outside a transaction block and whose lock ends with it:
// `SaveStatementTimeout`, `LiftDefaultStatementTimeout`, the statement of the registry's take
// (`Take.SQL`) and `RestoreStatementTimeout`, and then the move, which so runs under the bound that
// was in force before the wait.
// Queue a lock wait that way only where no statement of the pipeline names a table, because pgx
// prepares them all before the lift runs, and the prepare of a statement that names a table can
// wait for that table's lock.
// No lint finds a new lock wait that misses this rule, so a review has to.
func ExecLockWait(ctx context.Context, tx pgx.Tx, sql string, args ...any) error {
	_, err := ExecLockWaitTag(ctx, tx, sql, args...)
	return err
}

// ExecLockWaitTag is ExecLockWait answering the lock's command tag, for a caller that reads how
// many rows the lock took (RowsAffected), with the same part rule.
func ExecLockWaitTag(ctx context.Context, tx pgx.Tx, sql string, args ...any) (pgconn.CommandTag, error) {
	batch := &LockBatch{}
	var tag pgconn.CommandTag
	QueueLockWait(batch, "", sql, args...).Exec(func(answered pgconn.CommandTag) error {
		tag = answered
		return nil
	})
	if err := SendBatch(ctx, tx, batch); err != nil {
		return pgconn.CommandTag{}, err
	}
	return tag, nil
}

// LockBatch is a batch that queues lock waits (QueueLockWait) beside other statements. Its only
// send is SendBatch, which splits before a lock's prepare where the part began without a lift
// and its SQL is not known to be relation-free. pgx prepares a part before running any of it.
type LockBatch struct {
	batch pgx.Batch
	locks advisorystore.Batch
}

// Queue queues sql with args on b, as pgx.Batch.Queue does.
func (b *LockBatch) Queue(sql string, args ...any) *pgx.QueuedQuery {
	return b.batch.Queue(sql, args...)
}

// QueueExec queues sql with args on b, as QueueExec queues it on a pgx.Batch.
func (b *LockBatch) QueueExec(what, sql string, args ...any) {
	QueueExec(&b.batch, what, sql, args...)
}

// QueueKeys queues on b the lock registry's statement s over keys of takes of one row, or of the
// three owner rows together (advisorystore.TryKeys, advisorystore.WaitKeys), and answers what it
// takes, which its callback fills as SendBatch reads it, before the callback of the statement b
// queues after it: a read that the keys guard reads the answer in its own callback. A callback
// queued before s that fails on the client after it read its result cleanly, such as one that
// answers pgx.ErrNoRows, does not keep s from being read, as it does not keep the registry's own
// takes (advisorystore.Batch.Send), and SendBatch answers the first failure, s's own where s failed
// first; the answer's Err is then s's own. The registry sends one probe statement of its own right
// before s, in the same pipeline, so in the same round trip save where pgx first prepares the probe
// on its own; as advisorystore.Batch.QueueKeys says, the answer's Err is advisorystore.ErrNotRun
// where the registry knows s holds no key, and advisorystore.ErrNotRead, after which the
// transaction must roll back, where the registry cannot read s's answer and cannot tell that s did
// not run. A wait, and the probe before it, run under the statement_timeout in force, which the
// caller sets around it (QueueStatementTimeout, or a lift and its restore). Where that bound ends
// during the probe and no callback queued before s met a failure, the answer's Err is
// advisorystore.ErrNotRun and SendBatch answers the SQLSTATE 57014; behind a callback that met one,
// such as pgx.ErrNoRows, the answer's Err is advisorystore.ErrNotRead and SendBatch answers the
// first failure, that callback's own where it answered it.
// Where SendBatch's context ends before s answers, in s's part or an earlier one, the registry
// counts s as cancelled.
func (b *LockBatch) QueueKeys(s advisorystore.KeyStatement) *advisorystore.KeyAnswer {
	return b.locks.QueueKeys(&b.batch, s)
}

// QueueReadAsOwner queues the reads that queue puts on b to run as the tables' owner, as the function QueueReadAsOwner does.
func (b *LockBatch) QueueReadAsOwner(ctx context.Context, tx pgx.Tx, rule OwnerRule, queue func(*pgx.Batch)) error {
	return QueueReadAsOwner(ctx, tx, &b.batch, rule, queue)
}

// QueueLockWait queues on b, as QueueExec does, sql with args, a statement whose only work is to
// take a lock, with the session's default statement_timeout lifted for that statement alone
// (ExecLockWait): the statements b queues after it run under the bound in force before it. what
// names the statement in its failure, which an empty what leaves as Postgres answered it. It
// answers the lock's queued query, whose callback the caller can replace.
func QueueLockWait(b *LockBatch, what, sql string, args ...any) *pgx.QueuedQuery {
	restore := queueLiftDefaultStatementTimeout(&b.batch)
	lock := b.Queue(sql, args...)
	if what != "" {
		Queued{query: lock, what: what}.Exec(nil)
	}
	restore()
	return lock
}

// SendBatch sends b in tx in parts and closes their results in queue order, so each queued
// callback runs. A part ends after a lift only when it began without a lift in force and the
// immediately following lock is not known to be relation-free (ExecLockWait). pgx prepares every
// statement of a part before executing any of them, so a part
// that begins lifted needs no further lift end, even after a restore. Each part carries at most
// sendBound argument bytes, except for one oversized statement. A size end preserves the lift for
// the next part's prepares. An error between a lift and its restore can leave tx usable with no
// statement_timeout, so after an error the caller rolls back tx or its savepoint.
func SendBatch(ctx context.Context, tx pgx.Tx, b *LockBatch) error {
	queued := b.batch.QueuedQueries
	watchWaits(tx, queued)
	measured, bytes := -1, 0
	size := func(index int) (int, error) {
		if index != measured {
			bytes = argumentsBytes(queued[index].Arguments)
			measured = index
		}
		return bytes, nil
	}
	lifted := false
	for start := 0; start < len(queued); {
		end, nextLifted, _ := partEnd(queued, start, sendBound, size, lifted)
		if err := b.locks.Send(ctx, tx, &pgx.Batch{QueuedQueries: queued[start:end]}).Close(); err != nil {
			return err
		}
		start, lifted = end, nextLifted
	}
	return nil
}

var sessionLockExecutionOnlyStatements = [...]string{
	`select pg_advisory_lock(hashtext($1))`,
	`select pg_advisory_lock($1)`,
	`select pg_advisory_lock(` + graphQLSlotSQLKey + `)`,
}

func sessionLockExecutionOnly(sql string) bool {
	for _, allowed := range sessionLockExecutionOnlyStatements {
		if sql == allowed {
			return true
		}
	}
	return false
}

// ExecSessionLockWait runs sql with args on conn, a statement whose only work is to take a
// session-level lock, with the session's default statement_timeout lifted for it alone. conn must
// hold no transaction. It takes three forms of sql: a select of one advisory-lock call whose key
// the catalog alone decides, from literals, parameters cast to pg_catalog's text, int4, int8 or
// bool, hashtext, hashtextextended, lower, btrim and OPERATOR(pg_catalog.||), with pg_catalog.
// before each function's and type's name and no from, subquery or row name; a statement of
// public.owner_lock as this package writes it; and those of sessionLockExecutionOnlyStatements. Any
// other, and a QueryRewriter argument, is refused before anything is sent, and the session stays
// open. The forms are this narrow because preparing a statement can itself wait for a relation's
// lock, through a table reference, a composite type or the resolution of a function's name.
//
// It sends the lift and sql unprepared, in one batch that ends with one Sync, so their implicit
// transaction keeps the lift in force while sql is parsed and runs. pgx prepares the new statements
// of its own batches before the first of them runs, so there a statement whose preparation waits
// for a relation's lock would wait under the default.
//
// Where the batch fails, the server may still have granted the lock, as when a cancel races the
// grant, so ExecSessionLockWait closes conn: the session's end frees the lock, and pgxpool destroys
// a pooled connection that is closed as its caller releases it.
func ExecSessionLockWait(ctx context.Context, conn *pgx.Conn, sql string, args ...any) error {
	if status := conn.PgConn().TxStatus(); status != 'I' {
		return fmt.Errorf("a session-level lock wait needs a connection that holds no transaction, and this one's status is %q", status)
	}
	if !sessionLockExecutionOnly(sql) && mayDependOnRelation(sql) {
		return errors.New("a session-level lock wait needs a recognized lock statement")
	}
	for _, arg := range args {
		if _, rewrites := arg.(pgx.QueryRewriter); rewrites {
			return errors.New("a session-level lock wait does not accept a QueryRewriter")
		}
	}
	if err := sendSessionLockWait(ctx, conn, sql, args); err != nil {
		return duty.CloseSession(conn, err)
	}
	return nil
}

// QueueStatementTimeout is QueueStatementTimeout for a write phase's batch: the statement the
// write phase queues next runs under a statement_timeout of d, and the restore gives the
// statements after it the one in force before.
func (b *WriteBatch) QueueStatementTimeout(d time.Duration) (restore func()) {
	queue := func(sql string) { b.Queue("bound a statement's statement_timeout", sql) }
	return queueAround(queue, StatementTimeoutConfig(d))
}

// QueueLockWait queues on b, as Queue does, sql with args, a statement whose only work is to take
// a lock, with the session's default statement_timeout lifted for that statement alone
// (ExecLockWait): the statements b queues after it run under the bound in force before it. what
// names the statement in its failure, which an empty what leaves as Postgres answered it. Send
// follows SendBatch's part rule. It answers the lock's Queued.
func (b *WriteBatch) QueueLockWait(what, sql string, args ...any) Queued {
	queue := func(sql string) { b.Queue("lift a lock wait's default statement_timeout", sql) }
	restore := queueAround(queue, LiftDefaultStatementTimeout)
	lock := b.Queue(what, sql, args...)
	restore()
	return lock
}

func queueAround(queue func(sql string), set string) (restore func()) {
	queue(SaveStatementTimeout)
	queue(set)
	return func() { queue(RestoreStatementTimeout) }
}
