package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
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

const ServerTransactionBound = 5 * time.Second

// LimitTransactionToDeadlineQuery gives the transaction and each statement and lock wait the caller's remaining time.
const LimitTransactionToDeadlineQuery = `select set_config('transaction_timeout', $1, true), set_config('statement_timeout', $1, true), set_config('lock_timeout', $1, true)`

// LimitTransactionToDeadline lets PostgreSQL end a transaction even if the client cannot cancel it.
func LimitTransactionToDeadline(ctx context.Context, tx pgx.Tx) error {
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil
	}
	left := max(time.Until(deadline), time.Millisecond)
	limit := strconv.FormatInt(int64((left+time.Millisecond-1)/time.Millisecond), 10) + "ms"
	_, err := tx.Exec(ctx, LimitTransactionToDeadlineQuery, limit)
	return err
}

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

const defaultStatementTimeout = "dispatch.default_statement_timeout"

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
// its lock (queueLiftDefaultStatementTimeout): where the statement_timeout in force is the
// session's default - the role's (RoleStatementTimeout), or the one that the connection sent at
// startup - it lifts it, for a lock whose holder can rightly hold it longer than that default,
// where a cut wait fails what waited; where the transaction set a bound of its own, it sets that
// bound again, so the wait runs under it. It reads which in the same statement: the bound in force
// is the session's default where it equals the default the connection recorded as it opened
// (defaultStatementTimeout), both as current_setting shows them, so a transaction that set its
// bound to the session's default reads as one that set none. Where the connection holds no
// recorded default - a `discard all` or `reset all` cleared it, and it reads empty, or nothing
// recorded it, and it reads NULL - it reads pg_settings for that statement alone, and compares the
// setting with its reset_val, both in the catalog's milliseconds. Postgres plans that read as an
// InitPlan, which runs only when the fallback reads it, so a lock wait on a connection that
// recorded its default reads no pg_settings.
//
// Queue it by itself, with no restore after it, only on a connection that holds no transaction: in a
// transaction the lift can last until the transaction ends.
const LiftDefaultStatementTimeout = `select pg_catalog.set_config('statement_timeout', ` +
	`case when coalesce(pg_catalog.current_setting('` + defaultStatementTimeout + `', true), '') OPERATOR(pg_catalog.<>) '' ` +
	`then case when pg_catalog.current_setting('statement_timeout') OPERATOR(pg_catalog.=) pg_catalog.current_setting('` + defaultStatementTimeout + `', true) ` +
	`then '0' else pg_catalog.current_setting('statement_timeout') end ` +
	`else (select case when setting OPERATOR(pg_catalog.=) reset_val then '0' else setting end ` +
	`from pg_catalog.pg_settings where name OPERATOR(pg_catalog.=) 'statement_timeout') end, true)`

const statementTimeoutBefore = "dispatch.statement_timeout_before"

const (
	// SaveStatementTimeout keeps the statement_timeout in force in statementTimeoutBefore,
	// transaction-local, for RestoreStatementTimeout (QueueStatementTimeout).
	SaveStatementTimeout = `select pg_catalog.set_config('` + statementTimeoutBefore + `', pg_catalog.current_setting('statement_timeout'), true)`
	// RestoreStatementTimeout sets the statement_timeout SaveStatementTimeout kept,
	// transaction-local.
	RestoreStatementTimeout = `select pg_catalog.set_config('statement_timeout', pg_catalog.current_setting('` + statementTimeoutBefore + `'), true)`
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
// rightly hold it past the role's default (RoleStatementTimeout) - a block-index pass over a large
// document holds its owner's lock for tens of seconds - and a wait that default cut would fail a
// write that succeeds once the holder lets go. The holder's own statements keep their bounds. A
// transaction that set a bound of its own keeps it for the wait, which that bound ends with
// SQLSTATE 57014 as it ends any of the transaction's statements. The wait still ends with ctx,
// whose end cancels the statement, and under any lock_timeout in force. The statements after it in
// tx run under the statement_timeout in force before it.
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
}

// Queue queues sql with args on b, as pgx.Batch.Queue does.
func (b *LockBatch) Queue(sql string, args ...any) *pgx.QueuedQuery {
	return b.batch.Queue(sql, args...)
}

// QueueExec queues sql with args on b, as QueueExec queues it on a pgx.Batch.
func (b *LockBatch) QueueExec(what, sql string, args ...any) {
	QueueExec(&b.batch, what, sql, args...)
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
	for _, query := range queued {
		watchWait(tx, query.SQL)
	}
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
		if err := tx.SendBatch(ctx, &pgx.Batch{QueuedQueries: queued[start:end]}).Close(); err != nil {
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
		return closeSession(conn, err)
	}
	return nil
}

// TrySessionLock runs sql with args on conn, a select of pg_try_advisory_lock, and answers whether
// it took the lock. Where sql fails it closes conn's session, as ExecSessionLockWait does.
func TrySessionLock(ctx context.Context, conn *pgx.Conn, sql string, args ...any) (bool, error) {
	var locked bool
	if err := conn.QueryRow(ctx, sql, args...).Scan(&locked); err != nil {
		return false, closeSession(conn, err)
	}
	return locked, nil
}

func closeSession(conn *pgx.Conn, err error) error {
	cleanup, cancel := duty.LeaseCall()
	defer cancel()
	return errors.Join(err, conn.Close(cleanup))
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
