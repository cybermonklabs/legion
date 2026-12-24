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

var ended = func() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}()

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
// where the server answers SQLSTATE 0A000 and the statement the registry's tracer judges it of
// has a text the connection prepared under a lock wait's lift (prepareUnderLift). A statement whose
// result type a migration changed answers 0A000 (cached plan must not change result type) each
// time it runs. prepareUnderLift prepares each statement by its text; pgx drops a statement of its
// statement cache on a failure but never one so prepared, and runs one so prepared for every
// statement of that text the connection sends: a bare query, such as the keyword fill's read of
// its cursor, as well as a lock wait. So only a new connection prepares that statement again. With
// the close, a connection whose failure of that text is judged its own (below) fails that one
// statement, and a pool gives the next caller a fresh connection; without it, every statement of
// that text fails until the connection closes. A 0A000 judged of a statement of another text
// leaves the connection open, as pgx does, so its caller goes on, as a search goes on past a
// progress read whose plan changed: in a batch too, where a statement of a lifted text, such as
// the save of the bound, runs beside it.
//
// The error names no statement. The tracer (TraceConn) judges it of the query it saw start and
// not end, else in a batch of the statement after the last answer it saw, and of none while
// neither runs, as for a call outside pgx's queries and batches (Prepare, CopyFrom, a PgConn
// call). pgx reads some answers without the tracer, so a judged statement can be another than the
// one that failed: an error before a batch's first answer (its deallocation, its preparation, or a
// query rewriter's statements, such as prepareUnderLift's) is judged of its first statement; one
// among the answers pgx drains after a callback's error, of the statement after the last answer
// traced; once a callback leaves rows unread, each later answer of that batch, of the statement
// before its own; and a query whose rows its caller dropped unclosed is judged running until the
// next query starts. Such a misjudgment either closes a connection needlessly or leaves open a
// connection whose lifted statement failed, until a failure of that statement is judged its own.
// On a connection without the tracer, any 0A000 closes a connection that prepared under a lift.
// Install it on every Dispatch connection configuration, beside TraceConn: store.PoolConfig,
// store.ConnConfig and store.Connect call it.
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
