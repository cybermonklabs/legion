package store

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// RoleStatementTimeout is the default statement_timeout that migration
// 20261223010000_role_statement_timeout gives the role it runs as, the server's role, in the
// database it runs in (alter role … in database … set), so that every session of that role there,
// of every process, starts with it: a statement that runs or waits past it is ended with SQLSTATE
// 57014 and fails its caller, unless its transaction sets a bound of its own
// (StatementTimeoutSetting) or its migration declares one (-- pgmigrate:statement-timeout). The
// migration writes the value in its own text, which cannot read this constant, and
// TestTheServersRoleStartsEverySessionAtAThirtySecondStatementTimeout holds the two equal.
// storetest gives each database it makes the same default, since a copy of a database keeps none
// of its role settings, so each test that takes its store there runs under production's bound.
const RoleStatementTimeout = 30 * time.Second

// StatementTimeout is d as a statement_timeout holds it: whole milliseconds, never under one,
// since a statement_timeout of 0 turns the bound off. A caller that names the bound in force -
// in a message, say - names this rather than d.
func StatementTimeout(d time.Duration) time.Duration {
	return time.Duration(max(d.Milliseconds(), 1)) * time.Millisecond
}

// StatementTimeoutSetting is the `set local` that bounds each later statement of a transaction
// to d, as StatementTimeout holds it, written as a bare number of milliseconds. Not d.String():
// Go writes a minute or more as "1m0s" and less than a millisecond as "500µs", and Postgres
// refuses both for statement_timeout (invalid value for parameter "statement_timeout").
func StatementTimeoutSetting(d time.Duration) string {
	return "set local statement_timeout = " + strconv.FormatInt(StatementTimeout(d).Milliseconds(), 10)
}

// StatementTimeoutConfig is StatementTimeoutSetting as set_config writes it, transaction-local as
// `set local` is. It is the form a pipeline sends: a pipeline that opens no transaction block runs
// its statements in one implicit transaction, where `set local` takes effect but draws Postgres's
// warning on every run (SET LOCAL can only be used in transaction blocks), and set_config does not.
func StatementTimeoutConfig(d time.Duration) string {
	return "select set_config('statement_timeout', '" + strconv.FormatInt(StatementTimeout(d).Milliseconds(), 10) + "', true)"
}

// ReadOnlyConfig is the set_config that makes the transaction it runs in read-only,
// transaction-local as `set transaction read only` is. Postgres takes a move to read-only at any
// point of a transaction, the implicit one of a pipeline included.
const ReadOnlyConfig = `select set_config('transaction_read_only', 'on', true)`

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

// defaultStatementTimeout is the setting of the session's own in which each connection Dispatch
// opens on its database keeps the statement_timeout its session started with
// (recordDefaultStatementTimeout), for LiftDefaultStatementTimeout to read. It is
// advisorystore.DefaultStatementTimeout, beside the lift that reads it.
const defaultStatementTimeout = advisorystore.DefaultStatementTimeout

// RecordDefaultStatementTimeoutQuery keeps the statement_timeout in force in
// defaultStatementTimeout, session-level (set_config(…, false)), as current_setting shows it. A
// test that counts what a request sends on the wire (storetest.SentStore) sees it as the first
// statement of each connection a pool opens (storetest.SentStatement.ConnectionFirst), whichever
// request opens it, and leaves that one out of the request's count.
const RecordDefaultStatementTimeoutQuery = `select set_config('` + defaultStatementTimeout + `', current_setting('statement_timeout'), false)`

// recordDefaultStatementTimeout is the connect hook of every connection PoolConfig and ConnConfig
// configure (pgconn's AfterConnect): it records the session's default statement_timeout in
// defaultStatementTimeout, once, as the connection opens, before any statement sets a bound, for
// the connection's whole life. A session of the server's role starts at the role's default
// (RoleStatementTimeout); one opened before the role-default migration ran starts at 0 and records
// 0, which is its true default. It is pgconn's hook rather than the pool's, so it runs on every
// connection opened from a copy of the configuration (Pool.Config, a pooled connection's own
// Config), a pool whose own AfterConnect a caller replaced included, and pgx's tracers do not see
// its statement. A `discard all` or `reset all` clears the value, and nothing records it again:
// LiftDefaultStatementTimeout then reads pg_settings for that connection's later lock waits.
func recordDefaultStatementTimeout(ctx context.Context, conn *pgconn.PgConn) error {
	if _, err := conn.Exec(ctx, RecordDefaultStatementTimeoutQuery).ReadAll(); err != nil {
		return fmt.Errorf("record the session's default statement_timeout: %w", err)
	}
	return nil
}

// LiftDefaultStatementTimeout, SaveStatementTimeout and RestoreStatementTimeout are the statements
// a lock wait sends around its lock: the save of the statement_timeout in force, the lift of the
// session's default for the lock alone, which keeps a bound the transaction set of its own, and,
// after the lock, the restore of the bound saved. They are the advisory lock registry's, which
// sends them around each of its takes that waits and defines them with the whole rule
// (advisorystore's lockwait.go): one spelling, which the waits for a row's or a table's lock here
// queue too, through the registry's QueueLift (QueueLiftDefaultStatementTimeout, ExecLockWait,
// WriteBatch.QueueLockWait), and which a bounded statement's save and restore share
// (QueueStatementTimeout).
const (
	LiftDefaultStatementTimeout = advisorystore.LiftDefaultStatementTimeout
	SaveStatementTimeout        = advisorystore.SaveStatementTimeout
	RestoreStatementTimeout     = advisorystore.RestoreStatementTimeout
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

// QueueLiftDefaultStatementTimeout is QueueStatementTimeout for a lock wait: for the statements b
// queues next, up to the restore, it lifts the statement_timeout where that is the session's
// default and keeps a bound the transaction set of its own (LiftDefaultStatementTimeout), and has
// each of them that the connection b is sent on has not prepared prepared under that lift before b
// runs (advisorystore.QueueLift).
func QueueLiftDefaultStatementTimeout(b *pgx.Batch) (restore func()) {
	return advisorystore.QueueLift(b, func(sql string) { b.Queue(sql) })
}

// LockWaiter is what ExecLockWait runs on: a transaction, a savepoint of one, or a connection.
type LockWaiter interface {
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// ExecLockWait runs sql with args on q, a statement whose only work is to take a lock, with the
// session's default statement_timeout lifted for that statement alone
// (QueueLiftDefaultStatementTimeout): it sends four statements in one round trip, the save of the
// statement_timeout in force (SaveStatementTimeout), the lift (LiftDefaultStatementTimeout), sql,
// and the restore of the saved bound (RestoreStatementTimeout); a connection that has not prepared
// them first prepares them under the lift, in round trips of their own (advisorystore.QueueLift).
// The lock's holder may rightly hold it past the role's default (RoleStatementTimeout) - a
// block-index pass over a large document holds its owner's lock for tens of seconds - and a wait
// that default cut would fail a write that succeeds once the holder lets go. The holder's own
// statements keep their bounds. A transaction that set a bound of its own keeps it for the wait,
// which that bound ends with SQLSTATE 57014 as it ends any of the transaction's statements. The
// wait still ends with ctx, whose end cancels the statement, and under any lock_timeout in force.
// The statements after it in q's transaction run under the statement_timeout in force before it.
// The server's code waits through it for a row's or a table's lock: an advisory lock is a take of
// the registry's, which waits so itself (advisorystore's lockwait.go).
func ExecLockWait(ctx context.Context, q LockWaiter, sql string, args ...any) error {
	_, err := ExecLockWaitTag(ctx, q, sql, args...)
	return err
}

// ExecLockWaitTag is ExecLockWait answering the lock's command tag, for a caller that reads how
// many rows the lock took (RowsAffected), sending the save, the lift, the lock and the restore as
// ExecLockWait sends them.
func ExecLockWaitTag(ctx context.Context, q LockWaiter, sql string, args ...any) (pgconn.CommandTag, error) {
	batch := &pgx.Batch{}
	restore := QueueLiftDefaultStatementTimeout(batch)
	var tag pgconn.CommandTag
	batch.Queue(sql, args...).Exec(func(answered pgconn.CommandTag) error {
		tag = answered
		return nil
	})
	restore()
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return pgconn.CommandTag{}, err
	}
	return tag, nil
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
// (ExecLockWait), and prepared under that lift where the connection has not prepared it
// (advisorystore.QueueLift): the statements b queues after it run under the bound in force before
// it. what names the statement in its failure, which an empty what leaves as Postgres answered it.
// It answers the lock's Queued.
func (b *WriteBatch) QueueLockWait(what, sql string, args ...any) Queued {
	queue := func(sql string) { b.Queue("lift a lock wait's default statement_timeout", sql) }
	restore := advisorystore.QueueLift(&b.batch, queue)
	lock := b.Queue(what, sql, args...)
	restore()
	return lock
}

// queueAround queues SaveStatementTimeout and set through queue, and answers the function that
// queues RestoreStatementTimeout.
func queueAround(queue func(sql string), set string) (restore func()) {
	queue(SaveStatementTimeout)
	queue(set)
	return func() { queue(RestoreStatementTimeout) }
}

// readBeforeBound reads, from results, the answers of the two statements queued ahead of the
// statement they hold to a bound, the save and the setting (queueAround, advisorystore.QueueLift),
// for a caller that reads a batch's answers in order.
func readBeforeBound(results pgx.BatchResults) error {
	for range 2 {
		if _, err := results.Exec(); err != nil {
			return err
		}
	}
	return nil
}
