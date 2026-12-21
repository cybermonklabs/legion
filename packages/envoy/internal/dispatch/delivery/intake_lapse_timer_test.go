package delivery

// The standby's lapse timer (heldDurable.run): a standby that finds the durable's hold held live
// arms a timer to the lapse its read found, and tries for the hold again when it fires. The rows
// here hold the two things asked of that timer: it never displaces a holder that holds the hold
// live, and it fires nothing once the standby has stopped or has taken the hold another way.
//
// Each row runs its standby on a hold clock only the row moves (holdTries), so the standby's
// polls, its lapse timer and its tries come at the moments the row sets, and each verdict reads
// that clock, never the wall clock. Whether a hold is live is the database's to say: the hold's
// row lapses on Postgres's now(), which no clock of the test moves, so a row writes the hold's row
// itself where time on that clock matters (holdElsewhere, setHoldRowLeft, passHoldRowTime,
// holdRenewals.leadNext, leftAtRead.setNext), as lapseHoldRow and keepHoldRowLive do
// (dispatch://INFRA-3149/comment/cc01d314-cbbc-4990-b232-cb40ac523f86, item 6).

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldElsewhereFor is how long a hold a row of this file writes stays live on the database's clock
// before the row moves it: past anything the row waits for, so no stall of the machine lapses it
// first. A standby's read finds about that much left, and arms its lapse timer that far out on its
// hold clock.
const heldElsewhereFor = time.Hour

// renewsPoll is how often the standby of
// TestAHolderThatRenewsBetweenAStandbysReadAndItsLapseTimerKeepsTheHold polls
// (heldDurable.bindEvery): one poll comes between its first read, which finds heldElsewhereFor
// left, and the lapse that read found, and the next poll comes past that lapse.
const renewsPoll = 40 * time.Minute

// renewalLead is how long before the lapse the standby's first read found the holder's renewal of
// TestAHolderThatRenewsBetweenAStandbysReadAndItsLapseTimerKeepsTheHold lands, on the database's
// clock (holdRenewals.leadNext places it there): less than intakeHoldTTL, so the expiry the renewal
// writes carries the hold past that lapse. The holder's second renewal is placed by a lead of
// heldElsewhereFor, past the database's clock as that renewal's own call reads it, so it lands on a
// live row however long the row's steps since the first took. Each renewal writes its expiry on
// Postgres's now(), so the row's own steps from the latest renewal it lets land to its read of the
// hold before the timer must take less than intakeHoldTTL less renewalLead of the wall clock: the
// row checks that read, and fails as not arranged where they took longer. From that read to the
// timer's own read no wall-clock time counts, since the row sets the hold's time left in the timer's
// read's own transaction (leftAtRead.setNext).
const renewalLead = 2 * time.Second

// expiryReadSlack is how far a hold's time left as duty.HoldToken reads it, in whole microseconds,
// may stand from the bounds a row reads off the hold's row (readHold, in float seconds) around it:
// the rounding of the two units, never time passing.
const expiryReadSlack = time.Millisecond

// A holder whose renewal lands between a standby's read of its hold and the moment the lapse timer
// that read armed fires keeps its hold. The timer fires and the standby attempts: the attempt reads
// the hold again, finds it live with the time the renewal gave it, stands by, and arms to that.
// One process holds the hold throughout, and it is the holder: no statement of the standby's
// takes the hold, the hold's row names the holder with its token unchanged, the holder's own
// renewal affected its row and moved its loss deadline on, so its hold still covers its delivery
// once its hold clock has passed the loss deadline it had before, the durable still delivers to
// the holder's subject, and the holder handles a message published afterwards.
//
// The ordering is set on clocks the row moves. Each process's hold clock is a fake only the row
// moves (holdTries); the database's now() is not, so the row moves the hold's row itself where time
// on that clock matters: with the standby's clock at its poll (passHoldRowTime), in each renewal's
// own call (holdRenewals.leadNext) and in the timer's read's own transaction (leftAtRead.setNext).
// The holder takes the durable over at its first try, and the row writes its hold's row live
// heldElsewhereFor on, as the standby starts. The standby's first try reads the hold live and arms
// its timer to the lapse that read found; the time it found is held to the database's expiry read
// just before and just after it. Its next poll comes renewsPoll later, before that lapse, and the
// row fails that poll's read (holdReads.failWhile), as a read Postgres does not answer fails: the
// timer must stay armed at the lapse the read before it found. The row then moves the standby's
// clock to renewalLead before that lapse, and moves the holder's clock to its next renewal, which
// lands renewalLead before the hold's row lapses on the database's clock (holdRenewals.leadNext):
// the row requires that the renewal affected the holder's row, that it moved the row's expiry at
// least intakeHoldTTL less renewalLead past the lapse the lead set (the renewal writes
// intakeHoldTTL past a now() no earlier than that set) and no more than intakeHoldTTL past the
// database's clock as the renewal's own call read it once the renewal had answered, and that it
// moved the holder's loss deadline on. It then moves the holder's clock to the loss deadline it had
// before, which brings the holder's next renewal, placed by a lead of heldElsewhereFor, and
// requires that it affected the holder's row too: neither renewal depends on how long the row's own
// steps took before or after it.
// It moves the holder's clock to a renewal only once the hold's renewal loop has armed that tick,
// and takes the renewal as handled only once the loop has armed the tick after it, which
// the loop does after the renewal's answer has moved the loss deadline (renewalTicks). The row then
// moves the standby's clock on to the lapse, which fires the timer. The timer's read goes to
// Postgres in a transaction that first sets the holder's row to lapse what the row's read just
// before found less renewalLead past the database's clock (leftAtRead.setNext), as renewalLead
// passing on that clock would leave it. Both statements read the transaction's one now(), so the
// timer's read finds exactly that time left, however long the machine stalls between the row's
// steps or between the two statements. The row holds the time the timer's read found to the time
// left the set wrote and to the database's expiry read after it. The timer's attempt comes at the
// lapse, before the standby's next poll. Without the renewal, the timer's read would find the hold
// lapsed at that moment, and the standby would take it. The row fails rather than prove nothing
// when its arrangement missed.
//
// What keeps the holder is the attempt's own read of the hold, and behind it the take's condition
// in Postgres (duty.TryHold): a standby whose timer path ignores what its read found still takes
// nothing, its take affecting no row, and one that also takes without that condition takes the
// hold from the holder here, which this row fails.
func TestAHolderThatRenewsBetweenAStandbysReadAndItsLapseTimerKeepsTheHold(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	holderTries := newHoldTries()
	holder := newTakeOverProcess(t, pool, natsURL)
	holderTries.on(holder.intake)
	renewals := &holdRenewals{DurableLeases: holder.intake.leases, ticks: watchRenewalTicks(holderTries, holder.intake)}
	holder.intake.leases = renewals
	startIntake(t, holder.intake)
	if !holderTries.first(t, "the holder's try as it started") {
		t.Fatalf("the row is not arranged: the holder did not take the durable over at its try as it started: %s", consumerState(publisher))
	}
	held, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable the holder bound: %v", err)
	}
	delivering := subscribedDelivery(holder.intake)
	if delivering == nil {
		t.Fatal("the row is not arranged: the holder bound the durable with no delivery of its own")
	}
	// The hold was taken, and the holder's run began, at the moment its hold clock stands at: its
	// renewals and its checks of the durable fall intakeHoldRenew apart from there.
	taken := delivering.hold.Deadline().Add(-(intakeHoldTTL - intakeHoldMargin))
	if now := holderTries.clock.Now(); !now.Equal(taken) {
		t.Fatalf("the row is not arranged: the holder's hold clock moved to %s while it took the durable over, from %s where it took the hold", now, taken)
	}
	// The hold's renewal loop arms its first tick on a goroutine of its own (duty.TryHold), which can
	// come after the try. The row moves the holder's clock only once it has: a move before that arm
	// would place the tick intakeHoldRenew past the move rather than at it.
	if tick := renewals.ticks.next(t, "the hold's renewal loop to arm its first renewal (duty.Hold.renew)"); tick.stopped || !tick.at.Equal(taken.Add(intakeHoldRenew)) {
		t.Fatalf("the hold's renewal loop %s, want its first renewal armed at %s, intakeHoldRenew past the take", tick, taken.Add(intakeHoldRenew))
	}
	// The take-over records the holder's subject as the hold's token after it has bound the
	// durable (heldDurable.recordBound).
	owner := holdOwner{holder: holder.intake.holder.String(), token: held.Config.DeliverSubject}
	waitFor(t, func() bool { return readHoldOwner(t, ctx, pool) == owner }, func() string {
		return fmt.Sprintf("the hold's row names %+v, want the holder's %+v", readHoldOwner(t, ctx, pool), owner)
	})
	setHoldRowLeft(t, pool, holder.intake.holder, heldElsewhereFor)

	standbyTries := newHoldTries()
	standby := newTakeOverProcess(t, pool, natsURL)
	standbyTries.on(standby.intake)
	standby.intake.bindEvery = renewsPoll
	atRead := &leftAtRead{DurableLeases: standby.intake.leases, ctx: ctx}
	reads := &holdReads{DurableLeases: atRead}
	standby.intake.leases = reads
	var failing atomic.Bool
	reads.failWhile(func(time.Time) bool { return failing.Load() })
	var attemptsMu sync.Mutex
	var attempts []time.Time
	standby.intake.attemptHook = func() {
		attemptsMu.Lock()
		defer attemptsMu.Unlock()
		attempts = append(attempts, standbyTries.clock.Now())
	}
	started := standbyTries.clock.Now()
	leftBefore := readHold(t, ctx, pool).left
	startIntake(t, standby.intake)
	if standbyTries.first(t, "the standby's try as it started") {
		t.Fatalf("two holders: the standby took the durable over at its try as it started, while the holder held the hold live: the hold's row names %+v, the holder is %s; %s",
			readHoldOwner(t, ctx, pool), holder.intake.holder, consumerState(publisher))
	}
	leftAfter := readHold(t, ctx, pool).left
	lapse := lapseArmedBy(t, standbyTries, reads, "the standby's try as it started")
	armedLeft := lapse.Sub(started)
	if armedLeft > leftBefore+expiryReadSlack || armedLeft < leftAfter-expiryReadSlack {
		t.Fatalf("the standby's first read found the hold with %s left, where the hold's row on the database's clock had %s left just before that read and %s just after it",
			armedLeft, leftBefore, leftAfter)
	}

	failing.Store(true)
	passHoldRowTime(t, pool, renewsPoll)
	standbyTries.clock.Advance(renewsPoll)
	if standbyTries.ended(t, "the standby's poll between its first read and the lapse that read found") {
		t.Fatalf("two holders: the standby's poll, whose read the row failed, took the durable over from the holder: %s", consumerState(publisher))
	}
	failing.Store(false)
	noted, _ := reads.noted()
	if poll := noted[len(noted)-1]; len(noted) != 2 || poll.err != errCutOff {
		t.Fatalf("the row is not arranged: the standby's poll between its first read and the lapse did not read the hold once and fail: its reads %s",
			readsFrom(noted, noted[0].sent))
	}
	if armed := standbyTries.clock.Armed(); !slices.Contains(armed, lapse) {
		t.Fatalf("the standby's poll, whose read failed, left no lapse timer armed at %s, the lapse its first read found: armed %v", lapse, armed)
	}

	standbyTries.clock.Set(lapse.Add(-renewalLead))
	beforeRenewal := delivering.hold.Deadline()
	renewals.leadNext(renewalLead)
	renewal := renewals.next(t, taken.Add(intakeHoldRenew), taken.Add(2*intakeHoldRenew), "the holder's renewal after the standby's poll")
	requireLeadRenewal(t, renewal, "the holder's renewal")
	seen := renewal.lead
	if after := delivering.hold.Deadline(); !after.After(beforeRenewal) {
		t.Fatalf("the holder's renewal affected its row, and its loss deadline stayed at %s, not past %s, where it stood before the renewal", after, beforeRenewal)
	}
	// The expiry the renewal wrote is held to the database's clock as the renewal's own call read it,
	// at the lead's set before the renewal (leadSeen.expiry, renewalLead past that clock) and after
	// the renewal had answered (leadSeen.answered), not to that clock as this read finds it: the time
	// from the renewal to this read is the row's own steps, and the time from the renewal to the read
	// after it a step of the double's, either of which a loaded machine can stretch past
	// intakeHoldTTL, and nothing acts on the hold's row meanwhile.
	renewed := readHold(t, ctx, pool)
	if renewed.expires.Before(seen.expiry.Add(intakeHoldTTL-renewalLead)) || renewed.expires.After(seen.answered.Add(intakeHoldTTL)) {
		t.Fatalf("the holder's renewal left the hold's row expiring at %s, where the lead's set before it gave the row until %s and the database's clock read %s once the renewal had answered; want at least intakeHoldTTL (%s) less renewalLead (%s) past the lead's lapse and no more than intakeHoldTTL past that read",
			renewed.expires, seen.expiry, seen.answered, intakeHoldTTL, renewalLead)
	}
	// Past the loss deadline the hold had before the renewal, which only the renewal moved on. The
	// move passes the holder's next renewal too, which the row lets land before it reads the hold,
	// placed by a lead of heldElsewhereFor: the row's own steps since the first renewal can stretch
	// past intakeHoldTTL, and a renewal renews no row that has lapsed (duty.Hold.renew). The lead
	// needs only to leave the row live.
	renewals.leadNext(heldElsewhereFor)
	again := renewals.next(t, beforeRenewal, taken.Add((beforeRenewal.Sub(taken)/intakeHoldRenew+1)*intakeHoldRenew),
		"the holder's renewal on the way to the loss deadline it had before the first")
	requireLeadRenewal(t, again, "the holder's second renewal")
	if !delivering.holdCovers() {
		t.Fatalf("the holder's hold no longer covers its delivery at %s on its hold clock, the loss deadline it had before its renewal: its loss deadline is %s",
			holderTries.clock.Now(), delivering.hold.Deadline())
	}

	leftPre := readHold(t, ctx, pool).left
	if leftPre <= renewalLead {
		t.Fatalf("the row is not arranged: the renewed hold had %s left on the database's clock before the standby's timer, %s before the lapse; the steps since the holder's latest renewal took longer than its intakeHoldTTL (%s) allows",
			leftPre, renewalLead, intakeHoldTTL)
	}
	atRead.setNext(holder.intake.holder, leftPre-renewalLead)
	standbyTries.clock.Set(lapse)
	took := standbyTries.ended(t, "the standby's lapse timer's try")
	if set, ran := atRead.noted(); ran && (set.err != nil || set.rows != 1) {
		t.Fatalf("the row is not arranged: in the timer's read's own transaction, the row was to set the holder's row to lapse %s past the database's clock, and that set affected %d rows (error %v)",
			leftPre-renewalLead, set.rows, set.err)
	}
	if took {
		t.Fatalf("two holders: the standby's lapse timer took the durable over from the holder, whose renewal landed after the standby's read: the hold's row names %+v, the holder is %s; %s",
			readHoldOwner(t, ctx, pool), holder.intake.holder, consumerState(publisher))
	}
	leftPost := readHold(t, ctx, pool).left
	noted, execs := reads.noted()
	if len(noted) != 3 {
		t.Fatalf("the standby read the hold %d times as its lapse timer fired, want once: its reads since it started %s",
			len(noted)-2, readsFrom(noted, noted[0].sent))
	}
	fired := noted[2]
	for _, exec := range execs {
		if exec.rows > 0 {
			t.Fatalf("two holders: a statement of the standby's affected %d rows: it took the hold from the holder; the hold's row now names %+v, the holder is %s",
				exec.rows, readHoldOwner(t, ctx, pool), holder.intake.holder)
		}
	}
	if now := readHoldOwner(t, ctx, pool); now != owner {
		t.Fatalf("the hold was displaced: its row names %+v, want the holder's %+v", now, owner)
	}
	if fired.err != nil || fired.left > leftPre-renewalLead+expiryReadSlack || fired.left < leftPost-expiryReadSlack {
		t.Fatalf("the standby's lapse timer's read found the hold with %s left (error %v), want the time the holder's renewal gave it: the hold's row on the database's clock had %s left just before that read and %s just after it",
			fired.left, fired.err, leftPre-renewalLead, leftPost)
	}
	rearmed := lapse.Add(fired.left)
	if armed := standbyTries.clock.Armed(); !slices.Contains(armed, rearmed) {
		t.Fatalf("the standby's lapse timer's read found the hold live until %s on its hold clock, and the standby armed no lapse timer there: armed %v",
			rearmed, armed)
	}
	attemptsMu.Lock()
	made := slices.Clone(attempts)
	attemptsMu.Unlock()
	nextPoll := started.Add(2 * renewsPoll)
	if want := []time.Time{started, started.Add(renewsPoll), lapse}; !slices.EqualFunc(made, want, time.Time.Equal) || !lapse.Before(nextPoll) {
		t.Fatalf("the standby attempted at %v on its hold clock, want at its start, at its poll and at the lapse its first read found, %v, before its next poll at %s",
			made, want, nextPoll)
	}
	if subscribedDelivery(standby.intake) != nil {
		t.Fatal("the standby subscribed to the durable the holder holds")
	}
	if subscribedDelivery(holder.intake) != delivering || !delivering.holdCovers() {
		t.Fatalf("the holder no longer holds its hold: its delivery is the one it bound %t, and its hold covers it %t",
			subscribedDelivery(holder.intake) == delivering, delivering.holdCovers())
	}
	info := awaitPushBound(t, publisher, "", "the durable the holder holds is bound to nobody")
	if info.Config.DeliverSubject != held.Config.DeliverSubject {
		t.Fatalf("the durable delivers to %s, want the holder's subject %s", info.Config.DeliverSubject, held.Config.DeliverSubject)
	}
	publishMergedPullRequest(t, publisher, 41)
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.Config.DeliverSubject == held.Config.DeliverSubject && info.AckFloor.Stream > held.AckFloor.Stream && info.NumAckPending == 0
	}, func() string {
		return "the holder did not handle a message published once the standby's timer had fired: " + consumerState(publisher)
	})
	t.Logf("the standby's first read found the hold live with %s left (%s to %s on the database's clock) and armed its lapse timer there; its poll %s later failed its read and left the timer armed; the holder's renewal, %s before the lapse, affected its row and moved its loss deadline from %s to %s; at the lapse the timer's read found %s left (%s to %s on the database's clock), and the standby stood by and armed its timer again, sending %d statements through Exec, none of which affected a row",
		armedLeft, leftAfter, leftBefore, renewsPoll, renewalLead, beforeRenewal, delivering.hold.Deadline(), fired.left, leftPost, leftPre-renewalLead, len(execs))
}

// A standby that stops leaves no lapse timer to fire: it found the hold held live, armed its timer
// to the lapse, and stopped before that lapse. Its run returns with nothing armed on its hold clock
// (holdTries), every goroutine it ran returns, and nothing of it reads the hold or makes an attempt
// once the row moves that clock past the lapse.
func TestAStandbyThatStopsLeavesNoLapseTimerToFire(t *testing.T) {
	// Not parallel: it counts every goroutine of the process (runtime.NumGoroutine,
	// awaitGoroutinesBackTo), which the goroutines of a test beside it would change.
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	holdElsewhere(t, ctx, pool, heldElsewhereFor)
	tries := newHoldTries()
	standby := newTakeOverProcess(t, pool, natsURL)
	tries.on(standby.intake)
	reads := &holdReads{DurableLeases: standby.intake.leases}
	standby.intake.leases = reads

	before := runtime.NumGoroutine()
	run := runNotingAttempts(t, standby.intake)
	// The timer the standby stops with is one its poll armed, not only its first attempt.
	tries.standBy(t, "the standby, while another process held the hold live", 1)
	lapse := lapseArmedBy(t, tries, reads, "the standby's poll")
	armedAt := tries.clock.Now()
	run.stop()
	readsAtStop, _ := reads.noted()
	attemptsAtStop := len(run.attempts())
	if armed := tries.clock.Armed(); len(armed) > 0 {
		t.Fatalf("the stopped standby left %d timers armed on its hold clock, %v, its lapse timer at %s among them %t",
			len(armed), armed, lapse, slices.Contains(armed, lapse))
	}
	tries.clock.Set(lapse.Add(durableBindInterval))
	if noted, _ := reads.noted(); len(noted) != len(readsAtStop) {
		t.Fatalf("the standby read the hold %d times after it stopped, once its hold clock had passed the lapse its timer was armed for", len(noted)-len(readsAtStop))
	}
	if attempts := len(run.attempts()); attempts != attemptsAtStop {
		t.Fatalf("the standby made %d attempts after it stopped, once its hold clock had passed the lapse its timer was armed for", attempts-attemptsAtStop)
	}
	after := awaitGoroutinesBackTo(t, before)
	t.Logf("the standby armed its lapse timer %s on its hold clock and stopped; it left nothing armed there, read nothing and attempted nothing once that clock passed the lapse, and the process ran %d goroutines, %d before the standby's run",
		lapse.Sub(armedAt), after, before)
}

// A standby whose poll takes the hold before the lapse timer it armed fires leaves no timer to
// fire: once the hold is its own, no lapse timer of its is armed at all, at the lapse its earlier
// read found or anywhere else, so no attempt of its comes off its polls. Another process holds the
// hold live, the standby's first read finds it so and arms the timer, and the other process then
// lets the hold go, so the standby's next poll takes it. The durable is bound by a process of the
// build before holds, which the standby, holding the hold, waits for (heldDurable.boundElsewhere):
// it delivers nothing, so it would make an attempt whenever a lapse timer left armed fired. A
// standby that delivered would show nothing either way, since run attempts nothing while the intake
// delivers.
//
// The standby's hold clock is a fake only the row moves (holdTries), so the row reads what the
// standby armed on it (clocktest.Fake.Armed) rather than when on the wall clock its attempts came:
// after the take, exactly the timers of a standby that holds the hold and delivers nothing, its
// next poll and its next check of the durable (heldDurable.run) and its hold's first renewal and
// loss deadline (duty.Hold), and nothing beside them. The hold's renewal loop arms its ticker on a
// goroutine of its own, so the row reads those timers only once the loop has armed it, as the stack
// of the arm shows (renewalTicks): no other timer armed at the moment of that renewal, a lapse timer
// reset to it among them, stands in for the loop's tick. The row fails rather than prove nothing
// when its arrangement missed.
func TestAStandbyWhosePollTakesTheHoldLeavesNoLapseTimerToFire(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	bindAsPreviousBuild(t, intakeTestClient(t))

	tries := newHoldTries()
	standby := newTakeOverProcess(t, pool, natsURL)
	tries.on(standby.intake)
	ticks := watchRenewalTicks(tries, standby.intake)
	reads := &holdReads{DurableLeases: standby.intake.leases}
	standby.intake.leases = reads
	letGo := holdElsewhere(t, ctx, pool, heldElsewhereFor)
	started := tries.clock.Now()
	startIntake(t, standby.intake)
	tries.standBy(t, "the standby, while another process held the hold live", 0)
	lapse := lapseArmedBy(t, tries, reads, "the standby's try as it started")

	letGo()
	if tries.next(t, "the standby's poll once the other process let its hold go") {
		t.Fatal("the row is not arranged: the standby delivers from the durable a process of the build before holds is bound to, so no attempt of its comes at a lapse either way")
	}
	if _, execs := reads.noted(); !slices.ContainsFunc(execs, func(exec leaseExec) bool { return exec.rows == 1 }) {
		t.Fatalf("the row is not arranged: the standby's poll did not take the hold the other process let go: its statements %+v", execs)
	}
	if owner := readHoldOwner(t, ctx, pool); owner.holder != standby.intake.holder.String() {
		t.Fatalf("the hold's row names %+v, want the standby %s that took it", owner, standby.intake.holder)
	}
	took := tries.clock.Now()
	want := []time.Time{
		took.Add(durableBindInterval),              // the next poll (heldDurable.run's ticker)
		started.Add(intakeHoldRenew),               // the next check of the durable, on the grid run began at
		took.Add(intakeHoldRenew),                  // the hold's first renewal (duty.Hold.renew)
		took.Add(intakeHoldTTL - intakeHoldMargin), // the hold's loss deadline (duty.Hold.Deadline)
	}
	slices.SortFunc(want, time.Time.Compare)
	if tick := ticks.next(t, "the hold's renewal loop to arm its first renewal (duty.Hold.renew)"); tick.stopped || !tick.at.Equal(took.Add(intakeHoldRenew)) {
		t.Fatalf("the hold's renewal loop %s, want its first renewal armed at %s, intakeHoldRenew past the take", tick, took.Add(intakeHoldRenew))
	}
	armed := tries.clock.AwaitArmedWhere(t, "the timers of a standby that holds the hold and delivers nothing", func(armed []time.Time) bool {
		return !slices.ContainsFunc(want, func(at time.Time) bool { return !slices.ContainsFunc(armed, at.Equal) })
	})
	if !slices.EqualFunc(armed, want, time.Time.Equal) {
		t.Fatalf("the standby's poll took the hold and left %v armed on its hold clock, want exactly its next poll, its next check, its hold's first renewal and its loss deadline, %v: a lapse timer left armed, here at the lapse its first read found (%s) %t, would fire an attempt off its polls",
			armed, want, lapse, slices.ContainsFunc(armed, lapse.Equal))
	}
	t.Logf("the standby's first read found the other process's hold live until %s on its hold clock and armed its lapse timer there; its poll took the hold at %s, after which its hold clock holds %v",
		lapse, took, armed)
}

// lapseArmedBy is the lapse that the try of tries' intake which ended last armed its lapse timer
// to: the moment its hold clock stands at, which the row has not moved since that try, plus the
// time that try's read of the hold (reads) found the hold had left. It fails the row, naming the
// try in what, unless that read found the hold live and the timer is armed there.
func lapseArmedBy(t *testing.T, tries *holdTries, reads *holdReads, what string) time.Time {
	t.Helper()
	noted, _ := reads.noted()
	if len(noted) == 0 {
		t.Fatalf("the row is not arranged: %s read no hold", what)
	}
	read := noted[len(noted)-1]
	if read.err != nil || read.left <= 0 {
		t.Fatalf("the row is not arranged: %s found the hold with %s left (error %v), want it held live: its reads %s",
			what, read.left, read.err, readsFrom(noted, noted[0].sent))
	}
	lapse := tries.clock.Now().Add(read.left)
	if armed := tries.clock.Armed(); !slices.Contains(armed, lapse) {
		t.Fatalf("%s found the hold live until %s on its hold clock, and armed no lapse timer there: armed %v", what, lapse, armed)
	}
	return lapse
}

// setHoldRowLeftStatement sets the hold's row, the one named $1 where it names holder $2, to lapse
// $3 seconds past the database's now(): what setHoldRowLeft and leftAtRead send.
const setHoldRowLeftStatement = `update duty_holds set expires_at = now() + make_interval(secs => $3) where name = $1 and holder = $2`

// setHoldRowLeft sets the delivery durable's hold row, which names holder, to lapse left past the
// database's now(): the test's own statement, on the test's own pool, which places the hold's lapse
// on the database's clock where the row needs it. It renews nothing: the holder's loss deadline
// stays where its take or its last renewal left it (duty.Hold.Deadline).
func setHoldRowLeft(t *testing.T, pool *store.Pool, holder uuid.UUID, left time.Duration) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), setHoldRowLeftStatement, intakeHold, holder, left.Seconds())
	if err != nil {
		t.Fatalf("set the holder's hold row to lapse %s on: %v", left, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("control: the delivery durable's hold row does not name the holder %s, so the row has no hold of its to set", holder)
	}
}

// passHoldRowTime moves the delivery durable's hold row d nearer its lapse on the database's
// clock, as d passing on that clock would, whichever holder it names: the test's own statement, on
// the test's own pool. A row that moves a standby's hold clock d on (holdTries) passes the hold's
// row the same d at the same step, since the database's now() does not move with the fake, and the
// standby's next read would otherwise find the hold as far from its lapse as before.
func passHoldRowTime(t *testing.T, pool *store.Pool, d time.Duration) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update duty_holds set expires_at = expires_at - make_interval(secs => $2) where name = $1`,
		intakeHold, d.Seconds())
	if err != nil {
		t.Fatalf("pass %s of the hold row's time on the database's clock: %v", d, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatal("control: the delivery durable has no hold row to pass time on")
	}
}

// leftAtRead is the lease pool under a standby's holdReads that sets the delivery durable's hold
// row to lapse a time left past the database's clock in the transaction of one read of the hold:
// what setNext names, where its row still names that holder. Both statements of that transaction
// read one now(), its start, so the read finds exactly the time left the set wrote, whatever time
// passes between them; a row places the hold's time left at a read this way, not with a statement
// of its own ahead of the step that sends the read. A stall of the machine before the set that
// outlasts the time the row had left lapses the row, and the set, which asks only that the row
// names the holder, makes it live again before the read: nothing acts on the hold's row meanwhile,
// as both processes' hold clocks are fakes only the row moves. The set runs on the row's own
// context (ctx), the read and its commit on the one the read came with, so a read the product
// sends on an ended context fails as the read's own error. The set runs below holdReads, so
// holdReads notes the read and not the set.
type leftAtRead struct {
	DurableLeases
	// ctx is the row's own context, which the set runs on.
	ctx context.Context

	mu     sync.Mutex
	holder uuid.UUID
	left   time.Duration
	// affected is what the set affected once it ran (ran).
	affected leaseExec
	ran      bool
}

// setNext makes the next read of the hold run in a transaction that first sets holder's row to
// lapse left past the database's clock.
func (a *leftAtRead) setNext(holder uuid.UUID, left time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.holder, a.left = holder, left
}

// noted is what the set setNext asked for affected, and whether it ran.
func (a *leftAtRead) noted() (leaseExec, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.affected, a.ran
}

func (a *leftAtRead) noteSet(affected leaseExec) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.affected, a.ran = affected, true
}

func (a *leftAtRead) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	a.mu.Lock()
	holder, left := a.holder, a.left
	a.left = 0
	a.mu.Unlock()
	if left <= 0 {
		return a.DurableLeases.QueryRow(ctx, sql, args...)
	}
	conn, err := a.Acquire(a.ctx)
	if err != nil {
		a.noteSet(leaseExec{err: fmt.Errorf("take a connection for the set: %w", err)})
		return a.DurableLeases.QueryRow(ctx, sql, args...)
	}
	tx, err := conn.Begin(a.ctx)
	if err != nil {
		conn.Release()
		a.noteSet(leaseExec{err: fmt.Errorf("begin the set's transaction: %w", err)})
		return a.DurableLeases.QueryRow(ctx, sql, args...)
	}
	tag, err := tx.Exec(a.ctx, setHoldRowLeftStatement, intakeHold, holder, left.Seconds())
	a.noteSet(leaseExec{rows: tag.RowsAffected(), err: err})
	return setThenRead{row: tx.QueryRow(ctx, sql, args...), tx: tx, conn: conn, ctx: ctx}
}

// setThenRead is the read leftAtRead sends in the set's transaction: scanning it commits the set,
// or rolls it back where the read failed, and gives the connection back.
type setThenRead struct {
	row  pgx.Row
	tx   pgx.Tx
	conn *pgxpool.Conn
	ctx  context.Context
}

func (r setThenRead) Scan(dest ...any) error {
	defer r.conn.Release()
	if err := r.row.Scan(dest...); err != nil {
		_ = r.tx.Rollback(context.WithoutCancel(r.ctx))
		return err
	}
	return r.tx.Commit(r.ctx)
}

// holdRenewals is a holder's lease pool that notes each renewal of the delivery durable's hold the
// holder sends (duty.Hold.renew's statement, holdRenewal) and what it affected, in the order of
// their answers, and the holder's hold clock as renewalTicks, which notes each tick the hold's
// renewal loop arms. Every other statement goes through as it came.
type holdRenewals struct {
	DurableLeases
	ticks *renewalTicks

	mu      sync.Mutex
	renewed []notedRenewal
	lead    time.Duration
}

// notedRenewal is one renewal as holdRenewals noted it: what it affected, and what the lead set
// before it saw, where leadNext asked for one.
type notedRenewal struct {
	leaseExec
	lead leadSeen
}

// leadSeen is what a lead (leadNext) saw on the database's clock: the expiry the set before the
// renewal wrote, and the clock read once the renewal had answered. err is the set's or the read's
// own error (leadRenewal).
type leadSeen struct {
	expiry, answered time.Time
	err              error
}

func (r *holdRenewals) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	if !strings.HasPrefix(sql, holdRenewal) || len(arguments) == 0 || arguments[0] != intakeHold {
		return r.DurableLeases.Exec(ctx, sql, arguments...)
	}
	r.mu.Lock()
	lead := r.lead
	r.lead = 0
	r.mu.Unlock()
	var seen leadSeen
	var tag pgconn.CommandTag
	var err error
	if lead > 0 {
		seen, tag, err = r.leadRenewal(ctx, lead, sql, arguments)
	} else {
		tag, err = r.DurableLeases.Exec(ctx, sql, arguments...)
	}
	r.mu.Lock()
	r.renewed = append(r.renewed, notedRenewal{leaseExec: leaseExec{rows: tag.RowsAffected(), err: err}, lead: seen})
	r.mu.Unlock()
	return tag, err
}

// leadRenewal sends the renewal leadNext asked a lead for: it sets the hold's row to lapse lead past
// the database's clock (clock_timestamp(), the clock the renewal's own guard reads), sends the
// renewal, then reads that clock. The set's or the read's error goes into the leadSeen alone, and
// the renewal is sent even when the set failed, so the hold sees only its renewal's own answer.
func (r *holdRenewals) leadRenewal(ctx context.Context, lead time.Duration, sql string, arguments []any) (leadSeen, pgconn.CommandTag, error) {
	var seen leadSeen
	if err := r.DurableLeases.QueryRow(ctx, `update duty_holds set expires_at = clock_timestamp() + make_interval(secs => $2) where name = $1 returning expires_at`,
		intakeHold, lead.Seconds()).Scan(&seen.expiry); err != nil {
		seen.err = fmt.Errorf("set the hold's row to lapse %s on before the renewal: %w", lead, err)
	}
	tag, err := r.DurableLeases.Exec(ctx, sql, arguments...)
	r.mu.Lock()
	force := len(r.renewed) == 0 // CONTROL ONLY: the first renewal
	r.mu.Unlock()
	if force {
		time.Sleep(16 * time.Second) // CONTROL ONLY: a loaded machine's 16 s stall between the renewal and the clock read after it
	}
	if readErr := r.DurableLeases.QueryRow(ctx, `select clock_timestamp()`).Scan(&seen.answered); readErr != nil {
		seen.err = errors.Join(seen.err, fmt.Errorf("read the database's clock after the renewal: %w", readErr))
	}
	return seen, tag, err
}

// leadNext makes the next renewal the holder sends set the hold's row to lapse lead past the
// database's clock first, in the renewal's own call (leadRenewal), and note what it saw on that
// clock (leadSeen). A row places the lapse a renewal lands before this way, not with a statement
// of its own ahead of the renewal: what passes between the set and the renewal is then the two
// statements of one call, not the row's own steps, which a loaded machine can stretch past lead.
// The clock read after the renewal bounds when it landed; requireLeadRenewal holds a renewal to it.
func (r *holdRenewals) leadNext(lead time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lead = lead
}

// requireLeadRenewal holds renewal, a renewal leadNext asked a lead for, to its own answer. The row
// is not arranged where the renewal is not the one the lead was asked for, where the lead failed, or
// where the renewal changed no row once the database's clock had passed the lapse the lead set: its
// own call then took longer than its lead, and it may have landed on a lapsed row. A renewal that
// changed no row while that clock was still before the lapse landed on a live row. Otherwise the
// renewal must have affected the holder's own row. what names the renewal.
func requireLeadRenewal(t *testing.T, renewal notedRenewal, what string) {
	t.Helper()
	seen := renewal.lead
	if seen.err != nil || seen.expiry.IsZero() {
		t.Fatalf("the row is not arranged: %s is not the one holdRenewals.leadNext asked a lead for, or its lead failed (error %v); the renewal affected %d rows, error %v",
			what, seen.err, renewal.rows, renewal.err)
	}
	if renewal.err == nil && renewal.rows == 0 && !seen.answered.Before(seen.expiry) {
		t.Fatalf("the row is not arranged: %s's own call took longer than its lead on the database's clock, from the set that gave the hold's row until %s to the read after the renewal at %s, so the renewal may have landed on a lapsed row and changed none",
			what, seen.expiry, seen.answered)
	}
	if renewal.err != nil || renewal.rows != 1 {
		t.Fatalf("%s affected %d rows (error %v), want the holder's own row", what, renewal.rows, renewal.err)
	}
}

// next moves the holder's hold clock to at, past the tick the hold's renewal loop armed last, and
// answers the renewal that tick brings once the loop has handled it. The loop's next change to its
// ticker's timer says so: it arms the next tick, at following, only once the renewal's answer has
// moved the loss deadline (duty.Hold.confirm), and it stops the ticker once a renewal found the row
// another's, lapsed or gone and the loop has returned. what names the renewal for the wait's
// give-up. The renewal it answers carries what its lead saw (leadSeen), where leadNext asked for
// one.
func (r *holdRenewals) next(t *testing.T, at, following time.Time, what string) notedRenewal {
	t.Helper()
	r.mu.Lock()
	landed := len(r.renewed)
	r.mu.Unlock()
	r.ticks.Set(at)
	tick := r.ticks.next(t, what+" to be handled, and the hold's renewal loop to arm the renewal after it (duty.Hold.renew)")
	r.mu.Lock()
	renewed := slices.Clone(r.renewed[landed:])
	r.mu.Unlock()
	if len(renewed) != 1 {
		t.Fatalf("%s: the hold's renewal loop %s after %d renewals, want after one", what, tick, len(renewed))
	}
	if !tick.stopped && !tick.at.Equal(following) {
		t.Fatalf("%s: the hold's renewal loop %s, want its next renewal at %s", what, tick, following)
	}
	return renewed[0]
}

// renewalTicks is a process's hold clock (holdTries) as the process's intake and its hold use it:
// the fake itself, which also notes each change the hold's renewal loop (duty.Hold.renew) makes to
// its ticker's timer. It knows that timer as the one clock.NewTicker made for the loop, as the
// stack of the call that made it shows, so no change to another timer -- a lapse timer reset to the
// moment of a renewal among them -- is noted.
type renewalTicks struct {
	*clocktest.Fake
	ticks testwait.Stream[renewalTick]
}

// renewalTick is one change the hold's renewal loop made to its ticker's timer: armed for at, or
// stopped, as the loop stops it once it returns.
type renewalTick struct {
	at      time.Time
	stopped bool
}

func (r renewalTick) String() string {
	if r.stopped {
		return "stopped its ticker"
	}
	return fmt.Sprintf("armed its ticker for %s", r.at)
}

// watchRenewalTicks gives intake, after holdTries.on has given it tries' fake, that fake as
// renewalTicks, and returns it.
func watchRenewalTicks(tries *holdTries, intake *Intake) *renewalTicks {
	ticks := &renewalTicks{Fake: tries.clock}
	intake.holdClock = ticks
	return ticks
}

func (c *renewalTicks) NewTimer(d time.Duration) clock.Timer {
	at := c.Now().Add(d)
	timer := c.Fake.NewTimer(d)
	if !madeForHoldRenewals() {
		return timer
	}
	c.ticks.Add(renewalTick{at: at})
	return renewalTimer{Timer: timer, ticks: c}
}

// madeForHoldRenewals reports whether the NewTimer that calls it was called by clock.NewTicker for
// a hold's renewal loop.
func madeForHoldRenewals() bool {
	callers := make([]uintptr, 8)
	frames := runtime.CallersFrames(callers[:runtime.Callers(3, callers)])
	ticker, more := frames.Next()
	if !more || !strings.HasSuffix(ticker.Function, "/clock.NewTicker") {
		return false
	}
	loop, _ := frames.Next()
	return strings.HasSuffix(loop.Function, "/duty.(*Hold).renew")
}

// next waits for the renewal loop's next change to its ticker's timer, naming what at the wait's
// give-up.
func (c *renewalTicks) next(t *testing.T, what string) renewalTick {
	t.Helper()
	return testwait.Next(t, what, &c.ticks, func(renewalTick) bool { return true })
}

// renewalTimer is the timer of a hold's renewal loop's ticker, which notes each change clock.Ticker
// makes to it after its NewTimer: ResetAt, as it arms each next tick, and Stop.
type renewalTimer struct {
	clock.Timer
	ticks *renewalTicks
}

func (r renewalTimer) ResetAt(at time.Time) bool {
	armed := r.Timer.ResetAt(at)
	r.ticks.ticks.Add(renewalTick{at: at})
	return armed
}

func (r renewalTimer) Stop() bool {
	stopped := r.Timer.Stop()
	r.ticks.ticks.Add(renewalTick{stopped: true})
	return stopped
}

// holdOwner is the holder and token the delivery durable's hold's row records.
type holdOwner struct {
	holder string
	token  string
}

// readHoldOwner reads who the delivery durable's hold's row names, and its token.
func readHoldOwner(t *testing.T, ctx context.Context, pool *store.Pool) holdOwner {
	t.Helper()
	var owner holdOwner
	if err := pool.QueryRow(ctx, `select holder::text, token from duty_holds where name = $1`, intakeHold).Scan(&owner.holder, &owner.token); err != nil {
		t.Fatalf("read who the hold's row names: %v", err)
	}
	return owner
}

// holdElsewhere writes the delivery durable's hold as another process's, live for left on the
// database's clock, and answers the deletion of that row, as that process's release deletes it.
func holdElsewhere(t *testing.T, ctx context.Context, pool *store.Pool, left time.Duration) (letGo func()) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into duty_holds (name, holder, token, expires_at) values ($1, $2, '', now() + make_interval(secs => $3))`,
		intakeHold, uuid.New(), left.Seconds()); err != nil {
		t.Fatalf("write the durable's hold as another process's: %v", err)
	}
	return func() {
		if _, err := pool.Exec(ctx, `delete from duty_holds where name = $1`, intakeHold); err != nil {
			t.Fatalf("let the other process's hold go: %v", err)
		}
	}
}

// bindAsPreviousBuild creates the delivery durable and binds client to it, as a process of the
// build before holds does: a binding no hold records, which an intake holding the hold waits for
// (heldDurable.boundElsewhere).
func bindAsPreviousBuild(t *testing.T, client *bus.Client) {
	t.Helper()
	config := deliveryConsumerConfig(tuningFor(t))
	if _, err := client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the durable a process of the build before holds binds: %v", err)
	}
	bound, err := client.Subscribe(config.FilterSubject, func(*natsgo.Msg) {}, natsgo.Bind(bus.Stream, config.Durable), natsgo.ManualAck())
	if err != nil {
		t.Fatalf("bind the durable as a process of the build before holds: %v", err)
	}
	t.Cleanup(func() { _ = bound.Unsubscribe() })
	awaitPushBound(t, client, "", "the durable is not bound to the process of the build before holds")
}

// notedRun is one intake's run, started by the row, with the moment of each attempt it makes while
// it delivers nothing noted: run calls the intake's attemptHook before every such attempt, whatever
// started it -- the first, a poll, the lapse timer (heldDurable.run) -- so a hook that notes the
// moment notes them all.
type notedRun struct {
	mu   sync.Mutex
	at   []time.Time
	stop func()
}

// runNotingAttempts runs intake by Intake.Run, noting its attempts, until the test ends or its stop
// is called; the stop returns once the run has. Its callers' intakes (newTakeOverProcess) route by a
// settings cache that has made its first read (loadedSettingsCache), so Run starts its run at once.
func runNotingAttempts(t *testing.T, intake *Intake) *notedRun {
	t.Helper()
	noted := &notedRun{}
	intake.attemptHook = func() {
		noted.mu.Lock()
		noted.at = append(noted.at, time.Now())
		noted.mu.Unlock()
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		intake.Run(ctx)
	}()
	noted.stop = sync.OnceFunc(func() {
		cancel()
		<-done
	})
	t.Cleanup(noted.stop)
	return noted
}

// attempts is when each attempt was made, in order.
func (r *notedRun) attempts() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.at)
}

// awaitGoroutinesBackTo waits, through the wait the tests share (testwait.Until), for this process
// to run no more goroutines than before and none that runNotingAttempts started, and answers how
// many it runs then; at the wait's give-up the row fails with the last count it read.
func awaitGoroutinesBackTo(t *testing.T, before int) int {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("this process to run at most the %d goroutines it ran before the standby's run, and none of that run's", before), func() (int, bool) {
		n := runtime.NumGoroutine()
		if n > before {
			return n, false
		}
		stacks := make([]byte, 1<<22)
		return n, !strings.Contains(string(stacks[:runtime.Stack(stacks, true)]), "runNotingAttempts")
	})
}
