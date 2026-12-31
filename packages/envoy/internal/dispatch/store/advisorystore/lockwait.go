package advisorystore

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
)

// DefaultStatementTimeout is a setting of the session's own, a placeholder no server parameter
// holds, in which each connection Dispatch opens on its database keeps the statement_timeout its
// session started with (store's connect hook records it), for LiftDefaultStatementTimeout to read.
const DefaultStatementTimeout = "dispatch.default_statement_timeout"

// LiftDefaultStatementTimeout is the set_config, transaction-local, that a lock wait sends before
// its lock: where the statement_timeout in force is the session's default - the role's
// (store.RoleStatementTimeout), or the one that the connection sent at startup - it lifts it, for a
// lock whose holder can rightly hold it longer than that default, where a cut wait fails what
// waited; where the transaction or the session set a bound of its own (`set local` or `set`), it
// sets that bound again, so the wait runs under it. It reads which in the same statement: the bound
// in force is the session's default where it equals the default the connection recorded as it
// opened (DefaultStatementTimeout), both as current_setting shows them, so a bound set to that
// default reads as none set. Where the connection holds no recorded default - a `discard all` or
// `reset all` cleared it, and it reads empty, or nothing recorded it, and it reads NULL - it reads
// pg_settings for that statement alone, and compares the setting with its reset_val, both in the
// catalog's milliseconds.
// Postgres plans that read as an InitPlan, which runs only when the fallback reads it, so a lock
// wait on a connection that recorded its default reads no pg_settings. A wait past the default
// spends no CPU or I/O while it waits, though its backend still holds a connection slot. It names
// each function and operator by its schema (pg_catalog), as the save and the restore do, so a
// search_path the transaction set cannot put another in its place. It keeps no bound to restore, so
// it is for a transaction that ends with the wait; a wait inside a longer one sends
// SaveAndLiftStatementTimeout.
const LiftDefaultStatementTimeout = `select pg_catalog.set_config('statement_timeout', ` +
	`case when coalesce(pg_catalog.current_setting('` + DefaultStatementTimeout + `', true), '') OPERATOR(pg_catalog.<>) '' ` +
	`then case when pg_catalog.current_setting('statement_timeout') OPERATOR(pg_catalog.=) pg_catalog.current_setting('` + DefaultStatementTimeout + `', true) ` +
	`then '0' else pg_catalog.current_setting('statement_timeout') end ` +
	`else (select case when setting OPERATOR(pg_catalog.=) reset_val then '0' else setting end ` +
	`from pg_catalog.pg_settings where name OPERATOR(pg_catalog.=) 'statement_timeout') end, true)`

const statementTimeoutBefore = "dispatch.statement_timeout_before"

const (
	saveStatementTimeout    = `pg_catalog.set_config('` + statementTimeoutBefore + `', pg_catalog.current_setting('statement_timeout'), true)`
	restoreStatementTimeout = `pg_catalog.set_config('statement_timeout', pg_catalog.current_setting('` + statementTimeoutBefore + `'), true)`

	// SaveStatementTimeout keeps the statement_timeout in force in statementTimeoutBefore,
	// transaction-local, for RestoreStatementTimeout.
	SaveStatementTimeout = `select ` + saveStatementTimeout
	// RestoreStatementTimeout sets the statement_timeout SaveStatementTimeout or
	// SaveAndLiftStatementTimeout kept, transaction-local.
	RestoreStatementTimeout = `select ` + restoreStatementTimeout
	// SaveAndLiftStatementTimeout is SaveStatementTimeout and LiftDefaultStatementTimeout in one
	// statement, which a lock wait sends before its lock. The save is the first operand that the
	// outer case reads, so it runs on every path and before the bound changes; it answers the bound
	// it kept, which the case compares with the session's recorded default.
	SaveAndLiftStatementTimeout = `select pg_catalog.set_config('statement_timeout', ` +
		`case when ` + saveStatementTimeout + ` OPERATOR(pg_catalog.=) pg_catalog.current_setting('` + DefaultStatementTimeout + `', true) then '0' ` +
		`when coalesce(pg_catalog.current_setting('` + DefaultStatementTimeout + `', true), '') OPERATOR(pg_catalog.<>) '' ` +
		`then pg_catalog.current_setting('statement_timeout') ` +
		`else (select case when setting OPERATOR(pg_catalog.=) reset_val then '0' else setting end ` +
		`from pg_catalog.pg_settings where name OPERATOR(pg_catalog.=) 'statement_timeout') end, true)`
)

func (t Take) waits() bool { return t.statement.Mode != Tried && !t.embedded }

func (t Take) restoresItself() bool { return t.waits() && restoring[t.statement.sql] != "" }

const liftWithClock = SaveAndLiftStatementTimeout + `, clock_timestamp()`

// QueueLift queues the save and the lift of a lock wait (SaveAndLiftStatementTimeout) through queue,
// which queues one statement at the end of batch, and answers end, which the caller calls once it
// has queued the statements that wait: end queues the restore through queue and has the lift carry
// the rewriter that prepares every statement of the wait under the lift (liftedPrepare).
func QueueLift(batch *pgx.Batch, queue func(sql string)) (end func()) {
	from := batch.Len()
	queue(SaveAndLiftStatementTimeout)
	return func() {
		queue(RestoreStatementTimeout)
		new(liftedPrepare).arm(batch.QueuedQueries[from:])
	}
}

type liftedPrepare struct {
	statements []*pgx.QueuedQuery
	argument   [1]any
}

func (w *liftedPrepare) arm(statements []*pgx.QueuedQuery) {
	w.statements = statements
	w.argument[0] = w
	statements[0].Arguments = w.argument[:]
}

func (w *liftedPrepare) RewriteQuery(ctx context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	return sql, args, prepareUnderLift(ctx, conn, w.statements)
}

const (
	liftInTransaction = "begin; " + LiftDefaultStatementTimeout
	endTransaction    = "rollback"
	liftedSavepoint   = "dispatch_lifted_prepare"
	liftInSavepoint   = "savepoint " + liftedSavepoint + "; " + LiftDefaultStatementTimeout
	endSavepoint      = "rollback to savepoint " + liftedSavepoint + "; release savepoint " + liftedSavepoint
)

func prepareUnderLift(ctx context.Context, conn *pgx.Conn, statements []*pgx.QueuedQuery) error {
	if !preparesApart(conn) {
		return nil
	}
	cold := unprepared(ctx, conn, statements)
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
		liftedTexts(conn.PgConn())[sql] = true
	}
	if err := execSimple(ctx, conn, end); err != nil {
		return failed(err)
	}
	return nil
}

func execSimple(ctx context.Context, conn *pgx.Conn, sql string) error {
	_, err := conn.PgConn().Exec(ctx, sql).ReadAll()
	return err
}

type endedContext struct{ context.Context }

func (endedContext) Done() <-chan struct{} { return closedDone }

func (endedContext) Err() error { return context.Canceled }

var closedDone = func() chan struct{} {
	done := make(chan struct{})
	close(done)
	return done
}()

func unprepared(ctx context.Context, conn *pgx.Conn, statements []*pgx.QueuedQuery) []string {
	ended := endedContext{ctx}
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

const preparesApartKey = "dispatch.advisory.prepares-apart"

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

const preparedUnderLiftKey = "dispatch.advisory.prepared-under-lift"

// RefreshLiftedPrepares installs on config an OnPgError that calls the config's own handler (pgx's
// closes the connection on a FATAL) and closes the connection where that handler does, and also
// where the server answers SQLSTATE 0A000 and the statement the registry's tracer takes for the one
// that failed (below) has a text the connection prepared under a lock wait's lift
// (prepareUnderLift). A statement whose result type a migration changed answers 0A000 (cached plan
// must not change result type) each time it runs. pgx keys each statement prepareUnderLift prepares
// by its text; it drops a statement of its statement cache on a failure but never one so prepared,
// and runs one so prepared for every statement of that text it sends: a bare query, such as the
// keyword fill's read of its cursor, as well as a lock wait. So only another connection prepares
// that statement again, or this one after a DeallocateAll, such as the session reset that follows
// a session key's release (pgmigrate.ResetSession). Where the statement taken is the one that
// failed, the close ends a connection on which every statement of that text that pgx sends would
// fail, and the pool's next caller gets another connection; without it, they fail until the
// connection closes or deallocates the statement. A 0A000 taken for a statement of another text
// leaves the connection open, as pgx does, so its caller goes on, as a search goes on past a
// progress read whose plan changed: in a batch too, where a statement of a lifted text, such as
// the lift of the bound, runs beside it.
//
// The error names no statement, so the tracer (TraceConn) takes one for it: the query it saw start
// and not end, else in a batch the statement that follows as many of its statements as the tracer
// saw answers of (the first, before any), else none, as for a call outside pgx's queries and
// batches (Prepare, CopyFrom, a PgConn call). pgx reads some answers without the tracer, so the
// statement taken can be another than the one that failed: in a batch, the answers before its
// first, for which the first statement is taken, and the rest of the batch after a reader of its
// answers returns an error or leaves rows unclosed, where the tracer then counts too few. So the
// hook can close a connection needlessly, or leave one open after a lifted statement failed, until
// a later 0A000 is taken for a statement of a lifted text. The connection's lifted texts also
// outlive a DeallocateAll, after which pgx's statement cache can hold such a text, and drops it on
// a failure, so the hook's close at that failure is needless too. On a connection without the
// tracer, any 0A000 closes a connection that prepared under a lift. Install it on every Dispatch
// connection configuration, beside TraceConn.
func RefreshLiftedPrepares(config *pgx.ConnConfig) {
	next := config.OnPgError
	config.OnPgError = func(conn *pgconn.PgConn, pgErr *pgconn.PgError) bool {
		keep := next == nil || next(conn, pgErr)
		return keep && (!sqlstate.Of(pgErr.Code).Is(pgerrcode.FeatureNotSupported) || !runsLiftedPrepare(conn))
	}
}

func liftedTexts(conn *pgconn.PgConn) map[string]bool {
	data := conn.CustomData()
	lifted, _ := data[preparedUnderLiftKey].(map[string]bool)
	if lifted == nil {
		lifted = map[string]bool{}
		data[preparedUnderLiftKey] = lifted
	}
	return lifted
}

func runsLiftedPrepare(conn *pgconn.PgConn) bool {
	data := conn.CustomData()
	lifted, _ := data[preparedUnderLiftKey].(map[string]bool)
	if len(lifted) == 0 {
		return false
	}
	s, _ := data[stateKey].(*connection)
	switch {
	case s == nil:
		return true
	case s.querySQL != "":
		return lifted[s.querySQL]
	case s.batch != nil:
		return s.batchIndex < s.batch.Len() && lifted[s.batch.QueuedQueries[s.batchIndex].SQL]
	default:
		return false
	}
}
