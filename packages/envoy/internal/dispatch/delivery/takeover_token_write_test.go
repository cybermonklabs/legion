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
	blocker := r.lockHoldRow(t, ctx)

	attempted := make(chan struct{})
	go func() {
		defer close(attempted)
		// The test's own context, not ctx: ctx ends as the row's waits give up, and would end the
		// write with them, so a write no bound ends would answer the wait that should fail.
		r.d.attempt(t.Context())
	}()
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
	blocker := r.lockHoldRow(t, ctx)

	attempted := make(chan struct{})
	go func() {
		defer close(attempted)
		r.d.attempt(ctx)
	}()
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
type refusedDials struct {
	refusing      atomic.Bool
	refuseOnWrite atomic.Bool
	mu            sync.Mutex
	set           []string
	writer        uint32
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
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case strings.Contains(data.SQL, "set_config('statement_timeout'") && len(data.Args) == 1:
		if budget, ok := data.Args[0].(string); ok {
			r.set = append(r.set, budget)
		}
	case strings.Contains(data.SQL, "update duty_holds set token") && r.writer == 0:
		r.writer = conn.PgConn().PID()
		if r.refuseOnWrite.Load() {
			r.refusing.Store(true)
		}
	}
	return ctx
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
