package delivery

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// takeIdleOff turns the take's idle-transaction bound off for a test that holds the take open
// across its own steps and so does not target that bound (duty.HoldOptions.TakeIdle).
var takeIdleOff time.Duration

// lateTake wraps one process's lease pool and holds the take of the durable's hold until the test
// lets it go. duty sends the take in a transaction, which reaches lateTx; a take sent as one
// statement, outside a transaction, reaches Exec. reached closes in whichever of the two the take
// arrives at, and landed carries the answer of the commit, or of the one-statement send.
type lateTake struct {
	DurableLeases
	once    sync.Once
	reached chan struct{}
	release chan struct{}
	landed  chan error
	// take is the context the take was sent under, set before reached closes.
	take context.Context
	// beginner opens the transaction a take needs, read from the pool once at construction.
	beginner interface {
		BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
	}
	// late is closed once a take its caller gave up is on its way to the database on a context of
	// its own. Only a take sent as one statement reaches it: a transaction's take is rolled back.
	late     chan struct{}
	lateOnce sync.Once
	// loseAnswer makes the take's commit answer lostAnswer in place of nil: the row is committed
	// and the caller is told it is not. The row sets it before the intake starts.
	loseAnswer bool
	// letGo lets the take reach the database; a second call does nothing.
	letGo func()
}

// newLateTake is a lateTake on leases. It lets the take go at the test's cleanup too, so a row that
// fails before it calls letGo leaves no goroutine waiting.
func newLateTake(t *testing.T, leases DurableLeases) *lateTake {
	t.Helper()
	beginner, ok := leases.(interface {
		BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
	})
	if !ok {
		t.Fatalf("the test's lease pool (%T) opens no transaction, which a take needs", leases)
	}
	l := &lateTake{DurableLeases: leases, beginner: beginner, reached: make(chan struct{}), release: make(chan struct{}), landed: make(chan error, 1), late: make(chan struct{})}
	l.letGo = sync.OnceFunc(func() { close(l.release) })
	t.Cleanup(l.letGo)
	return l
}

// BeginTx opens a transaction of the pool's, in the wrapper that holds this row's take (lateTx).
func (l *lateTake) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := l.beginner.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &lateTx{Tx: tx, take: l}, nil
}

// takeEnded reports whether the context the take was sent under has ended. Reading its Err makes a
// context on a fake clock (clocktest) take its parent's end at once rather than on a goroutine of
// its own, so once a run's end has ended the take's context, the take is answered with that end
// before the test lets the take go (letGo).
func (l *lateTake) takeEnded() bool { return l.take.Err() != nil }

// Exec sends every statement but the take as it comes. A take reaches it only if duty sends it as
// one statement, outside a transaction: let go while its context lasts, it lands as the row asks
// (loseAnswer); where its context ends first, the caller is answered with that end, and the
// statement reaches the database afterwards on a context of its own. duty's own take goes through
// the transaction (lateTx).
func (l *lateTake) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	if !strings.HasPrefix(sql, "insert into duty_holds") {
		return l.DurableLeases.Exec(ctx, sql, arguments...)
	}
	l.once.Do(func() {
		l.take = ctx
		close(l.reached)
	})
	select {
	case <-l.release:
		tag, err := l.DurableLeases.Exec(context.WithoutCancel(ctx), sql, arguments...)
		l.landed <- err
		if err == nil && l.loseAnswer {
			return tag, lostAnswer
		}
		return tag, err
	case <-ctx.Done():
		l.lateOnce.Do(func() { close(l.late) })
		go func() {
			<-l.release
			_, err := l.DurableLeases.Exec(context.Background(), sql, arguments...)
			l.landed <- err
		}()
		return pgconn.CommandTag{}, ctx.Err()
	}
}

// lostAnswer is what a commit answers where the row asked for an answer that never arrives: the
// commit landed, and the caller is told it did not.
var lostAnswer = errors.New("the commit's answer never reached this process")

// lateTx is one transaction of a lateTake's pool: it holds the take's insert until the test lets
// it go, and answers the commit as the row asked.
type lateTx struct {
	pgx.Tx
	take *lateTake
}

// Exec sends the statement, and holds the take's insert in the transaction until the test lets it
// go: the row is written and its lock held meanwhile, as a take whose answer this process waits
// for holds it.
func (t *lateTx) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	tag, err := t.Tx.Exec(ctx, sql, arguments...)
	if !strings.HasPrefix(sql, "insert into duty_holds") {
		return tag, err
	}
	t.take.once.Do(func() {
		t.take.take = ctx
		close(t.take.reached)
	})
	select {
	case <-t.take.release:
	case <-ctx.Done():
	}
	return tag, err
}

// Commit commits, and answers lostAnswer in place of nil where the row asked for a commit whose
// answer never arrives (lateTake.loseAnswer): the row is committed and the caller is told it is
// not, which is the one way a take leaves a row no hold here renews or frees.
func (t *lateTx) Commit(ctx context.Context) error {
	err := t.Tx.Commit(context.WithoutCancel(ctx))
	t.take.landed <- err
	if err == nil && t.take.loseAnswer {
		return lostAnswer
	}
	return err
}

// startIntakeWithHeldTake runs one intake whose take of the durable's hold is held in the database
// (lateTake), and returns it with its pool and the run's cancel, once the take has reached the
// database. The caller lets the take go.
func startIntakeWithHeldTake(t *testing.T, loseAnswer bool) (leases *lateTake, pool *store.Pool, endRun context.CancelFunc, ran <-chan struct{}) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	client := intakeTestClient(t)
	leases = newLateTake(t, deliveryTestLeases(t, pool))
	leases.loseAnswer = loseAnswer
	durable := newHeldDurable(tuningFor(t), client, leases, deliveryConsumerConfig, intakeKeyWithoutWindow, func(*intakeDelivery, intakeMessage) {})
	durable.holdClock = fakeIntakeClock()
	durable.takeIdle = &takeIdleOff
	run, cancel := context.WithCancel(ctx)
	ending := make(chan struct{})
	go func() {
		defer close(ending)
		durable.run(run)
	}()
	testwait.Receive(t, "the intake's take of the hold to reach the database", leases.reached)
	return leases, pool, cancel, ending
}

// requireHoldFree fails t unless the durable's hold has no time left on the database's clock: a
// standby takes the durable over at its next try rather than one intakeHoldTTL (15 s) later.
func requireHoldFree(t *testing.T, pool *store.Pool, what string) {
	t.Helper()
	name := intakeHoldName(bus.DispatchDeliveryDurable)
	if _, left, err := duty.HoldToken(context.Background(), pool, name); err != nil || left > 0 {
		t.Fatalf("after the intake stopped, %s left the hold %s live for %s (error %v); want it free, so a standby takes the durable over at its next try", what, name, left, err)
	}
}

// An intake whose run ends while its take of the durable's hold is still in the database leaves no
// hold behind, in either of the two ways that take can end.
//
//   - The run's end reaches the intake before the take commits. The take is rolled back
//     (duty.TryHold, which commits only while its context lasts), so the row it inserted is gone
//     and nothing holds the name. Without that, the take committed after the intake had given it
//     up and held the name for one intakeHoldTTL, with no hold in this process to renew or free
//     it: a standby then took the durable over 15 s late.
//   - The commit's answer never reaches the intake, though it committed. TryHold lapses the row
//     before returning; if that lapse fails, the intake retries it before its next try and at stop.
func TestAnIntakeWhoseRunEndsWithItsTakeInFlightLeavesTheHoldFree(t *testing.T) {
	t.Parallel()
	t.Run("the run ends before the take commits", func(t *testing.T) {
		t.Parallel()
		leases, pool, endRun, ran := startIntakeWithHeldTake(t, false)
		endRun()
		if !leases.takeEnded() {
			t.Fatal("control: the run's end did not end the take's context, so the take was never given up")
		}
		// On the transaction path, the insert is rolled back before the run returns. On the
		// one-statement control, it reaches the database only after the stop.
		testwait.Receive(t, "the intake's run to return", ran)
		leases.letGo()
		select {
		case <-leases.late:
			if err := testwait.Receive(t, "the given-up take to reach the database", leases.landed); err != nil {
				t.Logf("the given-up take answered %v once it reached the database", err)
			}
		default:
		}
		requireHoldFree(t, pool, "its take")
	})
	t.Run("the commit's answer never reaches the intake", func(t *testing.T) {
		t.Parallel()
		leases, pool, endRun, ran := startIntakeWithHeldTake(t, true)
		leases.letGo()
		if err := testwait.Receive(t, "the take's commit to reach the database", leases.landed); err != nil {
			t.Fatalf("control: the commit answered %v; want it to land, with only its answer lost", err)
		}
		// The intake read no answer, so it holds no hold and goes on standing by; its run ends as
		// a process's does.
		endRun()
		testwait.Receive(t, "the intake's run to return", ran)
		requireHoldFree(t, pool, "the commit whose answer it never read")
	})
}

var errFirstLapse = errors.New("the first cleanup lapse failed")

type failFirstLapse struct {
	*lateTake
	failed atomic.Bool
}

func (f *failFirstLapse) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.HasPrefix(sql, "with lapsed as") && f.failed.CompareAndSwap(false, true) {
		return pgconn.CommandTag{}, errFirstLapse
	}
	return f.lateTake.Exec(ctx, sql, args...)
}

// If an unanswered take's first lapse fails, the next try must retry that lapse before it reads
// the row. Otherwise it finds its own unrenewed hold live and stands by until the TTL passes.
func TestAnIntakeRetriesAnUnansweredTakesFailedLapseBeforeStandingBy(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	client := intakeTestClient(t)
	held := newLateTake(t, deliveryTestLeases(t, pool))
	held.loseAnswer = true
	leases := &failFirstLapse{lateTake: held}
	durable := newHeldDurable(tuningFor(t), client, leases, deliveryConsumerConfig, intakeKeyWithoutWindow, func(*intakeDelivery, intakeMessage) {})
	durable.holdClock = fakeIntakeClock()
	durable.takeIdle = &takeIdleOff
	done := make(chan struct{})
	go func() { durable.takeHold(ctx); close(done) }()
	testwait.Receive(t, "the take to reach the database", held.reached)
	held.letGo()
	if err := testwait.Receive(t, "the take's commit to land", held.landed); err != nil {
		t.Fatalf("control: the take did not commit: %v", err)
	}
	testwait.Receive(t, "the unanswered take to return", done)
	if !leases.failed.Load() || !durable.unsettled.Pending() {
		t.Fatal("control: the first cleanup did not fail and leave the take unanswered")
	}
	held.loseAnswer = false
	durable.takeHold(ctx)
	if durable.hold == nil {
		t.Fatal("the next try stood by on its own unanswered take instead of retrying its failed lapse")
	}
	t.Cleanup(func() { _ = durable.hold.Release(context.Background()) })
}

// When the first cleanup of an unanswered take fails and the run stops before another try, its
// stop retries the lapse. The committed row must be free rather than kept for the hold's TTL.
func TestAnIntakeStoppingAfterAFailedLapseRetriesIt(t *testing.T) {
	t.Parallel()
	pool, parent := deliveryTestPool(t)
	seedDeliverySettings(t, parent, pool)
	client := intakeTestClient(t)
	held := newLateTake(t, deliveryTestLeases(t, pool))
	held.loseAnswer = true
	leases := &failFirstLapse{lateTake: held}
	tuning := tuningFor(t)
	attempted := make(chan struct{}, 1)
	hook := func(*heldDurable) { attempted <- struct{}{} }
	tuning.attempted.Store(&hook)
	durable := newHeldDurable(tuning, client, leases, deliveryConsumerConfig, intakeKeyWithoutWindow, func(*intakeDelivery, intakeMessage) {})
	durable.holdClock = fakeIntakeClock()
	durable.takeIdle = &takeIdleOff
	ctx, cancel := context.WithCancel(parent)
	stopped := make(chan struct{})
	go func() { defer close(stopped); durable.run(ctx) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the intake run to stop", stopped)
	})
	testwait.Receive(t, "the take to reach the database", held.reached)
	held.letGo()
	if err := testwait.Receive(t, "the take's commit to land", held.landed); err != nil {
		t.Fatalf("control: the take did not commit: %v", err)
	}
	testwait.Receive(t, "the failed first take to return", attempted)
	if !leases.failed.Load() || !durable.unsettled.Pending() {
		t.Fatal("control: the first cleanup did not fail and leave the take unanswered")
	}
	cancel()
	testwait.Receive(t, "the intake run to stop", stopped)
	requireHoldFree(t, pool, "the unanswered take after its first lapse failed")
}
