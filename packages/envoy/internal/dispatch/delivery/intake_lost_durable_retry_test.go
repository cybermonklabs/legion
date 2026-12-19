package delivery

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testwait"
)

// failFirstTokenWrite is a hold's pool whose first token write (duty.Hold.SetToken's statement),
// once armed, fails, as one the database refused while it was briefly out of reach; every other
// statement reaches the database.
type failFirstTokenWrite struct {
	DurableLeases
	armed atomic.Bool
}

func (f *failFirstTokenWrite) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	if strings.HasPrefix(sql, holdTokenWrite) && f.armed.CompareAndSwap(true, false) {
		return pgconn.CommandTag{}, errCutOff
	}
	return f.DurableLeases.Exec(ctx, sql, arguments...)
}

// holdTokenWrite opens the statement a hold writes its token with, duty.Hold.SetToken's, which the
// duty package keeps to itself.
const holdTokenWrite = "update duty_holds set token = "

// The start of a durable a holder finds gone is recorded in the hold's token even when the first
// write of it fails: the holder tries the write again while it holds the hold, and takes the start
// as recorded only once it has landed (recordLoss). Tried once, as before, a failed write left the
// token with no start, so a holder after this one that found the durable still gone would read no
// start. The test arms one failure of the next token write, holds the durable's consumer lease so
// no take-over runs, deletes the durable and moves the holder's hold clock to the check that finds
// it gone; the retry waits on that clock, its wait reported by the tuning's retrying hook, and the
// test moves the clock there. The hold's row lasts a day on the database's clock (dayLongHoldRows),
// so the renewals the moves bring land however much wall time a loaded machine puts between them.
func TestALostDurablesStartIsRecordedOnceItsWriteLandsAfterAFailedTry(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 63)
	publisher := intakeTestClient(t)
	checks := make(chan struct{}, 1)
	checked := func() {
		select {
		case checks <- struct{}{}:
		default:
		}
	}
	tuningFor(t).checked.Store(&checked)
	retries := make(chan time.Duration, 1)
	retrying := func(_ *heldDurable, wait time.Duration) {
		select {
		case retries <- wait:
		default:
		}
	}
	tuningFor(t).retrying.Store(&retrying)

	leases := &failFirstTokenWrite{DurableLeases: dayLongHoldRows{deliveryTestLeases(t, pool)}}
	holdClock := fakeIntakeClock()
	start := holdClock.Now()
	intake := newIntake(tuningFor(t), intakeTestClient(t), pool, leases, newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.holdClock = holdClock
	startIntake(t, intake)
	awaitPushBound(t, publisher, "", "the intake never bound its durable")
	moveToCheck := func(n int) {
		t.Helper()
		holdClock.AwaitArmedAt(t, fmt.Sprintf("the intake's check %d of its durable", n), start.Add(time.Duration(n)*intakeHoldRenew))
		holdClock.Set(start.Add(time.Duration(n) * intakeHoldRenew))
	}
	publishPullRequestEnvelope(t, publisher, "acme", "widgets", 6301, openedForKey(6301, key, "6301630163016301630163016301630163016301"))
	floor := publishPullRequestEnvelope(t, publisher, "acme", "widgets", 6302, openedForKey(6302, key, "6302630263026302630263026302630263026302"))
	awaitAcknowledged(t, publisher)
	moveToCheck(1)
	testwait.Receive(t, "the intake's check that reads the ack floor at the second pull request", checks)

	taken, release := make(chan struct{}), make(chan struct{})
	go func() {
		duty.Exclusive(ctx, nil, deliveryTestLeases(t, pool), consumerLease(bus.DispatchDeliveryDurable), time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	t.Cleanup(sync.OnceFunc(func() { close(release) }))
	testwait.Receive(t, fmt.Sprintf("the test to take the %s lease", consumerLease(bus.DispatchDeliveryDurable)), taken)
	if err := publisher.JS().DeleteConsumer(bus.Stream, bus.DispatchDeliveryDurable); err != nil {
		t.Fatalf("delete the delivery durable: %v", err)
	}
	leases.armed.Store(true)
	moveToCheck(2)
	wait := testwait.Receive(t, "the intake to wait to try the failed write of the lost durable's start again", retries)
	holdClock.AwaitArmedAt(t, "the intake's wait before it tries the write again", holdClock.Now().Add(wait))
	holdClock.Set(holdClock.Now().Add(wait))
	var token string
	waitFor(t, func() bool {
		read, _, err := duty.HoldToken(ctx, pool, intakeHoldName(bus.DispatchDeliveryDurable))
		token = read
		return err == nil && parseIntakeHoldToken(read).start == floor+1
	}, func() string {
		return fmt.Sprintf("the hold's token after the retried write is %q, want it to record the start %d", token, floor+1)
	})
}
