package store

import (
	"context"
	"errors"
	"slices"
	"strconv"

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
// the transaction wrote. The others run only where the record holds a write. An ordinary step that a
// write batch carried (WithBatchableBeforeCommit) ran before all of them, as the batch's last statement,
// and runs again in its place where anything was sent after that batch, by the steps before it too.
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
type beforeCommitBatchKey struct{}
type beforeRequestWriteCommitKey struct{}

func beforeCommitOf(ctx context.Context) BeforeCommit {
	ordinary, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	return stepsAround(ctx, ordinary)
}

func stepsAround(ctx context.Context, ordinary BeforeCommit) BeforeCommit {
	requestWrite, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	return observedSteps(ctx, chainBeforeCommit(requestWrite, chainBeforeCommit(writeCheckOf(ctx).commit, ordinary)))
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
// a layer that installs its step inside another's keeps both. It takes off the queue that
// WithBatchableBeforeCommit installed, so each of two ordinary steps runs at commit, in order. A
// transaction already failed when its caller commits it skips the steps: pgx answers that commit
// with its own rollback error, as it would without one.
func WithBeforeCommit(ctx context.Context, step BeforeCommit) context.Context {
	earlier, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	return context.WithValue(withoutBatchedStep(ctx), beforeCommitKey{}, chainBeforeCommit(earlier, step))
}

// WithBatchableBeforeCommit adds step as WithBeforeCommit does, with queue, which adds the statement
// of step to a write batch and reports whether it did. Where step is the only ordinary step and no
// request-write step (WithBeforeRequestWriteCommit) stands, the first write batch (WriteBatch.Send)
// with which the record of a transaction that did not begin read-only holds a write ends with that
// statement. Commit then skips step while that batch is the last thing the transaction sent: a
// statement, a batch, a copy or a savepoint's begin, release or rollback after it makes Commit take
// step again, so step must be one that can run twice. The steps of the fence and of the write check
// (WithFenceStep, WithBeforeWrite) still run at commit, and Commit asks whether the batch was the last
// thing sent only after them, in step's own place, so what they send counts too. A keyed write marks
// its Idempotency-Key committed this way (api/core/requestkit/request_keys.go), in the round trip of
// the write itself and not in one of its own while the write holds its locks.
func WithBatchableBeforeCommit(ctx context.Context, step BeforeCommit, queue func(*WriteBatch) bool) context.Context {
	earlier, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	ctx = WithBeforeCommit(ctx, step)
	if earlier != nil || queue == nil {
		return ctx
	}
	return context.WithValue(ctx, beforeCommitBatchKey{}, queue)
}

func withoutBatchedStep(ctx context.Context) context.Context {
	if queue, _ := ctx.Value(beforeCommitBatchKey{}).(func(*WriteBatch) bool); queue != nil {
		return context.WithValue(ctx, beforeCommitBatchKey{}, (func(*WriteBatch) bool)(nil))
	}
	return ctx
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
// limit on the request's waits for its turn (WithTurnRequest). A transaction that keeps the request's
// own books alone needs no such context, since its record holds no write. The write records nothing on
// the request's attempt, so a new attempt can make it again; a document room that it fails still holds
// that attempt (AwaitRoom).
func AsideFromRequest(ctx context.Context) context.Context {
	return asideFromAttempt(outsideRequest(ctx))
}

func outsideRequest(ctx context.Context) context.Context {
	ctx = context.WithValue(WithoutBeforeWrite(WithoutTurnRequest(ctx)), beforeRequestWriteCommitKey{}, BeforeCommit(nil))
	return context.WithValue(withoutBatchedStep(ctx), beforeCommitKey{}, BeforeCommit(nil))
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
	attempt       *Attempt
	conflict      transactionConflict
	fenceStep     BeforeCommit
	beforeCommit  BeforeCommit
	queueStep     func(*WriteBatch) bool
	stepInBatch   bool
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

func newClassedTx(ctx context.Context, inner pgx.Tx, state *transactionState) *classedTx {
	state.attempt = AttemptFrom(ctx)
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

func (s *transactionState) writesWith(batch *pgx.Batch) bool {
	return s.holdsWrite() || slices.ContainsFunc(batch.QueuedQueries, func(item *pgx.QueuedQuery) bool {
		class, err := s.admittedClass(item.SQL, item.Arguments)
		return err == nil && writesRows(class)
	})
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

func (s *transactionState) commit(ctx context.Context, wrote bool) error {
	var stored bool
	err := s.root.inner.Commit(context.WithValue(ctx, commitStoredKey{}, &stored))
	if stored {
		err = nil
	}
	s.commitAnswered(err, wrote)
	return err
}

func (s *transactionState) commitAnswered(err error, wrote bool) {
	s.attempt.refused(err, AtCommit)
	noAnswer := CommitHadNoAnswer(err)
	if wrote && s.turnRequest != nil && (err == nil || noAnswer) {
		s.turnRequest.noteCommit()
	}
	switch {
	case err == nil && wrote:
		s.attempt.RecordDurable("a transaction that wrote committed")
		if s.committed != nil {
			s.committed()
		}
	case noAnswer:
		s.attempt.RecordDurable("a COMMIT had no answer")
	}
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
	if err := t.control(ctx, "savepoint "+name); err != nil {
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
		err := t.control(ctx, "release savepoint "+t.savepoint)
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
	err := t.state.conflict.faultedCommit(t.state, t.state.commit)(ctx, wrote)
	t.state.end()
	return err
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

func (s *transactionState) takeSteps(ctx context.Context) {
	s.fenceStep, s.beforeCommit = FenceStepOf(ctx), beforeCommitOf(ctx)
	requestWrite, _ := ctx.Value(beforeRequestWriteCommitKey{}).(BeforeCommit)
	queue, _ := ctx.Value(beforeCommitBatchKey{}).(func(*WriteBatch) bool)
	if s.readOnly || requestWrite != nil || queue == nil {
		return
	}
	ordinary, _ := ctx.Value(beforeCommitKey{}).(BeforeCommit)
	s.queueStep, s.beforeCommit = queue, stepsAround(ctx, s.unlessInBatch(ordinary))
}

func (s *transactionState) unlessInBatch(step BeforeCommit) BeforeCommit {
	return func(ctx context.Context, tx pgx.Tx) error {
		if s.stepInBatch {
			return nil
		}
		return step(ctx, tx)
	}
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
		err := t.control(ctx, "rollback to savepoint "+t.savepoint)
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
	err := t.control(ctx, "rollback to savepoint "+t.savepoint+"; release savepoint "+t.savepoint)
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

func (t *classedTx) record(ctx context.Context, sql string, args []any) (sentSQL string, sentArgs []any, sent func(), err error) {
	conn, err := t.sendsOn()
	if err != nil {
		return "", nil, nil, err
	}
	if t.state.viewed {
		if err := requireStatementRules(ctx, sql); err != nil {
			return "", nil, nil, err
		}
	}
	if err := refuseWrittenArguments(conn, args); err != nil {
		return "", nil, nil, err
	}
	class, err := t.state.admittedClass(sql, args)
	if err != nil {
		return "", nil, nil, err
	}
	t.state.record(sql, class)
	t.observer.see(ctx, sql, args)
	sentSQL, sentArgs = t.state.conflict.faulted(t.state, sql, args)
	return sentSQL, sentArgs, t.state.send(), nil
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
	t.state.recordBatch(batch, classes)
	t.observer.seeBatch(ctx, batch)
	return t.state.attempt.batch(t.state.conflict.faultedBatch(t.state, batch, classes)), t.state.send(), nil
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
	t.state.commitAnswered(err, false)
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
	s.stepInBatch = false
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
	sql, args, sent, err := t.record(ctx, sql, args)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer sent()
	tag, err := t.inner.Exec(ctx, sql, args...)
	t.state.attempt.refused(err, AtStatement)
	return tag, err
}

func (t *classedTx) control(ctx context.Context, sql string) error {
	t.state.stepInBatch = false
	_, err := t.inner.Exec(ctx, sql)
	t.state.attempt.refused(err, AtStatement)
	return err
}

func (t *classedTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	sql, args, sent, err := t.record(ctx, sql, args)
	if err != nil {
		return failedRows(err), err
	}
	defer sent()
	rows, err := t.inner.Query(ctx, sql, args...)
	t.state.attempt.refused(err, AtStatement)
	return t.state.attempt.rows(rows), err
}

func (t *classedTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	sql, args, sent, err := t.record(ctx, sql, args)
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err).QueryRow()
	}
	defer sent()
	return t.state.attempt.row(t.inner.QueryRow(ctx, sql, args...))
}

func (t *classedTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	recorded, sent, err := t.recordBatch(ctx, batch, false)
	if err != nil {
		return pgx.FailedBatchResults(&pgx.Batch{}, err)
	}
	defer sent()
	return t.state.attempt.results(t.inner.SendBatch(ctx, recorded))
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
	count, err := t.state.conflict.faultedCopy(t.state, t.inner).CopyFrom(ctx, table, columns, source)
	t.state.attempt.refused(err, AtStatement)
	return count, err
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
