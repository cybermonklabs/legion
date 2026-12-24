package advisorystore

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// A take that waits for its lock goes out between two statements of its own, in the take's round
// trip: one before it that lifts the session's default statement_timeout for it alone
// (LiftDefaultStatementTimeout), behind the one that keeps the statement_timeout in force
// (SaveStatementTimeout), and one after it that gives the statements after it that statement_timeout
// back (RestoreStatementTimeout). Postgres arms a statement's statement_timeout as the statement
// starts, from the setting then, so each setting is a statement of its own. The lock's holder may
// rightly hold it past the default every session of the server's role starts with
// (store.RoleStatementTimeout) - a block-index pass over a large document holds its owner's lock for
// tens of seconds - and a wait that default cut would fail a write that succeeds once the holder
// lets go. A wait spends no database time, and the holder's own statements keep their bounds. A
// transaction that set a bound of its own keeps it for the wait, which that bound ends with SQLSTATE
// 57014 as it ends any of the transaction's statements. The wait still ends with its context, whose
// end cancels the statement, and under any lock_timeout in force. Every setting is
// transaction-local (set_config(…, true)), so none outlives the transaction the statements run in:
// the caller's, or the implicit one of a batch sent on a connection that holds none, which ends with
// the batch.
//
// The wait's statements are prepared under the lift too. pgx sends a batch in its connection's
// exec mode, which on a Dispatch pool caches statements: before any statement of the batch runs, it
// prepares each one the connection has not prepared, in a round trip of its own, under the
// statement_timeout in force then - the session's default, since no lift has run yet. Parse
// analysis takes an access share lock on each table a statement names, so a prepare queues behind a
// table lock as its statement would, and that default would cut the wait before the lift ran. So
// the save carries a rewriter (liftedPrepare) that pgx calls with the connection that sends the
// batch, before it prepares anything: it prepares there, under the lift, each statement of the
// wait that connection has not prepared, and the batch prepares none of them
// (prepareUnderLift).
//
// These statements are the one spelling of that policy: the store's waits for a row's or a table's
// lock (store.ExecLockWait, store.WriteBatch.QueueLockWait) queue the same ones around their lock
// (QueueLift). A take's batch sends the lift as liftWithClock, which answers the server's clock
// too: the take's start, as the take's own statement answers its grant (Batch.Send).

// DefaultStatementTimeout is a setting of the session's own, a placeholder no server parameter
// holds, in which each connection Dispatch opens on its database keeps the statement_timeout its
// session started with (store's connect hook records it), for LiftDefaultStatementTimeout to read.
const DefaultStatementTimeout = "dispatch.default_statement_timeout"

// LiftDefaultStatementTimeout is the set_config, transaction-local, that a lock wait sends before
// its lock: where the statement_timeout in force is the session's default - on every session of the
// server's role, the role's (store.RoleStatementTimeout) - it lifts it, for a lock whose holder can
// rightly hold it longer than that default, where a cut wait fails what waited; where the
// transaction set a bound of its own, it sets that bound again, so the wait runs under it. It reads
// which in the same statement: the bound in force is the session's default where it equals the
// default the connection recorded as it opened (DefaultStatementTimeout), both as current_setting
// shows them, so a transaction that set its bound to the session's default reads as one that set
// none. Where the connection holds no recorded default - a `discard all` or `reset all` cleared it,
// and it reads empty, or nothing recorded it, and it reads NULL - it reads pg_settings for that
// statement alone, and compares the setting with its reset_val, both in the catalog's milliseconds.
// Postgres plans that read as an InitPlan, which runs only when the fallback reads it, so a lock
// wait on a connection that recorded its default reads no pg_settings.
const LiftDefaultStatementTimeout = `select set_config('statement_timeout', ` +
	`case when coalesce(current_setting('` + DefaultStatementTimeout + `', true), '') <> '' ` +
	`then case when current_setting('statement_timeout') = current_setting('` + DefaultStatementTimeout + `', true) ` +
	`then '0' else current_setting('statement_timeout') end ` +
	`else (select case when setting = reset_val then '0' else setting end ` +
	`from pg_catalog.pg_settings where name = 'statement_timeout') end, true)`

// statementTimeoutBefore is a setting of the transaction's own, a placeholder no server parameter
// holds, in which SaveStatementTimeout keeps the statement_timeout in force before the statement
// a bound of its own is set for, and from which RestoreStatementTimeout sets it again.
const statementTimeoutBefore = "dispatch.statement_timeout_before"

const (
	// SaveStatementTimeout keeps the statement_timeout in force in statementTimeoutBefore,
	// transaction-local, for RestoreStatementTimeout.
	SaveStatementTimeout = `select set_config('` + statementTimeoutBefore + `', current_setting('statement_timeout'), true)`
	// RestoreStatementTimeout sets the statement_timeout SaveStatementTimeout kept,
	// transaction-local.
	RestoreStatementTimeout = `select set_config('statement_timeout', current_setting('` + statementTimeoutBefore + `'), true)`
)

// waits reports whether t goes out between the statements around a lock wait: its statement waits
// for its lock, in every mode but a try, and is the registry's own, not a caller's statement that
// embeds it (Embed), whose bound is the caller's.
func (t Take) waits() bool { return t.statement.Mode != Tried && !t.embedded }

// liftWithClock is LiftDefaultStatementTimeout as a take's batch sends it, the statement just
// before the take's own: its second column is the server's clock as it ran, the start of the take's
// wait (Batch.Send). The lift itself is LiftDefaultStatementTimeout's, so the policy keeps one
// spelling, and the store's own lock waits send that constant as it is.
const liftWithClock = LiftDefaultStatementTimeout + `, clock_timestamp()`

// QueueLift queues the save and the lift of a lock wait through queue, which queues one statement
// at the end of batch, and answers end, which the caller calls once it has queued the statements
// that wait: end queues the restore through queue and has the save carry the rewriter that
// prepares every statement of the wait under the lift (liftedPrepare). The store's waits for a
// row's or a table's lock queue their statements so, each through its own queue
// (store.QueueLiftDefaultStatementTimeout, store.WriteBatch.QueueLockWait), as a take's batch queues
// its own (Batch.Send).
func QueueLift(batch *pgx.Batch, queue func(sql string)) (end func()) {
	from := batch.Len()
	queue(SaveStatementTimeout)
	queue(LiftDefaultStatementTimeout)
	return func() {
		queue(RestoreStatementTimeout)
		new(liftedPrepare).arm(batch.QueuedQueries[from:])
	}
}

// liftedPrepare is the pgx.QueryRewriter that the save of a wait carries as its one argument. pgx
// calls a query's rewriter with the connection that sends it - for a batch's query, after it
// deallocates invalidated statements and before it prepares any statement of the batch - and binds
// the arguments the rewriter answers, which here are the save's own: none. The rewriter prepares
// the wait's statements on that connection under the lift (prepareUnderLift) and leaves the save as
// it was.
type liftedPrepare struct {
	statements []*pgx.QueuedQuery
	argument   [1]any
}

// arm has statements[0], the save of the wait whose statements are statements, carry w.
func (w *liftedPrepare) arm(statements []*pgx.QueuedQuery) {
	w.statements = statements
	w.argument[0] = w
	statements[0].Arguments = w.argument[:]
}

func (w *liftedPrepare) RewriteQuery(ctx context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	return sql, args, prepareUnderLift(ctx, conn, w.statements)
}

// The statements that open and end the scope a wait's statements are prepared in. They go out in
// the simple protocol, so none of them is prepared first. A transaction-local setting sent outside
// a transaction ends with the implicit transaction of its own round trip, so on a connection that
// holds no transaction the lift opens one, in which nothing is written, and the scope's end rolls
// it back. Inside the caller's transaction the lift is made in a savepoint, whose rollback gives
// the transaction back the statement_timeout in force before it, and whose release ends it; the
// save's setting (SaveStatementTimeout) stays as the caller's statements left it.
const (
	liftInTransaction = "begin; " + LiftDefaultStatementTimeout
	endTransaction    = "rollback"
	liftedSavepoint   = "dispatch_lifted_prepare"
	liftInSavepoint   = "savepoint " + liftedSavepoint + "; " + LiftDefaultStatementTimeout
	endSavepoint      = "rollback to savepoint " + liftedSavepoint + "; release savepoint " + liftedSavepoint
)

// prepareUnderLift prepares on conn each of statements that conn has not prepared under its own
// text (unprepared), under the lift. pgx keeps a statement it prepared under its text as its name
// (pgx.Conn.Prepare), and a batch that sends that text sends no prepare of its own for it. The
// lift opens a scope of its own (liftInTransaction, liftInSavepoint) in one round trip, each
// statement is prepared in one more, and the scope ends in a last one (endTransaction,
// endSavepoint); a connection that has prepared every statement of the wait sends none of them.
// The scope's statements go through pgconn, as pgx sends the round trip that prepares a batch's
// statements, so a tracer sees the prepares, the batch, whose span holds them all, and its lift,
// and nothing of the scope. A connection that prepares nothing apart from a batch (preparesApart)
// needs no scope, nor does a transaction a failed statement aborted, whose batch answers that
// failure.
//
// A failure here fails the batch before it is sent, as a failed prepare of pgx's own would: a
// caller's transaction stays aborted, and a transaction of the scope's own is rolled back.
func prepareUnderLift(ctx context.Context, conn *pgx.Conn, statements []*pgx.QueuedQuery) error {
	if !preparesApart(conn) {
		return nil
	}
	cold := unprepared(conn, statements)
	if len(cold) == 0 {
		return nil
	}
	open, end := liftInSavepoint, endSavepoint
	switch conn.PgConn().TxStatus() {
	case 'I':
		open, end = liftInTransaction, endTransaction
	case 'T':
	default:
		return nil
	}
	failed := func(err error) error {
		if end == endTransaction {
			_ = execSimple(ctx, conn, endTransaction)
		}
		return fmt.Errorf("prepare a lock wait's statements under its lift: %w", err)
	}
	if err := execSimple(ctx, conn, open); err != nil {
		return failed(err)
	}
	for _, sql := range cold {
		if _, err := conn.Prepare(ctx, sql, sql); err != nil {
			return failed(err)
		}
	}
	if err := execSimple(ctx, conn, end); err != nil {
		return failed(err)
	}
	return nil
}

// execSimple sends sql, one or more statements, on conn's pgconn in the simple protocol, and
// answers the first failure among them.
func execSimple(ctx context.Context, conn *pgx.Conn, sql string) error {
	_, err := conn.PgConn().Exec(ctx, sql).ReadAll()
	return err
}

// ended is a context that has ended, under which unprepared asks pgx about a statement.
var ended = func() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}()

// unprepared is each of statements, once, that conn has not prepared under its own text. pgx
// answers a Prepare of a statement it holds so from its own map before it reads the context, and
// pgconn answers an ended context before it sends anything, so a Prepare under ended costs no
// round trip: it answers nil where conn holds the statement and the context's end where it does
// not. A prepare tracer sees each one end, as already prepared or with that end.
func unprepared(conn *pgx.Conn, statements []*pgx.QueuedQuery) []string {
	var cold []string
	for _, q := range statements {
		if slices.Contains(cold, q.SQL) {
			continue
		}
		if _, err := conn.Prepare(ended, q.SQL, q.SQL); err != nil {
			cold = append(cold, q.SQL)
		}
	}
	return cold
}

// preparesApartKey is where a connection keeps, in its pgconn custom data, whether it prepares a
// batch's new statements apart from the batch (preparesApart).
const preparesApartKey = "dispatch.advisory.prepares-apart"

// preparesApart reports whether conn prepares the statements of a batch that it has not prepared in
// a round trip of their own, ahead of the batch: in each exec mode but QueryExecModeExec, which
// parses each statement in the batch's own pipeline once the statements ahead of it have run, and
// the simple protocol, which sends the batch as one query that Postgres analyses a statement at a
// time. A connection's mode never changes, and Config copies the whole configuration, so the
// connection reads it once.
func preparesApart(conn *pgx.Conn) bool {
	data := conn.PgConn().CustomData()
	apart, read := data[preparesApartKey].(bool)
	if !read {
		mode := conn.Config().DefaultQueryExecMode
		apart = mode != pgx.QueryExecModeExec && mode != pgx.QueryExecModeSimpleProtocol
		data[preparesApartKey] = apart
	}
	return apart
}
