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
// itself where time on that clock matters (holdElsewhere, setHoldRowLeft, passHoldRowTime), as
// lapseHoldRow and keepHoldRowLive do
// (dispatch://INFRA-3149/comment/cc01d314-cbbc-4990-b232-cb40ac523f86, item 6).

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldElsewhereFor is how long a hold a row of this file writes stays live on the database's clock
// before the row moves it: past anything the row waits for, so no stall of the machine lapses it
// first. A standby's read finds about that much left, and arms its lapse timer that far out on its
// hold clock.
const heldElsewhereFor = time.Hour

// renewedHoldLeft is how long the holder's renewal in
// TestAHolderThatRenewsBetweenAStandbysReadAndItsLapseTimerKeepsTheHold gives the hold from the
// moment it lands: longer than the heldElsewhereFor the standby's read found, so the hold is still
// live once the row has moved the database's clock to the lapse that read found.
const renewedHoldLeft = 2 * heldElsewhereFor

// soleTimerPoll is how often the standby of
// TestAHolderThatRenewsBetweenAStandbysReadAndItsLapseTimerKeepsTheHold polls
// (heldDurable.bindEvery): past the lapse its first read finds, and past the one its lapse timer's
// read then finds, so its one try after its first is its lapse timer's.
const soleTimerPoll = 2 * renewedHoldLeft

// A holder whose renewal lands between a standby's read of its hold and the moment the lapse timer
// that read armed fires keeps its hold. The timer fires and the standby attempts: the attempt reads
// the hold again, finds it live with the time the renewal gave it, stands by, and arms to that.
// One process holds the hold throughout, and it is the holder: no statement of the standby's
// takes the hold, the hold's row names the holder with its token unchanged, the holder's delivery
// is the one it bound and its hold still covers it, the durable still delivers to the holder's
// subject, and the holder handles a message published afterwards.
//
// The ordering is set on clocks the row moves. The holder's hold clock is a fake the row never
// moves after the holder's first try, which takes the durable over, so the holder renews nothing
// and its hold never reaches its loss deadline; the row writes the hold's row as its renewals
// would (setHoldRowLeft), live heldElsewhereFor as the standby starts. The standby polls only every
// soleTimerPoll, so its one try after its first is its lapse timer's. Its first try reads the hold
// live and arms the timer to the lapse that read found. The holder's renewal then lands: the row
// sets the hold's row renewedHoldLeft past the database's now(). The row then moves both clocks to
// that lapse together: the database's by passing the hold's row that much nearer its lapse
// (passHoldRowTime), and the standby's by setting it there, which fires the timer. Without the
// renewal, the timer's read would find the hold lapsed at that moment, and the standby would take
// it. The row fails rather than prove nothing when its arrangement missed.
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
	standby.intake.bindEvery = soleTimerPoll
	reads := &holdReads{DurableLeases: standby.intake.leases}
	standby.intake.leases = reads
	startIntake(t, standby.intake)
	if standbyTries.first(t, "the standby's try as it started") {
		t.Fatalf("two holders: the standby took the durable over at its try as it started, while the holder held the hold live: the hold's row names %+v, the holder is %s; %s",
			readHoldOwner(t, ctx, pool), holder.intake.holder, consumerState(publisher))
	}
	lapse := lapseArmedBy(t, standbyTries, reads, "the standby's try as it started")
	armedLeft := lapse.Sub(standbyTries.clock.Now())

	setHoldRowLeft(t, pool, holder.intake.holder, renewedHoldLeft)
	passHoldRowTime(t, pool, armedLeft)
	before, _ := reads.noted()
	standbyTries.clock.Set(lapse)
	if standbyTries.ended(t, "the standby's lapse timer's try") {
		t.Fatalf("two holders: the standby's lapse timer took the durable over from the holder, whose renewal landed after the standby's read: the hold's row names %+v, the holder is %s; %s",
			readHoldOwner(t, ctx, pool), holder.intake.holder, consumerState(publisher))
	}
	noted, execs := reads.noted()
	if len(noted) != len(before)+1 {
		t.Fatalf("the standby read the hold %d times as its lapse timer fired, want once: its reads since it started %s",
			len(noted)-len(before), readsFrom(noted, noted[0].sent))
	}
	fired := noted[len(before)]
	for _, exec := range execs {
		if exec.rows > 0 {
			t.Fatalf("two holders: a statement of the standby's affected %d rows: it took the hold from the holder; the hold's row now names %+v, the holder is %s",
				exec.rows, readHoldOwner(t, ctx, pool), holder.intake.holder)
		}
	}
	if now := readHoldOwner(t, ctx, pool); now != owner {
		t.Fatalf("the hold was displaced: its row names %+v, want the holder's %+v", now, owner)
	}
	if fired.err != nil || fired.left <= 0 {
		t.Fatalf("the standby's lapse timer's read found the hold with %s left (error %v), want it live with the time the holder's renewal gave it",
			fired.left, fired.err)
	}
	rearmed := lapse.Add(fired.left)
	if armed := standbyTries.clock.Armed(); !slices.Contains(armed, rearmed) {
		t.Fatalf("the standby's lapse timer's read found the hold live until %s on its hold clock, and the standby armed no lapse timer there: armed %v",
			rearmed, armed)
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
	t.Logf("the standby's first read found the hold live with %s left and armed its lapse timer there; the holder's renewal then gave the hold %s; at the lapse the timer's read found %s left, and the standby stood by and armed its timer again %s on, sending %d statements through Exec, none of which affected a row",
		armedLeft, renewedHoldLeft, fired.left, fired.left, len(execs))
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
// fire: once the hold is its own, nothing is armed on its hold clock at the lapse its earlier read
// found, so no attempt of its comes there. Another process holds the hold live, the standby's
// first read finds it so and arms the timer, and the other process then lets the hold go, so the
// standby's next poll takes it. The durable is bound by a process of the build before holds, which
// the standby, holding the hold, waits for (heldDurable.boundElsewhere): it delivers nothing, so it
// would make an attempt at the lapse were the timer still armed there. A standby that delivered
// would show nothing either way, since run attempts nothing while the intake delivers.
//
// The standby's hold clock is a fake only the row moves (holdTries), so the row reads what the
// standby armed on it (clocktest.Fake.Armed) rather than when on the wall clock its attempts came.
// The row fails rather than prove nothing when its arrangement missed.
func TestAStandbyWhosePollTakesTheHoldLeavesNoLapseTimerToFire(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	bindAsPreviousBuild(t, intakeTestClient(t))

	tries := newHoldTries()
	standby := newTakeOverProcess(t, pool, natsURL)
	tries.on(standby.intake)
	reads := &holdReads{DurableLeases: standby.intake.leases}
	standby.intake.leases = reads
	letGo := holdElsewhere(t, ctx, pool, heldElsewhereFor)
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
	armed := tries.clock.Armed()
	if slices.Contains(armed, lapse) {
		t.Fatalf("the standby's poll took the hold and left its lapse timer armed at %s, the lapse its first read found, %s on: armed %v",
			lapse, lapse.Sub(tries.clock.Now()), armed)
	}
	t.Logf("the standby's first read found the other process's hold live until %s on its hold clock and armed its lapse timer there; its poll took the hold at %s, after which its hold clock holds %v",
		lapse, tries.clock.Now(), armed)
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

// setHoldRowLeft sets the delivery durable's hold row, which names holder, to lapse left past the
// database's now(), as a renewal of the holder's that landed then would (duty.Hold's renewal sets
// its TTL past now()): the test's own statement, on the test's own pool. A holder whose hold runs
// on a fake hold clock the row does not move through a renewal renews nothing, so the row writes
// its renewals so.
func setHoldRowLeft(t *testing.T, pool *store.Pool, holder uuid.UUID, left time.Duration) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update duty_holds set expires_at = now() + make_interval(secs => $3) where name = $1 and holder = $2`,
		intakeHold, holder, left.Seconds())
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
