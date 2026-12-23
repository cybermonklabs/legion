package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

// RefusedMethodError names a pgx API that could bypass the transaction's record.
type RefusedMethodError struct{ Method string }

func (e *RefusedMethodError) Error() string {
	return "store: " + e.Method + " is refused because it bypasses the statement record"
}

// SnapshotStatementError is a statement rejected before it could change a Snapshot.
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

// RanStatement is the caller's original SQL and the effect the store assigned to it.
// For CopyFrom, SQL is the COPY command and Class is Copy.
type RanStatement = txrecord.Statement

type statementObserverKey struct{}

// ObserveStatements calls fn for each statement sent by a transaction opened on ctx
// or any of its savepoints.
// A batch reports its items in order, as well as the Batch that sent them.
func ObserveStatements(ctx context.Context, fn func(RanStatement)) context.Context {
	return context.WithValue(ctx, statementObserverKey{}, fn)
}

// BeforeCommit is a step a transaction takes before COMMIT when its record holds a
// Write or Copy that survived rollback. An error from the step rolls the transaction back.
// The step's context carries the transaction's own attempt (AttemptFrom), the one of the context
// it began on, whatever context its commit is given.
type BeforeCommit func(ctx context.Context, tx pgx.Tx) error

type beforeCommitKey struct{}
type beforeRequestWriteCommitKey struct{}
type transactionWroteKey struct{}

// WithBeforeCommit appends step to the steps inherited by transactions opened on ctx.
// Transactions run these steps in registration order.
func WithBeforeCommit(ctx context.Context, step BeforeCommit) context.Context {
	return appendBeforeCommit(ctx, beforeCommitKey{}, step)
}

// WithBeforeRequestWriteCommit appends step to the request-write steps inherited by transactions
// opened on ctx. A transaction runs them, in registration order, after the steps of
// WithBeforeCommit, so the key mark reads whether the transaction has an id before a row a
// request-write step locks, as the controller recheck's FOR SHARE does, assigns it one. A
// request-write step reads and locks but writes nothing: the key would not mark its write, and the
// attempt would not count it durable.
func WithBeforeRequestWriteCommit(ctx context.Context, step BeforeCommit) context.Context {
	return appendBeforeCommit(ctx, beforeRequestWriteCommitKey{}, step)
}

// WithoutRequestWriteCommit takes the request-write steps off ctx and keeps the steps of
// WithBeforeCommit, for a side effect that writes none of the request's own work.
func WithoutRequestWriteCommit(ctx context.Context) context.Context {
	return context.WithValue(ctx, beforeRequestWriteCommitKey{}, []BeforeCommit(nil))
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

// beforeCommitSteps is the steps a transaction opened on ctx takes: the steps of WithBeforeCommit,
// then its request-write steps, each in registration order.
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

// RecordTransactionWrote shares the transaction-ID check from a before-commit step
// that already read it in its own statement, so Commit can use that answer.
func RecordTransactionWrote(ctx context.Context, assigned bool) {
	if check, _ := ctx.Value(transactionWroteKey{}).(*transactionWriteCheck); check != nil && !check.checked {
		check.checked = true
		check.wrote = assigned
	}
}

type transactionBeginner interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

// BeginOn opens a classed transaction on a connection the caller already holds.
// Ending the transaction does not release the caller's connection.
func BeginOn(ctx context.Context, conn *pgxpool.Conn, options pgx.TxOptions) (pgx.Tx, error) {
	return beginTransaction(ctx, conn, options, false)
}

func beginTransaction(ctx context.Context, db transactionBeginner, options pgx.TxOptions, snapshot bool) (pgx.Tx, error) {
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
		// SnapshotOn also accepts an interface whose BeginTx used store.Pool.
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

// transactionState is shared by the outer transaction and every savepoint. Each handle
// tracks one level; SQL sent on a parent while a savepoint is open still runs in the
// innermost active level, just as it does in PostgreSQL. savepoints is the number in the name
// of the savepoint the last Begin tried to open (sp_<n>), so each Begin names a new one. owed is
// the savepoint whose second end is owed (RollbackAndRelease), while one is.
type transactionState struct {
	active     *classedTx
	attempt    *Attempt
	steps      []BeforeCommit
	observer   func(RanStatement)
	history    []RanStatement
	cut        asof.Cut
	owed       *owedEnd
	ordinal    int
	savepoints int
	atCut      bool
	snapshot   bool
	// sent is whether the transaction has sent anything: a statement through the record, a
	// batch, a fault's conflict or a savepoint's begin. ImportSnapshot reads it, since PostgreSQL
	// takes a snapshot's import only before the transaction's first query.
	sent bool
}

// classedTx implements pgx.Tx and records statement effects.
// It refuses Conn, Prepare, LargeObjects, query rewriters and transaction-control SQL.
type classedTx struct {
	inner   pgx.Tx
	state   *transactionState
	parent  *classedTx
	release func()
	wrote   bool
	closed  bool
}

// owedEnd is a savepoint whose RollbackAndRelease failed with SQLSTATE 57014, and whether its
// parent had written before that failed end moved the savepoint's writes to it.
type owedEnd struct {
	savepoint   *classedTx
	parentWrote bool
}

// EndOwedError is a transaction's refusal of a statement or a call while a savepoint's second end
// is owed (RollbackAndRelease), for the reasons RollbackAndRelease gives: Postgres would refuse
// most of them, and the rest would take away the savepoint the end needs.
type EndOwedError struct{ Savepoint string }

func (e *EndOwedError) Error() string {
	return "store: the end of savepoint " + e.Savepoint + " is owed: its RollbackAndRelease met SQLSTATE 57014, " +
		"and the transaction takes nothing but that end again, or its own rollback"
}

// refusal is what t answers in place of sending anything: pgx.ErrTxClosed where t has ended, an
// EndOwedError while a savepoint's second end is owed, and nil otherwise.
func (t *classedTx) refusal() error {
	if t.closed {
		return pgx.ErrTxClosed
	}
	if owed := t.state.owed; owed != nil {
		return &EndOwedError{Savepoint: owed.savepoint.inner.(*savepoint).name}
	}
	return nil
}

var _ pgx.Tx = (*classedTx)(nil)

// Begin opens a savepoint of the same classed type, under a name of this package's.
// Committing it releases the savepoint and keeps its recorded writes.
// Rolling it back drops those writes. RollbackAndRelease does both ends at once, and needs the
// savepoint's name for it, which pgx's nested transaction keeps to itself: so Begin sends the
// SAVEPOINT sp_<n> itself, with n counted by this transaction, outside the statement record, as
// Commit and Rollback send theirs.
func (t *classedTx) Begin(ctx context.Context) (pgx.Tx, error) {
	if err := t.refusal(); err != nil {
		return nil, err
	}
	driver := t.inner
	if open, ok := driver.(*savepoint); ok {
		driver = open.driver
	}
	t.state.savepoints++
	t.state.sent = true
	name := "sp_" + strconv.Itoa(t.state.savepoints)
	if _, err := driver.Exec(ctx, "savepoint "+name); err != nil {
		t.state.attempt.refused(err, AtStatement)
		return nil, err
	}
	open := &savepoint{driver: driver, name: name}
	child := &classedTx{inner: open, state: t.state, parent: t.state.active}
	open.owner = child
	t.state.active = child
	return child, nil
}

// savepoint is the driver under a savepoint that classedTx.Begin opened: its statements run on
// the driver of the outermost transaction, and its Commit and Rollback send RELEASE SAVEPOINT and
// ROLLBACK TO SAVEPOINT of its name. Once its classedTx (owner) has ended, each method that would
// send something on its own answers pgx.ErrTxClosed and sends nothing, so the statements of a
// batch that reads lazily, at a cut (cutBatchResults) or under the census (sampleBatch), cannot
// run in the parent after the savepoint ended. LargeObjects is refused, as its owner refuses it.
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

// rollbackAndRelease sends ROLLBACK TO SAVEPOINT and then RELEASE SAVEPOINT of s's name as one
// list. The Exec carries no argument, so pgx sends the list as one query of the simple protocol:
// one round trip. Postgres runs a rollback to a savepoint in a transaction that a failed
// statement aborted (SQLSTATE 25P02), and the release after it in the transaction the rollback
// left usable.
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
	if s.owner.closed {
		return pgconn.CommandTag{}, pgx.ErrTxClosed
	}
	return s.driver.Exec(ctx, sql, args...)
}

func (s *savepoint) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if s.owner.closed {
		return nil, pgx.ErrTxClosed
	}
	return s.driver.Query(ctx, sql, args...)
}

func (s *savepoint) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if s.owner.closed {
		return errRow{err: pgx.ErrTxClosed}
	}
	return s.driver.QueryRow(ctx, sql, args...)
}

func (s *savepoint) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if s.owner.closed {
		return errBatchResults{err: pgx.ErrTxClosed}
	}
	return s.driver.SendBatch(ctx, batch)
}

func (s *savepoint) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, source pgx.CopyFromSource) (int64, error) {
	if s.owner.closed {
		return 0, pgx.ErrTxClosed
	}
	return s.driver.CopyFrom(ctx, table, columns, source)
}

func (s *savepoint) Prepare(ctx context.Context, name, sql string) (*pgconn.StatementDescription, error) {
	if s.owner.closed {
		return nil, pgx.ErrTxClosed
	}
	return s.driver.Prepare(ctx, name, sql)
}

func (s *savepoint) LargeObjects() pgx.LargeObjects { return s.owner.LargeObjects() }

func (s *savepoint) Conn() *pgx.Conn { return s.driver.Conn() }

// ErrNotSavepoint is RollbackAndRelease's refusal of a pgx.Tx that is not a savepoint Begin opened
// on a transaction of this package: the outer transaction, or a pgx.Tx of another type, such as
// one that wraps such a savepoint. RollbackAndRelease sends nothing then.
var ErrNotSavepoint = errors.New("store: RollbackAndRelease takes a savepoint that Begin opened on a store transaction")

// RollbackAndRelease ends tx, a savepoint that Begin opened on a transaction of this package, both
// ways in one round trip: it rolls back to the savepoint and then releases it, sent as one list.
// The rollback undoes what tx and the savepoints under it did, including a `set local` and the
// failure of a statement, so it also ends a savepoint in which a statement failed (such as
// SQLSTATE 55P03, after which each statement answers 25P02). The release then ends the
// subtransaction tx opened, so the statements after it run where tx's SAVEPOINT ran: where that
// was the transaction itself, Postgres takes pg_export_snapshot again, which it refuses in a
// subtransaction (SQLSTATE 25001). A pgx.Tx ends a savepoint one way only: its Rollback leaves
// the savepoint open, and its Commit keeps what the savepoint did and fails where a statement in
// it failed.
//
// The list is the transaction type's own, as Begin's SAVEPOINT is, so a caller still sends no
// transaction control as SQL (TransactionControlError). The type sends it as it sends Begin's,
// Commit's and Rollback's: outside the statement record, so it has no class, no observer
// (ObserveStatements) and no census entry sees it, and at a cut asof.Bind does not bind it.
//
// It closes tx and each savepoint opened under it and drops their recorded writes, so the
// before-commit steps (WithBeforeCommit) follow the writes that remain; tx's parent keeps its own
// writes and stays open. Where the list fails, Postgres may have run none of it, so tx and the
// savepoints under it close and their recorded writes move to the parent, as a release moves
// them. A closed tx answers pgx.ErrTxClosed, and any other pgx.Tx ErrNotSavepoint; neither sends
// anything.
//
// Where the list fails with SQLSTATE 57014, its caller may end tx once more: the next
// RollbackAndRelease of tx sends the list again. Postgres raises a cancel that a statement's timer
// left pending when the next command arrives, before it runs any of it, and raising it spends it,
// so such a cancel on the list ran none of it: the savepoint is still in place, and the error left
// the innermost level open in Postgres aborted, tx's own or one under it. Whether to send the
// second end is the caller's: a caller that answers the cancel as its bound sends none. Until it
// is sent, the transaction refuses every statement and call, on tx's parent and every level, with
// an EndOwedError, and takes only that end or the rollback of the whole transaction, before
// sending anything: Postgres answers a statement, a SAVEPOINT or a RELEASE sent then with SQLSTATE
// 25P02 and takes a COMMIT as the rollback of the whole transaction, and a ROLLBACK TO a savepoint
// above tx would take tx's savepoint away, so the owed end would find none. So nothing writes
// between the two ends, and a second end that succeeds puts the record back as a first one would
// have: the savepoint's writes are undone, and the parent keeps the writes it had before. After
// the second end, tx answers pgx.ErrTxClosed, a third end among them, and an end that failed with
// any other error is not sent again.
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
		t.state.owed = nil
		_, err := open.driver.Exec(ctx, open.endList())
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
	if t.parent == nil && !t.closed {
		// The rollback of the whole transaction undoes the savepoint an owed end names, too.
		t.state.owed = nil
		defer t.end(false)
		return t.inner.Rollback(ctx)
	}
	if err := t.refusal(); err != nil {
		return err
	}
	err := t.inner.Rollback(ctx)
	if err == nil {
		t.end(false)
	} else {
		t.closed = true
	}
	return err
}

func (t *classedTx) Commit(ctx context.Context) error {
	if err := t.refusal(); err != nil {
		return err
	}
	s := t.state
	if t.parent != nil {
		err := t.inner.Commit(ctx)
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
		if err := writeOracle(ctx, t.inner, wrote, s.history); err != nil {
			endRead(ctx, t.inner)
			return err
		}
	}
	if wrote && (len(s.steps) != 0 || s.attempt.hasFault()) && t.inner.Conn().PgConn().TxStatus() == 'T' {
		if len(s.steps) != 0 {
			check := new(transactionWriteCheck)
			stepCtx := context.WithValue(ctx, transactionWroteKey{}, check)
			stepCtx = context.WithValue(stepCtx, attemptKey{}, s.attempt)
			for _, step := range s.steps {
				if err := step(stepCtx, t); err != nil {
					endRead(ctx, t.inner)
					return err
				}
			}
			if check.checked {
				wrote = check.wrote
			}
		}
		if wrote {
			if state := s.attempt.takeFault(CommitConflict, s.ordinal, ""); state != "" {
				if err := armCommitConflict(ctx, t.inner, state); err != nil {
					endRead(ctx, t.inner)
					return err
				}
			}
		}
	}
	err := t.inner.Commit(ctx)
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

// CommitHadNoAnswer reports whether err, a transaction's Commit error, carries no answer of
// PostgreSQL's to the COMMIT, so the transaction may have committed: a refusal PostgreSQL sent, a
// commit pgx turned into a rollback and a transaction already closed each say it did not.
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
	if writes(statement.Class) {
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
		// A read can run before its transaction reaches a write and receives its ordinal.
		ordinal = -1
	}
	return s.attempt.takeFault(BeforeStatement, ordinal, sql)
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
	bound, args, statement, err := t.statement(sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	observation := startObservation(ctx, t.inner, statement)
	tag, err := t.inner.Exec(ctx, bound, args...)
	observation.finish(tag, err)
	t.state.attempt.refused(err, AtStatement)
	return tag, err
}

func (t *classedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	bound, args, statement, err := t.statement(sql, args)
	if err != nil {
		return nil, err
	}
	observation := startObservation(ctx, t.inner, statement)
	rows, err := t.inner.Query(ctx, bound, args...)
	t.state.attempt.refused(err, AtStatement)
	if err != nil {
		// Rows a failed Query answers are not read, so the observation ends here.
		observation.finish(pgconn.CommandTag{}, err)
		observation = nil
	}
	return protectRows(rows, t.state.attempt, nil, observation), err
}

func (t *classedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	bound, args, statement, err := t.statement(sql, args)
	if err != nil {
		return errRow{err: err}
	}
	if observation := startObservation(ctx, t.inner, statement); observation != nil {
		rows, _ := t.inner.Query(ctx, bound, args...)
		return batchRow{rows: protectRows(rows, t.state.attempt, nil, observation)}
	}
	return protectRow(t.inner.QueryRow(ctx, bound, args...), t.state.attempt)
}

func (t *classedTx) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, source pgx.CopyFromSource) (int64, error) {
	if err := t.refusal(); err != nil {
		return 0, err
	}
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
		_, err := t.inner.Exec(ctx, conflictSQL(fault))
		t.state.attempt.refused(err, AtStatement)
		return 0, err
	}
	t.state.record(statement)
	observation := startObservation(ctx, t.inner, statement)
	count, err := t.inner.CopyFrom(ctx, table, columns, source)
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

// pgConnOf is the connection under tx, of which BackendPID, TxStatus and ConnClosed each hand out one reading,
// never the connection itself, so the type's refusal of Conn stands. At a cut it refuses as Conn
// does.
func pgConnOf(tx pgx.Tx) *pgconn.PgConn {
	if t, ok := tx.(*classedTx); ok && !t.state.atCut {
		return t.inner.Conn().PgConn()
	}
	return tx.Conn().PgConn()
}

// BackendPID answers the server process of tx's connection, for code that names its backend
// to Postgres (pg_stat_activity, pg_locks). At a cut it refuses as Conn does (pgConnOf).
func BackendPID(tx pgx.Tx) uint32 { return pgConnOf(tx).PID() }

// TxStatus answers the transaction status that tx's connection last read from Postgres: 'T' in a
// transaction, 'E' in one a failed statement aborted, and 'I' outside any. At a cut it refuses as
// Conn does (pgConnOf), whether or not tx has ended. Otherwise, a store transaction or savepoint
// whose level has ended panics with pgx.ErrTxClosed, the error its Begin, Commit, Rollback and
// statement, batch and copy methods answer then (refusal): the end of the outermost level ends
// every level, and its connection may be back in the pool, where another caller's statements write
// the status this would read. A pgx.Tx of another type is read as it is, through its own Conn.
func TxStatus(tx pgx.Tx) byte { return openPgConnOf(tx).TxStatus() }

// ConnClosed answers whether tx's connection is closed, as a database restart or failover closes
// every live backend's, with TxStatus's refusals. A pgx.Tx of another type with no connection,
// such as a test's double, answers false.
func ConnClosed(tx pgx.Tx) bool {
	if _, ok := tx.(*classedTx); !ok && tx.Conn() == nil {
		return false
	}
	return openPgConnOf(tx).IsClosed()
}

// openPgConnOf is pgConnOf for a reading of the connection's state, which refuses a store
// transaction or savepoint whose level has ended (TxStatus).
func openPgConnOf(tx pgx.Tx) *pgconn.PgConn {
	if t, ok := tx.(*classedTx); ok && !t.state.atCut && t.closed {
		panic(pgx.ErrTxClosed)
	}
	return pgConnOf(tx)
}

// InnerConnForTest gives a test fixture the connection hidden by the transaction type.
// Only tests and test helpers may call it. It deliberately does not unwrap a cut.
func InnerConnForTest(tx pgx.Tx) *pgx.Conn {
	if tx, ok := tx.(*classedTx); ok {
		return tx.InnerConnForTest()
	}
	return tx.Conn()
}

// InnerConnForTest serves test helpers that cannot import store.
func (t *classedTx) InnerConnForTest() *pgx.Conn {
	if t.state.atCut {
		return t.Conn()
	}
	return t.inner.Conn()
}

// CopyFromTextForTest records a fixture's text-protocol COPY, which pgx.Tx.CopyFrom
// cannot express. Only storetest and tests may call it.
func CopyFromTextForTest(ctx context.Context, tx pgx.Tx, source io.Reader, sql string) (pgconn.CommandTag, error) {
	if t, ok := tx.(*classedTx); ok {
		if t.state.atCut || t.state.snapshot {
			return pgconn.CommandTag{}, t.refuse("Tx.CopyFrom")
		}
		statement := RanStatement{SQL: sql, Class: Copy}
		t.state.record(statement)
		obs := startObservation(ctx, t.inner, statement)
		tag, err := t.inner.Conn().PgConn().CopyFrom(ctx, source, sql)
		obs.finish(tag, err)
		return tag, err
	}
	return tx.Conn().PgConn().CopyFrom(ctx, source, sql)
}
