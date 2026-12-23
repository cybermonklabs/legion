package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A take-over whose write of its start to the hold's token, before it deletes the durable
// (takeOver), is blocked on the hold's row ends within its budget, takeOverCallTimeout, 3 s on the
// hold's clock, and gives its consumer lease up, the durable left as it was: another process's try
// of the lease then takes it, and once this intake lets its hold go, another process takes the
// durable over. The write never lands: once the hold's row is let go and the write's backend has
// finished its statement, the token is what it was before the take-over.
//
// The row holds the write with a transaction of its own that locks the hold's row (lockHoldRow).
// The pool notes the backend of the write's statement as that statement starts, and from then
// refuses every new connection (refusedDials), so a cancel request pgx sends for a write whose
// context ends, on a connection of its own, never reaches the database, as on the network that kept
// the write from answering. The backend comes from that note rather than from pg_stat_activity
// alone: the write's statement_timeout ends it 3 s after it starts, and a test process stalled that
// long would miss it there. The row waits to see that backend active and waiting on a lock, and
// only then waits for the write to end at its bound. The intake's hold clock, a fake, never moves,
// so it stays below the write's guard, duty.SetTokenMargin past the budget, and only the
// statement_timeout the write's statement went out with, the whole budget, can end the write; the
// row reads that budget among the statement_timeouts the lease pool's statements set. After it lets
// the row go, the row waits until the database no longer shows the write's backend active, so its
// statement has finished, committed or not, before the row reads the token.
//
// The controls each fail at one line. With the statement_timeout out and the guard kept, nothing
// ends the write, and the row fails at its wait for the write to end at its bound, the guard's
// context still live; so it does with both bounds out. With one autocommit UPDATE, which the
// database commits once the row is let go even after its client has gone, on a context
// that ends at the budget on the wall clock, the write ends at that wait but lands later, and the
// row fails at its reading of the token.
func TestATakeOverWhoseTokenWriteDoesNotAnswerGivesItsLeaseUpWithinTheCallBound(t *testing.T) {
	t.Parallel()
	dials := &refusedDials{}
	dials.refuseOnWrite.Store(true)
	r := newLeaseLossRigOn(t, dials.leases)
	ctx := testwait.Context(t)
	seedDeliverySettings(t, ctx, r.pool)
	holdClock := r.d.holdClock.(*clocktest.Fake)
	deployed := startingAt(r.d.config(r.d.tuning), 1)
	if _, err := r.d.nats.JS().AddConsumer(bus.Stream, &deployed); err != nil {
		t.Fatalf("create the durable the take-over deletes: %v", err)
	}
	before, err := r.d.nats.JS().ConsumerInfo(bus.Stream, r.d.name)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	tokenBefore := r.holdToken(t, ctx)
	start := r.joinAttemptBeforeStop(t)
	blocker := r.lockHoldRow(t, ctx)

	// The test's own context, not ctx: ctx ends as the row's waits give up, and would end the
	// write with them, so a write no bound ends would answer the wait that should fail.
	attempted := start(func() {
		r.d.attempt(t.Context())
	})

	writer := dials.awaitWriter(t)
	r.awaitBackendBlocked(t, ctx, writer, attempted)
	testwait.Until(t, "the token write blocked on the hold's row to end at its bound, within its 3 s budget, the hold clock below the write's guard", func() (string, bool) {
		select {
		case <-attempted:
			return "the attempt ended", true
		default:
		}
		return fmt.Sprintf("the attempt still running, the hold clock at %s, its timers armed at %v", holdClock.Now().Format(time.RFC3339Nano), holdClock.Armed()), false
	})
	written, ok := r.loggedError("dispatch delivery: record the take-over's start before deleting NATS consumer")
	if !ok || !endedAtItsBound(written) {
		t.Fatalf("the take-over logged its token write's failure %q (%v), want it ended at its bound", written, ok)
	}
	var lines lockedBuffer
	if !r.tryLease(ctx, slog.New(slog.NewJSONHandler(&lines, nil))) {
		t.Fatalf("another process's try of the consumer lease did not take it after the token write ended: %v", loggedMessages(loggedRecords(&lines)))
	}
	if info, err := r.d.nats.JS().ConsumerInfo(bus.Stream, r.d.name); err != nil || !info.Created.Equal(before.Created) {
		t.Fatalf("the durable after the token write ended = %+v (%v), want it as it was, created at %s", info, err, before.Created)
	}

	if err := blocker.Rollback(ctx); err != nil {
		t.Fatalf("let the hold's row go: %v", err)
	}
	r.awaitBackendIdle(t, ctx, writer)
	if token := r.holdToken(t, ctx); token != tokenBefore {
		t.Fatalf("the hold's token once its row was let go and the write's backend finished = %q, want %q: the token write that timed out landed after the take-over gave its lease up", token, tokenBefore)
	}
	if budgets, want := dials.budgets(), wholeBudget(); !slices.Equal(budgets, []string{want}) {
		t.Fatalf("the token write's statements were given the statement_timeouts %v, want the one %s its write, blocked on the row, went out with: the whole budget, on a hold clock that stood still", budgets, want)
	}
	dials.refusing.Store(false)
	if err := r.d.hold.Release(ctx); err != nil {
		t.Fatalf("let the intake's hold go: %v", err)
	}
	other := newTakeOverProcess(t, r.pool, testnats.URL(t))
	other.intake.attempt(ctx)
	r.requireBoundOnceTo(t, other.delivers(), r.d.config(r.d.tuning))
}

// endedAtItsBound says whether a token write's logged error is its end at its bound: the
// database's statement_timeout (SQLSTATE 57014, query_canceled) or the call's context.
func endedAtItsBound(written string) bool {
	return strings.Contains(written, "SQLSTATE 57014") || strings.Contains(written, context.DeadlineExceeded.Error())
}

// wholeBudget is the statement_timeout a token write's first statement sets on a hold clock that
// has not moved since the write began: all of takeOverCallTimeout.
func wholeBudget() string {
	return fmt.Sprintf("%dms", takeOverCallTimeout.Milliseconds())
}

// A take-over's record of the subject it bound (recordBound) whose try is blocked on the hold's
// row ends within its budget, takeOverCallTimeout on the hold's clock, and the try never lands:
// once the hold's row is let go and the try's backend has finished its statement, the token is
// what it was before the take-over, and the try after it records the subject. The durable is
// missing, so the record is the take-over's first token write. The row holds the record with a
// transaction of its own that locks the hold's row (lockHoldRow), and moves the intake's hold
// clock, a fake, only once it has read the token: until then no context of the try ends, and the
// statement_timeout the try's statement was sent with, all of the budget on a clock that has not
// moved, is what ends it. The wait before the next try is then armed on that clock at the first
// retry, and the try logged its end at that statement_timeout.
//
// The control is the record with no statement_timeout, its context's guard kept or no context
// bound at all: the try waits on the row for as long as the clock stands still, and the row fails
// at its wait for the next try.
func TestATakeOversRecordOfItsSubjectThatTimesOutNeverLandsLater(t *testing.T) {
	t.Parallel()
	dials := &refusedDials{}
	r := newLeaseLossRigOn(t, dials.leases)
	ctx := testwait.Context(t)
	holdClock := r.d.holdClock.(*clocktest.Fake)
	retry := holdClock.Now().Add(takeOverFirstRetry)
	tokenBefore := r.holdToken(t, ctx)
	start := r.joinAttemptBeforeStop(t)
	blocker := r.lockHoldRow(t, ctx)

	attempted := start(func() {
		r.d.attempt(ctx)
	})

	holdClock.AwaitArmedAt(t, "the wait before the record's next try", retry)
	const step = "record the intake's deliver subject"
	if ended := r.loggedStepRetried(step); !strings.Contains(ended, "SQLSTATE 57014") {
		t.Fatalf("the record's first try logged its end %q, want the statement_timeout its budget set (SQLSTATE 57014)", ended)
	}

	if err := blocker.Rollback(ctx); err != nil {
		t.Fatalf("let the hold's row go: %v", err)
	}
	r.awaitBackendIdle(t, ctx, dials.awaitWriter(t))
	if token := r.holdToken(t, ctx); token != tokenBefore {
		t.Fatalf("the hold's token once its row was let go = %q, want %q: the record of the subject that timed out landed after its try ended", token, tokenBefore)
	}
	if budgets, want := dials.budgets(), wholeBudget(); !slices.Equal(budgets, []string{want}) {
		t.Fatalf("the record's try was given the statement_timeouts %v, want the one %s: the whole budget, on a hold clock that stood still", budgets, want)
	}
	holdClock.Set(retry)
	testwait.Receive(t, "the take-over to record its subject at the next try", attempted)
	r.requireBoundOnce(t, r.d.config(r.d.tuning))
}

// contextEndSpan is how long TestATakeOversRecordOfItsSubjectWritesOnAContextThatEndsOneSecondPastItsBudget
// holds the token write's context quiet after a move of the hold clock: the context package ends a
// context derived from a fake clock's one on a goroutine of its own after that one's end.
const contextEndSpan = 100 * time.Millisecond

// A take-over's record of the subject it bound (recordBound) writes the hold's token on a context
// that ends duty.SetTokenMargin, 1 s, past the write's budget, takeOverCallTimeout, 3 s: 4 s after
// the write began on the hold clock, and not at the end of retryHeld's 3 s try. The durable is
// missing, so the record is the take-over's first token write. The pool holds the write's first
// statement as it starts, before anything of it is sent (refusedDials.holdFirstWrite), with the
// context the write acquired its connection with; the intake's hold clock is a fake that stood still
// since the write began. The row moves it past the try's end and short of the guard, and the
// write's context stays live; then past the guard, and the context ends. Let go, the write fails on
// its ended context, and the next try records the subject.
//
// The control is the code of c88e5ff8, where the record ran on retryHeld's try context: the
// write's context ends at the first move, at the try's end.
func TestATakeOversRecordOfItsSubjectWritesOnAContextThatEndsOneSecondPastItsBudget(t *testing.T) {
	t.Parallel()
	dials := &refusedDials{holdFirstWrite: make(chan struct{}), writeHeld: make(chan context.Context, 1)}
	var letGo sync.Once
	release := func() { letGo.Do(func() { close(dials.holdFirstWrite) }) }
	r := newLeaseLossRigOn(t, dials.leases)
	start := r.joinAttemptBeforeStop(t)
	ctx := testwait.Context(t)
	holdClock := r.d.holdClock.(*clocktest.Fake)
	began := holdClock.Now()

	t.Cleanup(release)
	attempted := start(func() {
		r.d.attempt(ctx)
	})

	write := testwait.Receive(t, "the record's token write to begin its first statement", dials.writeHeld)
	short := began.Add(takeOverCallTimeout + duty.SetTokenMargin/2)
	holdClock.Set(short)
	testwait.Quiet(t, fmt.Sprintf("the token write's context, the hold clock moved to %s after the write began, past the try's %s and short of its guard at %s",
		short.Sub(began), takeOverCallTimeout, takeOverCallTimeout+duty.SetTokenMargin), write.Done(), contextEndSpan,
		"the context package ends a context derived from the fake hold clock's on a goroutine of its own, which no state of the test reaches")
	past := began.Add(takeOverCallTimeout + duty.SetTokenMargin + duty.SetTokenMargin/2)
	holdClock.Set(past)
	testwait.Receive(t, "the token write's context to end once the hold clock passed its guard", write.Done())
	if err := write.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the token write's context ended %v with the hold clock %s after the write began, want its deadline past its guard", err, past.Sub(began))
	}
	t.Logf("the token write's context was live %s after the write began and had ended at its deadline %s after it, its guard %s past its %s budget",
		short.Sub(began), past.Sub(began), duty.SetTokenMargin, takeOverCallTimeout)
	release()
	retry := past.Add(takeOverFirstRetry)
	holdClock.AwaitArmedAt(t, "the wait before the record's next try", retry)
	holdClock.Set(retry)
	testwait.Receive(t, "the take-over to record its subject at the next try", attempted)
	r.requireBoundOnce(t, r.d.config(r.d.tuning))
}

// loggedStepRetried is the error of the first try of step the intake logged as tried again
// (takeOverStepRetried), empty when it logged none.
func (r *leaseLossRig) loggedStepRetried(step string) string {
	for _, record := range r.logs() {
		if record["msg"] == takeOverStepRetried && record["step"] == step {
			ended, _ := record["error"].(string)
			return ended
		}
	}
	return ""
}

// joinAttemptBeforeStop answers a function that starts the row's attempt and answers the channel
// that attempt closes as it returns. It registers a cleanup that ends and joins a started attempt
// before the rig's cleanup stops the intake (newLeaseLossRigOn), since the stop reads and writes
// what the attempt writes; a row that fails before it starts its attempt joins nothing. The row
// registers the release of what holds the attempt's token write after this call, so that release
// runs first. The take-over's finish is bounded on the hold's fake clock, not on the attempt's
// context (finishTakeOver), so the join moves that clock to the bound's end, short of the hold's
// loss deadline, whose expiry would wait through the shared wait a cleanup after a give-up is
// past; for the same reason the join waits testwait.CleanupShare on the wall clock.
func (r *leaseLossRig) joinAttemptBeforeStop(t *testing.T) func(attempt func()) <-chan struct{} {
	t.Helper()
	holdClock := r.d.holdClock.(*clocktest.Fake)
	var (
		attempted chan struct{}
		finished  time.Time
	)
	t.Cleanup(func() {
		if attempted == nil {
			return
		}
		select {
		case <-attempted:
			return
		default:
		}
		holdClock.Set(finished)
		if _, joined := testwait.Within(attempted, testwait.CleanupShare); !joined {
			t.Errorf("the attempt had not returned %s after the row let go of its token write and moved the hold clock to %s, the end of its take-over's bound, so the intake's stop runs beside it; the hold clock has %v armed; its lines: %v",
				testwait.CleanupShare, finished.Format(time.RFC3339Nano), holdClock.Armed(), loggedMessages(r.logs()))
		}
	})
	return func(attempt func()) <-chan struct{} {
		finished = holdClock.Now().Add(takeOverFinishWithin)
		attempted = make(chan struct{})
		go func() {
			defer close(attempted)
			attempt()
		}()
		return attempted
	}
}

// lockHoldRow begins a transaction of the test's own that locks the intake's hold's row, so a token
// write waits for it until the test rolls that transaction back.
func (r *leaseLossRig) lockHoldRow(t *testing.T, ctx context.Context) pgx.Tx {
	t.Helper()
	blocker, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the hold's row: %v", err)
	}
	t.Cleanup(func() { _ = blocker.Rollback(context.Background()) })
	if _, err := blocker.Exec(ctx, `select 1 from duty_holds where name = $1 for update`, intakeHoldName(r.d.name)); err != nil {
		t.Fatalf("lock the hold's row: %v", err)
	}
	return blocker
}

// awaitBackendBlocked waits to see the backend pid active and waiting on a lock, the token write it
// runs blocked on the row a lockHoldRow transaction holds, or for attempted to close: the write's
// statement_timeout ends it once the budget has run on the database's clock, which a test process
// stalled that long would not have read in time, and the rows after this read how it ended.
func (r *leaseLossRig) awaitBackendBlocked(t *testing.T, ctx context.Context, pid uint32, attempted <-chan struct{}) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the token write's backend %d to be seen active and waiting on a lock", pid), func() (string, bool) {
		select {
		case <-attempted:
			return "the attempt ended", true
		default:
		}
		var state, waiting string
		if err := r.pool.QueryRow(ctx, `select coalesce(state, ''), coalesce(wait_event_type, '') from pg_stat_activity where pid = $1`, int64(pid)).Scan(&state, &waiting); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the state of the token write's backend %d: %v", pid, err)
		}
		return state + "/" + waiting, state == "active" && waiting == "Lock"
	})
}

// awaitBackendIdle waits until the database no longer shows the backend pid running a statement,
// so a token write it ran has finished, committed or rolled back, before the caller reads the row.
func (r *leaseLossRig) awaitBackendIdle(t *testing.T, ctx context.Context, pid uint32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the backend %d of the token write that ended to finish its statement", pid), func() (string, bool) {
		var state string
		err := r.pool.QueryRow(ctx, `select coalesce(state, '') from pg_stat_activity where pid = $1`, int64(pid)).Scan(&state)
		if errors.Is(err, pgx.ErrNoRows) {
			return "gone", true
		}
		if err != nil {
			t.Fatalf("read the state of the token write's backend %d: %v", pid, err)
		}
		return state, state != "active"
	})
}

// loggedError is the error of the first line the intake wrote with msg, and false when it wrote
// none.
func (r *leaseLossRig) loggedError(msg string) (string, bool) {
	for _, record := range r.logs() {
		if record["msg"] == msg {
			if err, ok := record["error"].(string); ok {
				return err, true
			}
			return "", true
		}
	}
	return "", false
}

// refusedDials makes a lease pool over the test's database whose new connections it refuses while
// refusing is set, as a network that refuses a connection does. As its tracer it notes the
// statement_timeout each statement on it sets (budgets) and the backend of the first token write's
// statement (awaitWriter), and sets refusing as that statement starts when refuseOnWrite is set.
// When holdFirstWrite is set, it holds the first token write's first statement as it starts,
// before anything of it is sent, until holdFirstWrite is closed, and sends that statement's context,
// the one the write acquired its connection with, on writeHeld.
type refusedDials struct {
	refusing       atomic.Bool
	refuseOnWrite  atomic.Bool
	holdFirstWrite chan struct{}
	writeHeld      chan context.Context
	mu             sync.Mutex
	set            []string
	writer         uint32
	heldWrite      bool
}

func (r *refusedDials) leases(t *testing.T, pool *store.Pool) DurableLeases {
	t.Helper()
	refusable := storetest.Reopened(t, &store.Store{Pool: pool}, func(config *pgxpool.Config) {
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			if r.refusing.Load() {
				return nil, errors.New("the test's network refuses the connection")
			}
			return dial(ctx, network, address)
		}
		tracers := []pgx.QueryTracer{r}
		if config.ConnConfig.Tracer != nil {
			tracers = append(tracers, config.ConnConfig.Tracer)
		}
		config.ConnConfig.Tracer = multitracer.New(tracers...)
	})
	return deliveryTestLeases(t, refusable.Pool)
}

func (r *refusedDials) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if r.noted(conn, data) {
		r.writeHeld <- ctx
		<-r.holdFirstWrite
	}
	return ctx
}

// noted notes what TraceQueryStart reads of a statement, and reports whether the tracer holds it:
// the first token write's first statement, when holdFirstWrite is set.
func (r *refusedDials) noted(conn *pgx.Conn, data pgx.TraceQueryStartData) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case strings.Contains(data.SQL, "set_config('statement_timeout'") && len(data.Args) == 1:
		if budget, ok := data.Args[0].(string); ok {
			r.set = append(r.set, budget)
		}
		if r.holdFirstWrite != nil && !r.heldWrite {
			r.heldWrite = true
			return true
		}
	case strings.Contains(data.SQL, "update duty_holds set token") && r.writer == 0:
		r.writer = conn.PgConn().PID()
		if r.refuseOnWrite.Load() {
			r.refusing.Store(true)
		}
	}
	return false
}

func (*refusedDials) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// budgets is the statement_timeouts the pool's statements have set so far, in order.
func (r *refusedDials) budgets() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.set)
}

// awaitWriter waits for the first token write's statement to start on the pool, and answers the
// pid of the backend it runs on.
func (r *refusedDials) awaitWriter(t *testing.T) uint32 {
	t.Helper()
	return testwait.Until(t, "the token write's statement to start", func() (uint32, bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.writer, r.writer != 0
	})
}

// holdToken reads the token the intake's hold's row records, under a lock on the row.
func (r *leaseLossRig) holdToken(t *testing.T, ctx context.Context) string {
	t.Helper()
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of the hold's token: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var token string
	if err := tx.QueryRow(ctx, `select token from duty_holds where name = $1 for update`, intakeHoldName(r.d.name)).Scan(&token); err != nil {
		t.Fatalf("read the hold's token: %v", err)
	}
	return token
}
