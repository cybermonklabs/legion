//go:build testhooks

package delivery

import (
	"errors"
	"fmt"
	"math"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestAStartChosenAfterARealLossOutlivesTheAttemptWhoseCreateFails(t *testing.T) {
	t.Parallel()
	ackWaitPastTheRun(t)
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	publisher, position := streamCreatedAgain(t, ctx, pool)
	copies := startThreeCopies(t, testnats.URL(t))
	var failing atomic.Bool
	failing.Store(true)
	failCreatesWhile(t, failing.Load)
	process := newTakeOverProcess(t, pool, copies.url)
	holdClock := fakeIntakeClock()
	process.intake.holdClock, process.intake.leases = holdClock, dayLongHoldRows{process.intake.leases}
	retrying := func(*heldDurable, time.Duration) { holdClock.Advance(takeOverFinishWithin) }
	tuningFor(t).retrying.Store(&retrying)

	process.intake.attempt(ctx)
	copies.StoreLaterFrom(1)
	passPosition(t, publisher, position)
	process.intake.attempt(ctx)
	if !createGivenUp(logs) || deliveryDurable(t, publisher) != nil {
		t.Fatalf("control: the attempt that chose the start did not give its create up: %s, %v", consumerState(publisher), logs())
	}
	if got := errorLines(logs(), consumernames.DispatchDeliveryDurable, map[string]uint64{"start_seq": position, "created_at": 1}); got != 1 {
		t.Errorf("the failed attempt wrote %d ERROR lines that name the position %d and the chosen start 1, want 1: %v", got, position, logs())
	}
	failing.Store(false)
	process.intake.stop(testwait.Context(t))

	next := newTakeOverProcess(t, pool, testnats.URL(t))
	next.intake.attempt(ctx)
	created := deliveryDurable(t, publisher)
	if next.delivers() == "" || created == nil || created.Config.OptStartSeq != 1 {
		t.Fatalf("the next process left the consumer %+v, want it created at the start 1 that the failed attempt chose: %v", created, logs())
	}
	awaitEverythingAcknowledged(t, publisher)
	if got, want := deliveryDurable(t, publisher).Delivered.Consumer, streamLastSeq(t, publisher); got != want {
		t.Errorf("the next process was delivered %d messages, want each of the %d stored since the loss", got, want)
	}
}

func TestAStartChosenAfterARealLossOutlivesTheAttemptWhoseDeleteFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		ownStart uint64
		next     bool
	}{
		{name: "the same process tries again", ownStart: 1},
		{name: "the next process tries again", ownStart: 3, next: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ackWaitPastTheRun(t)
			logs := captureIntakeLogs(t)
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			publisher := intakeTestClient(t)
			const handled, since = 12, 3
			for number := 1; number <= since; number++ {
				publishMergedPullRequest(t, publisher, number)
			}
			found := unboundDeliveryDurable(t, publisher, row.ownStart)
			copies := startThreeCopies(t, testnats.URL(t))
			copies.nameHandled(handled)
			deletes := testnats.StartUnansweredRelayOn(t, copies.url, "$JS.API.CONSUMER.DELETE."+testnatsstream.NotificationsStream+"."+consumernames.DispatchDeliveryDurable)
			deletes.Misdirect(0, math.MaxInt, "test.copies.nobody")
			process := newTakeOverProcess(t, pool, deletes.URL())
			holdClock := fakeIntakeClock()
			process.intake.holdClock, process.intake.leases = holdClock, dayLongHoldRows{process.intake.leases}
			retrying := func(d *heldDurable, _ time.Duration) {
				if d == &process.intake.heldDurable {
					holdClock.Advance(takeOverFinishWithin)
				}
			}
			tuningFor(t).retrying.Store(&retrying)

			process.intake.attempt(ctx)
			copies.StoreLaterFrom(1)
			process.intake.attempt(ctx)
			if got := deliveryDurable(t, publisher); got == nil || !got.Created.Equal(found.Created) || deletes.Sent() == 0 || recordedStart(t, ctx, pool) != 1 {
				t.Fatalf("control: the attempt that chose the start sent %d deletes, recorded the start %d and left %s; want its delete failed, the start 1 recorded and the consumer in place: %v",
					deletes.Sent(), recordedStart(t, ctx, pool), consumerState(publisher), logs())
			}
			deletes.Misdirect(0, 0, "")
			passPosition(t, publisher, handled+1)
			if row.next {
				process.intake.stop(testwait.Context(t))
				process = newTakeOverProcess(t, pool, copies.url)
			}
			process.intake.attempt(ctx)
			created := deliveryDurable(t, publisher)
			if process.delivers() == "" || created == nil || created.Created.Equal(found.Created) || created.Config.OptStartSeq != 1 {
				t.Fatalf("the attempt after the failed delete left the consumer %+v, want a new one at the chosen start 1: %v", created, logs())
			}
			awaitEverythingAcknowledged(t, publisher)
			if got, want := deliveryDurable(t, publisher).Delivered.Consumer, streamLastSeq(t, publisher); got != want {
				t.Errorf("the new consumer delivered %d messages, want each of the %d stored since the loss", got, want)
			}
			if row.next {
				return
			}
			letGo(t, ctx, publisher, process)
			process.intake.attempt(ctx)
			if again := deliveryDurable(t, publisher); process.delivers() == "" || again == nil || again.Config.OptStartSeq != handled+1 {
				t.Errorf("the process's later take-over, with the messages up to %d handled again, left the consumer %+v, want it created right after them: %v", handled, again, logs())
			}
		})
	}
}

func TestAStartAtTheStreamsEndOutlivesTheAttemptWhoseCreateFails(t *testing.T) {
	t.Parallel()
	ackWaitPastTheRun(t)
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	publisher := intakeTestClient(t)
	want := publishMergedPullRequest(t, publisher, 1) + 1
	var failing atomic.Bool
	failing.Store(true)
	failCreatesWhile(t, failing.Load)
	process := newTakeOverProcess(t, pool, testnats.URL(t))
	holdClock := fakeIntakeClock()
	process.intake.holdClock, process.intake.leases = holdClock, dayLongHoldRows{process.intake.leases}
	retrying := func(*heldDurable, time.Duration) { holdClock.Advance(takeOverFinishWithin) }
	tuningFor(t).retrying.Store(&retrying)
	process.intake.attempt(ctx)
	if !createGivenUp(logs) || deliveryDurable(t, publisher) != nil {
		t.Fatalf("control: the first attempt did not give its create up: %s, %v", consumerState(publisher), logs())
	}
	failing.Store(false)
	process.intake.stop(testwait.Context(t))
	publishMergedPullRequest(t, publisher, 2)

	next := newTakeOverProcess(t, pool, testnats.URL(t))
	next.intake.attempt(ctx)
	created := deliveryDurable(t, publisher)
	if next.delivers() == "" || created == nil || created.Config.OptStartSeq != want {
		t.Fatalf("the next process left the consumer %+v, want it created at %d, the stream's end at the failed attempt: %v", created, want, logs())
	}
	awaitEverythingAcknowledged(t, publisher)
	if got := deliveryDurable(t, publisher).Delivered.Consumer; got != 1 {
		t.Errorf("the next process was delivered %d messages, want the 1 published after the failed attempt", got)
	}
}

func TestACIIntakeAfterARealLossStartsAtTheFirstMessageOfTheStream(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		grows, fails bool
	}{
		{name: "whose end stays below the position"},
		{name: "whose end passes the position before the next attempt", grows: true},
		{name: "whose create fails once the start is chosen", grows: true, fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			calls := &recordingCI{}
			r, held := notificationsLaneWithoutItsDurable(t, calls)
			const fetched = 9
			r.moveNotificationsPosition(fetched)
			direct, copies := r.url, r.throughThreeCopies()
			lane, client := r.newLane(cievidence.NotificationsDurable)
			if err := lane.ensureCIDurable(t.Context()); !errors.Is(err, bus.ErrOldStreamEnd) || r.laneDurable(cievidence.NotificationsDurable) != nil {
				t.Fatalf("the first take-over after the loss = %v, want %v and nothing changed before a second answer: %s", err, bus.ErrOldStreamEnd, r.logs.String())
			}
			copies.StoreLaterFrom(1)
			last := held
			for i := 0; i == 0 || row.grows && last <= fetched; i++ {
				last = r.publishDelivery(contracts.GithubCIRepair, fmt.Sprintf("since-%d", i), repairOfARead)
			}
			if row.fails {
				refused := errors.New("the test refuses the create: the server answered 503")
				refuse := func() error { return refused }
				r.tuning.beforeCreate.Store(&refuse)
				ctx := t.Context()
				hold, err := duty.TryHold(ctx, lane.leases, intakeHoldName(lane.positionKey), lane.holder, duty.HoldOptions{
					TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin,
				})
				if err != nil || hold == nil {
					t.Fatalf("take the intake's hold before the refused create: hold %v, error %v", hold, err)
				}
				takeoverErr := lane.ensureCIDurable(ctx)
				if err := hold.Release(ctx); err != nil {
					t.Fatalf("release the intake's hold after the refused create: %v", err)
				}
				if !errors.Is(takeoverErr, refused) {
					t.Fatalf("control: the take-over whose create is refused = %v, want %v", takeoverErr, refused)
				}
			}
			said := func() int {
				return errorLines(loggedRecords(r.logs), cievidence.NotificationsDurable, map[string]uint64{"fetched_seq": fetched, "start_seq": 1})
			}
			if row.fails {
				if got := said(); got != 1 {
					t.Errorf("the failed attempt wrote %d ERROR lines that name the position %d and the chosen start 1, want 1: %s", got, fetched, r.logs.String())
				}
				r.tuning.beforeCreate.Store(nil)
				r.url = direct
				lane, client = r.newLane(cievidence.NotificationsDurable)
			}
			applied := calls.count()
			r.run(lane, client)
			created := testwait.Until(t, "the CI intake to create its durable again", func() (*natsgo.ConsumerInfo, bool) {
				info := r.laneDurable(cievidence.NotificationsDurable)
				return info, info != nil
			})
			if created.Config.OptStartSeq != 1 {
				t.Fatalf("after the loss the CI intake created its durable at %d, want the stream's first message", created.Config.OptStartSeq)
			}
			r.awaitLane(lane, last, created.Created)
			if got := calls.count() - applied; got != int(last-held) {
				t.Errorf("the CI intake applied %d messages, want each of the %d stored since the loss", got, last-held)
			}
			if got := said(); got != 1 {
				t.Errorf("the CI intake wrote %d ERROR lines that name the position %d and the chosen start 1, want 1: %s", got, fetched, r.logs.String())
			}
		})
	}
}
