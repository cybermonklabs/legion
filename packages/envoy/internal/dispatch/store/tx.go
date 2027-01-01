package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// BeforeCommit is a step that a transaction takes just before COMMIT, inside that transaction. What
// it writes commits with the transaction's own writes or not at all. After an error no COMMIT is sent
// and no later step runs, and Commit returns the error wrapped in a *BeforeCommitError.
//
// A request's context holds steps in four slots, which a transaction takes in this order: the Legion
// fence's (WithFenceStep), the request-write steps (WithBeforeRequestWriteCommit), the write check's
// (WithBeforeWrite) and the ordinary steps (WithBeforeCommit), the mark of a request's
// Idempotency-Key among them. The fence's and the request-write steps can wait for a lock, and the write
// check judges what ended during those waits, so it follows them. The fence's step runs in each
// transaction that did not begin read-only, whatever the record holds, since it asks PostgreSQL whether
// the transaction wrote. The others run only where the record holds a write.
type BeforeCommit func(ctx context.Context, tx pgx.Tx) error

// BeforeCommitError is the failure of a transaction's BeforeCommit step: the transaction rolled
// back and its COMMIT was never sent, so nothing it wrote is stored. Err is the step's own failure,
// which errors.Is and errors.As reach and whose message it keeps. A step the caller's deadline
// ended is still a COMMIT that never ran, though pgx reports the step's statement as sent. A caller
// that must tell a write that may have landed from one that did not asks CommitStoredNothing.
type BeforeCommitError struct {
	Err error
}

func (e *BeforeCommitError) Error() string { return e.Err.Error() }

func (e *BeforeCommitError) Unwrap() error { return e.Err }

// CommitNotSentError proves COMMIT was not sent, so none of the transaction's writes can commit.
// Err retains the cause and its message for callers that also handle cancellation.
type CommitNotSentError struct {
	Err error
}

func (e *CommitNotSentError) Error() string { return e.Err.Error() }

func (e *CommitNotSentError) Unwrap() error { return e.Err }

// CommitStoredNothing reports whether a Commit error proves that nothing of its transaction is
// stored: COMMIT was never sent, or PostgreSQL answered it with an ERROR that can only come before it
// records the commit: a deferred constraint or trigger that refuses the transaction, a serialization
// failure, a deadlock, a lock_timeout or a cancel. A cancel proves it only because Commit answers no
// error once PostgreSQL has answered COMMIT, since PostgreSQL can raise one after that answer. Every
// other error leaves the outcome unknown, since this list names only errors that are known to come
// before the commit's record: a session ended while it waits for a synchronous standby has committed
// already, and a cancellation without PostgreSQL's answer says nothing. In the class of the rollbacks
// (40), 40003 says that the outcome is unknown.
// Use it only on an error of Commit, or of a COMMIT whose tag was read the same way (AnsweredCommit),
// not on an arbitrary statement error, whose transaction can still commit. The proof does not
// authorize a retry.
func CommitStoredNothing(err error) bool {
	var notSent *CommitNotSentError
	var stepFailed *BeforeCommitError
	if errors.As(err, &notSent) || errors.As(err, &stepFailed) || pgconn.SafeToRetry(err) {
		return true
	}
	state := ReadSQLState(err)
	refused := state.PgError()
	return refused != nil && refused.SeverityUnlocalized == "ERROR" &&
		(state.IntegrityConstraintViolation() || state.TransactionRollback() && !state.Is(pgerrcode.StatementCompletionUnknown) || state.ObjectNotInPrerequisiteState() ||
			state.PLpgSQLError() || state.Is(pgerrcode.QueryCanceled))
}

type beforeCommitKey struct{}
type beforeRequestWriteCommitKey struct{}

func beforeCommitOf(ctx context.Context) BeforeCommit {
	ordinary, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	requestWrite, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	return chainBeforeCommit(requestWrite, chainBeforeCommit(writeCheckOf(ctx).commit, ordinary))
}

func chainBeforeCommit(first, then BeforeCommit) BeforeCommit {
	if first == nil {
		return then
	}
	if then == nil {
		return first
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := first(ctx, tx); err != nil {
			return err
		}
		return then(ctx, tx)
	}
}

// WithBeforeRequestWriteCommit adds a step to every transaction a Pool opens under ctx or a context
// derived from it, but a ReadSnapshot, before the write check's step (WithBeforeWrite) and the
// ordinary ones (WithBeforeCommit). Steps in this slot run in the order of their installation. A write
// beside the request begins under AsideFromRequest, which omits the steps of all three slots.
func WithBeforeRequestWriteCommit(ctx context.Context, step BeforeCommit) context.Context {
	earlier, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	return context.WithValue(ctx, beforeRequestWriteCommitKey{}, chainBeforeCommit(earlier, step))
}

// WithBeforeCommit returns ctx carrying step, which every transaction a Pool opens under ctx, or a
// context derived from it, takes before it commits, but a ReadSnapshot, which is read-only and takes
// none. A transaction takes its steps only where its record holds a write (Write, Copy) that no
// rollback to a savepoint undid: one that read, locked or kept a request's own books commits with
// none. A keyed write marks its Idempotency-Key committed this way, in the transaction of the write
// itself (api/core/requestkit/request_keys.go).
//
// A step already on ctx stays: it runs first, then step, and the first error ends the commit, so
// a layer that installs its step inside another's keeps both. A transaction already failed when
// its caller commits it skips the steps: pgx answers that commit with its own rollback error, as
// it would without one.
func WithBeforeCommit(ctx context.Context, step BeforeCommit) context.Context {
	earlier, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	return context.WithValue(ctx, beforeCommitKey{}, chainBeforeCommit(earlier, step))
}

// WithoutBeforeCommit returns ctx with both request-write and ordinary steps taken off, and with
// them the write check of WithBeforeWrite, so nothing asks about the request's credential, for a
// transaction that writes none of the request's own work, and whose commit leaves the limit on the
// request's waits for its turn in force (WithTurnRequest). Where such a transaction commits before
// the request's write, a crash between the two must leave the key for the repeat to run rather
// than answer it KEY_COMMITTED for a write nobody made. The writing check's events log opens the
// transaction of each row with it (Store.InsertWritingCheckEvent): the row is the check's record
// of the request's write and no part of that write, so its transaction must not take the step
// that marks the request's key committed.
// The records of a write's related checks and suggestions (api's insertRelatedChecks and
// persistSuggestions), of a going run's posts and of each search (api's ExecRecord) take it too.
// It leaves the fence's step (WithFenceStep): the records' transactions still commit for the
// request, so a daemon write's transaction of each kind checks the Legion fence before it commits.
// The writing-check log uses a detached context without the request's fence.
func WithoutBeforeCommit(ctx context.Context) context.Context {
	ctx = WithoutBeforeWrite(WithoutTurnRequest(ctx))
	ctx = context.WithValue(ctx, beforeRequestWriteCommitKey{}, BeforeCommit(nil))
	return context.WithValue(ctx, beforeCommitKey{}, BeforeCommit(nil))
}

type commitCheckKey struct{}

// WithCommitCheck returns ctx carrying check for the one Commit that ctx is given to. The pool's
// transaction calls it after every BeforeCommit step, with only the database's COMMIT left to send,
// since a step runs statements and what check compares can change while they run. An error rolls the
// transaction back, and Commit returns it as a *BeforeCommitError.
func WithCommitCheck(ctx context.Context, check func() error) context.Context {
	return context.WithValue(ctx, commitCheckKey{}, check)
}

// AsideFromRequest is ctx for a write that a request makes beside what it was asked for, such as the
// record of a check, what GitHub answered or the settlement of a document before its issue closes.
// Its transactions take none of the request's steps but the Legion fence's (WithFenceStep), so such a
// write of a deposed daemon is refused too, and none is held to the check of the request's writes
// (WithBeforeWrite). It can commit before the request's own: if it marked the request's key, a crash
// between the two would answer the repeat KEY_COMMITTED for a write nobody made. Nor does it end the
// limit on the request's waits for its turn (WithTurnRequest).
func AsideFromRequest(ctx context.Context) context.Context {
	ctx = context.WithValue(WithoutBeforeWrite(WithoutTurnRequest(ctx)), beforeRequestWriteCommitKey{}, BeforeCommit(nil))
	return context.WithValue(ctx, beforeCommitKey{}, BeforeCommit(nil))
}

// RefusedMethodError is a way to send SQL past the record of a transaction, refused before
// anything is sent. Conn and LargeObjects return no error, so they panic with it.
type RefusedMethodError struct{ Method string }

func (e *RefusedMethodError) Error() string {
	return "store: " + e.Method + " is refused, because the store would not know what it sends"
}

type classedTx struct {
	inner     pgx.Tx
	state     *transactionState
	parent    *classedTx
	savepoint string
	wrote     bool
	closed    bool
	observer  txObserver
}

type transactionState struct {
	root          classedTx
	active        *classedTx
	fenceStep     BeforeCommit
	beforeCommit  BeforeCommit
	committed     func()
	turnRequest   *turnRequest
	forget        func()
	release       func()
	releaseConn   func()
	readOnly      bool
	sending       bool
	snapshot      bool
	viewed        bool
	role          *txRole
	viewerContext context.Context
	viewer        *PreparedViewer
	observer      txObserver
	oracle        oracleStatements
	savepoints    int
}

var _ pgx.Tx = (*classedTx)(nil)

func newClassedTx(inner pgx.Tx, state *transactionState) *classedTx {
	state.root = classedTx{inner: inner, state: state, observer: state.observer}
	state.active = &state.root
	return &state.root
}

func refuseBeginOptions(options pgx.TxOptions) error {
	refused := ""
	switch {
	case options.BeginQuery != "":
		refused = "BeginTx with a BeginQuery"
	case options.CommitQuery != "":
		refused = "BeginTx with a CommitQuery"
	case !slices.Contains([]pgx.TxIsoLevel{"", pgx.Serializable, pgx.RepeatableRead, pgx.ReadCommitted, pgx.ReadUncommitted}, options.IsoLevel):
		refused = "BeginTx with an IsoLevel that is none of pgx's"
	case !slices.Contains([]pgx.TxAccessMode{"", pgx.ReadWrite, pgx.ReadOnly}, options.AccessMode):
		refused = "BeginTx with an AccessMode that is none of pgx's"
	case !slices.Contains([]pgx.TxDeferrableMode{"", pgx.Deferrable, pgx.NotDeferrable}, options.DeferrableMode):
		refused = "BeginTx with a DeferrableMode that is none of pgx's"
	default:
		return nil
	}
	return &RefusedMethodError{Method: refused}
}

func (t *classedTx) isWithin(outer *classedTx) bool {
	for level := t; level != nil; level = level.parent {
		if level == outer {
			return true
		}
	}
	return false
}

func (s *transactionState) holdsWrite() bool {
	for level := s.active; level != nil; level = level.parent {
		if level.wrote {
			return true
		}
	}
	return false
}

func (s *transactionState) send() (sent func()) {
	s.sending = true
	return func() { s.sending = false }
}

func (s *transactionState) end() {
	s.root.closed = true
	if s.forget != nil {
		s.forget()
	}
	s.release()
	s.releaseConn()
}

// open refuses a call on a transaction that has ended, a savepoint that is still open when its
// transaction ends among them: the pool may have given the connection to another caller. It also refuses
// one that an argument makes while pgx encodes it for a send: the send is judged and recorded by then, and
// a savepoint rolled back or a setting changed in between would make its record wrong.
func (t *classedTx) open() error {
	switch {
	case t.closed || t.state.root.closed:
		return pgx.ErrTxClosed
	case t.state.sending:
		return &RefusedMethodError{Method: "a call on a transaction from an argument that it is sending"}
	}
	return nil
}

func (t *classedTx) Begin(ctx context.Context) (pgx.Tx, error) {
	if err := t.open(); err != nil {
		return nil, err
	}
	t.state.savepoints++
	name := "sp_" + strconv.Itoa(t.state.savepoints)
	if _, err := t.inner.Exec(ctx, "savepoint "+name); err != nil {
		return nil, err
	}
	savepoint := &classedTx{inner: t.inner, state: t.state, parent: t.state.active, savepoint: name, observer: t.observer}
	t.state.active = savepoint
	return savepoint, nil
}

// Commit runs the transaction's steps (BeforeCommit) and sends its COMMIT. Once PostgreSQL has answered
// that COMMIT, it answers nil whatever error follows, since the transaction is stored: PostgreSQL raises
// a cancel that came during the commit after that answer, where it logs the statement's duration, and
// the session or the connection can end there too. pgx gives the error alone, so the answer is read
// where the connection's tracer sees it (argumentReleaser), which open sets on the server's pools. A
// pool whose tracer a test replaced answers the error.
func (t *classedTx) Commit(ctx context.Context) error {
	if err := t.open(); err != nil {
		return err
	}
	if t.parent != nil {
		_, err := t.inner.Exec(ctx, "release savepoint "+t.savepoint)
		t.endSavepoint(true)
		return err
	}
	if accesslog.ClientEnded(ctx) {
		_ = t.Rollback(ctx)
		return &CommitNotSentError{Err: ctx.Err()}
	}
	wrote := t.state.holdsWrite()
	if err := t.state.oracle.judge(ctx, t.inner.Conn(), wrote); err != nil {
		_ = t.Rollback(ctx)
		return err
	}
	if step := t.state.stepBefore(wrote); step != nil && t.inner.Conn().PgConn().TxStatus() == 'T' {
		if err := step(ctx, t); err != nil {
			_ = t.Rollback(ctx)
			return &BeforeCommitError{Err: err}
		}
	}
	if err := t.readyToCommit(ctx); err != nil {
		_ = t.Rollback(ctx)
		return &CommitNotSentError{Err: err}
	}
	if check, held := ctx.Value(commitCheckKey{}).(func() error); held {
		if err := check(); err != nil {
			_ = t.Rollback(ctx)
			return &BeforeCommitError{Err: err}
		}
	} else {
		watchUnchecked(t.inner)
	}
	var stored bool
	err := t.inner.Commit(context.WithValue(ctx, commitStoredKey{}, &stored))
	if stored {
		err = nil
	}
	if wrote && t.state.turnRequest != nil && !storedNothing(err) {
		t.state.turnRequest.noteCommit()
	}
	if wrote && err == nil && t.state.committed != nil {
		t.state.committed()
	}
	t.state.end()
	return err
}

func storedNothing(err error) bool {
	return CommitStoredNothing(err) || errors.Is(err, pgx.ErrTxCommitRollback)
}

// readyToCommit clears what the transaction's statements left on the connection (ClearArguments), which
// pgx would do just before the COMMIT, and then refuses the COMMIT once ctx has ended canceled. pgx sends
// none on an ended context and closes the connection for its open transaction, so a statement that ended
// with its result as its client left would cost the connection that its cancel left usable. A cancellation
// after that answers pgx's own error, which alone does not say whether COMMIT reached the server.
func (t *classedTx) readyToCommit(ctx context.Context) error {
	err := clearConnection(ctx, t.inner.Conn(), 'T')
	if ctx.Err() == context.Canceled {
		return ctx.Err()
	}
	return err
}

func (s *transactionState) stepBefore(wrote bool) BeforeCommit {
	step := s.beforeCommit
	if !wrote {
		step = nil
	}
	if s.readOnly {
		return step
	}
	return chainBeforeCommit(s.fenceStep, step)
}

func (t *classedTx) Rollback(ctx context.Context) error {
	if err := t.open(); err != nil {
		return err
	}
	if t.parent != nil {
		_, err := t.inner.Exec(ctx, "rollback to savepoint "+t.savepoint)
		t.endSavepoint(err != nil)
		return err
	}
	defer t.state.end()
	return Rollback(ctx, t.inner)
}

func (t *classedTx) endSavepoint(keep bool) {
	wrote := false
	for level := t.state.active; ; level = level.parent {
		level.closed = true
		wrote = wrote || level.wrote
		if level == t {
			break
		}
	}
	t.state.active = t.parent
	if keep && wrote {
		t.parent.wrote = true
	}
}

// ErrNotSavepoint is RollbackAndRelease's answer for a transaction that is no savepoint of one.
var ErrNotSavepoint = errors.New("store: RollbackAndRelease takes a savepoint that a transaction of a Pool opened")

// RollbackAndRelease ends savepoint as its Rollback does and releases it in the same round trip,
// where Rollback alone leaves it open in Postgres until the transaction ends. Where Postgres
// cancels it (SQLSTATE 57014) the savepoint is still open, and calling it again ends it.
func RollbackAndRelease(ctx context.Context, savepoint pgx.Tx) error {
	for {
		if open, ok := savepoint.(interface {
			RollbackAndRelease(ctx context.Context) error
		}); ok {
			return open.RollbackAndRelease(ctx)
		}
		wrapped, ok := savepoint.(WrappedTx)
		if !ok {
			return ErrNotSavepoint
		}
		savepoint = wrapped.Unwrapped()
	}
}

func (t *classedTx) RollbackAndRelease(ctx context.Context) error {
	if t.parent == nil {
		return ErrNotSavepoint
	}
	if err := t.open(); err != nil {
		return err
	}
	_, err := t.inner.Exec(ctx, "rollback to savepoint "+t.savepoint+"; release savepoint "+t.savepoint)
	if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.endSavepoint(err != nil)
	}
	return err
}

func (t *classedTx) sendsOn() (*pgx.Conn, error) {
	if err := t.open(); err != nil {
		return nil, err
	}
	conn := t.inner.Conn()
	return conn, refuseTextSettings(conn)
}

func (t *classedTx) record(ctx context.Context, sql string, args []any) (sent func(), err error) {
	conn, err := t.sendsOn()
	if err != nil {
		return nil, err
	}
	if t.state.viewed {
		if err := requireStatementRules(ctx, sql); err != nil {
			return nil, err
		}
	}
	if err := refuseWrittenArguments(conn, args); err != nil {
		return nil, err
	}
	class, err := t.state.admittedClass(sql, args)
	if err != nil {
		return nil, err
	}
	t.state.record(sql, class)
	t.observer.see(ctx, sql, args)
	return t.state.send(), nil
}

func (t *classedTx) recordBatch(ctx context.Context, batch *pgx.Batch, unnamed bool) (recorded *pgx.Batch, sent func(), err error) {
	conn, err := t.sendsOn()
	if err != nil {
		return nil, nil, err
	}
	if err := refuseBatchBegin(batch); err != nil {
		return nil, nil, err
	}
	if t.state.viewed {
		if err := requireBatchRules(ctx, batch); err != nil {
			return nil, nil, err
		}
	}
	if unnamed && !t.state.readOnly {
		return nil, nil, &RefusedMethodError{Method: "an unnamed batch in a transaction that did not begin read-only"}
	}
	if !unnamed {
		if err := refuseBatchMode(conn, batch); err != nil {
			return nil, nil, err
		}
	}
	classes, err := t.state.judgeBatch(batch)
	if err != nil {
		return nil, nil, err
	}
	recorded = batchOver(batch, refusingResults)
	t.state.recordBatch(recorded, classes)
	t.observer.seeBatch(ctx, recorded)
	return recorded, t.state.send(), nil
}

func (s *transactionState) judgeBatch(batch *pgx.Batch) ([]Class, error) {
	if err := refuseBatchBegin(batch); err != nil {
		return nil, err
	}
	classes := make([]Class, len(batch.QueuedQueries))
	for i, item := range batch.QueuedQueries {
		class, err := s.admittedClass(item.SQL, item.Arguments)
		if err != nil {
			return nil, err
		}
		classes[i] = class
	}
	return classes, nil
}

func (s *transactionState) recordBatch(batch *pgx.Batch, classes []Class) {
	for i, item := range batch.QueuedQueries {
		s.record(item.SQL, classes[i])
	}
}

func (t *classedTx) commitReadBatch(ctx context.Context, batch *pgx.Batch) error {
	if batch.Len() == 0 {
		return t.Commit(ctx)
	}
	closing, sent, err := t.recordBatch(ctx, batch, false)
	if err != nil {
		return err
	}
	defer sent()
	closing.Queue("commit")
	err = t.inner.SendBatch(ctx, closing).Close()
	if err == nil || t.inner.Conn().PgConn().TxStatus() == 'I' {
		t.state.end()
	}
	return err
}

func writesRows(class Class) bool { return class == Write || class == Copy }

func (s *transactionState) record(sql string, class Class) {
	if writesRows(class) {
		s.active.wrote = true
	}
	watchRows(s.root.inner, sql)
	s.oracle.add(sql, class)
}

func (s *transactionState) admittedClass(sql string, args []any) (Class, error) {
	class, err := admittedClass(sql, args)
	if err != nil {
		return class, err
	}
	if slices.Contains(roleStatements, sql) {
		return Read, nil
	}
	if s.snapshot {
		return class, refuseInSnapshot(statementClasses.of(sql))
	}
	if s.readOnly && statementClasses.of(sql).setsModes {
		return Read, &RefusedMethodError{Method: "a text that can set the modes of a transaction that began read-only"}
	}
	return class, nil
}

func (s *transactionState) admittedSettings(settings string) (Class, error) {
	if s.viewed && statementClasses.of(settings).setsUnbound {
		return Read, &RefusedMethodError{Method: "a begin whose settings can change the modes of a transaction under a request's viewer"}
	}
	return s.admittedClass(settings, nil)
}

func admittedClass(sql string, args []any) (Class, error) {
	class := statementClasses.of(sql)
	if class.control != "" {
		return class.class, &TransactionControlError{Command: class.control}
	}
	if class.forPgx {
		return class.class, &RefusedMethodError{Method: "a PREPARE under a name that pgx gives its own statements"}
	}
	if class.runsBlock {
		return class.class, &RefusedMethodError{Method: "a DO block"}
	}
	for _, arg := range args {
		if _, rewrites := arg.(pgx.QueryRewriter); rewrites && !advisorystore.OwnRewriter(arg) {
			return class.class, &RefusedMethodError{Method: "a pgx.QueryRewriter"}
		}
	}
	return class.class, nil
}

func (t *classedTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	sent, err := t.record(ctx, sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer sent()
	return t.inner.Exec(ctx, sql, args...)
}

func (t *classedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	sent, err := t.record(ctx, sql, args)
	if err != nil {
		return failedRows(err), err
	}
	defer sent()
	rows, err := t.inner.Query(ctx, sql, args...)
	return refusingRows(rows), err
}

func (t *classedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	sent, err := t.record(ctx, sql, args)
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	defer sent()
	return classedRow{t.inner.QueryRow(ctx, sql, args...)}
}

func (t *classedTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	recorded, sent, err := t.recordBatch(ctx, batch, false)
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err)
	}
	defer sent()
	return refusingResults(t.inner.SendBatch(ctx, recorded))
}

func (t *classedTx) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, source pgx.CopyFromSource) (int64, error) {
	if _, err := t.sendsOn(); err != nil {
		return 0, err
	}
	if t.state.snapshot {
		return 0, &SnapshotError{Class: Copy}
	}
	t.state.record("copy", Copy)
	defer t.state.send()()
	return t.inner.CopyFrom(ctx, table, columns, source)
}

func (t *classedTx) Prepare(context.Context, string, string) (*pgconn.StatementDescription, error) {
	return nil, &RefusedMethodError{Method: "Tx.Prepare"}
}

func (t *classedTx) Conn() *pgx.Conn { panic(&RefusedMethodError{Method: "Tx.Conn"}) }

func (t *classedTx) LargeObjects() pgx.LargeObjects {
	panic(&RefusedMethodError{Method: "Tx.LargeObjects"})
}

func failedRows(err error) pgx.Rows {
	rows, _ := pgx.FailedBatchResults(&pgx.Batch{}, err).Query()
	return rows
}

func pgxConnOf(tx pgx.Tx) *pgx.Conn {
	tx = unwrapped(tx)
	if classed, ok := tx.(*classedTx); ok {
		tx = classed.inner
	}
	if tx == nil {
		return nil
	}
	return tx.Conn()
}

// BackendPID is the backend process id, or zero when tx has no connection.
func BackendPID(tx pgx.Tx) uint32 {
	if conn := pgxConnOf(tx); conn != nil {
		return conn.PgConn().PID()
	}
	return 0
}

// TxStatus is what tx's connection says of its transaction: 'T' while it stands, 'E' once a
// statement of it failed, 'I' when there is none.
func TxStatus(tx pgx.Tx) byte {
	if conn := pgxConnOf(tx); conn != nil {
		return conn.PgConn().TxStatus()
	}
	return 'I'
}

// ConnClosed is whether tx's connection is gone. A stand-in that has no connection answers false.
func ConnClosed(tx pgx.Tx) bool {
	conn := pgxConnOf(tx)
	return conn != nil && conn.IsClosed()
}

const literalReadPlansKey = "dispatch.store.literalReadPlans"
const literalReadPlanLimit = 32

// LiteralReadRequest remembers each connection's first visit across both historical batches.
type LiteralReadRequest struct {
	token         *byte
	coldOnArrival sync.Map // *literalReadPlans -> bool
}

// NewLiteralReadRequest starts an independent historical read. The connection cache retains
// only the token, so it does not keep the request's decisions for other connections alive.
func NewLiteralReadRequest() *LiteralReadRequest {
	return &LiteralReadRequest{token: new(byte)}
}

type literalReadPlans struct {
	cut         string
	seenCut     string
	seenRequest *byte
	names       map[string]string
	dirty       bool
}

// QueryWithLiteralReadPlan can retain a read-only statement after repeated use of its literal cut.
// The connection keeps a separate, bounded set of names for these plans, so unique cuts cannot
// evict the ordinary prepared statements. A request's two batches do not count as two requests.
func QueryWithLiteralReadPlan(ctx context.Context, tx pgx.Tx, request *LiteralReadRequest, cut, sql string, args ...any) (pgx.Rows, error) {
	t, ok := tx.(*classedTx)
	if !ok || !t.state.readOnly || request == nil || request.token == nil || statementClasses.of(sql).class != Read || !literalBindArguments(args) {
		return tx.Query(ctx, sql, args...)
	}
	sent, err := t.record(ctx, sql, args)
	if err != nil {
		return failedRows(err), err
	}
	defer sent()
	conn := t.inner.Conn()
	custom := conn.PgConn().CustomData()
	plans, _ := custom[literalReadPlansKey].(*literalReadPlans)
	if plans == nil {
		plans = &literalReadPlans{}
		custom[literalReadPlansKey] = plans
	}
	if !plans.shouldPrepare(request, cut, sql) {
		rows, err := t.inner.Query(ctx, sql, args...)
		return refusingRows(rows), err
	}
	return readLiteralPlan(ctx, conn, plans, cut, sql, args)
}

// Only the binder's describe mode and ordinary bind values use the retained plans.
func literalBindArguments(args []any) bool {
	if len(args) == 0 || args[0] != pgx.QueryExecModeCacheDescribe {
		return false
	}
	for _, arg := range args[1:] {
		switch arg.(type) {
		case pgx.QueryExecMode, pgx.QueryResultFormats, pgx.QueryResultFormatsByOID, pgx.QueryRewriter:
			return false
		}
	}
	return true
}

// A trace can replay this read from its bound SQL and arguments without the connection's plan name.
func readLiteralPlan(ctx context.Context, conn *pgx.Conn, plans *literalReadPlans, cut, sql string, args []any) (pgx.Rows, error) {
	tracer := conn.Config().Tracer
	if tracer != nil {
		ctx = tracer.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: sql, Args: args})
	}
	description, err := plans.prepare(ctx, conn, cut, sql)
	var query pgx.ExtendedQueryBuilder
	if err == nil {
		err = query.Build(conn.TypeMap(), description, args[1:])
	}
	if err != nil {
		if tracer != nil {
			tracer.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{Err: err})
		}
		return failedRows(err), err
	}
	result := conn.PgConn().ExecStatement(ctx, description, query.ParamValues, query.ParamFormats, query.ResultFormats)
	rows := pgx.RowsFromResultReader(conn.TypeMap(), result)
	if tracer != nil {
		rows = &tracedRows{Rows: rows, conn: conn, end: func(tag pgconn.CommandTag, err error) {
			tracer.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{CommandTag: tag, Err: err})
		}}
	}
	return refusingRows(rows), nil
}

func (p *literalReadPlans) shouldPrepare(request *LiteralReadRequest, cut, sql string) bool {
	warm := !p.dirty && p.cut == cut
	if cold, visited := request.coldOnArrival.Load(p); visited {
		if cold.(bool) || !warm {
			return false
		}
	} else if !warm {
		repeated := p.seenCut == cut && p.seenRequest != request.token
		p.seenCut, p.seenRequest = cut, request.token
		request.coldOnArrival.Store(p, !repeated)
		return repeated
	} else {
		request.coldOnArrival.Store(p, false)
	}
	return p.names[sql] != "" || len(p.names) < literalReadPlanLimit
}

func (p *literalReadPlans) prepare(ctx context.Context, conn *pgx.Conn, cut, sql string) (*pgconn.StatementDescription, error) {
	if p.dirty || p.cut != cut {
		for text, name := range p.names {
			if err := conn.Deallocate(ctx, name); err != nil {
				p.dirty = true
				return nil, err
			}
			delete(p.names, text)
		}
		p.dirty, p.cut = false, cut
		p.names = make(map[string]string)
	}
	name := p.names[sql]
	if name == "" {
		name = "dispatch_literal_read_" + strconv.Itoa(len(p.names))
	}
	description, err := conn.Prepare(ctx, name, sql)
	if err != nil {
		p.dirty = true
		return nil, err
	}
	p.names[sql] = name
	return description, nil
}

// InvalidateLiteralReadPlans leaves the next historical read cold after a failed batch.
func InvalidateLiteralReadPlans(tx pgx.Tx) {
	if t, ok := tx.(*classedTx); ok {
		if p, ok := t.inner.Conn().PgConn().CustomData()[literalReadPlansKey].(*literalReadPlans); ok {
			p.dirty = true
			p.seenCut, p.seenRequest = "", nil
		}
	}
}
