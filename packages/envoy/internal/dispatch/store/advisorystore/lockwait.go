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
// search_path the transaction set cannot put another in its place. Store's lock waits send the
// same save and restore texts and this set_config (store.LiftDefaultStatementTimeout); a take that
// waits in a timed batch sends the same set_config with the server's clock beside it (liftWithClock).
//
// In the same statement it sets a client_connection_check_interval of 1s where the one in force is
// 0, and leaves a shorter or longer one of the session or the transaction as it is. A lock wait
// whose client goes away has pgx close the connection and send one cancel as it closes (pgconn's
// asyncClose). PostgreSQL drops a cancel that reaches the backend between two statements of a
// pipeline, and one that is lost on the way does not reach it at all. Without the check, nothing
// then ends the wait, which no statement_timeout bounds once it is lifted: the backend holds every
// lock its transaction took until the one it waits for is free, and then ends as it finds its
// client gone. With the check, the backend sees within a second that its client is gone and ends,
// which gives back its locks. Postgres arms the check as a statement starts, from the setting
// then, so the lift, a statement of its own before the lock, sets it for the lock. The restore
// gives back the interval the save kept, so the statements after the lock keep their session's.
const LiftDefaultStatementTimeout = `select pg_catalog.set_config('statement_timeout', ` +
	`case when coalesce(pg_catalog.current_setting('` + DefaultStatementTimeout + `', true), '') OPERATOR(pg_catalog.<>) '' ` +
	`then case when pg_catalog.current_setting('statement_timeout') OPERATOR(pg_catalog.=) pg_catalog.current_setting('` + DefaultStatementTimeout + `', true) ` +
	`then '0' else pg_catalog.current_setting('statement_timeout') end ` +
	`else (select case when setting OPERATOR(pg_catalog.=) reset_val then '0' else setting end ` +
	`from pg_catalog.pg_settings where name OPERATOR(pg_catalog.=) 'statement_timeout') end, true), ` +
	LockWaitClientCheck

// LockWaitClientCheck is the set_config call, with no select before it, that sets a
// client_connection_check_interval of 1s, transaction-local, where the one in force is 0, and leaves
// a shorter or longer one of the session or the transaction as it is. LiftDefaultStatementTimeout
// ends with it, and a lock wait that a bound of its own ends sends it beside that bound
// (store.QueueBoundedLockWait).
const LockWaitClientCheck = `pg_catalog.set_config('client_connection_check_interval', ` +
	`case when pg_catalog.current_setting('client_connection_check_interval') OPERATOR(pg_catalog.=) '0' ` +
	`then '1s' else pg_catalog.current_setting('client_connection_check_interval') end, true)`

const (
	statementTimeoutBefore = "dispatch.statement_timeout_before"
	clientCheckBefore      = "dispatch.lock_wait_client_check_before"
)

const (
	// SaveStatementTimeout keeps the statement_timeout in force in statementTimeoutBefore and the
	// client_connection_check_interval in force in clientCheckBefore, transaction-local, for
	// RestoreStatementTimeout.
	SaveStatementTimeout = `select pg_catalog.set_config('` + statementTimeoutBefore + `', pg_catalog.current_setting('statement_timeout'), true), ` +
		`pg_catalog.set_config('` + clientCheckBefore + `', pg_catalog.current_setting('client_connection_check_interval'), true)`
	// RestoreStatementTimeout sets the statement_timeout and the client_connection_check_interval
	// that SaveStatementTimeout kept, transaction-local.
	RestoreStatementTimeout = `select pg_catalog.set_config('statement_timeout', pg_catalog.current_setting('` + statementTimeoutBefore + `'), true), ` +
		`pg_catalog.set_config('client_connection_check_interval', pg_catalog.current_setting('` + clientCheckBefore + `'), true)`
)

func (t Take) waits() bool { return t.statement.Mode != Tried && !t.embedded }

const liftWithClock = LiftDefaultStatementTimeout + `, clock_timestamp()`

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

// OwnRewriter answers whether arg is one of the two arguments this package puts on the statements
// it sends around a lock. Each leaves the statement and its arguments unchanged, and what a
// liftedPrepare sends by itself it has rolled back before pgx sends the statement.
func OwnRewriter(arg any) bool {
	own := false
	switch arg.(type) {
	case *clockArm, *liftedPrepare:
		own = true
	}
	return ownKeyRewriter(arg, own)
}

const (
	liftInTransaction = "begin; " + LiftDefaultStatementTimeout
	endTransaction    = "rollback"
	liftedSavepoint   = "dispatch_lifted_prepare"
	liftInSavepoint   = "savepoint " + liftedSavepoint + "; " + LiftDefaultStatementTimeout
	endSavepoint      = "rollback to savepoint " + liftedSavepoint + "; release savepoint " + liftedSavepoint
)

func prepareUnderLift(ctx context.Context, conn *pgx.Conn, statements []*pgx.QueuedQuery) error {
	if !pipelined(conn) {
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

const pipelinedKey = "dispatch.advisory.pipelined"

func pipelined(conn *pgx.Conn) bool {
	data := conn.PgConn().CustomData()
	pipeline, read := data[pipelinedKey].(bool)
	if !read {
		mode := conn.Config().DefaultQueryExecMode
		pipeline = mode != pgx.QueryExecModeExec && mode != pgx.QueryExecModeSimpleProtocol
		data[pipelinedKey] = pipeline
	}
	return pipeline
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
