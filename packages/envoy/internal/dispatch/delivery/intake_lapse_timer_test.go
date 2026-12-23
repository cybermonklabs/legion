package delivery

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

const heldElsewhereFor = time.Hour

const renewsPoll = 40 * time.Minute

const renewalLead = 2 * time.Second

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
	taken := delivering.hold.Deadline().Add(-(intakeHoldTTL - intakeHoldMargin))
	if now := holderTries.clock.Now(); !now.Equal(taken) {
		t.Fatalf("the row is not arranged: the holder's hold clock moved to %s while it took the durable over, from %s where it took the hold", now, taken)
	}
	if tick := renewals.ticks.next(t, "the hold's renewal loop to arm its first renewal (duty.Hold.renew)"); tick.stopped || !tick.at.Equal(taken.Add(intakeHoldRenew)) {
		t.Fatalf("the hold's renewal loop %s, want its first renewal armed at %s, intakeHoldRenew past the take", tick, taken.Add(intakeHoldRenew))
	}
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
	renewed := readHold(t, ctx, pool)
	if renewed.expires.Before(seen.expiry.Add(intakeHoldTTL-renewalLead)) || renewed.expires.After(seen.answered.Add(intakeHoldTTL)) {
		t.Fatalf("the holder's renewal left the hold's row expiring at %s, where the lead's set before it gave the row until %s and the database's clock read %s once the renewal had answered; want at least intakeHoldTTL (%s) less renewalLead (%s) past the lead's lapse and no more than intakeHoldTTL past that read",
			renewed.expires, seen.expiry, seen.answered, intakeHoldTTL, renewalLead)
	}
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
//
//nolint:paralleltest // it counts every goroutine of the process (runtime.NumGoroutine, awaitGoroutinesBackTo), which the goroutines of a test beside it would change.
func TestAStandbyThatStopsLeavesNoLapseTimerToFire(t *testing.T) {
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
		took.Add(durableBindInterval),
		started.Add(intakeHoldRenew),
		took.Add(intakeHoldRenew),
		took.Add(intakeHoldTTL - intakeHoldMargin),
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

const setHoldRowLeftStatement = `update duty_holds set expires_at = now() + make_interval(secs => $3) where name = $1 and holder = $2`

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

type leftAtRead struct {
	DurableLeases
	ctx context.Context

	mu       sync.Mutex
	holder   uuid.UUID
	left     time.Duration
	affected leaseExec
	ran      bool
}

func (a *leftAtRead) setNext(holder uuid.UUID, left time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.holder, a.left = holder, left
}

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

type holdRenewals struct {
	DurableLeases
	ticks *renewalTicks

	mu      sync.Mutex
	renewed []notedRenewal
	lead    time.Duration
}

type notedRenewal struct {
	leaseExec
	lead leadSeen
}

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

func (r *holdRenewals) leadRenewal(ctx context.Context, lead time.Duration, sql string, arguments []any) (leadSeen, pgconn.CommandTag, error) {
	var seen leadSeen
	if err := r.DurableLeases.QueryRow(ctx, `update duty_holds set expires_at = clock_timestamp() + make_interval(secs => $2) where name = $1 returning expires_at`,
		intakeHold, lead.Seconds()).Scan(&seen.expiry); err != nil {
		seen.err = fmt.Errorf("set the hold's row to lapse %s on before the renewal: %w", lead, err)
	}
	tag, err := r.DurableLeases.Exec(ctx, sql, arguments...)
	if readErr := r.DurableLeases.QueryRow(ctx, `select clock_timestamp()`).Scan(&seen.answered); readErr != nil {
		seen.err = errors.Join(seen.err, fmt.Errorf("read the database's clock after the renewal: %w", readErr))
	}
	return seen, tag, err
}

func (r *holdRenewals) leadNext(lead time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lead = lead
}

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

type renewalTicks struct {
	*clocktest.Fake
	ticks testwait.Stream[renewalTick]
}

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

func (c *renewalTicks) next(t *testing.T, what string) renewalTick {
	t.Helper()
	return testwait.Next(t, what, &c.ticks, func(renewalTick) bool { return true })
}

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

type holdOwner struct {
	holder string
	token  string
}

func readHoldOwner(t *testing.T, ctx context.Context, pool *store.Pool) holdOwner {
	t.Helper()
	var owner holdOwner
	if err := pool.QueryRow(ctx, `select holder::text, token from duty_holds where name = $1`, intakeHold).Scan(&owner.holder, &owner.token); err != nil {
		t.Fatalf("read who the hold's row names: %v", err)
	}
	return owner
}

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

type notedRun struct {
	mu   sync.Mutex
	at   []time.Time
	stop func()
}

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

func (r *notedRun) attempts() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.at)
}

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
