package store

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// RoleStatementTimeout is the default statement_timeout that migration
// 20261202205755_role_statement_timeout gives the role it runs as, the server's role, in the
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

// LiftDefaultStatementTimeout is the set_config, transaction-local, that a lock wait sends before
// its lock (QueueLiftDefaultStatementTimeout): where the statement_timeout in force is the
// session's default - on every session of the server's role, the role's (RoleStatementTimeout) -
// it lifts it, for a lock whose holder can rightly hold it longer than that default, where a cut
// wait fails what waited; where the transaction set a bound of its own, it sets that bound again,
// so the wait runs under it. It reads which in the same statement: the bound in force is the
// session's default where pg_settings holds it equal to its reset_val, so a transaction that set
// its bound to the session's default reads as one that set none.
const LiftDefaultStatementTimeout = `select set_config('statement_timeout', case when setting = reset_val then '0' else setting end, true) from pg_settings where name = 'statement_timeout'`

// statementTimeoutBefore is a setting of the transaction's own, a placeholder no server parameter
// holds, in which SaveStatementTimeout keeps the statement_timeout in force before the statement
// a bound of its own is set for, and from which RestoreStatementTimeout sets it again.
const statementTimeoutBefore = "dispatch.statement_timeout_before"

const (
	// SaveStatementTimeout keeps the statement_timeout in force in statementTimeoutBefore,
	// transaction-local, for RestoreStatementTimeout (QueueStatementTimeout).
	SaveStatementTimeout = `select set_config('` + statementTimeoutBefore + `', current_setting('statement_timeout'), true)`
	// RestoreStatementTimeout sets the statement_timeout SaveStatementTimeout kept,
	// transaction-local.
	RestoreStatementTimeout = `select set_config('statement_timeout', current_setting('` + statementTimeoutBefore + `'), true)`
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

// QueueLiftDefaultStatementTimeout is QueueStatementTimeout for a lock wait: for the statement b
// queues next alone, it lifts the statement_timeout where that is the session's default and keeps
// a bound the transaction set of its own (LiftDefaultStatementTimeout).
func QueueLiftDefaultStatementTimeout(b *pgx.Batch) (restore func()) {
	return queueAround(func(sql string) { b.Queue(sql) }, LiftDefaultStatementTimeout)
}

// LockWaiter is what ExecLockWait runs on: a transaction, a savepoint of one, or a connection.
type LockWaiter interface {
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// ExecLockWait runs sql with args on q, a statement whose only work is to take a lock, with the
// session's default statement_timeout lifted for that statement alone
// (QueueLiftDefaultStatementTimeout), the three in one round trip. The lock's holder may rightly
// hold it past the role's default (RoleStatementTimeout) - a block-index pass over a large
// document holds its owner's lock for tens of seconds - and a wait that default cut would fail a
// write that succeeds once the holder lets go. A wait spends no database time, and the holder's
// own statements keep their bounds. A transaction that set a bound of its own keeps it for the
// wait, which that bound ends with SQLSTATE 57014 as it ends any of the transaction's statements.
// The wait still ends with ctx, whose end cancels the statement, and under any lock_timeout in
// force. The statements after it in q's transaction run under the statement_timeout in force
// before it.
func ExecLockWait(ctx context.Context, q LockWaiter, sql string, args ...any) error {
	batch := &pgx.Batch{}
	QueueLockWait(batch, "", sql, args...)
	return q.SendBatch(ctx, batch).Close()
}

// QueueLockWait queues on b, as QueueExec does, sql with args, a statement whose only work is to
// take a lock, with the session's default statement_timeout lifted for that statement alone
// (ExecLockWait): the statements b queues after it run under the bound in force before it. what
// names the statement in its failure, which an empty what leaves as Postgres answered it.
func QueueLockWait(b *pgx.Batch, what, sql string, args ...any) {
	restore := QueueLiftDefaultStatementTimeout(b)
	if what == "" {
		b.Queue(sql, args...)
	} else {
		QueueExec(b, what, sql, args...)
	}
	restore()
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
// names the statement in its failure, which an empty what leaves as Postgres answered it. It
// answers the lock's Queued.
func (b *WriteBatch) QueueLockWait(what, sql string, args ...any) Queued {
	queue := func(sql string) { b.Queue("lift a lock wait's default statement_timeout", sql) }
	restore := queueAround(queue, LiftDefaultStatementTimeout)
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

// readBeforeBound reads, from results, the answers of the two statements queueAround queues ahead
// of the statement it holds to a bound, the save and the setting, for a caller that reads a
// batch's answers in order.
func readBeforeBound(results pgx.BatchResults) error {
	for range 2 {
		if _, err := results.Exec(); err != nil {
			return err
		}
	}
	return nil
}
