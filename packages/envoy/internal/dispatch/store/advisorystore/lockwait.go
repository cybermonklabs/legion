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
	open, end := liftInSavepoint, endSavepoint
	switch conn.PgConn().TxStatus() {
	case 'I':
		open, end = liftInTransaction, endTransaction
	case 'T':
	default:
		return nil
	}
	lifted := liftedOf(conn.PgConn())
	for _, q := range statements {
		if i := slices.Index(lifted.stale, q.SQL); i >= 0 {
			if err := conn.Deallocate(ctx, q.SQL); err != nil {
				return fmt.Errorf("deallocate a lock wait's stale statement: %w", err)
			}
			lifted.stale = slices.Delete(lifted.stale, i, i+1)
		}
	}
	cold := unprepared(conn, statements)
	if len(cold) == 0 {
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
		lifted.prepared = append(lifted.prepared, sql)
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

const liftedPreparesKey = "dispatch.advisory.lifted-prepares"

// liftedPrepares holds the statements a connection prepared under a lift (prepareUnderLift): stale
// holds those it prepared before an SQLSTATE 0A000 (RefreshLiftedPrepares) and has not prepared
// again since, which a lock wait deallocates before it prepares its cold statements, and prepared
// holds the rest.
type liftedPrepares struct {
	prepared []string
	stale    []string
}

func liftedOf(conn *pgconn.PgConn) *liftedPrepares {
	data := conn.CustomData()
	lifted, _ := data[liftedPreparesKey].(*liftedPrepares)
	if lifted == nil {
		lifted = &liftedPrepares{}
		data[liftedPreparesKey] = lifted
	}
	return lifted
}

// RefreshLiftedPrepares installs on config an OnPgError that, on SQLSTATE 0A000, marks stale every
// statement the connection has prepared under a lock wait's lift, then calls the config's own
// handler (pgx's closes the connection on a FATAL). A statement whose result type a migration
// changed answers 0A000 (cached plan must not change result type) each time it runs. pgx drops such
// a statement from its statement cache on a failure, but never from its map of explicitly prepared
// statements, which prepareUnderLift fills and pgx reads first; the next wait of a stale statement
// deallocates it and prepares it again, so it fails one wait on each connection rather than every
// wait until the connection closes. The error names no statement, so the mark takes them all, and
// each is prepared again only at its next wait. Install it on every Dispatch connection
// configuration, beside TraceConn: store.PoolConfig, store.ConnConfig and store.Connect call it.
func RefreshLiftedPrepares(config *pgx.ConnConfig) {
	next := config.OnPgError
	config.OnPgError = func(conn *pgconn.PgConn, pgErr *pgconn.PgError) bool {
		if pgErr.Code == "0A000" {
			if lifted, _ := conn.CustomData()[liftedPreparesKey].(*liftedPrepares); lifted != nil {
				lifted.stale = append(lifted.stale, lifted.prepared...)
				lifted.prepared = lifted.prepared[:0]
			}
		}
		return next == nil || next(conn, pgErr)
	}
}
