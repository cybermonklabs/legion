package advisorystore

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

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
// wait on a connection that recorded its default reads no pg_settings. A wait past the default
// spends no CPU or I/O while it waits, though its backend still holds a connection slot.
const LiftDefaultStatementTimeout = `select set_config('statement_timeout', ` +
	`case when coalesce(current_setting('` + DefaultStatementTimeout + `', true), '') <> '' ` +
	`then case when current_setting('statement_timeout') = current_setting('` + DefaultStatementTimeout + `', true) ` +
	`then '0' else current_setting('statement_timeout') end ` +
	`else (select case when setting = reset_val then '0' else setting end ` +
	`from pg_catalog.pg_settings where name = 'statement_timeout') end, true)`

const statementTimeoutBefore = "dispatch.statement_timeout_before"

const (
	// SaveStatementTimeout keeps the statement_timeout in force in statementTimeoutBefore,
	// transaction-local, for RestoreStatementTimeout.
	SaveStatementTimeout = `select set_config('` + statementTimeoutBefore + `', current_setting('statement_timeout'), true)`
	// RestoreStatementTimeout sets the statement_timeout SaveStatementTimeout kept,
	// transaction-local.
	RestoreStatementTimeout = `select set_config('statement_timeout', current_setting('` + statementTimeoutBefore + `'), true)`
)

func (t Take) waits() bool { return t.statement.Mode != Tried && !t.embedded }

const liftWithClock = LiftDefaultStatementTimeout + `, clock_timestamp()`

// QueueLift queues the save and the lift of a lock wait through queue, which queues one statement
// at the end of batch, and answers end, which the caller calls once it has queued the statements
// that wait: end queues the restore through queue and has the save carry fixed preparation
// metadata (liftedPrepare). Raw pgx senders prepare through its rewriter; store senders extract
// the metadata and own that work on the sending connection. The store's waits for a row's or a
// table's lock queue their statements so (store.QueueLiftDefaultStatementTimeout,
// store.WriteBatch.QueueLockWait), as a take's batch queues its own (Batch.Send).
func QueueLift(batch *pgx.Batch, queue func(sql string)) (end func()) {
	from := batch.Len()
	queue(SaveStatementTimeout)
	queue(LiftDefaultStatementTimeout)
	return func() {
		queue(RestoreStatementTimeout)
		new(liftedPrepare).arm(batch.QueuedQueries[from:])
	}
}

type liftedPrepare struct {
	statements []*pgx.QueuedQuery
	texts      []string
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

// LiftedPrepareScope returns the registry's fixed temporary preparation scope for an idle or
// open connection. Other transaction states permit no preparation and return empty statements.
func LiftedPrepareScope(status byte) (open, end string) {
	switch status {
	case 'I':
		return liftInTransaction, endTransaction
	case 'T':
		return liftInSavepoint, endSavepoint
	default:
		return "", ""
	}
}

func prepareUnderLift(ctx context.Context, conn *pgx.Conn, statements []*pgx.QueuedQuery) error {
	if !preparesApart(conn) {
		return nil
	}
	cold := unprepared(ctx, conn, statements)
	if len(cold) == 0 {
		return nil
	}
	open, end := LiftedPrepareScope(conn.PgConn().TxStatus())
	if open == "" {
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

func unprepared(ctx context.Context, conn *pgx.Conn, statements []*pgx.QueuedQuery) []string {
	ended := endedChild(ctx)
	var cold []string
	for _, q := range statements {
		cold = appendUnprepared(ended, conn, cold, q.SQL)
	}
	return cold
}

func endedChild(ctx context.Context) context.Context {
	ended, cancel := context.WithCancel(ctx)
	cancel()
	return ended
}

func appendUnprepared(ended context.Context, conn *pgx.Conn, cold []string, sql string) []string {
	if !slices.Contains(cold, sql) {
		if _, err := conn.Prepare(ended, sql, sql); err != nil {
			cold = append(cold, sql)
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
// the save of the bound, runs beside it.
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
// connection configuration, beside TraceConn: store.PoolConfig, store.ConnConfig and store.Connect
// call it.
func RefreshLiftedPrepares(config *pgx.ConnConfig) {
	next := config.OnPgError
	config.OnPgError = func(conn *pgconn.PgConn, pgErr *pgconn.PgError) bool {
		keep := next == nil || next(conn, pgErr)
		return keep && (pgErr.Code != "0A000" || !runsLiftedPrepare(conn))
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
