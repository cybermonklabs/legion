package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

type RefusedMethodError struct{ Method string }

func (e *RefusedMethodError) Error() string {
	return "store: " + e.Method + " is refused because it bypasses the statement record"
}

type SnapshotStatementError struct {
	Class   Class
	Setting string
}

func (e *SnapshotStatementError) Error() string {
	if e.Setting != "" {
		return fmt.Sprintf("store: a snapshot refuses setting %q", e.Setting)
	}
	return fmt.Sprintf("store: a snapshot refuses a %s statement", e.Class)
}

type RanStatement = txrecord.Statement

type statementObserverKey struct{}

func ObserveStatements(ctx context.Context, fn func(RanStatement)) context.Context {
	return context.WithValue(ctx, statementObserverKey{}, fn)
}

type BeforeCommit func(ctx context.Context, tx pgx.Tx) error

// BeforeCommitError is the failure of a transaction's BeforeCommit step: the transaction rolled
// back and its COMMIT was never sent, so nothing it wrote is stored. Err is the step's own failure,
// which errors.Is and errors.As reach and whose message it keeps. A caller that must tell a write
// that may have landed from one that did not reads it: a step the caller's deadline ended is
// still a COMMIT that never ran, though pgx reports the step's statement as sent.
type BeforeCommitError struct {
	Err error
}

func (e *BeforeCommitError) Error() string { return e.Err.Error() }

func (e *BeforeCommitError) Unwrap() error { return e.Err }

type beforeCommitKey struct{}
type beforeRequestWriteCommitKey struct{}
type transactionWroteKey struct{}

func WithBeforeCommit(ctx context.Context, step BeforeCommit) context.Context {
	return appendBeforeCommit(ctx, beforeCommitKey{}, step)
}

func WithBeforeRequestWriteCommit(ctx context.Context, step BeforeCommit) context.Context {
	return appendBeforeCommit(ctx, beforeRequestWriteCommitKey{}, step)
}

func WithoutRequestWriteCommit(ctx context.Context) context.Context {
	return context.WithValue(ctx, beforeRequestWriteCommitKey{}, []BeforeCommit(nil))
}

func withoutCommitSteps(ctx context.Context) context.Context {
	return context.WithValue(WithoutRequestWriteCommit(ctx), beforeCommitKey{}, []BeforeCommit(nil))
}

func appendBeforeCommit(ctx context.Context, key any, step BeforeCommit) context.Context {
	if step == nil {
		return ctx
	}
	steps, _ := ctx.Value(key).([]BeforeCommit)
	next := make([]BeforeCommit, len(steps)+1)
	copy(next, steps)
	next[len(steps)] = step
	return context.WithValue(ctx, key, next)
}

func beforeCommitSteps(ctx context.Context) []BeforeCommit {
	ordinary, _ := ctx.Value(beforeCommitKey{}).([]BeforeCommit)
	requestWrite, _ := ctx.Value(beforeRequestWriteCommitKey{}).([]BeforeCommit)
	if len(requestWrite) == 0 {
		return ordinary
	}
	return append(ordinary[:len(ordinary):len(ordinary)], requestWrite...)
}

type transactionWriteCheck struct {
	checked bool
	wrote   bool
}

func RecordTransactionWrote(ctx context.Context, assigned bool) {
	if check, _ := ctx.Value(transactionWroteKey{}).(*transactionWriteCheck); check != nil && !check.checked {
		check.checked = true
		check.wrote = assigned
	}
}

type transactionBeginner interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

func BeginOn(ctx context.Context, conn *pgxpool.Conn, options pgx.TxOptions) (pgx.Tx, error) {
	if err := refuseSessionHandle(ctx, "BeginOn"); err != nil {
		return nil, err
	}
	return beginTransaction(ctx, conn, options, false)
}

func beginTransaction(ctx context.Context, db transactionBeginner, options pgx.TxOptions, snapshot bool) (pgx.Tx, error) {
	if scope := sessionLockFrom(ctx); scope != nil {
		if err := scope.check(); err != nil {
			return nil, err
		}
	}
	cut, atCut := asof.CutFrom(ctx)
	if options.BeginQuery != "" {
		if atCut {
			return nil, &RefusedAtCutError{Method: "BeginTx with BeginQuery", Cut: cut}
		}
		return nil, &RefusedMethodError{Method: "BeginTx with BeginQuery"}
	}
	if options.CommitQuery != "" {
		return nil, &RefusedMethodError{Method: "BeginTx with CommitQuery"}
	}
	if atCut {
		options.AccessMode = pgx.ReadOnly
	}
	inner, err := db.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	if tx, ok := inner.(*classedTx); ok {
		tx.state.snapshot = tx.state.snapshot || snapshot
		return tx, nil
	}
	steps := beforeCommitSteps(ctx)
	observer, _ := ctx.Value(statementObserverKey{}).(func(RanStatement))
	state := &transactionState{
		attempt: AttemptFrom(ctx), steps: steps, observer: observer,
		cut: cut, atCut: atCut, snapshot: snapshot,
	}
	tx := &classedTx{inner: inner, state: state}
	state.active = tx
	return tx, nil
}

type transactionState struct {
	active     *classedTx
	attempt    *Attempt
	steps      []BeforeCommit
	scope      *sessionLockScope
	observer   func(RanStatement)
	history    []RanStatement
	cut        asof.Cut
	owed       *owedEnd
	ordinal    int
	savepoints int
	atCut      bool
	snapshot   bool
	sent       bool
}

type classedTx struct {
	inner   pgx.Tx
	state   *transactionState
	parent  *classedTx
	release func()
	wrote   bool
	closed  bool
}

type owedEnd struct {
	savepoint   *classedTx
	parentWrote bool
}

type EndOwedError struct{ Savepoint string }

func (e *EndOwedError) Error() string {
	return "store: the end of savepoint " + e.Savepoint + " is owed: its RollbackAndRelease met SQLSTATE 57014, " +
		"and the transaction takes nothing but that end again, or its own rollback"
}

func (t *classedTx) refusal() error {
	if t.closed {
		return pgx.ErrTxClosed
	}
	if t.state.scope != nil {
		if err := t.state.scope.check(); err != nil {
			return err
		}
	}
	if owed := t.state.owed; owed != nil {
		return &EndOwedError{Savepoint: owed.savepoint.inner.(*savepoint).name}
	}
	return nil
}

var _ pgx.Tx = (*classedTx)(nil)

func (t *classedTx) admitScope(caller context.Context) (context.Context, func(), error) {
	s := t.state.scope
	if s == nil {
		return caller, func() {}, nil
	}
	if err := s.admit(); err != nil {
		return nil, nil, err
	}
	driverCtx, cancel := s.operationContext(caller)
	return driverCtx, sync.OnceFunc(func() {
		cancel()
		s.releaseOp()
	}), nil
}

func (t *classedTx) enter(caller context.Context) (context.Context, func(), error) {
	driverCtx, release, err := t.admitScope(caller)
	if err != nil {
		return nil, nil, err
	}
	if err := t.refusal(); err != nil {
		release()
		return nil, nil, err
	}
	return driverCtx, release, nil
}

func (t *classedTx) Begin(ctx context.Context) (pgx.Tx, error) {
	driverCtx, release, err := t.enter(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	driver := t.inner
	if open, ok := driver.(*savepoint); ok {
		driver = open.driver
	}
	t.state.savepoints++
	t.state.sent = true
	name := "sp_" + strconv.Itoa(t.state.savepoints)
	if _, err := driver.Exec(driverCtx, "savepoint "+name); err != nil {
		t.state.attempt.refused(err, AtStatement)
		return nil, err
	}
	open := &savepoint{driver: driver, name: name}
	child := &classedTx{inner: open, state: t.state, parent: t.state.active}
	open.owner = child
	t.state.active = child
	return child, nil
}

type savepoint struct {
	driver pgx.Tx
	name   string
	owner  *classedTx
}

var _ pgx.Tx = (*savepoint)(nil)

func (s *savepoint) Begin(ctx context.Context) (pgx.Tx, error) { return s.owner.Begin(ctx) }

func (s *savepoint) Commit(ctx context.Context) error {
	return s.send(ctx, "release savepoint "+s.name)
}

func (s *savepoint) Rollback(ctx context.Context) error {
	return s.send(ctx, "rollback to savepoint "+s.name)
}

func (s *savepoint) rollbackAndRelease(ctx context.Context) error {
	return s.send(ctx, s.endList())
}

func (s *savepoint) endList() string {
	return "rollback to savepoint " + s.name + "; release savepoint " + s.name
}

func (s *savepoint) send(ctx context.Context, control string) error {
	_, err := s.Exec(ctx, control)
	return err
}

func (s *savepoint) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	driverCtx, release, err := s.owner.admitScope(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer release()
	if s.owner.closed {
		return pgconn.CommandTag{}, pgx.ErrTxClosed
	}
	if err := s.owner.scopedSQL(sql); err != nil {
		return pgconn.CommandTag{}, err
	}
	return s.driver.Exec(driverCtx, sql, args...)
}

func (s *savepoint) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	driverCtx, release, err := s.owner.admitScope(ctx)
	if err != nil {
		return nil, err
	}
	if s.owner.closed {
		release()
		return nil, pgx.ErrTxClosed
	}
	if err := s.owner.scopedSQL(sql); err != nil {
		release()
		return nil, err
	}
	rows, err := s.driver.Query(driverCtx, sql, args...)
	if err != nil || s.owner.state.scope == nil {
		release()
		return rows, err
	}
	return protectRows(rows, nil, release, nil), nil
}

func (s *savepoint) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if s.owner.state.scope == nil {
		if s.owner.closed {
			return errRow{err: pgx.ErrTxClosed}
		}
		return s.driver.QueryRow(ctx, sql, args...)
	}
	rows, err := s.Query(ctx, sql, args...)
	if err != nil {
		return errRow{err: err}
	}
	return batchRow{rows: rows}
}

func (s *savepoint) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	driverCtx, release, err := s.owner.admitScope(ctx)
	if err != nil {
		return errBatchResults{err: err}
	}
	if s.owner.closed {
		release()
		return errBatchResults{err: pgx.ErrTxClosed}
	}
	if err := s.owner.scopedBatch(batch); err != nil {
		release()
		return errBatchResults{err: err}
	}
	results := s.driver.SendBatch(driverCtx, batch)
	if s.owner.state.scope == nil {
		release()
		return results
	}
	return &scopedBatchResults{BatchResults: results, release: release}
}

func (s *savepoint) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, source pgx.CopyFromSource) (int64, error) {
	driverCtx, release, err := s.owner.admitScope(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	if s.owner.closed {
		return 0, pgx.ErrTxClosed
	}
	return s.driver.CopyFrom(driverCtx, table, columns, source)
}

func (s *savepoint) Prepare(ctx context.Context, name, sql string) (*pgconn.StatementDescription, error) {
	driverCtx, release, err := s.owner.admitScope(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if s.owner.closed {
		return nil, pgx.ErrTxClosed
	}
	if err := s.owner.scopedSQL(sql); err != nil {
		return nil, err
	}
	return s.driver.Prepare(driverCtx, name, sql)
}

func (s *savepoint) LargeObjects() pgx.LargeObjects { return s.owner.LargeObjects() }

func (s *savepoint) Conn() *pgx.Conn { return s.driver.Conn() }

var ErrNotSavepoint = errors.New("store: RollbackAndRelease takes a savepoint that Begin opened on a store transaction")

func RollbackAndRelease(ctx context.Context, tx pgx.Tx) error {
	t, ok := tx.(*classedTx)
	var open *savepoint
	if ok {
		open, ok = t.inner.(*savepoint)
	}
	if !ok {
		return ErrNotSavepoint
	}
	if owed := t.state.owed; owed != nil && owed.savepoint == t {
		driverCtx, release, err := t.admitScope(ctx)
		if err != nil {
			return err
		}
		defer release()
		t.state.owed = nil
		_, err = open.driver.Exec(driverCtx, open.endList())
		if err == nil {
			t.parent.wrote = owed.parentWrote
		}
		return err
	}
	if err := t.refusal(); err != nil {
		return err
	}
	parentWrote := t.parent.wrote
	err := open.rollbackAndRelease(ctx)
	t.end(err != nil)
	if err != nil && ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.state.owed = &owedEnd{savepoint: t, parentWrote: parentWrote}
	}
	return err
}

func (t *classedTx) end(keep bool) {
	for child := t.state.active; ; child = child.parent {
		child.closed = true
		if keep && child.wrote && t.parent != nil {
			t.parent.wrote = true
		}
		if child == t {
			break
		}
	}
	t.state.active = t.parent
	if t.release != nil {
		t.release()
	}
}

func (t *classedTx) Rollback(ctx context.Context) error {
	driverCtx, release, err := t.admitScope(ctx)
	if err != nil {
		if t.parent == nil && t.release != nil {
			t.release()
		}
		return err
	}
	defer release()
	if t.parent == nil && !t.closed {
		t.state.owed = nil
		defer t.end(false)
		return t.inner.Rollback(driverCtx)
	}
	if err := t.refusal(); err != nil {
		return err
	}
	err = t.inner.Rollback(driverCtx)
	if err == nil {
		t.end(false)
	} else {
		t.closed = true
	}
	return err
}

func (t *classedTx) Commit(ctx context.Context) error {
	driverCtx, release, err := t.admitScope(ctx)
	if err != nil {
		if t.parent == nil && t.state.scope != nil {
			if t.release != nil {
				t.release()
			}
			return &BeforeCommitError{Err: err}
		}
		return err
	}
	if err := t.refusal(); err != nil {
		release()
		if t.parent == nil && t.state.scope != nil && t.state.scope.check() != nil {
			if t.release != nil {
				t.release()
			}
			return &BeforeCommitError{Err: err}
		}
		return err
	}
	defer release()
	s := t.state
	if t.parent != nil {
		err := t.inner.Commit(driverCtx)
		s.attempt.refused(err, AtCommit)
		if err == nil {
			t.end(true)
		} else {
			t.closed = true
		}
		return err
	}
	defer t.end(false)
	var wrote bool
	for child := s.active; child != nil; child = child.parent {
		wrote = wrote || child.wrote
	}
	if writeOracle != nil {
		if err := writeOracle(driverCtx, t.inner, wrote, s.history); err != nil {
			endRead(driverCtx, t.inner)
			return err
		}
	}
	if wrote && (len(s.steps) != 0 || s.attempt.hasFault()) && t.inner.Conn().PgConn().TxStatus() == 'T' {
		if len(s.steps) != 0 {
			check := new(transactionWriteCheck)
			stepCtx := context.WithValue(ctx, transactionWroteKey{}, check)
			stepCtx = context.WithValue(stepCtx, attemptKey{}, s.attempt)
			if s.scope != nil {
				stepCtx = context.WithValue(stepCtx, sessionLockKey{}, s.scope)
			}
			for _, step := range s.steps {
				if err := step(stepCtx, t); err != nil {
					endRead(driverCtx, t.inner)
					return &BeforeCommitError{Err: err}
				}
			}
			if check.checked {
				wrote = check.wrote
			}
		}
		if wrote {
			if state := s.attempt.takeFault(CommitConflict, s.ordinal, ""); state != "" {
				if err := armCommitConflict(driverCtx, t.inner, state); err != nil {
					endRead(driverCtx, t.inner)
					return err
				}
			}
		}
	}
	if s.scope != nil {
		if err := s.scope.check(); err != nil {
			endRead(driverCtx, t.inner)
			return &BeforeCommitError{Err: err}
		}
	}
	err = t.inner.Commit(driverCtx)
	if s.attempt != nil {
		s.attempt.refused(err, AtCommit)
		switch {
		case err == nil && wrote:
			s.attempt.recordDurable("writing transaction committed")
		case CommitHadNoAnswer(err):
			s.attempt.recordDurable("commit has no answer")
		}
	}
	return err
}

func CommitHadNoAnswer(err error) bool {
	var pg *pgconn.PgError
	return err != nil && !errors.As(err, &pg) && !errors.Is(err, pgx.ErrTxCommitRollback) && !errors.Is(err, pgx.ErrTxClosed)
}

func hasQueryRewriter(args []any) bool {
	for _, arg := range args {
		if _, ok := arg.(pgx.QueryRewriter); ok {
			return true
		}
	}
	return false
}

func checkedClass(sql string, args []any, snapshot bool) (Class, error) {
	if hasQueryRewriter(args) {
		return Write, &RefusedMethodError{Method: "pgx.QueryRewriter"}
	}
	result := statementClasses.inspect(sql)
	if err := refuseTransactionControl(sql, result.Result); err != nil {
		return result.Class, err
	}
	if snapshot {
		if result.Class != Read {
			return result.Class, &SnapshotStatementError{Class: result.Class}
		}
		if setting := result.readOnlySetting; setting != "" {
			return result.Class, &SnapshotStatementError{Class: Read, Setting: setting}
		}
	}
	return result.Class, nil
}

func writes(class Class) bool { return class == Write || class == Copy }

func (s *transactionState) record(statement RanStatement) {
	s.sent = true
	if statement.Phase == "" && writes(statement.Class) {
		s.active.wrote = true
	}
	if writeOracle != nil {
		s.history = append(s.history, statement)
	}
	if s.observer != nil {
		s.observer(statement)
	}
	recordClassedText(statement)
}

func (t *classedTx) fault(sql string, class Class) string {
	s := t.state
	if s.attempt == nil {
		return ""
	}
	if writes(class) && s.ordinal == 0 {
		s.ordinal = s.attempt.beginWrite()
		if fault := s.attempt.takeFault(BeforeFirstWrite, s.ordinal, ""); fault != "" {
			return fault
		}
	}
	ordinal := s.ordinal
	if ordinal == 0 {
		ordinal = -1
	}
	return s.attempt.takeFault(BeforeStatement, ordinal, sql)
}

func (t *classedTx) scopedSQL(sql string) error {
	if t.state.scope != nil && statementClasses.inspect(sql).SessionAdvisory {
		return &RefusedMethodError{Method: "session advisory lock mutation in a session lock scope"}
	}
	return nil
}

func (t *classedTx) scopedBatch(batch *pgx.Batch) error {
	if t.state.scope == nil {
		return nil
	}
	for _, item := range batch.QueuedQueries {
		if err := t.scopedSQL(item.SQL); err != nil {
			return err
		}
	}
	return nil
}

func (t *classedTx) statement(sql string, args []any) (string, []any, RanStatement, error) {
	if err := t.refusal(); err != nil {
		return "", nil, RanStatement{}, err
	}
	class, err := checkedClass(sql, args, t.state.snapshot)
	if err != nil {
		if t.state.atCut {
			err = cutRefusal(sql, t.state.cut, err)
		}
		return "", nil, RanStatement{}, err
	}
	if err := t.scopedSQL(sql); err != nil {
		return "", nil, RanStatement{}, err
	}
	bound := sql
	if t.state.atCut {
		bound, err = asof.Bind(sql, t.state.cut)
		if err != nil {
			return "", nil, RanStatement{}, err
		}
	}
	statement := RanStatement{SQL: sql, Class: class}
	if fault := t.fault(sql, class); fault != "" {
		t.state.sent = true
		return conflictSQL(fault), nil, RanStatement{}, nil
	}
	t.state.record(statement)
	return bound, boundArgs(sql, bound, args), statement, nil
}

func (t *classedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	driverCtx, release, err := t.enter(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer release()
	bound, args, statement, err := t.statement(sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	observation := startObservation(driverCtx, t.inner, statement)
	tag, err := t.inner.Exec(driverCtx, bound, args...)
	observation.finish(tag, err)
	t.state.attempt.refused(err, AtStatement)
	return tag, err
}

func (t *classedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	driverCtx, release, err := t.enter(ctx)
	if err != nil {
		return nil, err
	}
	bound, args, statement, err := t.statement(sql, args)
	if err != nil {
		release()
		return nil, err
	}
	observation := startObservation(driverCtx, t.inner, statement)
	rows, err := t.inner.Query(driverCtx, bound, args...)
	t.state.attempt.refused(err, AtStatement)
	if err != nil {
		observation.finish(pgconn.CommandTag{}, err)
		release()
		return protectRows(rows, t.state.attempt, nil, nil), err
	}
	return protectRows(rows, t.state.attempt, release, observation), nil
}

func (t *classedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	driverCtx, release, err := t.enter(ctx)
	if err != nil {
		return errRow{err: err}
	}
	bound, args, statement, err := t.statement(sql, args)
	if err != nil {
		release()
		return errRow{err: err}
	}
	observation := startObservation(driverCtx, t.inner, statement)
	if t.state.scope == nil && observation == nil {
		release()
		return protectRow(t.inner.QueryRow(ctx, bound, args...), t.state.attempt)
	}
	rows, err := t.inner.Query(driverCtx, bound, args...)
	if err != nil {
		observation.finish(pgconn.CommandTag{}, err)
		release()
		t.state.attempt.refused(err, AtRowRead)
		return errRow{err: err}
	}
	return batchRow{rows: protectRows(rows, t.state.attempt, release, observation)}
}

func (t *classedTx) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, source pgx.CopyFromSource) (int64, error) {
	driverCtx, release, err := t.enter(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	if t.state.atCut {
		return 0, t.refuse("Tx.CopyFrom")
	}
	if t.state.snapshot {
		return 0, &SnapshotStatementError{Class: Copy}
	}
	statement := RanStatement{Class: Copy}
	if writeOracle != nil || classCensus != nil || t.state.observer != nil || t.state.attempt != nil {
		statement = namedCopyStatement(table, columns)
	}
	if fault := t.fault(statement.SQL, Copy); fault != "" {
		t.state.sent = true
		_, err := t.inner.Exec(driverCtx, conflictSQL(fault))
		t.state.attempt.refused(err, AtStatement)
		return 0, err
	}
	t.state.record(statement)
	observation := startObservation(driverCtx, t.inner, statement)
	count, err := t.inner.CopyFrom(driverCtx, table, columns, source)
	if observation != nil {
		observation.finish(pgconn.NewCommandTag(fmt.Sprintf("COPY %d", count)), err)
	}
	t.state.attempt.refused(err, AtStatement)
	return count, err
}

func namedCopyStatement(table pgx.Identifier, columns []string) RanStatement {
	sql := "copy " + table.Sanitize()
	for i, column := range columns {
		if i == 0 {
			sql += " ("
		} else {
			sql += ", "
		}
		sql += pgx.Identifier{column}.Sanitize()
	}
	if len(columns) > 0 {
		sql += ")"
	}
	return RanStatement{SQL: sql + " from stdin", Class: Copy}
}

func (t *classedTx) refuse(method string) error {
	if t.state.atCut {
		return &RefusedAtCutError{Method: method, Cut: t.state.cut}
	}
	return &RefusedMethodError{Method: method}
}

func (t *classedTx) Prepare(context.Context, string, string) (*pgconn.StatementDescription, error) {
	return nil, t.refuse("Tx.Prepare")
}
func (t *classedTx) Conn() *pgx.Conn                { panic(t.refuse("Tx.Conn")) }
func (t *classedTx) LargeObjects() pgx.LargeObjects { panic(t.refuse("Tx.LargeObjects")) }

func pgConnOf(tx pgx.Tx) *pgconn.PgConn {
	if t, ok := tx.(*classedTx); ok && !t.state.atCut {
		return t.inner.Conn().PgConn()
	}
	return tx.Conn().PgConn()
}

func BackendPID(tx pgx.Tx) uint32 { return pgConnOf(tx).PID() }

func TxStatus(tx pgx.Tx) byte { return openPgConnOf(tx).TxStatus() }

func ConnClosed(tx pgx.Tx) bool {
	if _, ok := tx.(*classedTx); !ok && tx.Conn() == nil {
		return false
	}
	return openPgConnOf(tx).IsClosed()
}

func openPgConnOf(tx pgx.Tx) *pgconn.PgConn {
	if t, ok := tx.(*classedTx); ok && !t.state.atCut && t.closed {
		panic(pgx.ErrTxClosed)
	}
	return pgConnOf(tx)
}

func InnerConnForTest(tx pgx.Tx) *pgx.Conn {
	if tx, ok := tx.(*classedTx); ok {
		return tx.InnerConnForTest()
	}
	return tx.Conn()
}

func (t *classedTx) InnerConnForTest() *pgx.Conn {
	if t.state.atCut {
		return t.Conn()
	}
	return t.inner.Conn()
}

func CopyFromTextForTest(ctx context.Context, tx pgx.Tx, source io.Reader, sql string) (pgconn.CommandTag, error) {
	if t, ok := tx.(*classedTx); ok {
		driverCtx, release, err := t.enter(ctx)
		if err != nil {
			return pgconn.CommandTag{}, err
		}
		defer release()
		if t.state.atCut || t.state.snapshot {
			return pgconn.CommandTag{}, t.refuse("Tx.CopyFrom")
		}
		statement := RanStatement{SQL: sql, Class: Copy}
		t.state.record(statement)
		obs := startObservation(driverCtx, t.inner, statement)
		tag, err := t.inner.Conn().PgConn().CopyFrom(driverCtx, source, sql)
		obs.finish(tag, err)
		return tag, err
	}
	return tx.Conn().PgConn().CopyFrom(ctx, source, sql)
}
