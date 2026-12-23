package events

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The xmax hole, scripted with the counterexample the package documentation names. T2 took
// transaction id 100, T took 101 and drew event 7, then T2 drew event 8 and committed. The first
// observation's snapshot sees 8 and lists nothing in progress -- 101 is not below its xmax, so it
// is not in xip -- which is exactly the case where a rule trusting one snapshot's in-progress
// list would publish 8 while 7 can still commit. Its read of the event writers finds T, holding
// 101, below its own transaction id, and only a later read that finds no event writer below that
// id proves it.
//
// Gap tells the reader what each step waits for: the first observation alone is unproven, so
// the reader observes again at once; the second finds T still running below the first observer's
// id, so the gap is held until T ends; the third proves both and is unproven itself; the fourth
// proves it and leaves nothing above H.
func TestHorizonProvesAnObservationOnlyFromALaterSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := &scriptedHorizonDB{script: []scriptedObservation{
		{newest: 8, writer: 101, xid: 102},
		{newest: 8, writer: 101, xid: 103}, // T is still open
		{newest: 9, writer: 104, xid: 104}, // T has ended, and so have both observers
		{newest: 9, writer: 105, xid: 105},
	}}
	horizon := NewHorizon(db)
	for step, want := range []struct {
		safe int64
		gap  Gap
	}{
		{safe: 0, gap: GapUnproven},
		{safe: 0, gap: GapHeld},
		{safe: 8, gap: GapUnproven},
		{safe: 9, gap: GapNone},
	} {
		safe, err := horizon.Safe(ctx)
		if err != nil {
			t.Fatalf("observation %d: %v", step+1, err)
		}
		if gap := horizon.Gap(); safe != want.safe || gap != want.gap {
			t.Fatalf("after observation %d: Safe = %d, Gap = %d; want %d, %d", step+1, safe, gap, want.safe, want.gap)
		}
	}
}

// HeldBack is whether a reader that read the log up to the safe it was answered may have left an
// event above it. Scripted: the first observation sees 8 and proves nothing; the second proves it
// and sees nothing above it; the third sees 9 while an event writer below its own transaction id
// is still open; the fourth proves 9. A reader is held back while an observed id stands above H (a
// Gap other than GapNone), and also once H has been proven past the safe it read, which is how a
// reader whose held-back id another reader of the one Horizon proved meanwhile still asks to read
// it.
func TestHorizonHeldBackSaysAReaderLeftAnIDAboveWhatItRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := &scriptedHorizonDB{script: []scriptedObservation{
		{newest: 8, writer: 101, xid: 102},
		{newest: 8, writer: 103, xid: 103},
		{newest: 9, writer: 103, xid: 104},
		{newest: 9, writer: 105, xid: 105},
	}}
	horizon := NewHorizon(db)
	for step, want := range []struct {
		safe int64
		// heldBack is HeldBack of the safe this step's Safe answered, and earlier of the one the
		// step before it answered, which a reader that started then still holds.
		heldBack, earlier bool
	}{
		{safe: 0, heldBack: true, earlier: true},
		{safe: 8, heldBack: false, earlier: true},
		{safe: 8, heldBack: true, earlier: true},
		{safe: 9, heldBack: false, earlier: true},
	} {
		before := horizon.Proven()
		safe, err := horizon.Safe(ctx)
		if err != nil {
			t.Fatalf("observation %d: %v", step+1, err)
		}
		if safe != want.safe {
			t.Fatalf("after observation %d: Safe = %d, want %d", step+1, safe, want.safe)
		}
		if got := horizon.HeldBack(safe); got != want.heldBack {
			t.Errorf("after observation %d: HeldBack(%d) = %t, want %t (Gap %d)", step+1, safe, got, want.heldBack, horizon.Gap())
		}
		if got := horizon.HeldBack(before); got != want.earlier {
			t.Errorf("after observation %d: HeldBack(%d), the safe of a reader that read before it, = %t, want %t", step+1, before, got, want.earlier)
		}
	}
}

// A reader's read that leaves only its own observation unproven observes again at once, and that
// second observation proves the first whenever no older event writer is still open: the gap closes
// on two observations with no wait between. One held by an older event writer stays held for as
// long as that writer is open, however often the reader observes.
func TestHorizonGapClosesOnAnImmediateSecondObservation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		second scriptedObservation
		safe   int64
		gap    Gap
	}{
		{name: "no older event writer open", second: scriptedObservation{newest: 8, writer: 102, xid: 102}, safe: 8, gap: GapNone},
		{name: "an older event writer still open", second: scriptedObservation{newest: 8, writer: 90, xid: 102}, safe: 0, gap: GapHeld},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := &scriptedHorizonDB{script: []scriptedObservation{{newest: 8, writer: 90, xid: 101}, c.second}}
			horizon := NewHorizon(db)
			if safe, err := horizon.Safe(ctx); err != nil || safe != 0 || horizon.Gap() != GapUnproven {
				t.Fatalf("first observation: Safe = %d, %v, Gap = %d; want 0 and GapUnproven", safe, err, horizon.Gap())
			}
			if safe, err := horizon.Safe(ctx); err != nil || safe != c.safe || horizon.Gap() != c.gap {
				t.Fatalf("second observation: Safe = %d, %v, Gap = %d; want %d and %d", safe, err, horizon.Gap(), c.safe, c.gap)
			}
		})
	}
}

// horizonTestStart is where a horizon test's fake clock (Horizon.clock) stands until the test
// moves it.
var horizonTestStart = time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)

// awaitedHorizon is what an Await a test started (startAwait) answered.
type awaitedHorizon struct {
	safe int64
	err  error
}

// startAwait runs horizon.Await(ctx) on a goroutine of its own and answers the channel its answer
// comes on, so the test can move the Horizon's clock through the waits Await arms meanwhile.
func startAwait(ctx context.Context, horizon *Horizon) <-chan awaitedHorizon {
	awaited := make(chan awaitedHorizon, 1)
	go func() {
		safe, err := horizon.Await(ctx)
		awaited <- awaitedHorizon{safe: safe, err: err}
	}()
	return awaited
}

// moveThroughAwaitsWaits moves fake to the end of each wait that the Await answering on awaited
// arms on it, one at a time, until that Await answers, and returns each wait it moved through, from
// the fake's moment to the deadline armed, with the answer.
func moveThroughAwaitsWaits(t *testing.T, fake *clocktest.Fake, awaited <-chan awaitedHorizon) ([]time.Duration, awaitedHorizon) {
	t.Helper()
	var waits []time.Duration
	for {
		var answer *awaitedHorizon
		at := testwait.Until(t, "Await's next wait armed on its clock, or its answer", func() (time.Time, bool) {
			select {
			case got := <-awaited:
				answer = &got
				return time.Time{}, true
			default:
			}
			return awaitsWait(fake, fake.Armed())
		})
		if answer != nil {
			return waits, *answer
		}
		waits = append(waits, at.Sub(fake.Now()))
		fake.Set(at)
	}
}

// nextAwaitsWait waits until a wait of Await's (awaitsWait) is armed on fake and answers its end.
// what names the wait in a failure.
func nextAwaitsWait(t *testing.T, fake *clocktest.Fake, what string) time.Time {
	t.Helper()
	at, _ := awaitsWait(fake, fake.AwaitArmedWhere(t, what, func(armed []time.Time) bool {
		_, ok := awaitsWait(fake, armed)
		return ok
	}))
	return at
}

// awaitsWait is the earliest of armed, the deadlines pending on fake, that is a wait of Await's, if
// one is. An Await and the observations it takes are all that arm anything on fake: Await waits at
// most horizonBackoffMax, and an observation arms its bound (horizonObservationBound), far past
// that, while it runs.
func awaitsWait(fake *clocktest.Fake, armed []time.Time) (time.Time, bool) {
	now := fake.Now()
	for _, at := range armed {
		if at.Sub(now) <= horizonBackoffMax {
			return at, true
		}
	}
	return time.Time{}, false
}

// Await shares the readers' cadence: while only its own observation is unproven it observes again
// at once, so with no older event write open it returns after two observations and arms no wait on
// its clock; and it backs off only while an older event writer holds its observation, on the
// Horizon's clock (a fake the test moves): 10, 20, 40, 80, 160, 250 and 250 ms (horizonBackoff),
// then 250 ms after each later observation for as long as the writer holds it, past the 10 s that
// end a run of failed observations (horizonAwaitFailFor), since a held observation succeeded. A
// writer's end wakes no wait: the observation that proves the horizon comes once the wait armed
// then has ended, and Await answers it.
func TestHorizonAwaitBacksOffOnlyWhileAnOlderTransactionHoldsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("no older event writer open", func(t *testing.T) {
		db := &scriptedHorizonDB{script: []scriptedObservation{
			{newest: 8, writer: 90, xid: 101},
			{newest: 8, writer: 102, xid: 102},
		}}
		horizon := NewHorizon(db)
		fake := clocktest.New(horizonTestStart)
		horizon.clock = fake
		// The fake never moves, so a wait Await armed would hold it until the receive gives up.
		answer := testwait.Receive(t, "Await to answer with no backoff, its clock never moved", startAwait(ctx, horizon))
		if answer.err != nil || answer.safe != 8 {
			t.Fatalf("Await = %d, %v; want 8", answer.safe, answer.err)
		}
		if len(db.script) != 0 {
			t.Fatalf("Await returned with %d scripted observations left, want every one taken", len(db.script))
		}
		if armed := fake.Armed(); len(armed) != 0 {
			t.Fatalf("Await left %v armed on its clock, want no wait", armed)
		}
	})
	t.Run("an older event writer held past the failure bound", func(t *testing.T) {
		// Every observation sees id 8 and takes a transaction id above the one before. While the
		// older event writer, transaction 90, holds it, each read of the event writers finds 90,
		// below every observer; once it has ended, the read finds the observer's own id, above every
		// pending observer's, which proves them all.
		var released atomic.Bool
		db := &scriptedHorizonDB{}
		xid := uint64(100)
		db.observed = func() {
			xid++
			writer := uint64(90)
			if released.Load() {
				writer = xid
			}
			db.script = []scriptedObservation{{newest: 8, writer: writer, xid: xid}}
		}
		horizon := NewHorizon(db)
		fake := clocktest.New(horizonTestStart)
		horizon.clock = fake
		horizon.stallAfter = 24 * time.Hour // the stall warning is not under test
		awaited := startAwait(ctx, horizon)
		nextWait := func(what string) time.Time {
			t.Helper()
			return nextAwaitsWait(t, fake, what)
		}

		var waits []time.Duration
		for k := range 7 {
			at := nextWait(fmt.Sprintf("Await's backoff %d while the writer holds its observation", k+1))
			waits = append(waits, at.Sub(fake.Now()))
			fake.Set(at)
		}
		ms := time.Millisecond
		if want := []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms, 160 * ms, 250 * ms, 250 * ms}; !slices.Equal(waits, want) {
			t.Fatalf("Await backed off %v while the writer held its observation, want %v", waits, want)
		}
		for fake.Now().Sub(horizonTestStart) <= horizonAwaitFailFor {
			at := nextWait("Await's backoff while the writer holds its observation")
			if wait := at.Sub(fake.Now()); wait != horizonBackoffMax {
				t.Fatalf("Await backed off %v %v into the writer's hold, want its cap %v", wait, fake.Now().Sub(horizonTestStart), horizonBackoffMax)
			}
			fake.Set(at)
		}
		at := nextWait("Await's backoff once the writer has held its observation past the failure bound")
		if wait := at.Sub(fake.Now()); wait != horizonBackoffMax {
			t.Fatalf("Await backed off %v once the writer had held it past %v, want %v", wait, horizonAwaitFailFor, horizonBackoffMax)
		}
		select {
		case answer := <-awaited:
			t.Fatalf("Await = %d, %v with the writer still holding its observation past %v, want it still waiting", answer.safe, answer.err, horizonAwaitFailFor)
		default:
		}
		released.Store(true)
		fake.Set(at)
		answer := testwait.Receive(t, "Await to answer once the writer ended and its wait did", awaited)
		if answer.err != nil || answer.safe != 8 {
			t.Fatalf("Await once the writer ended = %d, %v; want 8 and no error", answer.safe, answer.err)
		}
	})
}

// Writes that overlap without a break keep every observation unproven for as long as the open
// transactions it overlaps. Scripted: observation i takes transaction id 1000+10i and sees id i,
// and the oldest event writer its read finds holds observation i-window's transaction id plus one,
// so it proves the observations up to i-window and no later one. Observations are 10 ms apart. H
// must then follow i-window closely after every observation, however many observations the window
// holds, and the pending list must stay within its bound. A window shorter than the bound keeps
// every observation, so H is exactly i-window. A longer one is thinned: thinning keeps neighbours at
// most step = ceil(4·span/horizonPendingLimit) apart, and span < window·10 ms, so neighbours are
// at most 4·window/horizonPendingLimit observations apart and H trails i-window by fewer than
// that: lagBound = 4·window/horizonPendingLimit (0 for the short window, 12 for the long one).
func TestHorizonFollowsContinuouslyOverlappingWrites(t *testing.T) {
	t.Parallel()
	for _, window := range []int{200, 3 * horizonPendingLimit} {
		t.Run(fmt.Sprintf("window of %d observations", window), func(t *testing.T) {
			ctx := context.Background()
			lagBound := int64(4 * window / horizonPendingLimit)
			db := &scriptedHorizonDB{}
			horizon := NewHorizon(db)
			fake := clocktest.New(horizonTestStart)
			horizon.clock = fake
			horizon.stallAfter = 24 * time.Hour // the stall warning is not under test
			xid := func(i int) uint64 { return uint64(1000 + 10*i) }
			for i := range window + 4000 {
				fake.Advance(10 * time.Millisecond)
				writer := xid(0) // proves nothing
				if i >= window {
					writer = xid(i-window) + 1
				}
				db.script = []scriptedObservation{{newest: int64(i), writer: writer, xid: xid(i)}}
				safe, err := horizon.Safe(ctx)
				if err != nil {
					t.Fatalf("observation %d: %v", i, err)
				}
				if kept := len(horizon.pending); kept > horizonPendingLimit {
					t.Fatalf("after observation %d: %d pending observations, want at most %d", i, kept, horizonPendingLimit)
				}
				provable := max(int64(i-window), 0)
				if safe > provable || safe < provable-lagBound {
					t.Fatalf("after observation %d: Safe = %d, want it in [%d, %d]: proven through observation %d, within %d of it",
						i, safe, max(provable-lagBound, 0), provable, provable, lagBound)
				}
			}
		})
	}
}

// A writer held open across more observations than the pending list holds must cost no memory
// past the list's bound, and once it ends the horizon must reach the newest id observed, not the
// newest one that happened to fit in the list.
func TestHorizonReachesTheNewestIDAfterAStallLongerThanThePendingList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const stuck = 3 * horizonPendingLimit
	db := &scriptedHorizonDB{}
	for i := range stuck {
		db.script = append(db.script, scriptedObservation{newest: int64(i + 1), writer: 10, xid: uint64(300 + i)})
	}
	db.script = append(db.script, scriptedObservation{newest: stuck, writer: 100_000, xid: 100_000})
	horizon := NewHorizon(db)
	fake := clocktest.New(horizonTestStart)
	horizon.clock = fake
	horizon.stallAfter = 24 * time.Hour // the stall warning is not under test
	for range stuck {
		fake.Advance(10 * time.Millisecond)
		if safe, err := horizon.Safe(ctx); err != nil || safe != 0 {
			t.Fatalf("Safe behind a writer open since transaction 10 = %d, %v; want 0", safe, err)
		}
		if kept := len(horizon.pending); kept > horizonPendingLimit {
			t.Fatalf("pending observations = %d, want at most %d", kept, horizonPendingLimit)
		}
	}
	if safe, err := horizon.Safe(ctx); err != nil || safe != stuck {
		t.Fatalf("Safe once the writer ended = %d, %v; want %d", safe, err, stuck)
	}
}

// A stall must name what causes it, at most once every warnEvery, and a diagnosis that fails
// must still leave the reader its horizon.
func TestHorizonStallWarningNamesTheHolderAndNeverFailsSafe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := &scriptedHorizonDB{holder: func(...any) error { return errors.New("pg_stat_activity unavailable") }}
	for i := range 4 {
		db.script = append(db.script, scriptedObservation{newest: 5, writer: 10, xid: uint64(20 + i)})
	}
	logged := &storetest.LockedLog{}
	fake := clocktest.New(horizonTestStart)
	horizon := NewHorizon(db)
	horizon.clock = fake
	horizon.logger = slog.New(slog.NewTextHandler(logged, nil))

	for step, advance := range []time.Duration{0, 6 * time.Second, 14 * time.Second, 20 * time.Second} {
		fake.Advance(advance)
		if step == 3 {
			started := fake.Now().Add(-time.Minute)
			db.holder = func(dest ...any) error {
				*dest[0].(*string) = "backend"
				*dest[1].(*int32) = 4242
				*dest[2].(**time.Time) = &started
				*dest[3].(*string) = "idle in transaction"
				*dest[4].(*string) = "holder-app"
				*dest[5].(*string) = "dispatch"
				*dest[6].(*string) = "update issues set title = 'x'"
				return nil
			}
		}
		if safe, err := horizon.Safe(ctx); err != nil || safe != 0 {
			t.Fatalf("Safe at step %d = %d, %v; want 0 and no error", step, safe, err)
		}
		want := []int{0, 1, 1, 2}[step]
		if got := waitForStallWarnings(t, logged, want); got != want {
			t.Fatalf("stall warnings after step %d = %d, want %d; log:\n%s", step, got, want, logged.String())
		}
	}
	lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
	if !strings.Contains(lines[0], "diagnosis_error=") || !strings.Contains(lines[0], "pending_for=6s") {
		t.Fatalf("first warning does not report its failed diagnosis and its 6 s wait: %s", lines[0])
	}
	for _, field := range []string{"pid=4242", "application_name=holder-app", "state=\"idle in transaction\"", "xact_start="} {
		if !strings.Contains(lines[1], field) {
			t.Fatalf("second warning lacks %s: %s", field, lines[1])
		}
	}
}

// The stall diagnosis reads the event writers on h.db, which for a server is the horizon pool:
// the two connections the horizon's own observations use. One diagnosis is bounded by
// horizonDiagnosisTimeout, so at the production warnEvery of 30 s it can never meet the next
// one; a test process runs warnEvery an order of magnitude below that bound, where every
// observation taken while a transaction stands would otherwise spawn a diagnosis of its own,
// several at once would queue for those two connections, and the observation the waiting reader
// needs would queue behind them. So one diagnosis is in flight at a time, and the next is due
// once it has ended.
func TestHorizonRunsOneStallDiagnosisAtATime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// The diagnosis hands over and then holds: it is in flight from the send until release
	// closes.
	entered := make(chan struct{})
	release := make(chan struct{})
	letDiagnosisEnd := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letDiagnosisEnd)
	var diagnoses atomic.Int32
	db := &scriptedHorizonDB{holder: func(...any) error {
		diagnoses.Add(1)
		entered <- struct{}{}
		<-release
		return pgx.ErrNoRows
	}}
	const observations = 4
	for i := range observations {
		db.script = append(db.script, scriptedObservation{newest: 5, writer: 10, xid: uint64(20 + i)})
	}
	logged := &storetest.LockedLog{}
	fake := clocktest.New(horizonTestStart)
	horizon := NewHorizon(db)
	horizon.clock = fake
	// Thresholds a test process runs: every observation here is a stall old enough to warn
	// about, and none is held back by the rate limit, so only the diagnosis in flight can
	// suppress a warning.
	horizon.stallAfter = 0
	horizon.warnEvery = 0
	horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
	// scheduled reports whether the observation the last Safe made scheduled a stall diagnosis:
	// stalled marks one it schedules by setting warnedAt to that observation's time and diagnosing,
	// under horizon.mu, before Safe returns. Each step moves the clock, so a warnedAt still at an
	// earlier step's time is an observation that scheduled none.
	scheduled := func() bool {
		horizon.mu.Lock()
		defer horizon.mu.Unlock()
		return horizon.warnedAt.Equal(fake.Now()) && horizon.diagnosing
	}

	if safe, err := horizon.Safe(ctx); err != nil || safe != 0 {
		t.Fatalf("Safe = %d, %v; want 0 and no error", safe, err)
	}
	if !scheduled() {
		t.Fatal("the first stalled observation scheduled no diagnosis")
	}
	testwait.Receive(t, "the first stall diagnosis to reach its query", entered)
	for step := range 2 {
		fake.Advance(time.Second)
		if safe, err := horizon.Safe(ctx); err != nil || safe != 0 {
			t.Fatalf("Safe at step %d, while a diagnosis is in flight, = %d, %v; want 0 and no error", step, safe, err)
		}
		if scheduled() {
			t.Fatalf("a second stall diagnosis started while the first was in flight; %d have reached their query", diagnoses.Load())
		}
	}

	letDiagnosisEnd()
	if got := waitForStallWarnings(t, logged, 1); got != 1 {
		t.Fatalf("stall warnings once the first diagnosis ended = %d, want 1; log:\n%s", got, logged.String())
	}
	// The flag is cleared in warnStall's defer, after the line is logged, so the next
	// observation waits on the flag rather than on the log.
	testwait.Until(t, "the first stall diagnosis to clear its flag after logging its warning", func() (bool, bool) {
		horizon.mu.Lock()
		diagnosing := horizon.diagnosing
		horizon.mu.Unlock()
		return diagnosing, !diagnosing
	})
	// Suppression while one stands, not one warning for the whole stall: the next observation
	// diagnoses again.
	fake.Advance(time.Second)
	if safe, err := horizon.Safe(ctx); err != nil || safe != 0 {
		t.Fatalf("Safe once the first diagnosis ended = %d, %v; want 0 and no error", safe, err)
	}
	if !scheduled() {
		t.Fatal("the stalled observation after the first diagnosis ended scheduled no diagnosis")
	}
	testwait.Receive(t, "the next stall diagnosis to reach its query", entered)
	if got := waitForStallWarnings(t, logged, 2); got != 2 {
		t.Fatalf("stall warnings over %d stalled observations = %d, want 2; log:\n%s", observations, got, logged.String())
	}
	if got := diagnoses.Load(); got != 2 {
		t.Fatalf("%d stalled observations ran %d diagnoses, want 2: one while each was in flight was suppressed", observations, got)
	}
}

// A long-lived Await (the event relay, at the start of each generation of it) waits on a
// lifetime, so an observation that fails every time (a horizon pool that cannot dial) must reach
// its caller as an error to log and retry on once observations have failed for
// horizonAwaitFailFor, not only when ctx ends. One success between failures restarts the bound:
// a database that fails now and then is one an Await rides out. The Horizon's clock is a fake the
// test moves through each wait Await arms on it: five failures, one success that proves nothing,
// then failures, of which Await must return the one that comes horizonAwaitFailFor of its clock's
// time after the first since the success, forty waits of 250 ms later.
func TestHorizonAwaitReturnsAnObservationErrorThatPersists(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	refused := errors.New("horizon pool: dial refused")
	failFor := int(horizonAwaitFailFor / horizonBackoffMax)
	db := &scriptedHorizonDB{}
	for range 5 {
		db.script = append(db.script, scriptedObservation{err: refused})
	}
	db.script = append(db.script, scriptedObservation{newest: 5, writer: 10, xid: 20})
	for range failFor + 5 {
		db.script = append(db.script, scriptedObservation{err: refused})
	}
	fake := clocktest.New(horizonTestStart)
	var observedAt []time.Time
	db.observed = func() { observedAt = append(observedAt, fake.Now()) }
	horizon := NewHorizon(db)
	horizon.clock = fake
	horizon.stallAfter = 24 * time.Hour // the stall warning is not under test
	horizon.logger = slog.New(slog.NewTextHandler(io.Discard, nil))

	_, answer := moveThroughAwaitsWaits(t, fake, startAwait(ctx, horizon))
	if !errors.Is(answer.err, refused) || errors.Is(answer.err, context.DeadlineExceeded) {
		t.Fatalf("Await while every observation fails = %d, %v; want the observation's error before ctx's deadline", answer.safe, answer.err)
	}
	if want := 5 + 1 + failFor + 1; len(observedAt) != want {
		t.Fatalf("Await returned its error after %d observations, want %d: five failures, a success, then %v of failures",
			len(observedAt), want, horizonAwaitFailFor)
	}
	if failedFor := observedAt[len(observedAt)-1].Sub(observedAt[6]); failedFor != horizonAwaitFailFor {
		t.Fatalf("Await gave up %v of its clock's time after the first failure since the success, want %v", failedFor, horizonAwaitFailFor)
	}
}

// An observation that fails must say so in the log, since a long-lived Await otherwise waits
// horizonAwaitFailFor with nothing to show why. It is logged at most once every warnEvery, since
// Await re-observes every 250 ms, and also when the caller that started it has left: no caller's
// cancellation reaches an observation, so its failure is never the caller's own doing. Each Safe
// below returns only once its observation's warning, if any, is in the log.
func TestHorizonLogsAFailedObservationAtMostOnceEveryWarnEvery(t *testing.T) {
	t.Parallel()
	refused := errors.New("horizon pool: dial refused")
	db, _, entered, release := heldScriptedHorizonDB(scriptedObservation{err: refused})
	logged := &storetest.LockedLog{}
	fake := clocktest.New(horizonTestStart)
	horizon := NewHorizon(db)
	horizon.clock = fake
	horizon.warnEvery = 30 * time.Second
	horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
	warnings := func() int { return strings.Count(logged.String(), "event horizon observation failed") }

	// At 0 s the caller leaves while its observation is held, and the observation then fails.
	leave := startLeaving(t.Context(), t, "the Safe of the caller that left while its observation ran", func(ctx context.Context) error {
		_, err := horizon.Safe(ctx)
		return err
	})
	testwait.Receive(t, "the leaving caller's observation to reach the database", entered)
	leave()
	close(release)
	testwait.Until(t, "the failure of the observation its caller left to be logged", func() (int, bool) {
		got := warnings()
		return got, got > 0
	})

	// At 0, 1, 11, 29, 30 and 31 s: the first warning, the left observation's at 0 s, holds the
	// next back until 30 s, warnEvery after it.
	for step, advance := range []time.Duration{0, time.Second, 10 * time.Second, 18 * time.Second, time.Second, time.Second} {
		fake.Advance(advance)
		db.script = []scriptedObservation{{err: refused}}
		if _, err := horizon.Safe(context.Background()); !errors.Is(err, refused) {
			t.Fatalf("Safe at step %d = %v, want the observation's error", step, err)
		}
		if got, want := warnings(), []int{1, 1, 1, 1, 2, 2}[step]; got != want {
			t.Fatalf("failure warnings after step %d = %d, want %d; log:\n%s", step, got, want, logged.String())
		}
	}
	if !strings.Contains(logged.String(), "dial refused") {
		t.Fatalf("failure warning does not carry the observation's error:\n%s", logged.String())
	}
}

// A write that drew a lower id and is still open keeps the horizon below it however often a reader
// asks, while a higher id beside it has committed; once it commits, Await reaches past both.
//
//nolint:paralleltest // requireHorizonBelow reads Await running out of a 300 ms context as Await waiting behind the writer, a window load could spend before Await waits at all.
func TestHorizonStaysBelowAnOpenLowerWrite(t *testing.T) {
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	horizon := NewHorizon(database.Pool)
	if _, err := horizon.Await(ctx); err != nil {
		t.Fatalf("await the empty log: %v", err)
	}

	lower, _ := openEventWriter(ctx, t, database)
	a := insertHorizonEvent(ctx, t, lower)
	higher, _ := openEventWriter(ctx, t, database)
	b := insertHorizonEvent(ctx, t, higher)
	if err := higher.Commit(ctx); err != nil {
		t.Fatalf("commit the higher write: %v", err)
	}
	if b <= a {
		t.Fatalf("higher write drew id %d, not above the open write's %d", b, a)
	}

	requireHorizonBelow(ctx, t, horizon, a)
	if err := lower.Commit(ctx); err != nil {
		t.Fatalf("commit the lower write: %v", err)
	}
	if safe, err := horizon.Await(ctx); err != nil || safe < b {
		t.Fatalf("Await after both writes committed = %d, %v; want at least %d", safe, err, b)
	}
}

// Only a transaction of Dispatch's own database that writes its event log can hold an event id, so
// a transaction that writes no event holds no reader back: one in another database on the
// instance, as another service's job, an operator's psql session or a test database's drop is, and
// one in Dispatch's own database that holds a transaction id and writes another table. An event
// committed while both stay open is final at once: one observation proves it, and Await answers it
// well inside the time a stall takes to be reported.
//
//nolint:paralleltest // Await must answer within horizonStallAfter (5 s), the time a stall takes to be reported, which is the subject.
func TestHorizonIsNotHeldByATransactionThatWritesNoEvent(t *testing.T) {
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	storetest.HoldTransactionIDInThePostgresDatabase(ctx, t)
	holdTransactionIDWithoutAnEvent(ctx, t, database)

	id := commitHorizonEvent(ctx, t, database)
	horizon := NewHorizon(database.Pool)
	if safe, err := horizon.Safe(ctx); err != nil || safe < id || horizon.Gap() != GapNone {
		t.Fatalf("Safe while a transaction is open in another database and one that wrote no event is open here = %d, %v, gap %d; want at least %d and no gap",
			safe, err, horizon.Gap(), id)
	}
	bounded, cancelBounded := context.WithTimeout(ctx, horizonStallAfter)
	defer cancelBounded()
	next := commitHorizonEvent(ctx, t, database)
	if safe, err := horizon.Await(bounded); err != nil || safe < next {
		t.Fatalf("Await while those transactions stay open = %d, %v; want at least %d within %s", safe, err, next, horizonStallAfter)
	}
}

// With no event write open in Dispatch's database, one observation proves itself: its read of the
// event writers finds none below its own transaction id, so the id its snapshot saw is final at
// once. H must then reach a freshly committed event after a single Safe, with no gap left open and
// nothing to observe again for. Only an event writer of this database takes that away, and the
// test's database has none but the test's own, so one attempt is the whole test: a transaction of
// another package's test, in its own database on the shared Postgres, holds nothing here.
func TestHorizonProvesItsOwnObservationWithNoEventWriteOpen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	horizon := NewHorizon(database.Pool)
	for range 3 {
		id := commitHorizonEvent(ctx, t, database)
		if safe, err := horizon.Safe(ctx); err != nil || safe < id || horizon.Gap() != GapNone {
			t.Fatalf("Safe after committing id %d with no event write open = %d, %v, gap %d; want at least %d and no gap",
				id, safe, err, horizon.Gap(), id)
		}
	}
}

// An open event write takes the shortcut away: the observer's read of the event writers finds it
// below the observer's own transaction id, so the observation does not prove its own A however
// quiet the log is, and an event that committed before that write even drew its id waits for it,
// since the read cannot tell which ids a writer holds. H moves once the write ends and a later
// observation runs.
//
//nolint:paralleltest // requireHorizonBelow reads Await running out of a 300 ms context as Await waiting behind the writer, a window load could spend before Await waits at all.
func TestHorizonDoesNotProveItsOwnObservationWhileAnEventWriteIsOpen(t *testing.T) {
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	horizon := NewHorizon(database.Pool)

	id := commitHorizonEvent(ctx, t, database)
	holder, holderXid := openEventWriter(ctx, t, database)
	open := insertHorizonEvent(ctx, t, holder)
	observation := takeOne(ctx, t, horizon)
	if observation.selfProven {
		t.Fatalf("an observation proved itself while the write of event %d, holding transaction id %d, is open", open, holderXid)
	}
	if observation.newest < id {
		t.Fatalf("the observation saw id %d, not the committed %d", observation.newest, id)
	}
	requireHorizonBelow(ctx, t, horizon, id)

	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("end the open event write: %v", err)
	}
	if safe, err := horizon.Await(ctx); err != nil || safe < open {
		t.Fatalf("Await after the write ended = %d, %v; want at least %d", safe, err, open)
	}
}

// A session that took a transaction id below an event writer's and has written no event holds no
// event id: an observation of that writer's committed event proves itself beside it. Once the
// session inserts an event it is an event writer, holding a transaction id below every later
// observer's, and the next event committed beside it waits for it.
//
//nolint:paralleltest // requireHorizonBelow reads Await running out of a 300 ms context as Await waiting behind the writer, a window load could spend before Await waits at all.
func TestHorizonIsHeldByASessionOnlyOnceItWritesAnEvent(t *testing.T) {
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	horizon := NewHorizon(database.Pool)

	holder, holderXid := openEventWriter(ctx, t, database)
	writer, writerXid := openEventWriter(ctx, t, database)
	id := insertHorizonEvent(ctx, t, writer)
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the event's writer: %v", err)
	}
	if writerXid <= holderXid {
		t.Fatalf("the event's writer took transaction id %d, not above the open session's %d", writerXid, holderXid)
	}
	observation := takeOne(ctx, t, horizon)
	if !observation.selfProven || observation.newest < id {
		t.Fatalf("an observation beside a session holding transaction id %d that wrote no event = %+v; want it to see %d and prove itself",
			holderXid, observation, id)
	}

	open := insertHorizonEvent(ctx, t, holder)
	next := commitHorizonEvent(ctx, t, database)
	requireHorizonBelow(ctx, t, horizon, open)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the session's event %d: %v", open, err)
	}
	if safe, err := horizon.Await(ctx); err != nil || safe < next {
		t.Fatalf("Await after the session's write ended = %d, %v; want at least %d", safe, err, next)
	}
}

// An observation reads the event writers after the mark, in the same transaction: an event write
// that opens between the two reads takes its transaction id after the observer's, and so draws
// its event id after the mark's snapshot, above the mark's newest id. Read the other way round,
// the writers' read would find no writer, and the mark would then see an event committed above
// the write's open id and prove it at once, so a reader would pass the open id for good. Here the
// observation waits between its two reads on an advisory lock the test holds, while the test opens
// an event write and commits a higher event; the horizon must stay below the open id.
func TestAnObservationReadsTheEventWritersAfterItsMark(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	before := commitHorizonEvent(ctx, t, database)
	gate := holdObservationGate(ctx, t, database)
	db := &pausedHorizonDB{Pool: database.Pool}
	db.armed.Store(true)
	horizon := newHeldHorizon(db)
	answered := safeInBackground(ctx, horizon)
	awaitObservationAtGate(ctx, t, database, "between its two reads")
	writer, _ := openEventWriter(ctx, t, database)
	open := insertHorizonEvent(ctx, t, writer)
	committed := commitHorizonEvent(ctx, t, database)
	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("release the gate: %v", err)
	}
	got := <-answered
	if got.err != nil || got.safe >= open {
		t.Fatalf("Safe of an observation whose two reads an event write opened between = %d, %v; want below the open event %d (the log stood at %d)",
			got.safe, got.err, open, before)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the open event: %v", err)
	}
	if safe, err := horizon.Await(ctx); err != nil || safe < committed {
		t.Fatalf("Await once the write committed = %d, %v; want at least %d", safe, err, committed)
	}
}

// An event writer that prepares its transaction (PREPARE TRANSACTION) leaves its backend: Postgres
// lists it in pg_prepared_xacts, then moves its locks to the prepared transaction, which pg_locks
// shows with no pid. eventWritersFrom takes one copy of pg_locks, where the preparing backend and
// its prepared transaction share virtualtransaction throughout the transfer. Thus a writer that
// prepares between the read's first step and its copy of pg_locks stays dated.
// Here the writer takes its transaction id and inserts an event, a higher event commits, and the
// observation then waits inside its read of the event writers, after its first step and before pg_locks
// (pausedHorizonDB.withinWriters), on an advisory lock the test holds, while the writer prepares.
// The horizon must stay below the writer's event until it commits. The server must allow
// prepared transactions (max_prepared_transactions above 0). An event insert notifies
// dispatch_events (the events_notify trigger), and Postgres refuses to prepare a transaction that
// has notified, so only an event write that bypassed that trigger can prepare: the writer here
// bypasses it as a logical replication apply worker does (session_replication_role = replica).
//
//nolint:paralleltest // requireHorizonBelow reads Await running out of a 300 ms context as Await waiting behind the writer, a window load could spend before Await waits at all.
func TestAnObservationFindsAnEventWriterThatPreparesDuringItsRead(t *testing.T) {
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var allowed int
	if err := database.Pool.QueryRow(ctx, `select current_setting('max_prepared_transactions')::int`).Scan(&allowed); err != nil {
		t.Fatalf("read max_prepared_transactions: %v", err)
	}
	if allowed == 0 {
		t.Skip("the server runs with max_prepared_transactions = 0, so PREPARE TRANSACTION fails; " +
			"start it with -c max_prepared_transactions=10 to run this test")
	}
	if n := strings.Count(oldestEventWriterSQL, observerXactIDCall); n != 1 {
		t.Fatalf("oldestEventWriterSQL calls %s %d times, not once between its two steps: the test cannot pause it there",
			observerXactIDCall, n)
	}
	if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`
		create function %s() returns xid8 language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(%d);
			return pg_current_xact_id_if_assigned();
		end
		$$
	`, pausedXactIDFunction, pausedObservationLock)); err != nil {
		t.Fatalf("create %s: %v", pausedXactIDFunction, err)
	}

	// This fixture exercises two-phase commit, which the request transaction refuses.
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire prepared event writer: %v", err)
	}
	t.Cleanup(conn.Release)
	writer, writerXid := openEventWriterOn(ctx, t, conn)
	if _, err := writer.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		t.Fatalf("turn the event writer's triggers off: %v", err)
	}
	open := insertHorizonEvent(ctx, t, writer)
	committed := commitHorizonEvent(ctx, t, database)
	gate := holdObservationGate(ctx, t, database)
	db := &pausedHorizonDB{Pool: database.Pool, withinWriters: true}
	db.armed.Store(true)
	horizon := newHeldHorizon(db)
	answered := safeInBackground(ctx, horizon)
	awaitObservationAtGate(ctx, t, database, "inside its read of the event writers")
	// A prepared transaction's name is the server's, not the database's, and so is a transaction
	// id: a name made from the writer's id is one no other test's prepared transaction has.
	gid := fmt.Sprintf("horizon-test-%d", writerXid)
	if _, err := writer.Exec(ctx, "prepare transaction '"+gid+"'"); err != nil {
		t.Fatalf("prepare the event writer's transaction: %v", err)
	}
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), "rollback prepared '"+gid+"'") })
	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("release the gate: %v", err)
	}
	got := <-answered
	if got.err != nil || got.safe >= open {
		t.Fatalf("Safe of an observation during whose read the writer of event %d prepared = %d, %v; want below %d (event %d committed above it)",
			open, got.safe, got.err, open, committed)
	}
	requireHorizonBelow(ctx, t, horizon, open)
	if _, err := conn.Exec(ctx, "commit prepared '"+gid+"'"); err != nil {
		t.Fatalf("commit the prepared event write: %v", err)
	}
	if safe, err := horizon.Await(ctx); err != nil || safe < committed {
		t.Fatalf("Await once the prepared write committed = %d, %v; want at least %d", safe, err, committed)
	}
}

// observationAnswer is what Safe answered on the goroutine safeInBackground ran it on.
type observationAnswer struct {
	safe int64
	err  error
}

// safeInBackground runs horizon.Safe on a goroutine of its own and sends its answer on the channel
// it returns.
func safeInBackground(ctx context.Context, horizon *Horizon) <-chan observationAnswer {
	answered := make(chan observationAnswer, 1)
	go func() {
		safe, err := horizon.Safe(ctx)
		answered <- observationAnswer{safe, err}
	}()
	return answered
}

// observeAnswer is what an observe that observeInto ran answered: the observation's number and its
// error.
type observeAnswer struct {
	number uint64
	err    error
}

// observeInto runs horizon.observe for an observation numbered above after and sends its answer on
// answers.
func observeInto(ctx context.Context, horizon *Horizon, after uint64, answers chan<- observeAnswer) {
	number, _, err := horizon.observe(ctx, after, &ownRuns{})
	answers <- observeAnswer{number, err}
}

// startLeaving runs call on a goroutine of its own, on a context of its own, and returns leave,
// which ends that context and requires call to return that context's own cancellation: a caller
// that leaves has it at once, whatever it waited on. what names the caller in a failure.
func startLeaving(ctx context.Context, t *testing.T, what string, call func(ctx context.Context) error) (leave func()) {
	t.Helper()
	leaving, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	left := make(chan error, 1)
	go func() { left <- call(leaving) }()
	return func() {
		t.Helper()
		cancel()
		if err := testwait.Receive(t, what+" to return once it left", left); !errors.Is(err, context.Canceled) {
			t.Fatalf("%s = %v once it left, want its own cancellation", what, err)
		}
	}
}

// holdObservationGate takes the advisory lock pausedObservationLock in a transaction of its own and
// returns that transaction: a pausedHorizonDB's observation waits on the lock until it ends.
func holdObservationGate(ctx context.Context, t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the gate: %v", err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock($1)`, pausedObservationLock); err != nil {
		t.Fatalf("take the gate's lock: %v", err)
	}
	return gate
}

// awaitObservationAtGate waits until a backend of this database waits on the gate's lock
// (holdObservationGate): the paused observation has reached the gate. where names the place the
// observation waits at, for the failure.
//
// The wait is for this database's waiter on the gate's own key: a waiter on an advisory lock in
// another database of the shared server would end it before the observation reached the gate, and
// the test would then pass with the order it checks broken.
func awaitObservationAtGate(ctx context.Context, t *testing.T, database *store.Store, where string) {
	t.Helper()
	testwait.Until(t, "the observation to reach the gate "+where, func() (bool, bool) {
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_locks
				where locktype = 'advisory' and not granted
					and database = (select oid from pg_database where datname = current_database())
					and classid = 0 and objid = $1 and objsubid = 1)
		`, pausedObservationLock).Scan(&waiting); err != nil {
			t.Fatalf("read whether the observation waits on the gate: %v", err)
		}
		return waiting, waiting
	})
}

// pausedObservationLock is the advisory lock key a pausedHorizonDB's observation waits on.
const pausedObservationLock = 4913

// observerXactIDCall is the call oldestEventWriterSQL makes between its two steps, for the
// observer's own transaction id.
const observerXactIDCall = "pg_current_xact_id_if_assigned()"

// pausedXactIDFunction names the function a pausedHorizonDB with withinWriters set calls in place
// of observerXactIDCall: it waits on pausedObservationLock, then answers that call. The test that
// sets withinWriters creates it in its database.
const pausedXactIDFunction = "horizon_test_paused_xact_id"

// pausedHorizonDB, once armed, holds the next observation on the advisory lock
// pausedObservationLock and passes every other batch through. It holds the observation between
// its two reads, with one statement added there that waits on the lock, or, with withinWriters
// set, inside its read of the event writers (oldestEventWriterSQL), which then calls
// pausedXactIDFunction in place of observerXactIDCall: after the read's first step has read the
// backends and the prepared transactions, and before its second reads pg_locks.
type pausedHorizonDB struct {
	*store.Pool
	armed         atomic.Bool
	withinWriters bool
}

func (db *pausedHorizonDB) Acquire(ctx context.Context) (poolConn, error) {
	return acquirePoolConn(ctx, db.Pool, db.send)
}

func (db *pausedHorizonDB) send(ctx context.Context, conn HorizonConn, batch *pgx.Batch) pgx.BatchResults {
	if len(batch.QueuedQueries) != 5 || !db.armed.CompareAndSwap(true, false) {
		return conn.SendBatch(ctx, batch)
	}
	paused := &pgx.Batch{}
	for index, query := range batch.QueuedQueries {
		sql := query.SQL
		switch {
		case index == 3 && db.withinWriters:
			sql = strings.Replace(sql, observerXactIDCall, pausedXactIDFunction+"()", 1)
		case index == 3:
			paused.Queue(`select pg_advisory_xact_lock($1)`, pausedObservationLock)
		}
		paused.Queue(sql, query.Arguments...)
	}
	if db.withinWriters {
		return conn.SendBatch(ctx, paused)
	}
	return &pausedResults{BatchResults: conn.SendBatch(ctx, paused)}
}

// poolConn is a connection of the test database's pool whose batches go through send: a test's
// HorizonDB that rewrites, holds or counts what an observation or a mark sends hands one out
// (Acquire), so it sees each such batch on the connection the Horizon waited for.
type poolConn struct {
	HorizonConn
	send func(ctx context.Context, conn HorizonConn, batch *pgx.Batch) pgx.BatchResults
}

func (c poolConn) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return c.send(ctx, c.HorizonConn, batch)
}

// acquirePoolConn acquires a connection of pool on ctx whose batches go through send.
func acquirePoolConn(ctx context.Context, pool *store.Pool, send func(context.Context, HorizonConn, *pgx.Batch) pgx.BatchResults) (poolConn, error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return poolConn{}, err
	}
	return poolConn{HorizonConn: conn, send: send}, nil
}

// pausedResults reads past the added statement's result before the observation's fourth.
type pausedResults struct {
	pgx.BatchResults
	read int
}

func (r *pausedResults) next() {
	if r.read++; r.read == 4 {
		_, _ = r.BatchResults.Exec()
	}
}

func (r *pausedResults) Exec() (pgconn.CommandTag, error) {
	r.next()
	return r.BatchResults.Exec()
}

func (r *pausedResults) QueryRow() pgx.Row {
	r.next()
	return r.BatchResults.QueryRow()
}

// The xmax hole on a real Postgres. T2 takes its transaction id first; T takes a higher one
// and draws the lower event id; T2 draws the higher id and commits. A snapshot taken then has its
// xmax one past T2's id, the newest completed one, so T's id is not below it and T is missing
// from its in-progress list although T is open and holds a lower id than the snapshot sees: a
// rule that trusted that one snapshot would publish T2's id. The horizon must stay below T's id
// until T commits.
//
// The snapshot is instance-wide: a transaction elsewhere on the instance (another test's, or this
// process's background database drops) that completes with a higher id in between moves xmax past
// T and closes the hole. So the scenario is built again, up to a bound, until a snapshot shows the
// hole, and the test logs whether it did. The horizon must stay below T's id either way: its read
// of the event writers finds T, whatever the snapshot lists.
//
//nolint:paralleltest // the xmax hole it builds shows only while no other transaction on the instance ends between T2's commit and the snapshot read; the parallel tests' writes would close it on most attempts, and the row would then test only the case without the hole.
func TestHorizonDoesNotPassAWriterAboveTheSnapshotXmax(t *testing.T) {
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	horizon := NewHorizon(database.Pool)
	if _, err := horizon.Await(ctx); err != nil {
		t.Fatalf("await the empty log: %v", err)
	}

	const attempts = 10
	for attempt := 1; ; attempt++ {
		t2, _ := openEventWriter(ctx, t, database)
		writer, writerXid := openEventWriter(ctx, t, database)
		lowerID := insertHorizonEvent(ctx, t, writer)
		higherID := insertHorizonEvent(ctx, t, t2)
		if err := t2.Commit(ctx); err != nil {
			t.Fatalf("commit T2: %v", err)
		}

		var visible int64
		var xmaxText string
		if err := database.Pool.QueryRow(ctx,
			`select coalesce(max(id), 0), pg_snapshot_xmax(pg_current_snapshot())::text from events`,
		).Scan(&visible, &xmaxText); err != nil {
			t.Fatalf("read one snapshot: %v", err)
		}
		xmax, err := strconv.ParseUint(xmaxText, 10, 64)
		if err != nil {
			t.Fatalf("parse snapshot xmax %q: %v", xmaxText, err)
		}
		// A snapshot lists in-progress ids only below its xmax, so an id at or above it is not
		// listed: T is open, yet missing from the snapshot's in-progress list.
		hole := writerXid >= xmax && visible >= higherID
		if !hole && attempt < attempts {
			if err := writer.Commit(ctx); err != nil {
				t.Fatalf("commit T: %v", err)
			}
			continue
		}
		t.Logf("xmax hole reproduced: %v on attempt %d (snapshot xmax %d sees id %d; T holds xid %d and id %d)",
			hole, attempt, xmax, visible, writerXid, lowerID)

		// The hole is why no snapshot alone proves anything: the observer's read of the event
		// writers finds T below the observer's own transaction id, whether the snapshot lists T in
		// progress or hides it above xmax.
		observation := takeOne(ctx, t, horizon)
		if observation.selfProven {
			t.Fatalf("an observation proved itself while T, holding id %d and transaction id %d, is open", lowerID, writerXid)
		}
		requireHorizonBelow(ctx, t, horizon, lowerID)
		if err := writer.Commit(ctx); err != nil {
			t.Fatalf("commit T: %v", err)
		}
		if safe, err := horizon.Await(ctx); err != nil || safe < higherID {
			t.Fatalf("Await after T committed = %d, %v; want at least %d", safe, err, higherID)
		}
		return
	}
}

// Await must cover every id committed before it was called, so it may not settle for an
// observation taken before the call: on a quiet log each Await after a commit returns exactly
// the new head.
func TestHorizonAwaitCoversEveryIDCommittedBeforeTheCall(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	horizon := NewHorizon(database.Pool)
	for range 4 {
		id := commitHorizonEvent(ctx, t, database)
		if safe, err := horizon.Await(ctx); err != nil || safe != id {
			t.Fatalf("Await after committing id %d on a quiet log = %d, %v; want %d", id, safe, err, id)
		}
	}
}

// A reset log (truncate events restart identity) hands out ids from 1 again, so a horizon that
// kept its old H would tell a reader that ids it has not yet seen are final, and skip them.
func TestHorizonResetForgetsTheOldLog(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	horizon := NewHorizon(database.Pool)
	for range 3 {
		commitHorizonEvent(ctx, t, database)
	}
	if safe, err := horizon.Await(ctx); err != nil || safe != 3 {
		t.Fatalf("Await before the reset = %d, %v; want 3", safe, err)
	}

	resetEventLog(ctx, t, database)
	head := commitHorizonEvent(ctx, t, database)
	horizon.Reset()
	if gap := horizon.Gap(); gap != GapNone {
		t.Fatalf("Gap right after Reset = %d, want GapNone", gap)
	}
	// The first observation after Reset answers the new log alone: it reaches the new head when
	// its own read of the event writers proves it, and 0 when it does not, never the old log's
	// horizon.
	if safe, err := horizon.Safe(ctx); err != nil || safe > head {
		t.Fatalf("Safe right after Reset = %d, %v; want no more than the new log's head %d", safe, err, head)
	}
	if safe, err := horizon.Await(ctx); err != nil || safe != head {
		t.Fatalf("Await after Reset = %d, %v; want the new head %d", safe, err, head)
	}
}

// An observation of the old log that is still in flight when Reset runs must not be recorded
// after it: a later observation would prove it safe and raise H back to the old log's head.
func TestHorizonResetDiscardsAnObservationInFlight(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	gated := &gatedHorizonDB{Pool: database.Pool, observed: make(chan struct{}), release: make(chan struct{})}
	horizon := newHeldHorizon(gated)
	for range 3 {
		commitHorizonEvent(ctx, t, database)
	}
	if safe, err := horizon.Await(ctx); err != nil || safe != 3 {
		t.Fatalf("Await before the reset = %d, %v; want 3", safe, err)
	}

	gated.armed.Store(true)
	done := make(chan error, 1)
	go func() {
		_, err := horizon.Safe(ctx)
		done <- err
	}()
	<-gated.observed // the observation has read the old log and committed
	resetEventLog(ctx, t, database)
	head := commitHorizonEvent(ctx, t, database)
	horizon.Reset()
	close(gated.release)
	if err := <-done; err != nil {
		t.Fatalf("Safe across the reset: %v", err)
	}
	if safe, err := horizon.Await(ctx); err != nil || safe != head {
		t.Fatalf("Await after Reset = %d, %v; want the new head %d", safe, err, head)
	}
}

// Safe must not settle for an observation already in flight when it is called: that one's
// snapshot can predate an event committed just before the call, and with its A at or below H it
// leaves no gap (Gap), so a reader would arm no re-read and the event would wait for the next
// notification however long that takes. Whatever Safe returns, an event committed before the call
// must be at or below H or keep a gap open. The test lets the observation in flight end only once
// the call has parked on it, so the call always finds it in flight, however slowly it gets there.
func TestHorizonSafeWaitsOutAnObservationInFlightBeforeTheCall(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	gated := &gatedHorizonDB{Pool: database.Pool, observed: make(chan struct{}), release: make(chan struct{})}
	horizon := newHeldHorizon(gated)
	first := commitHorizonEvent(ctx, t, database)
	if safe, err := horizon.Await(ctx); err != nil || safe != first {
		t.Fatalf("Await on a quiet log = %d, %v; want %d", safe, err, first)
	}

	// The stale observation's caller runs it, so only the call below parks.
	parked := make(chan struct{}, 1)
	horizon.afterObservationParked = func() {
		select {
		case parked <- struct{}{}:
		default:
		}
	}
	gated.armed.Store(true)
	stale := make(chan error, 1)
	go func() {
		_, err := horizon.Safe(ctx)
		stale <- err
	}()
	receiveBeforeTheDeadline(t, "the stale observation to read the log and commit", gated.observed)
	id := commitHorizonEvent(ctx, t, database)
	type result struct {
		safe int64
		err  error
	}
	called := make(chan result, 1)
	go func() {
		safe, err := horizon.Safe(ctx)
		called <- result{safe, err}
	}()
	receiveBeforeTheDeadline(t, "the call to park on the stale observation in flight", parked)
	close(gated.release)
	if err := receiveBeforeTheDeadline(t, "the Safe that ran the stale observation to return", stale); err != nil {
		t.Fatalf("Safe that ran the stale observation: %v", err)
	}
	got := receiveBeforeTheDeadline(t, "the Safe called while the stale observation was in flight to return", called)
	if got.err != nil {
		t.Fatalf("Safe after committing id %d: %v", id, got.err)
	}
	if got.safe < id && horizon.Gap() == GapNone {
		t.Fatalf("Safe after committing id %d = %d with no gap open: a reader would never re-read for it", id, got.safe)
	}
	horizon.mu.Lock()
	observed := horizon.newest
	horizon.mu.Unlock()
	if observed < id {
		t.Fatalf("Safe after committing id %d returned from observations that saw only up to %d", id, observed)
	}
}

// Every reader of a process calls Safe; concurrent calls must share observations, since each one
// costs a round trip and a transaction id. Callers that arrive while one is in flight wait it out
// and share the next, whether they reach it while it runs or only after it has ended.
func TestHorizonConcurrentSafeCallsShareAnObservation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	counting := &countingHorizonDB{Pool: database.Pool, entered: make(chan struct{}), release: make(chan struct{})}
	horizon := newHeldHorizon(counting)

	const callers = 8
	// The first caller's observation is held in flight, and every other caller calls only once it
	// is, so each of them must wait it out and take the next. The test waits for all of them to
	// be parked on it before it lets it end: a caller that called only after the next one had
	// ended would rightly run a third. Waiting on the parking itself is what the run's own
	// machinery reports; a sleep long enough on an idle machine is not long enough on a loaded
	// one.
	parked := make(chan struct{}, callers)
	horizon.afterObservationParked = func() { parked <- struct{}{} }
	errs := make(chan error, callers)
	safe := func() {
		_, err := horizon.Safe(ctx)
		errs <- err
	}
	go safe()
	receiveBeforeTheDeadline(t, "the first caller's observation to reach the database", counting.entered)
	for range callers - 1 {
		go safe()
	}
	for i := range callers - 1 {
		receiveBeforeTheDeadline(t, fmt.Sprintf("Safe call %d of the %d later ones to park on the held observation", i+1, callers-1), parked)
	}
	close(counting.release)
	for i := range callers {
		if err := receiveBeforeTheDeadline(t, fmt.Sprintf("Safe call %d of %d to return", i+1, callers), errs); err != nil {
			t.Fatalf("concurrent Safe: %v", err)
		}
	}
	// The held observation, and one more that the late callers share: the first of them to reach
	// the lock again runs it, and each of the others joins it in flight or, when it has already
	// ended, takes it as it stands, in whatever order the scheduler wakes them.
	if observations := counting.batches.Load(); observations != 2 {
		t.Fatalf("%d concurrent Safe calls ran %d observations, want 2: the one in flight when %d of them called, and the next, which those %d share", callers, observations, callers-1, callers-1)
	}
}

// heldScriptedHorizonDB is a scriptedHorizonDB that counts the observations it is asked for and
// holds the first, once entered closes, until release closes.
func heldScriptedHorizonDB(script ...scriptedObservation) (db *scriptedHorizonDB, observations *atomic.Int32, entered, release chan struct{}) {
	first := newObservationHold()
	db, observations = holdingScriptedHorizonDB(map[int32]observationHold{1: first}, script...)
	return db, observations, first.entered, first.release
}

// observationHold holds one observation of a scriptedHorizonDB where it reaches the database:
// entered closes once it has, and it waits there until release closes.
type observationHold struct {
	entered, release chan struct{}
}

func newObservationHold() observationHold {
	return observationHold{entered: make(chan struct{}), release: make(chan struct{})}
}

// holdingScriptedHorizonDB is a scriptedHorizonDB that counts the observations it is asked for and
// holds each one whose number, counted from 1, holds names, with the hold it names.
func holdingScriptedHorizonDB(holds map[int32]observationHold, script ...scriptedObservation) (*scriptedHorizonDB, *atomic.Int32) {
	observations := &atomic.Int32{}
	db := &scriptedHorizonDB{script: script, observed: func() {
		if hold, ok := holds[observations.Add(1)]; ok {
			close(hold.entered)
			<-hold.release
		}
	}}
	return db, observations
}

// newHeldHorizon is a Horizon on db whose clock is a clocktest.Fake the test never moves, for a
// test that holds an observation or a mark: however long the hold takes, no observation runs past
// horizonObservationBound, after which its callers would pass it over and start another, so no
// verdict depends on the wall clock.
func newHeldHorizon[C HorizonConn](db HorizonDB[C]) *Horizon {
	horizon := NewHorizon(db)
	horizon.clock = clocktest.New(horizonTestStart)
	return horizon
}

// recordingHorizonDB is a scriptedHorizonDB that records each batch sent on it: sent receives the
// context each batch is sent on, before the batch reaches the script, and closed receives once
// each batch's results are closed.
type recordingHorizonDB struct {
	*scriptedHorizonDB
	sent   chan context.Context
	closed chan struct{}
}

// newRecordingHorizonDB wraps db, with room in sent and closed for batches batches.
func newRecordingHorizonDB(db *scriptedHorizonDB, batches int) *recordingHorizonDB {
	return &recordingHorizonDB{scriptedHorizonDB: db, sent: make(chan context.Context, batches), closed: make(chan struct{}, batches)}
}

func (db *recordingHorizonDB) Acquire(ctx context.Context) (*recordingHorizonDB, error) {
	if _, err := db.scriptedHorizonDB.Acquire(ctx); err != nil {
		return nil, err
	}
	return db, nil
}

func (db *recordingHorizonDB) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	db.sent <- ctx
	return &closeRecordingResults{BatchResults: db.scriptedHorizonDB.SendBatch(ctx, batch), closed: db.closed}
}

// closeRecordingResults sends on closed once its results are closed.
type closeRecordingResults struct {
	pgx.BatchResults
	closed chan<- struct{}
}

func (r *closeRecordingResults) Close() error {
	err := r.BatchResults.Close()
	r.closed <- struct{}{}
	return err
}

// waitForEndedObservation waits until horizon's highest numbered ended observation (h.ended) is
// the one numbered number: an observation whose caller left has no caller to report its end, so
// the test reads the state its end writes.
func waitForEndedObservation(t *testing.T, horizon *Horizon, number uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("observation %d to end", number), func() (uint64, bool) {
		horizon.mu.Lock()
		defer horizon.mu.Unlock()
		if horizon.ended == nil {
			return 0, false
		}
		return horizon.ended.number, horizon.ended.number == number
	})
}

// A caller that waited out an observation and wakes only after the next one has ended takes that
// one as it ended, since it started after the call, and runs none of its own. The test holds six
// of the seven late callers in the parking hook, before they wait on the observation in flight,
// until the seventh has run the next observation to its end, so each of the six wakes to find it
// ended, however the scheduler wakes them.
func TestHorizonCallersThatWakeAfterTheNextObservationEndedTakeIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const callers = 8
	var script []scriptedObservation
	for i := range callers {
		script = append(script, scriptedObservation{newest: 8, xid: uint64(101 + i), selfProves: true})
	}
	db, observations, entered, release := heldScriptedHorizonDB(script...)
	horizon := newHeldHorizon(db)
	// A caller that wakes late and runs an observation of its own can park on another's, so the
	// hook may run more than once per caller; parked holds every such call.
	parked := make(chan struct{}, 2*callers)
	late := make(chan struct{})
	var parks atomic.Int32
	horizon.afterObservationParked = func() {
		parked <- struct{}{}
		if parks.Add(1) < callers-1 {
			<-late
		}
	}
	errs := make(chan error, callers)
	safe := func() {
		_, err := horizon.Safe(ctx)
		errs <- err
	}
	go safe()
	receiveBeforeTheDeadline(t, "the first caller's observation to reach the database", entered)
	for range callers - 1 {
		go safe()
	}
	for i := range callers - 1 {
		receiveBeforeTheDeadline(t, fmt.Sprintf("Safe call %d of the %d later ones to park on the held observation", i+1, callers-1), parked)
	}
	close(release)
	// The first caller's answer, and that of the late caller the hook let through, which ran the
	// next observation: once both are in, that observation has ended.
	for i := range 2 {
		if err := receiveBeforeTheDeadline(t, fmt.Sprintf("answer %d of 2 before the held callers wake: the first caller's and the next observation's runner's", i+1), errs); err != nil {
			t.Fatalf("Safe: %v", err)
		}
	}
	close(late)
	for i := range callers - 2 {
		if err := receiveBeforeTheDeadline(t, fmt.Sprintf("Safe call %d of the %d woken after the next observation had ended to return", i+1, callers-2), errs); err != nil {
			t.Fatalf("Safe of a caller that woke after the next observation had ended: %v", err)
		}
	}
	if got := observations.Load(); got != 2 {
		t.Fatalf("%d Safe calls, %d of them woken after the next observation had ended, ran %d observations, want 2", callers, callers-2, got)
	}
}

// A caller that leaves while the observation it started runs has its own cancellation at once,
// and the observation runs on to its end: a caller that woke late takes that one's answer, since
// it started after its call, and neither a cancellation that is not its own nor an observation of
// its own. A caller whose context had already ended starts no observation at all.
func TestHorizonACallerThatWokeLateTakesNoOtherCallersCancellation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	first, lefts := newObservationHold(), newObservationHold()
	db, observations := holdingScriptedHorizonDB(map[int32]observationHold{1: first, 2: lefts},
		scriptedObservation{newest: 8, xid: 101, selfProves: true},
		scriptedObservation{newest: 9, xid: 102, selfProves: true},
	)
	horizon := newHeldHorizon(db)
	parked, late := make(chan struct{}), make(chan struct{})
	horizon.afterObservationParked = func() {
		close(parked)
		<-late
	}
	firsts := make(chan error, 1)
	go func() {
		_, err := horizon.Safe(ctx)
		firsts <- err
	}()
	testwait.Receive(t, "the first caller's observation to reach the database", first.entered)
	waiter := safeInBackground(ctx, horizon)
	testwait.Receive(t, "the second caller to park on the held observation", parked)
	close(first.release)
	if err := testwait.Receive(t, "the Safe that started the first observation to return", firsts); err != nil {
		t.Fatalf("Safe that started the first observation: %v", err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := horizon.Safe(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Safe on a cancelled context = %v, want its own cancellation", err)
	}
	horizon.mu.Lock()
	started := horizon.started
	horizon.mu.Unlock()
	if started != 1 {
		t.Fatalf("%d observations started, want 1: a caller whose context had already ended started one", started)
	}

	leave := startLeaving(ctx, t, "the Safe of the caller that left while its observation ran", func(ctx context.Context) error {
		_, err := horizon.Safe(ctx)
		return err
	})
	testwait.Receive(t, "the leaving caller's observation to reach the database", lefts.entered)
	leave()
	close(lefts.release)
	waitForEndedObservation(t, horizon, 2)
	close(late)
	if got := testwait.Receive(t, "the Safe of the caller that woke late to return", waiter); got.err != nil || got.safe != 9 {
		t.Fatalf("Safe of the caller that woke late = %d, %v; want 9, the answer of the observation the other caller left", got.safe, got.err)
	}
	if got := observations.Load(); got != 2 {
		t.Fatalf("ran %d observations, want 2: the one waited out and the one the leaving caller started, which the late caller takes", got)
	}
}

// The caller that started an observation and leaves while others wait on it has its own
// cancellation at once, and its cancellation never reaches the observation's statements: their
// batch was sent on a context that no caller's cancellation ends, the observation runs on to its
// end, and the callers waiting on it share its answer, even one that wakes only after it has
// ended, so no other observation runs.
func TestHorizonCallersShareTheObservationACallerLeft(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	scripted, observations, entered, release := heldScriptedHorizonDB(
		scriptedObservation{newest: 8, xid: 101, selfProves: true},
	)
	db := newRecordingHorizonDB(scripted, 1)
	horizon := newHeldHorizon(db)
	leave := startLeaving(ctx, t, "the observe of the caller that left while its observation ran", func(ctx context.Context) error {
		_, _, err := horizon.observe(ctx, 0, &ownRuns{})
		return err
	})
	sent := testwait.Receive(t, "the leaving caller's observation to be sent", db.sent)
	testwait.Receive(t, "the leaving caller's observation to reach the database", entered)
	// The second caller to park is held before it waits, until the observation has ended.
	parked := make(chan struct{}, 2)
	late := make(chan struct{})
	var parks atomic.Int32
	horizon.afterObservationParked = func() {
		parked <- struct{}{}
		if parks.Add(1) == 2 {
			<-late
		}
	}
	answers := make(chan observeAnswer, 2)
	for range 2 {
		go observeInto(ctx, horizon, 0, answers)
	}
	for i := range 2 {
		testwait.Receive(t, fmt.Sprintf("caller %d of 2 to park on the leaving caller's observation", i+1), parked)
	}
	leave()
	if err := sent.Err(); err != nil {
		t.Fatalf("the observation's batch was sent on a context that its caller's cancellation ended (%v): pgx would cancel its statement on the server", err)
	}
	close(release)
	if got := testwait.Receive(t, "the observe of the caller that waited the observation out to return", answers); got.err != nil || got.number != 1 {
		t.Fatalf("observe of a caller that waited on the observation another caller left = observation %d, %v; want observation 1", got.number, got.err)
	}
	close(late)
	if got := testwait.Receive(t, "the observe of the caller that woke after the observation had ended to return", answers); got.err != nil || got.number != 1 {
		t.Fatalf("observe of a caller that woke after the observation another caller left had ended = observation %d, %v; want observation 1", got.number, got.err)
	}
	if got := observations.Load(); got != 1 {
		t.Fatalf("ran %d observations, want 1: the one the leaving caller started, which both other callers share", got)
	}
}

// An observation waits for its connection on the context of the caller that started it. A starter
// that leaves while every connection of the pool is held ends that wait, and the observation ends
// with nothing sent; a caller that joined it, whose own context is live, then starts another and
// takes that one's answer, never the starter's cancellation. The test's pool holds the first
// acquire until the context it waits on ends.
func TestHorizonACallerWhoseObservationsStarterLeftBeforeItHadAConnectionStartsAnother(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, batches := holdingScriptedHorizonDB(nil, scriptedObservation{newest: 8, xid: 101, selfProves: true})
	waiting := make(chan struct{})
	var acquires atomic.Int32
	db.acquiring = func(ctx context.Context) error {
		if acquires.Add(1) > 1 {
			return nil
		}
		close(waiting)
		<-ctx.Done()
		return ctx.Err()
	}
	horizon := newHeldHorizon(db)
	parked := make(chan struct{}, 1)
	horizon.afterObservationParked = func() { parked <- struct{}{} }
	leave := startLeaving(ctx, t, "the observe of the starter that left", func(ctx context.Context) error {
		_, _, err := horizon.observe(ctx, 0, &ownRuns{})
		return err
	})
	testwait.Receive(t, "the starter's observation to wait for a connection", waiting)
	joined := make(chan observeAnswer, 1)
	go observeInto(ctx, horizon, 0, joined)
	testwait.Receive(t, "the other caller to park on the observation waiting for a connection", parked)
	leave()
	if got := testwait.Receive(t, "the observe of the caller that joined to return", joined); got.err != nil || got.number != 2 {
		t.Fatalf("observe of a caller whose observation's starter left before it had a connection = observation %d, %v; want observation 2, which it started itself, and no error", got.number, got.err)
	}
	if got := batches.Load(); got != 1 {
		t.Fatalf("sent %d batches, want 1: the second observation's, and none of the first, whose starter left before it had a connection", got)
	}
}

// A Safe call that read the count while an observation was in flight, and looks for one only
// after another caller has run the next one to its end, takes that one, since it started after the
// call, and runs none of its own. The test holds the call in the boundary hook, after it read the
// count, until the other caller has its answer.
func TestHorizonACallerThatLooksLateAfterItsBoundaryTakesTheObservationThatEndedMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, observations, entered, release := heldScriptedHorizonDB(
		scriptedObservation{newest: 8, xid: 101, selfProves: true},
		scriptedObservation{newest: 8, xid: 102, selfProves: true},
		scriptedObservation{newest: 8, xid: 103, selfProves: true},
	)
	horizon := newHeldHorizon(db)
	first := make(chan error, 1)
	go func() {
		_, err := horizon.Safe(ctx)
		first <- err
	}()
	receiveBeforeTheDeadline(t, "the first caller's observation to reach the database", entered)
	counted, late := make(chan struct{}), make(chan struct{})
	var boundaries atomic.Int32
	horizon.afterObservationBoundary = func() {
		if boundaries.Add(1) == 1 {
			close(counted)
			<-late
		}
	}
	parked := make(chan struct{}, 1)
	horizon.afterObservationParked = func() { parked <- struct{}{} }
	held := make(chan error, 1)
	go func() {
		_, err := horizon.Safe(ctx)
		held <- err
	}()
	receiveBeforeTheDeadline(t, "the held call to read the count at its boundary", counted)
	other := make(chan error, 1)
	go func() {
		_, err := horizon.Safe(ctx)
		other <- err
	}()
	receiveBeforeTheDeadline(t, "the other call to park on the first observation", parked)
	close(release)
	if err := receiveBeforeTheDeadline(t, "the Safe that ran the first observation to return", first); err != nil {
		t.Fatalf("Safe that ran the first observation: %v", err)
	}
	if err := receiveBeforeTheDeadline(t, "the Safe that ran the next observation to return", other); err != nil {
		t.Fatalf("Safe that ran the next observation: %v", err)
	}
	close(late)
	if err := receiveBeforeTheDeadline(t, "the Safe held after its boundary to return", held); err != nil {
		t.Fatalf("Safe held after its boundary: %v", err)
	}
	if got := observations.Load(); got != 2 {
		t.Fatalf("ran %d observations, want 2: the one in flight at both later calls, and the next, which the call held after its boundary takes", got)
	}
}

// A Safe call answers from an observation recorded in the generation it returns H of, never from
// one a Reset discarded: that one's record is gone, so its answer is the H of 0 that the Reset
// left, with no gap open, and an event of the new log committed before the call is neither at or
// below H nor kept above it by a gap, so its reader would arm no re-read for it. The old log was
// observed through event 8, then the log was reset and its new event 1 committed before the calls.
// The test holds one call after its boundary while another runs the next observation, which sees
// the new event 1, and runs the Reset once that call has its answer, or while its observation is
// in flight. The run with no Reset is the control: the held call takes the observation that ended
// meanwhile and runs none of its own.
func TestHorizonACallerAcrossAResetAnswersFromAnObservationOfTheNewGeneration(t *testing.T) {
	t.Parallel()
	const newEvent = 1
	for _, c := range []struct {
		name string
		// reset is whether the Reset runs, and inFlight whether it runs while the other call's
		// observation is in flight rather than once that call has its answer.
		reset, inFlight bool
		// other and held are the H the other call and the held call answer. observations is how
		// many observations run in all, and the number of the newest the current generation
		// recorded: the old log's, the other call's and, after a Reset, one of the new generation.
		other, held  int64
		observations int32
	}{
		{name: "no Reset", other: 8, held: 8, observations: 2},
		{name: "Reset after the other call has its answer", reset: true, other: 8, held: newEvent, observations: 3},
		{name: "Reset while the other call's observation is in flight", reset: true, inFlight: true, other: newEvent, held: newEvent, observations: 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := t.Context()
			var observations atomic.Int32
			entered, release := make(chan struct{}), make(chan struct{})
			db := &scriptedHorizonDB{
				script: []scriptedObservation{
					{newest: 8, xid: 101, selfProves: true}, // the old log
					{newest: newEvent, xid: 102, selfProves: true},
					{newest: newEvent, xid: 103, selfProves: true},
				},
				observed: func() {
					if observations.Add(1) == 2 && c.inFlight {
						close(entered)
						<-release
					}
				},
			}
			horizon := newHeldHorizon(db)
			if safe, err := horizon.Safe(ctx); err != nil || safe != 8 {
				t.Fatalf("Safe on the old log = %d, %v; want 8", safe, err)
			}
			counted, late := make(chan struct{}), make(chan struct{})
			var boundaries atomic.Int32
			horizon.afterObservationBoundary = func() {
				if boundaries.Add(1) == 1 {
					close(counted)
					<-late
				}
			}
			type answer struct {
				safe int64
				gap  Gap
				err  error
			}
			call := func(answers chan<- answer) {
				safe, err := horizon.Safe(ctx)
				answers <- answer{safe, horizon.Gap(), err}
			}
			// check reports a call's answer and goes on, so a run shows each call's.
			check := func(who string, got answer, want int64) {
				t.Helper()
				switch {
				case got.err != nil:
					t.Errorf("Safe of %s: %v", who, got.err)
				case got.safe < newEvent && got.gap == GapNone:
					t.Errorf("Safe of %s = %d with no gap open, though event %d committed before the call: a reader would never re-read for it", who, got.safe, newEvent)
				case got.safe != want:
					t.Errorf("Safe of %s = %d, want %d", who, got.safe, want)
				}
			}
			held, other := make(chan answer, 1), make(chan answer, 1)
			go call(held)
			receiveBeforeTheDeadline(t, "the held call to read the count at its boundary", counted)
			go call(other)
			if c.inFlight {
				receiveBeforeTheDeadline(t, "the other call's observation to reach the database", entered)
				horizon.Reset()
				close(release)
			}
			check("the other call", receiveBeforeTheDeadline(t, "the other call to return", other), c.other)
			if c.reset && !c.inFlight {
				horizon.Reset()
			}
			close(late)
			check("the call held after its boundary", receiveBeforeTheDeadline(t, "the call held after its boundary to return", held), c.held)
			if got := observations.Load(); got != c.observations {
				t.Errorf("ran %d observations, want %d", got, c.observations)
			}
			horizon.mu.Lock()
			recorded := horizon.recorded
			horizon.mu.Unlock()
			if recorded != uint64(c.observations) {
				t.Errorf("the newest observation this generation recorded is %d, want %d", recorded, c.observations)
			}
		})
	}
}

// A caller after a Reset takes no ended observation whose record the Reset discarded: Reset
// forgets the one that ended before it, and one in flight across it does not stand as the newest
// ended observation once it ends, so the caller runs one of the new generation instead. Were
// either kept, a caller would be handed an observation whose record is gone, which Safe would
// discard before it looked again. The run with no Reset is the control: the caller takes the
// observation that ended and runs none of its own.
func TestHorizonACallerAfterAResetTakesNoObservationTheResetDiscarded(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// reset is whether the Reset runs, and inFlight whether it runs while the first
		// observation is in flight rather than once it has ended.
		reset, inFlight bool
		// number and generation are the observation the later caller answers, and observations
		// how many ran in all.
		number, generation uint64
		observations       int32
	}{
		{name: "no Reset", number: 1, generation: 0, observations: 1},
		{name: "Reset after the first observation ended", reset: true, number: 2, generation: 1, observations: 2},
		{name: "Reset while the first observation is in flight", reset: true, inFlight: true, number: 2, generation: 1, observations: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := t.Context()
			var observations atomic.Int32
			entered, release := make(chan struct{}), make(chan struct{})
			db := &scriptedHorizonDB{
				script: []scriptedObservation{
					{newest: 8, xid: 101, selfProves: true},
					{newest: 1, xid: 102, selfProves: true},
				},
				observed: func() {
					if observations.Add(1) == 1 && c.inFlight {
						close(entered)
						<-release
					}
				},
			}
			horizon := newHeldHorizon(db)
			type answer struct {
				number, generation uint64
				err                error
			}
			first := make(chan answer, 1)
			go func() {
				number, generation, err := horizon.observe(ctx, 0, &ownRuns{})
				first <- answer{number, generation, err}
			}()
			if c.inFlight {
				receiveBeforeTheDeadline(t, "the first observation to reach the database", entered)
				horizon.Reset()
				close(release)
			}
			// The first observation answers the generation it started in, which a Reset while it
			// was in flight has since left: that is what tells Safe to discard it.
			if got := receiveBeforeTheDeadline(t, "the first observation to end", first); got.err != nil || got.number != 1 || got.generation != 0 {
				t.Fatalf("observe of the first observation = observation %d of generation %d, %v; want observation 1 of generation 0", got.number, got.generation, got.err)
			}
			if c.reset && !c.inFlight {
				horizon.Reset()
			}
			number, generation, err := horizon.observe(ctx, 0, &ownRuns{})
			if err != nil || number != c.number || generation != c.generation {
				t.Errorf("observe after the first observation ended = observation %d of generation %d, %v; want observation %d of generation %d", number, generation, err, c.number, c.generation)
			}
			if got := observations.Load(); got != c.observations {
				t.Errorf("ran %d observations, want %d", got, c.observations)
			}
		})
	}
}

// A caller that waited out an observation takes the newest that ended after its call, even one
// whose caller left while it ran: that one ran on to its end with an answer, and h.ended holds it
// in place of the one before it. The test holds the second of two late callers in the parking hook
// until the first has run the next observation and a third caller has started another, left it,
// and that one has ended.
func TestHorizonALateCallerTakesTheNewestObservationThatEndedEvenOneItsCallerLeft(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	first, lefts := newObservationHold(), newObservationHold()
	db, observations := holdingScriptedHorizonDB(map[int32]observationHold{1: first, 3: lefts},
		scriptedObservation{newest: 8, xid: 101, selfProves: true},
		scriptedObservation{newest: 8, xid: 102, selfProves: true},
		scriptedObservation{newest: 9, xid: 103, selfProves: true},
	)
	horizon := newHeldHorizon(db)
	parked := make(chan struct{}, 2)
	late := make(chan struct{})
	var parks atomic.Int32
	horizon.afterObservationParked = func() {
		parked <- struct{}{}
		if parks.Add(1) == 2 {
			<-late
		}
	}
	firsts := make(chan error, 1)
	go func() {
		_, err := horizon.Safe(ctx)
		firsts <- err
	}()
	testwait.Receive(t, "the first caller's observation to reach the database", first.entered)
	answers := make(chan observeAnswer, 2)
	for range 2 {
		go observeInto(ctx, horizon, horizon.observationBoundary(), answers)
	}
	for i := range 2 {
		testwait.Receive(t, fmt.Sprintf("caller %d of 2 to park on the first observation", i+1), parked)
	}
	close(first.release)
	if err := testwait.Receive(t, "the Safe that started the first observation to return", firsts); err != nil {
		t.Fatalf("Safe that started the first observation: %v", err)
	}
	if got := testwait.Receive(t, "the late caller that started the next observation to return", answers); got.err != nil || got.number != 2 {
		t.Fatalf("observe of the late caller that started the next observation = observation %d, %v; want observation 2", got.number, got.err)
	}
	leave := startLeaving(ctx, t, "the Safe of the caller that left while its observation ran", func(ctx context.Context) error {
		_, err := horizon.Safe(ctx)
		return err
	})
	testwait.Receive(t, "the leaving caller's observation to reach the database", lefts.entered)
	leave()
	close(lefts.release)
	waitForEndedObservation(t, horizon, 3)
	close(late)
	if got := testwait.Receive(t, "the late caller that woke after the left observation had ended to return", answers); got.err != nil || got.number != 3 {
		t.Fatalf("observe of the late caller that woke after the observation another caller left had ended = observation %d, %v; want observation 3, the newest that ended", got.number, got.err)
	}
	if got := observations.Load(); got != 3 {
		t.Fatalf("ran %d observations, want 3: the one waited out, the next, and the one the leaving caller started, which the late caller takes", got)
	}
}

// An observation whose statements stop answering holds no caller past horizonObservationBound,
// measured on the Horizon's clock from their send, and what it observes when it ends is dropped:
// its statements can run after a newer observation's read of the event writers, which then proves
// nothing of it. The caller that started it passes it over once it is past its bound, logs its
// number and how long its statements had run, and starts another in its place; that caller, one
// that waited on the hung one and one that comes after the hung one ended all take the answer of
// the one started in its place. The test holds the first observation's statement, moves the
// Horizon's clock to its bound once its timer is armed, and lets the first end while the second's
// statement is held: the first's answer proves itself with an A and an X above the second's, so
// recorded it would raise H to 9 and stand as the newest ended observation. The caller that waited
// on the first is held in the parking hook until the first has ended, so it then finds it both
// ended and overdue.
func TestHorizonCallersPassOverAnObservationPastItsBound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hung, second := newObservationHold(), newObservationHold()
	woken := make(chan struct{})
	// Each observation takes the next scripted answer once it is let go: the hung one first.
	rig := startPassOver(ctx, t, map[int32]observationHold{1: hung, 2: second}, func() { <-woken },
		scriptedObservation{newest: 9, xid: 103, selfProves: true},
		scriptedObservation{newest: 8, xid: 102, selfProves: true},
	)
	rig.passTheBound(t)
	testwait.Receive(t, "the observation started in the hung one's place to reach the database", second.entered)

	close(hung.release)
	testwait.Receive(t, "the hung observation's run to end", rig.first.finished)
	inFlight, ended, safe, recorded := flightState(rig.horizon)
	if inFlight != 2 {
		t.Errorf("the hung observation's end left observation %d in flight (0 for none), want observation 2", inFlight)
	}
	if ended != 0 {
		t.Errorf("the hung observation's end left observation %d the newest ended, want none", ended)
	}
	if safe != 0 || recorded != 0 {
		t.Errorf("the hung observation's end left H %d and observation %d the newest recorded, want H 0 and none recorded", safe, recorded)
	}

	close(woken)
	go observeInto(ctx, rig.horizon, 0, rig.answers)
	close(second.release)
	for i := range 3 {
		if got := testwait.Receive(t, fmt.Sprintf("caller %d of 3 to return past the hung observation", i+1), rig.answers); got.err != nil || got.number != 2 {
			t.Fatalf("observe past the hung observation = observation %d, %v; want observation 2, started in its place", got.number, got.err)
		}
	}
	if _, _, safe, recorded := flightState(rig.horizon); safe != 8 || recorded != 2 {
		t.Errorf("H is %d and observation %d the newest recorded, want H 8 and observation 2", safe, recorded)
	}
	if got := strings.Count(rig.logged.String(), "running_for="); got != 1 {
		t.Fatalf("%d warnings of a caller that passed over an observation, want 1:\n%s", got, rig.logged.String())
	}
	if want := fmt.Sprintf("observation=1 running_for=%s", horizonObservationBound); !strings.Contains(rig.logged.String(), want) {
		t.Fatalf("the warning of the caller that passed over the hung observation lacks %q:\n%s", want, rig.logged.String())
	}
	if got := rig.batches.Load(); got != 2 {
		t.Fatalf("sent %d batches, want 2: the hung observation's and the one started in its place", got)
	}
}

// The bound frees the callers of an observation that stays hung: once the Horizon's clock reaches
// it, the caller that started the hung one, a caller already waiting on it and a caller that comes
// after the bound all take the answer of the one started in its place, which is recorded, while
// the hung one's statement is still held. When the hung one ends at last, its answer, an A above
// the newer one's that proves itself, replaces nothing: the newer one stays the newest ended and
// the newest recorded, H stays at its A, and no observation is left in flight. The caller waiting
// on the hung one leaves the parking hook at once, so it waits on it in observe's select.
func TestHorizonCallersTakeAnAnswerPastAnObservationThatStaysHung(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hung := newObservationHold()
	release := sync.OnceFunc(func() { close(hung.release) })
	t.Cleanup(release)
	// The hung observation takes its answer only once it is let go, so the one started in its
	// place takes the first.
	rig := startPassOver(ctx, t, map[int32]observationHold{1: hung}, func() {},
		scriptedObservation{newest: 8, xid: 102, selfProves: true},
		scriptedObservation{newest: 9, xid: 103, selfProves: true},
	)
	rig.passTheBound(t)
	go observeInto(ctx, rig.horizon, 0, rig.answers)
	for i := range 3 {
		if got := testwait.Receive(t, fmt.Sprintf("caller %d of 3 to answer while the hung observation is held", i+1), rig.answers); got.err != nil || got.number != 2 {
			t.Fatalf("observe while the hung observation is held = observation %d, %v; want observation 2, started in its place", got.number, got.err)
		}
	}
	select {
	case <-rig.first.finished:
		t.Fatal("the hung observation's run ended while its statement was held")
	default:
	}
	if _, ended, safe, recorded := flightState(rig.horizon); ended != 2 || safe != 8 || recorded != 2 {
		t.Errorf("while the hung observation is held, observation %d is the newest ended (0 for none), H is %d and observation %d the newest recorded; want observation 2, H 8 and observation 2", ended, safe, recorded)
	}

	release()
	testwait.Receive(t, "the hung observation's run to end", rig.first.finished)
	inFlight, ended, safe, recorded := flightState(rig.horizon)
	if inFlight != 0 {
		t.Errorf("the hung observation's end left observation %d in flight, want none", inFlight)
	}
	if ended != 2 || safe != 8 || recorded != 2 {
		t.Errorf("the hung observation's end left observation %d the newest ended (0 for none), H %d and observation %d the newest recorded; want observation 2, H 8 and observation 2", ended, safe, recorded)
	}
}

// The caller that passes over a hung observation starts the one it puts in its place before it
// logs the pass-over: a log that blocks then holds up that caller alone, while the new observation
// runs and arms its bound for the callers that join it. The test's log holds the warning until the
// new observation's statement has reached the database, which only that observation's run sends.
func TestHorizonACallerThatPassesOverStartsTheNewObservationBeforeItWarns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hung, second := newObservationHold(), newObservationHold()
	t.Cleanup(sync.OnceFunc(func() { close(hung.release) }))
	releaseSecond := sync.OnceFunc(func() { close(second.release) })
	t.Cleanup(releaseSecond)
	rig := startPassOver(ctx, t, map[int32]observationHold{1: hung, 2: second}, func() {},
		scriptedObservation{newest: 8, xid: 102, selfProves: true},
		scriptedObservation{newest: 9, xid: 103, selfProves: true},
	)
	ended := make(chan struct{})
	t.Cleanup(func() { close(ended) })
	rig.horizon.logger = slog.New(heldLog{Handler: slog.NewTextHandler(rig.logged, nil), until: second.entered, ended: ended})
	rig.passTheBound(t)
	testwait.Until(t, "the pass-over warning, which the log holds until the new observation's statement reaches the database, to be logged", func() (string, bool) {
		logged := rig.logged.String()
		return logged, strings.Contains(logged, "running_for=")
	})
	releaseSecond()
	for i := range 2 {
		if got := testwait.Receive(t, fmt.Sprintf("caller %d of 2 to answer past the hung observation", i+1), rig.answers); got.err != nil || got.number != 2 {
			t.Fatalf("observe past the hung observation = observation %d, %v; want observation 2, started in its place", got.number, got.err)
		}
	}
}

// A caller that passes over an observation logs a lag line (LagMeasurement) for it, marked
// passed_over=true, beside the head and the horizon as they stand: the passed-over observation
// records nothing, so it moves neither, and it never becomes the newest ended. Its lag_ms keeps an
// ended observation's meaning, how long the horizon has been held, so it runs from the oldest
// unproven observation where that is older than the passed-over one's send: in each case the
// observation before the passed-over one ends unproven (an event writer below its observer is
// open) with newest 5 at the start, the passed-over one is sent a gap later and passed over at its
// bound, and lag_ms is the gap and the bound, where a lag measured from its own send would read the
// bound alone. Before the first proven horizon, newest less an H of 0 is an event id, not a lag, so
// the line leaves lag_ids and safe_horizon out. The observation started in the passed-over one's
// place is held too, so nothing records between the pass-over and the test's read. The two held
// observations are let go one at a time, since each takes the next answer of the script.
func TestHorizonACallerThatPassesOverAnObservationLogsItsLag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// before is the observations that end before the passed-over one, which the script answers first.
		before []scriptedObservation
		gap    time.Duration
		fields string
		safe   int64
	}{
		{
			name:   "past a proven horizon",
			before: []scriptedObservation{{newest: 3, newestAt: horizonTestStart.Add(-time.Minute), xid: 100, selfProves: true}, {newest: 5, writer: 100, xid: 101}},
			gap:    2 * time.Second,
			fields: "lag_ms=12000 newest=5 horizon=events passed_over=true lag_ids=2 safe_horizon=3",
			safe:   3,
		},
		{
			name:   "before the first proven horizon",
			before: []scriptedObservation{{newest: 5, writer: 100, xid: 101}},
			gap:    time.Second,
			fields: "lag_ms=11000 newest=5 horizon=events passed_over=true",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			passed, next := newObservationHold(), newObservationHold()
			releasePassed := sync.OnceFunc(func() { close(passed.release) })
			releaseNext := sync.OnceFunc(func() { close(next.release) })
			// Each held observation takes the next answer of the script once let go, so the one
			// started in the passed-over one's place ends before the passed-over one is let go, on
			// a failure too (cleanups run last registered first). The cleanup waits on it with a
			// plain receive: a scripted observation ends at once when let go, and a testwait give-up
			// at the binary's deadline would let go of both at once.
			var replacement *horizonFlight
			t.Cleanup(releasePassed)
			t.Cleanup(func() {
				releaseNext()
				if replacement != nil {
					<-replacement.finished
				}
			})
			number := int32(len(tc.before)) + 1
			script := append(slices.Clone(tc.before),
				scriptedObservation{newest: 8, xid: 102, selfProves: true},
				scriptedObservation{newest: 9, xid: 103, selfProves: true})
			db, _ := holdingScriptedHorizonDB(map[int32]observationHold{number: passed, number + 1: next}, script...)
			horizon := NewHorizon(db)
			fake := clocktest.New(horizonTestStart)
			horizon.clock = fake
			logged := &storetest.LockedLog{}
			horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
			for i := range tc.before {
				if _, err := horizon.Safe(ctx); err != nil {
					t.Fatalf("Safe of observation %d: %v", i+1, err)
				}
			}
			fake.Advance(tc.gap)
			answers := make(chan observeAnswer, 1)
			go observeInto(ctx, horizon, horizon.observationBoundary(), answers)
			testwait.Receive(t, "the held observation's statement to reach the database", passed.entered)
			horizon.mu.Lock()
			held := horizon.inFlight
			horizon.mu.Unlock()
			bound := horizonTestStart.Add(tc.gap + horizonObservationBound)
			fake.AwaitArmedAt(t, "the held observation's bound", bound)
			fake.Set(bound)
			testwait.Receive(t, "the observation started in the held one's place to reach the database", next.entered)
			horizon.mu.Lock()
			replacement = horizon.inFlight
			horizon.mu.Unlock()
			line := testwait.Until(t, "the passed-over observation's lag line", func() (string, bool) {
				for _, line := range strings.Split(logged.String(), "\n") {
					if strings.Contains(line, LagMeasurement) && strings.Contains(line, "passed_over=") {
						return line, true
					}
				}
				return logged.String(), false
			})
			if _, fields, _ := strings.Cut(line, LagMeasurement+`" `); fields != tc.fields {
				t.Fatalf("the passed-over observation's lag line is %q, want its fields to be %q", line, tc.fields)
			}
			if got := strings.Count(logged.String(), "passed_over="); got != 1 {
				t.Fatalf("%d lag lines of a passed-over observation, want 1:\n%s", got, logged.String())
			}
			_, ended, safe, recorded := flightState(horizon)
			horizon.mu.Lock()
			newest := horizon.newest
			horizon.mu.Unlock()
			if want := uint64(len(tc.before)); ended != want || recorded != want || safe != tc.safe || newest != 5 {
				t.Errorf("after the pass-over, observation %d is the newest ended, %d the newest recorded, H %d and newest %d; want observation %d, observation %d, H %d and newest 5",
					ended, recorded, safe, newest, want, want, tc.safe)
			}
			releaseNext()
			if got := testwait.Receive(t, "the caller that passed over the held observation to return", answers); got.err != nil || got.number != uint64(number)+1 {
				t.Fatalf("observe past the passed-over observation = observation %d, %v; want observation %d, started in its place", got.number, got.err, number+1)
			}
			releasePassed()
			testwait.Receive(t, "the passed-over observation's run to end", held.finished)
		})
	}
}

// heldLog is a slog handler that holds each record in Handle until until closes, or ended does,
// and then hands it to the handler it wraps.
type heldLog struct {
	slog.Handler
	until, ended <-chan struct{}
}

func (h heldLog) Handle(ctx context.Context, record slog.Record) error {
	select {
	case <-h.until:
	case <-h.ended:
	}
	return h.Handler.Handle(ctx, record)
}

// passOverRig is a Horizon whose first observation hangs at its statement: the caller that
// started it and one that parked on it answer on answers, first is its flight and fake the
// Horizon's clock. logged holds the Horizon's warnings, and batches counts the batches sent.
type passOverRig struct {
	horizon *Horizon
	fake    *clocktest.Fake
	first   *horizonFlight
	answers chan observeAnswer
	logged  *storetest.LockedLog
	batches *atomic.Int32
}

// startPassOver holds each observation of a scripted Horizon that holds names, the first among
// them, and starts the caller that runs the first and one that parks on it, which runs
// firstParked in the parking hook before it waits on it.
func startPassOver(ctx context.Context, t *testing.T, holds map[int32]observationHold, firstParked func(), script ...scriptedObservation) passOverRig {
	t.Helper()
	db, batches := holdingScriptedHorizonDB(holds, script...)
	horizon := NewHorizon(db)
	fake := clocktest.New(horizonTestStart)
	horizon.clock = fake
	logged := &storetest.LockedLog{}
	horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
	parked := make(chan struct{})
	var parks atomic.Int32
	horizon.afterObservationParked = func() {
		if parks.Add(1) == 1 {
			close(parked)
			firstParked()
		}
	}
	rig := passOverRig{horizon: horizon, fake: fake, answers: make(chan observeAnswer, 3), logged: logged, batches: batches}
	go observeInto(ctx, horizon, 0, rig.answers)
	testwait.Receive(t, "the first observation's statement to reach the database", holds[1].entered)
	horizon.mu.Lock()
	rig.first = horizon.inFlight
	horizon.mu.Unlock()
	go observeInto(ctx, horizon, 0, rig.answers)
	testwait.Receive(t, "a caller to park on the first observation", parked)
	return rig
}

// passTheBound moves the Horizon's fake clock to the first observation's bound once its timer is
// armed, so the first is overdue when it returns.
func (rig passOverRig) passTheBound(t *testing.T) {
	t.Helper()
	bound := horizonTestStart.Add(horizonObservationBound)
	rig.fake.AwaitArmedAt(t, "the first observation's bound", bound)
	rig.fake.Set(bound)
}

// flightState reads, under h.mu, the number of the observation in flight and of the newest one
// ended, 0 for none, H and the number of the newest observation recorded.
func flightState(horizon *Horizon) (inFlight, ended uint64, safe int64, recorded uint64) {
	horizon.mu.Lock()
	defer horizon.mu.Unlock()
	if horizon.inFlight != nil {
		inFlight = horizon.inFlight.number
	}
	if horizon.ended != nil {
		ended = horizon.ended.number
	}
	return inFlight, ended, horizon.safe, horizon.recorded
}

// A caller's cancellation never reaches the statements of the observation it started, on the
// database itself: pgx answers a context that ends mid-statement by sending Postgres a
// CancelRequest, which would end a statement that the other callers share or wait on. Here the
// observation waits on the database, between its two reads, on an advisory lock the test holds
// (pausedHorizonDB), while the caller that started it leaves and another caller waits on it. The
// caller that left has its own cancellation at once; once the test lets the lock go, the
// observation commits with its answer, which the other caller takes as observation 1. Had the
// cancellation reached the statement, the observation would have failed and the other caller
// would have needed one of its own.
func TestHorizonAnObservationOnTheDatabaseRunsPastItsCallersCancellation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	gate := holdObservationGate(ctx, t, database)
	db := &pausedHorizonDB{Pool: database.Pool}
	db.armed.Store(true)
	horizon := newHeldHorizon(db)
	parked := make(chan struct{}, 1)
	horizon.afterObservationParked = func() { parked <- struct{}{} }
	leave := startLeaving(ctx, t, "the observe of the caller that left while its observation waited on the database", func(ctx context.Context) error {
		_, _, err := horizon.observe(ctx, 0, &ownRuns{})
		return err
	})
	awaitObservationAtGate(ctx, t, database, "between its two reads")
	joined := make(chan observeAnswer, 1)
	go observeInto(ctx, horizon, 0, joined)
	testwait.Receive(t, "the other caller to park on the observation at the gate", parked)
	leave()
	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("release the gate: %v", err)
	}
	if got := testwait.Receive(t, "the observe of the caller that waited on the observation to return", joined); got.err != nil || got.number != 1 {
		t.Fatalf("observe of a caller that waited on the observation another caller left = observation %d, %v; want observation 1 and no error", got.number, got.err)
	}
}

// A Mark whose caller leaves while its batch runs returns the caller's own cancellation at once,
// and the batch runs on to its end on a context no caller's cancellation ends, so it never
// reaches markSQL: the batch was sent on such a context, and its results are closed once it ends.
func TestHorizonAMarkWhoseCallerLeavesRunsItsBatchToItsEnd(t *testing.T) {
	t.Parallel()
	scripted, _, entered, release := heldScriptedHorizonDB(scriptedObservation{newest: 8, xid: 101})
	db := newRecordingHorizonDB(scripted, 1)
	horizon := newHeldHorizon(db)
	leave := startLeaving(t.Context(), t, "the Mark of the caller that left while its batch ran", func(ctx context.Context) error {
		_, err := horizon.Mark(ctx)
		return err
	})
	sent := testwait.Receive(t, "the mark's batch to be sent", db.sent)
	testwait.Receive(t, "the mark's batch to reach the database", entered)
	leave()
	if err := sent.Err(); err != nil {
		t.Fatalf("the mark's batch was sent on a context that its caller's cancellation ended (%v): pgx would cancel markSQL on the server", err)
	}
	close(release)
	testwait.Receive(t, "the results of the mark whose caller left to be closed", db.closed)
}

// A Mark waits for its connection on its caller's context, so a caller that leaves while every
// connection of the pool is held has its own cancellation at once, has sent nothing, and leaves
// nothing waiting for a connection. The test's pool holds each acquire until the context it waits
// on ends, and reports that end.
func TestHorizonAMarkWhoseCallerLeavesBeforeItHasAConnectionSendsNothing(t *testing.T) {
	t.Parallel()
	db, batches := holdingScriptedHorizonDB(nil, scriptedObservation{newest: 8, xid: 101})
	waiting, waited := make(chan struct{}), make(chan error, 1)
	db.acquiring = func(ctx context.Context) error {
		close(waiting)
		<-ctx.Done()
		waited <- ctx.Err()
		return ctx.Err()
	}
	horizon := newHeldHorizon(db)
	leave := startLeaving(t.Context(), t, "the Mark of the caller that left", func(ctx context.Context) error {
		_, err := horizon.Mark(ctx)
		return err
	})
	testwait.Receive(t, "the mark to wait for a connection", waiting)
	leave()
	if err := testwait.Receive(t, "the mark's wait for a connection to end", waited); !errors.Is(err, context.Canceled) {
		t.Fatalf("the mark's wait for a connection ended with %v, want its caller's cancellation", err)
	}
	if got := batches.Load(); got != 0 {
		t.Fatalf("a mark whose caller left before it had a connection sent %d batches, want none", got)
	}
}

// Await looks next for an observation numbered above every one that had ended when it last read
// the gap. One its gap check already counted tells it nothing new: taking it after a backoff
// would only leave the gap as it was and cost a second backoff before the observation that can
// prove anything. The test has Await join the first observation, numbered above its count, and
// holds it in the parking hook, before it waits on that one, until another caller has run the
// next to its end. An older transaction holds both, so Await's gap check reads both, held, and it
// backs off once, on its clock, which the test moves through every wait Await arms on it; the
// third observation then proves them.
func TestHorizonAwaitBacksOffOnceForObservationsItsGapCheckRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, observations, entered, release := heldScriptedHorizonDB(
		scriptedObservation{newest: 8, writer: 100, xid: 101},
		scriptedObservation{newest: 8, writer: 100, xid: 102}, // event writer 100 is still open
		scriptedObservation{newest: 8, xid: 103, selfProves: true},
	)
	horizon := NewHorizon(db)
	fake := clocktest.New(horizonTestStart)
	horizon.clock = fake
	counted, looks := make(chan struct{}), make(chan struct{})
	var boundaries atomic.Int32
	horizon.afterObservationBoundary = func() {
		if boundaries.Add(1) == 1 {
			close(counted)
			<-looks
		}
	}
	parked, late := make(chan struct{}), make(chan struct{})
	var parks atomic.Int32
	horizon.afterObservationParked = func() {
		if parks.Add(1) == 1 {
			close(parked)
			<-late
		}
	}
	awaited := startAwait(ctx, horizon)
	receiveBeforeTheDeadline(t, "Await to read the count at its boundary", counted) // 0: it looks only once the first observation is in flight
	first := make(chan error, 1)
	go func() {
		_, err := horizon.Safe(ctx)
		first <- err
	}()
	receiveBeforeTheDeadline(t, "the first caller's observation to reach the database", entered)
	close(looks)
	receiveBeforeTheDeadline(t, "Await to park on the first observation", parked)
	close(release)
	if err := receiveBeforeTheDeadline(t, "the Safe that ran the first observation to return", first); err != nil {
		t.Fatalf("Safe that ran the first observation: %v", err)
	}
	if _, err := horizon.Safe(ctx); err != nil {
		t.Fatalf("Safe that ran the second observation: %v", err)
	}
	close(late)
	waits, answer := moveThroughAwaitsWaits(t, fake, awaited)
	if answer.err != nil || answer.safe != 8 {
		t.Fatalf("Await = %d, %v; want 8", answer.safe, answer.err)
	}
	if got := observations.Load(); got != 3 {
		t.Fatalf("ran %d observations, want 3", got)
	}
	if want := []time.Duration{horizonBackoffMin}; !slices.Equal(waits, want) {
		t.Fatalf("Await armed %v on its clock, want %v: after its one backoff it took again the second observation, which its gap check had already read", waits, want)
	}
}

// The stall warning's diagnosis query must run on a real Postgres and name the event writer that
// holds the horizon: an open insert of this database's event log, not an older transaction in
// another database on the instance, which holds no event id.
func TestHorizonStallWarningNamesTheOpenEventWriter(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	storetest.HoldTransactionIDInThePostgresDatabase(ctx, t)
	commitHorizonEvent(ctx, t, database)
	holder, _ := openEventWriter(ctx, t, database)
	if _, err := holder.Exec(ctx, `set local application_name = 'horizon-stall-holder'`); err != nil {
		t.Fatalf("name the holder: %v", err)
	}
	insertHorizonEvent(ctx, t, holder)
	logged := &storetest.LockedLog{}
	horizon := NewHorizon(database.Pool)
	horizon.stallAfter = 0
	horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
	if _, err := horizon.Safe(ctx); err != nil {
		t.Fatalf("Safe: %v", err)
	}
	waitForStallWarnings(t, logged, 1)
	warning := logged.Lines(StallWarning)
	own := "database=" + database.Pool.Config().ConnConfig.Database
	if warning == "" || !strings.Contains(warning, "application_name=horizon-stall-holder") || !strings.Contains(warning, own) {
		t.Fatalf("stall warning does not name the open event writer (horizon-stall-holder, %s):\n%s", own, logged.String())
	}
	t.Log(strings.TrimSpace(warning))
}

// waitForStallWarnings waits for logged to hold at least want stall warnings, which a Horizon logs
// on a goroutine of its own, and returns how many it holds then.
func waitForStallWarnings(t *testing.T, logged *storetest.LockedLog, want int) int {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d stall warnings in the log", want), func() (int, bool) {
		got := strings.Count(logged.String(), StallWarning)
		return got, got >= want
	})
}

// requireHorizonBelow asserts that Safe stays below id however often it is asked, and that Await
// does not return within a short wait, while the write holding id is open.
func requireHorizonBelow(ctx context.Context, t *testing.T, horizon *Horizon, id int64) {
	t.Helper()
	for range 10 {
		safe, err := horizon.Safe(ctx)
		if err != nil {
			t.Fatalf("Safe: %v", err)
		}
		if safe >= id {
			t.Fatalf("Safe = %d while the write holding id %d is open", safe, id)
		}
	}
	if horizon.Gap() == GapNone {
		t.Fatalf("no gap open while a committed id above the open write's %d is observed", id)
	}
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if safe, err := horizon.Await(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Await while the write holding id %d is open = %d, %v; want it to wait", id, safe, err)
	}
}

// openEventWriter begins a transaction and takes its transaction id before anything else, as
// Broker.Append does before it draws an event id (the writer invariant).
func openEventWriter(ctx context.Context, t *testing.T, database *store.Store) (pgx.Tx, uint64) {
	t.Helper()
	return openEventWriterOn(ctx, t, database.Pool)
}

func openEventWriterOn(ctx context.Context, t *testing.T, db interface {
	Begin(context.Context) (pgx.Tx, error)
}) (pgx.Tx, uint64) {
	t.Helper()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin event writer: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	var text string
	if err := tx.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&text); err != nil {
		t.Fatalf("take the writer's transaction id: %v", err)
	}
	xid, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		t.Fatalf("parse transaction id %q: %v", text, err)
	}
	return tx, xid
}

// insertHorizonEvent inserts one ownerless event row in tx and returns its id.
func insertHorizonEvent(ctx context.Context, t *testing.T, tx pgx.Tx) int64 {
	t.Helper()
	var id int64
	if err := tx.QueryRow(ctx, `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'horizon.test', '{"kind":"user","id":"alice"}', '{}', false)
		returning id
	`).Scan(&id); err != nil {
		t.Fatalf("insert event: %v", err)
	}
	return id
}

// commitHorizonEvent inserts one event row in a transaction of its own and returns its id.
func commitHorizonEvent(ctx context.Context, t *testing.T, database *store.Store) int64 {
	t.Helper()
	tx, _ := openEventWriter(ctx, t, database)
	id := insertHorizonEvent(ctx, t, tx)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit event: %v", err)
	}
	return id
}

// takeOne takes one observation of horizon on a connection it acquires, and records nothing.
func takeOne(ctx context.Context, t *testing.T, horizon *Horizon) horizonObservation {
	t.Helper()
	conn, err := horizon.acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for one observation: %v", err)
	}
	observation, _, err := horizon.take(ctx, conn)
	if err != nil {
		t.Fatalf("take one observation: %v", err)
	}
	return observation
}

// holdTransactionIDWithoutAnEvent opens a transaction in Dispatch's own database that takes a
// transaction id and writes a table other than events, and holds it open until the test ends.
func holdTransactionIDWithoutAnEvent(ctx context.Context, t *testing.T, database *store.Store) {
	t.Helper()
	holder, _ := openEventWriter(ctx, t, database)
	if _, err := holder.Exec(ctx, `create temporary table no_event (id int) on commit drop`); err != nil {
		t.Fatalf("create the table the holder writes: %v", err)
	}
	if _, err := holder.Exec(ctx, `insert into no_event values (1)`); err != nil {
		t.Fatalf("write a table other than events: %v", err)
	}
}

// resetEventLog empties the event log and restarts its ids, as e2e/reset.ts's reset does: with every
// table that references events (project_access_changes), which a truncate of events alone refuses.
func resetEventLog(ctx context.Context, t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
}

// scriptedHorizonDB answers each observation with the next scripted row (or its scripted
// failure) and the stall diagnosis with holder. It is its own connection: Acquire hands it out,
// and its batches are sent on it. acquiring, when set, runs as each connection is asked for, on
// the context the Horizon asks on, and an error it returns fails that acquire. observed, when
// set, runs as each observation starts.
type scriptedHorizonDB struct {
	script    []scriptedObservation
	holder    func(dest ...any) error
	acquiring func(ctx context.Context) error
	observed  func()
}

// scriptedObservation is one observation's answer: the newest id it sees, its observer's
// transaction id, and writer, the oldest transaction id an event writer holds as its read finds
// it. selfProves is a read that finds no event writer open at all, which is what makes an
// observation prove itself; without it the script alone decides which observation proves which,
// since every script here has writer at or below xid. newestAt is the created_at of the event at
// newest, none when it is zero.
type scriptedObservation struct {
	newest     int64
	newestAt   time.Time
	writer     uint64
	xid        uint64
	selfProves bool
	err        error
}

func (db *scriptedHorizonDB) Acquire(ctx context.Context) (*scriptedHorizonDB, error) {
	if db.acquiring != nil {
		if err := db.acquiring(ctx); err != nil {
			return nil, err
		}
	}
	return db, nil
}

func (*scriptedHorizonDB) Release() {}

func (db *scriptedHorizonDB) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	if db.observed != nil {
		db.observed()
	}
	if len(db.script) == 0 {
		return &scriptedResults{err: errors.New("observation script exhausted")}
	}
	next := db.script[0]
	db.script = db.script[1:]
	return &scriptedResults{observation: next, err: next.err}
}

func (db *scriptedHorizonDB) QueryRow(context.Context, string, ...any) pgx.Row {
	if db.holder == nil {
		return scanRow(func(...any) error { return pgx.ErrNoRows })
	}
	return scanRow(db.holder)
}

// scriptedResults answers an observation's batch: its first row is the mark's (A, its created_at
// and X), its second the event writers' read.
type scriptedResults struct {
	observation scriptedObservation
	err         error
	rows        int
}

func (r *scriptedResults) Exec() (pgconn.CommandTag, error) { return pgconn.CommandTag{}, r.err }
func (r *scriptedResults) Query() (pgx.Rows, error)         { return nil, errors.New("not scripted") }
func (r *scriptedResults) Close() error                     { return r.err }
func (r *scriptedResults) Tx() pgx.Tx                       { return nil }

func (r *scriptedResults) QueryRow() pgx.Row {
	r.rows++
	writers := r.rows == 2
	return scanRow(func(dest ...any) error {
		if r.err != nil {
			return r.err
		}
		if writers {
			if r.observation.selfProves {
				*dest[0].(**string) = nil
				return nil
			}
			writer := strconv.FormatUint(r.observation.writer, 10)
			*dest[0].(**string) = &writer
			return nil
		}
		*dest[0].(*int64) = r.observation.newest
		*dest[1].(**time.Time) = nil
		if at := r.observation.newestAt; !at.IsZero() {
			*dest[1].(**time.Time) = &at
		}
		*dest[2].(*string) = strconv.FormatUint(r.observation.xid, 10)
		return nil
	})
}

type scanRow func(dest ...any) error

func (s scanRow) Scan(dest ...any) error { return s(dest...) }

// countingHorizonDB counts observations and holds the first until release closes.
type countingHorizonDB struct {
	*store.Pool
	batches atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func (db *countingHorizonDB) Acquire(ctx context.Context) (poolConn, error) {
	return acquirePoolConn(ctx, db.Pool, db.send)
}

func (db *countingHorizonDB) send(ctx context.Context, conn HorizonConn, batch *pgx.Batch) pgx.BatchResults {
	if db.batches.Add(1) == 1 {
		close(db.entered)
		<-db.release
	}
	return conn.SendBatch(ctx, batch)
}

// gatedHorizonDB, once armed, lets one observation run to its commit and then holds it, before
// the Horizon sees its result, until release closes.
type gatedHorizonDB struct {
	*store.Pool
	armed    atomic.Bool
	observed chan struct{}
	release  chan struct{}
}

func (db *gatedHorizonDB) Acquire(ctx context.Context) (poolConn, error) {
	return acquirePoolConn(ctx, db.Pool, db.send)
}

func (db *gatedHorizonDB) send(ctx context.Context, conn HorizonConn, batch *pgx.Batch) pgx.BatchResults {
	results := conn.SendBatch(ctx, batch)
	if !db.armed.CompareAndSwap(true, false) {
		return results
	}
	return &gatedResults{BatchResults: results, db: db}
}

type gatedResults struct {
	pgx.BatchResults
	db *gatedHorizonDB
}

func (r *gatedResults) Close() error {
	err := r.BatchResults.Close()
	close(r.db.observed)
	<-r.db.release
	return err
}

// WriterFloor bounds the ids a writer can still hold open by the newest mark older than every
// transaction that holds a write lock on events: an event insert open since before a mark may hold
// an id below its Newest, drawn before the mark's snapshot. An insert open since before the newer
// mark leaves only the older one, and once it ends the newer one counts again; with no mark older
// than it, the floor is H alone.
func TestWriterFloorTakesTheNewestMarkOlderThanEveryEventInsert(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	horizon := NewHorizon(database.Pool)

	first := commitHorizonEvent(ctx, t, database)
	older, err := horizon.Mark(ctx)
	if err != nil || older.Newest != first {
		t.Fatalf("older mark = %+v, %v; want newest %d", older, err, first)
	}
	writer, _ := openEventWriter(ctx, t, database)
	open := insertHorizonEvent(ctx, t, writer)
	second := commitHorizonEvent(ctx, t, database)
	newer, err := horizon.Mark(ctx)
	if err != nil || newer.Newest != second {
		t.Fatalf("newer mark = %+v, %v; want newest %d", newer, err, second)
	}

	if floor, ok, err := horizon.WriterFloor(ctx, newer, older); err != nil || !ok || floor != first {
		t.Fatalf("WriterFloor with an insert of event %d open since before the newer mark = %d, %t, %v; want the older mark's %d", open, floor, ok, err, first)
	}
	if floor, ok, err := horizon.WriterFloor(ctx, newer); err != nil || ok || floor != 0 {
		t.Fatalf("WriterFloor with only a mark newer than an open write = %d, %t, %v; want H (0), not ok", floor, ok, err)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatalf("end the open write: %v", err)
	}
	if floor, ok, err := horizon.WriterFloor(ctx, newer, older); err != nil || !ok || floor != second {
		t.Fatalf("WriterFloor once the write ended = %d, %t, %v; want the newer mark's %d", floor, ok, err, second)
	}
}

// Only a transaction in Dispatch's own database can write its event log, so one holding a
// transaction id in another database on the instance holds no event id: it holds back neither H
// (TestHorizonIsNotHeldByATransactionThatWritesNoEvent) nor any mark, and leaves every mark good.
func TestWriterFloorIgnoresATransactionInAnotherDatabase(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	horizon := NewHorizon(database.Pool)

	storetest.HoldTransactionIDInThePostgresDatabase(ctx, t)

	newest := commitHorizonEvent(ctx, t, database)
	mark, err := horizon.Mark(ctx)
	if err != nil {
		t.Fatalf("mark: %v", err)
	}
	if floor, ok, err := horizon.WriterFloor(ctx, mark); err != nil || !ok || floor != newest {
		t.Fatalf("WriterFloor with a transaction open in another database = %d, %t, %v; want the mark's %d", floor, ok, err, newest)
	}
}

// A mark counts only while the log it saw stands. A reset restarts the ids at 1, so a writer of the
// new log draws ids at or below an old mark's Newest after that mark: once the new log has climbed
// past it, the mark would vouch for ids still open. WriterFloor passes over a mark whose newest row
// is gone or carries another created_at.
func TestWriterFloorPassesOverAMarkFromBeforeAReset(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	horizon := NewHorizon(database.Pool)

	commitHorizonEvent(ctx, t, database)
	old := commitHorizonEvent(ctx, t, database)
	before, err := horizon.Mark(ctx)
	if err != nil || before.Newest != old {
		t.Fatalf("mark before the reset = %+v, %v; want newest %d", before, err, old)
	}
	resetEventLog(ctx, t, database)
	for range 3 {
		commitHorizonEvent(ctx, t, database)
	}
	writer, _ := openEventWriter(ctx, t, database)
	open := insertHorizonEvent(ctx, t, writer)
	if open <= before.Newest {
		t.Fatalf("the new log's open id %d is not above the old mark's newest %d, so this test proves nothing", open, before.Newest)
	}
	if floor, ok, err := horizon.WriterFloor(ctx, before); err != nil || ok || floor != 0 {
		t.Fatalf("WriterFloor with only a mark from before the reset = %d, %t, %v; want H (0), not ok", floor, ok, err)
	}
}

// A transaction that holds a transaction id but has inserted no event holds no event id: any it
// draws later it draws after every mark taken meanwhile, above their Newest. So it keeps no mark
// from counting, in Dispatch's own database as in another (a read in a transaction, a write to
// another table, an operator's open session).
func TestWriterFloorIgnoresATransactionThatHasInsertedNoEvent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	horizon := NewHorizon(database.Pool)

	holder, _ := openEventWriter(ctx, t, database)
	newest := commitHorizonEvent(ctx, t, database)
	mark, err := horizon.Mark(ctx)
	if err != nil {
		t.Fatalf("mark: %v", err)
	}
	if floor, ok, err := horizon.WriterFloor(ctx, mark); err != nil || !ok || floor != newest {
		t.Fatalf("WriterFloor with a transaction id held and no event inserted = %d, %t, %v; want the mark's %d", floor, ok, err, newest)
	}
	// Once it inserts, its event id stands above the mark.
	if id := insertHorizonEvent(ctx, t, holder); id <= mark.Newest {
		t.Fatalf("the holder's insert drew id %d, not above the mark's newest %d", id, mark.Newest)
	}
}

// A Horizon that persists writes its H to event_horizon once it advances, and another Horizon (a
// later process) reads it: every event at or below it is final, whichever process proved it. A
// value of a log since reset is not read: its event is gone, or carries another created_at.
func TestAPersistedHorizonIsReadByALaterProcessAndNotAcrossAReset(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	first := NewHorizon(database.Pool)
	first.PersistProven()
	later := NewHorizon(database.Pool)

	newest := commitHorizonEvent(ctx, t, database)
	testwait.Until(t, fmt.Sprintf("the persisted horizon to reach %d", newest), func() (int64, bool) {
		if _, err := first.Safe(ctx); err != nil {
			t.Fatalf("observe: %v", err)
		}
		persisted, err := later.Persisted(ctx)
		if err != nil {
			t.Fatalf("read the persisted horizon: %v", err)
		}
		return persisted, persisted >= newest
	})
	if later.Proven() != 0 {
		t.Fatalf("the later process proved %d itself, so this test proves nothing", later.Proven())
	}

	resetEventLog(ctx, t, database)
	for range int(newest) + 2 {
		commitHorizonEvent(ctx, t, database)
	}
	if got, err := later.Persisted(ctx); err != nil || got != 0 {
		t.Fatalf("the persisted horizon after a reset of the log = %d, %v; want 0, the old log's value passed over", got, err)
	}
}

// persistCountingDB counts the persist writes (persistHorizonSQL) sent through it, and refuses
// each while fail is set; every other batch and read goes to the test database's pool.
type persistCountingDB struct {
	*store.Pool
	fail     bool
	persists atomic.Int32
}

func (db *persistCountingDB) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if isPersistBatch(batch) {
		db.persists.Add(1)
		if db.fail {
			return &scriptedResults{err: errors.New("connection refused")}
		}
	}
	return db.Pool.SendBatch(ctx, batch)
}

// isPersistBatch reports whether batch is a persist write: the one statement persistHorizonSQL,
// as writePersisted sends it.
func isPersistBatch(batch *pgx.Batch) bool {
	return len(batch.QueuedQueries) == 1 && batch.QueuedQueries[0].SQL == persistHorizonSQL
}

// A persist write the database refuses is tried again only once horizonPersistEvery has passed,
// not by every observation that finds H above what was last written: each try runs for up to
// horizonPersistTimeout on a connection beside the horizon's observations, so a refusing database
// would otherwise cost a write and a connection at every observation. The caller that starts an
// observation returns only once the try it decided has ended (finished), and the test's calls run
// one at a time, so no try is in flight when the test observes again, counts or moves the clock.
func TestAFailedPersistIsTriedAgainOnlyOnceEveryPersistInterval(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db := &persistCountingDB{Pool: database.Pool, fail: true}
	horizon := NewHorizon(db)
	horizon.PersistProven()
	horizon.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	fake := clocktest.New(time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC))
	horizon.clock = fake
	observeAdvancing := func(times int) {
		t.Helper()
		for range times {
			before := horizon.Proven()
			commitHorizonEvent(ctx, t, database)
			for horizon.Proven() == before {
				if _, err := horizon.Safe(ctx); err != nil {
					t.Fatalf("observe: %v", err)
				}
			}
		}
	}

	observeAdvancing(10)
	if got := db.persists.Load(); got != 1 {
		t.Fatalf("ten advances of H within one persist interval, every write refused, tried %d persist writes, want 1", got)
	}
	fake.Advance(horizonPersistEvery)
	observeAdvancing(3)
	if got := db.persists.Load(); got != 2 {
		t.Fatalf("after one more persist interval, %d persist writes tried, want 2", got)
	}
}

// heldPersistDB holds each persist write (persistHorizonSQL) sent through it until release closes;
// every other batch and read goes to the test database's pool.
type heldPersistDB struct {
	*store.Pool
	release chan struct{}
}

func (db *heldPersistDB) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if isPersistBatch(batch) {
		<-db.release
	}
	return db.Pool.SendBatch(ctx, batch)
}

// The caller that starts an observation of a Horizon that persists returns only once that
// observation's run has ended, its persist write included, so event_horizon holds the H that Safe
// answers as soon as Safe returns: the write a call causes ends within that call (observe). The
// test holds the write until the caller that started the observation waits for the whole of its
// run (afterObservationStarted) and releases it there, so a caller that waited only for the
// observation's end, as each caller that joins an observation does, would return while the write
// was still held and read no row.
func TestHorizonACallerThatStartsAnObservationReturnsOnlyAfterItsPersistWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	db := &heldPersistDB{Pool: database.Pool, release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(db.release) })
	t.Cleanup(release)
	horizon := NewHorizon(db)
	horizon.PersistProven()
	logged := &storetest.LockedLog{}
	horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
	horizon.afterObservationStarted = release

	newest := commitHorizonEvent(ctx, t, database)
	safe, err := horizon.Safe(ctx)
	if err != nil || safe < newest {
		t.Fatalf("Safe after committing id %d with no event write open = %d, %v; want at least %d, which its observation then persists",
			newest, safe, err, newest)
	}
	persisted, err := horizon.Persisted(ctx)
	if err != nil {
		t.Fatalf("read the persisted horizon: %v", err)
	}
	if persisted != safe {
		t.Fatalf("event_horizon holds %d once Safe answered %d, want %d: the caller that started the observation returned before its persist write had committed, or that write failed (horizon log: %q)",
			persisted, safe, safe, logged.String())
	}
}

// scriptHoldingPersistDB is a scriptedHorizonDB whose persist write, the one batch a Horizon sends
// on its database rather than on a connection, is held: it closes entered and waits for release,
// then answers as written. The observations go to the script through the connection Acquire hands
// out.
type scriptHoldingPersistDB struct {
	*scriptedHorizonDB
	entered, release chan struct{}
}

func (db *scriptHoldingPersistDB) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	close(db.entered)
	<-db.release
	return &scriptedResults{}
}

// persistHeldHorizon is a Horizon that persists (PersistProven), on a scriptHoldingPersistDB whose
// observations take script's answers in turn and hold the one each of holds names, with a fake
// clock the test moves. persistEntered closes once a persist write has reached the database,
// releasePersist lets it end, and awaited receives each time a caller about to answer waits for the
// run of an observation it started (beforeOwnRunAwaited).
type persistHeldHorizon struct {
	horizon        *Horizon
	fake           *clocktest.Fake
	persistEntered <-chan struct{}
	awaited        chan struct{}
	releasePersist func()
}

func newPersistHeldHorizon(t *testing.T, holds map[int32]observationHold, script ...scriptedObservation) persistHeldHorizon {
	t.Helper()
	scripted, _ := holdingScriptedHorizonDB(holds, script...)
	db := &scriptHoldingPersistDB{scriptedHorizonDB: scripted, entered: make(chan struct{}), release: make(chan struct{})}
	horizon := NewHorizon(db)
	horizon.PersistProven()
	fake := clocktest.New(horizonTestStart)
	horizon.clock = fake
	horizon.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	rig := persistHeldHorizon{
		horizon: horizon, fake: fake, persistEntered: db.entered, awaited: make(chan struct{}, 1),
		releasePersist: sync.OnceFunc(func() { close(db.release) }),
	}
	t.Cleanup(rig.releasePersist)
	horizon.beforeOwnRunAwaited = func() { rig.awaited <- struct{}{} }
	return rig
}

// waitsForItsRun requires the caller that answers on answers to wait for the run of an observation
// it started (rig.awaited) rather than answer while that run's persist write is held. answered
// reads an answer for the failure, and what names the caller.
func waitsForItsRun[A any](t *testing.T, rig persistHeldHorizon, answers <-chan A, answered func(A) string, what string) {
	t.Helper()
	early := testwait.Until(t, what+" to wait for the run of an observation it started, or to answer", func() (string, bool) {
		select {
		case got := <-answers:
			return answered(got), true
		case <-rig.awaited:
			return "", true
		default:
			return "", false
		}
	})
	if early != "" {
		t.Fatalf("%s answered %s while the persist write of an observation it started was held: it answered before that observation's run had ended", what, early)
	}
}

// overdueStarter is a caller that started observation 1 of a persistHeldHorizon, held in
// afterObservationStarted before it waits on it, while that observation went past its bound and
// then ended: run recorded it, since no caller had passed it over, and holds its persist write.
// The hook holds only the first caller to enter it, and the starter enters it only after it has
// started observation 1's run, so the rig waits for the starter there before it returns: a caller
// that the test starts later would otherwise be first in, and wait on the hold itself.
// answers receives the caller's answer, and release lets the caller go on to wait, which wakes it
// on the observation's overdue.
type overdueStarter struct {
	persistHeldHorizon
	answers chan observeAnswer
	release func()
}

// startOverdueStarter starts the caller of an overdueStarter on a Horizon whose observations take
// script's answers in turn, the first once its bound has passed.
func startOverdueStarter(ctx context.Context, t *testing.T, script ...scriptedObservation) overdueStarter {
	t.Helper()
	hold := newObservationHold()
	held := make(chan struct{})
	rig := overdueStarter{
		persistHeldHorizon: newPersistHeldHorizon(t, map[int32]observationHold{1: hold}, script...),
		answers:            make(chan observeAnswer, 1),
		release:            sync.OnceFunc(func() { close(held) }),
	}
	t.Cleanup(rig.release)
	var starts atomic.Int32
	entered := make(chan struct{})
	rig.horizon.afterObservationStarted = func() {
		if starts.Add(1) == 1 {
			close(entered)
			<-held
		}
	}
	go observeInto(ctx, rig.horizon, 0, rig.answers)
	testwait.Receive(t, "observation 1's statement to reach the database", hold.entered)
	testwait.Receive(t, "the caller that started observation 1 to enter afterObservationStarted", entered)
	rig.horizon.mu.Lock()
	first := rig.horizon.inFlight
	rig.horizon.mu.Unlock()
	bound := horizonTestStart.Add(horizonObservationBound)
	rig.fake.AwaitArmedAt(t, "observation 1's bound", bound)
	rig.fake.Set(bound)
	testwait.Receive(t, "observation 1 to go overdue at its bound", first.overdue)
	close(hold.release)
	testwait.Receive(t, "observation 1's run to reach its persist write", rig.persistEntered)
	return rig
}

// waitsForTheRun is waitsForItsRun of rig's caller: answer says which observation it would answer.
func (rig overdueStarter) waitsForTheRun(t *testing.T, answer string) {
	t.Helper()
	waitsForItsRun(t, rig.persistHeldHorizon, rig.answers, func(got observeAnswer) string {
		return fmt.Sprintf("observation %d (%v), %s,", got.number, got.err, answer)
	}, "the caller that started observation 1")
}

// A caller that the bound of the observation it started wakes still returns only once that
// observation's run has ended, its persist write included (observe). Woken on overdue, it looks
// again; here run has taken h.mu first, and since no caller passed the observation over it was
// recorded as the newest ended, which the caller then finds and returns. The test holds the caller
// before it waits (afterObservationStarted) until the observation has gone overdue, ended and
// reached its persist write, which the test holds, and then lets it go.
//
// Control: the caller returning an ended observation without waiting for the run of the one it
// started returns observation 1 while its persist write is held, and the test fails there.
func TestHorizonAStarterWokenByItsObservationsBoundReturnsOnlyAfterItsPersistWrite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := startOverdueStarter(ctx, t, scriptedObservation{newest: 8, xid: 102, selfProves: true})
	rig.release()
	rig.waitsForTheRun(t, "found ended")
	rig.releasePersist()
	if got := testwait.Receive(t, "the caller that started observation 1 to return once its run has ended", rig.answers); got.err != nil || got.number != 1 {
		t.Fatalf("observe of the caller that started observation 1 = observation %d, %v; want observation 1", got.number, got.err)
	}
}

// The same holds when a newer observation has ended by the time the woken caller looks again: the
// caller returns the newer one, and still only once the run of the one it started has ended. Here
// another caller, which needs an observation above 1, starts observation 2 once observation 1 is
// recorded, and returns it, while observation 1's persist write is held.
//
// Control: the caller returning the newest ended observation without waiting for the run of the one
// it started returns observation 2 while observation 1's persist write is held.
func TestHorizonAStarterWokenByItsObservationsBoundWaitsForItsPersistWriteWhenANewerObservationEnded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := startOverdueStarter(ctx, t,
		scriptedObservation{newest: 8, xid: 102, selfProves: true},
		scriptedObservation{newest: 9, xid: 103, selfProves: true},
	)
	newer := make(chan observeAnswer, 1)
	go observeInto(ctx, rig.horizon, 1, newer)
	if got := testwait.Receive(t, "the caller that needs an observation above 1 to return", newer); got.err != nil || got.number != 2 {
		t.Fatalf("observe after observation 1 = observation %d, %v; want observation 2", got.number, got.err)
	}
	rig.release()
	rig.waitsForTheRun(t, "the newer one")
	rig.releasePersist()
	if got := testwait.Receive(t, "the caller that started observation 1 to return once its run has ended", rig.answers); got.err != nil || got.number != 2 {
		t.Fatalf("observe of the caller that started observation 1 = observation %d, %v; want observation 2, the newest ended", got.number, got.err)
	}
}

// A call that bounds its wait for H with a context of its own (AwaitWithin, as a since read
// bounds it by referencesSinceWait) answers only once the persist write of the observation that
// its bounded wait started has ended, though that wait ended first and the call then took H from
// an observation started after it. Observation 1 proves itself and holds its persist write. The
// bounded wait ends while the write is held, with the call's own context live, so the call starts
// observation 2, which persists nothing while observation 1's write runs and ends, and the call
// waits for observation 1's run before it answers H from observation 2.
//
// Control: the call made of two calls, Await on the bounded context and then Safe on its own,
// answers H while observation 1's write is held.
func TestHorizonAwaitWithinAnswersOnlyAfterThePersistWriteItsBoundedWaitStarted(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newPersistHeldHorizon(t, nil,
		scriptedObservation{newest: 8, xid: 102, selfProves: true},
		scriptedObservation{newest: 9, xid: 103, selfProves: true},
	)
	wait, endWait := context.WithCancel(ctx)
	t.Cleanup(endWait)
	answers := make(chan awaitedHorizon, 1)
	go func() {
		safe, err := rig.horizon.AwaitWithin(ctx, wait)
		answers <- awaitedHorizon{safe: safe, err: err}
	}()
	testwait.Receive(t, "observation 1's run to reach its persist write", rig.persistEntered)
	endWait()
	waitsForItsRun(t, rig, answers, func(got awaitedHorizon) string {
		return fmt.Sprintf("H %d (%v)", got.safe, got.err)
	}, "the call whose bounded wait ended")
	rig.releasePersist()
	if got := testwait.Receive(t, "the call to answer once observation 1's run has ended", answers); got.err != nil || got.safe != 9 {
		t.Fatalf("AwaitWithin = H %d, %v; want H 9, from observation 2", got.safe, got.err)
	}
}

// AwaitWithin answers its caller's own cancellation once its context has ended, whatever the end
// of its bounded wait left: here the bounded wait's deadline passed and then the caller left, both
// before the call, so the call starts no observation and answers context.Canceled, which the
// caller's log reads as a client that left rather than as the deadline's failure.
//
// Control: AwaitWithin answering the bounded wait's error once its context has ended answers
// context.DeadlineExceeded.
func TestHorizonAwaitWithinAnswersItsCallersCancellation(t *testing.T) {
	t.Parallel()
	horizon := newHeldHorizon(&scriptedHorizonDB{})
	ctx, cancel := context.WithCancel(t.Context())
	wait, endWait := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer endWait()
	cancel()
	if _, err := horizon.AwaitWithin(ctx, wait); !errors.Is(err, context.Canceled) {
		t.Fatalf("AwaitWithin with its bounded wait past its deadline and then its context cancelled = %v, want the context's cancellation", err)
	}
}

// One Await that an older event writer holds back for many observations keeps none of those it has
// answered past as its own (ownRuns): each observe that answers has seen the run of each one it
// started end and drops them, so the list it reads under h.mu at each observation stays as short
// as the observe in progress. The test runs Await's loop (awaitOf) on an ownRuns of its own and
// reads it under h.mu once Await waits in its backoff, between observations. Every observation
// sees id 8, and transaction 90, below each observer, holds them all, as in
// TestHorizonAwaitBacksOffOnlyWhileAnOlderTransactionHoldsIt.
//
// Control: ownRunsEnded keeping the observations it has seen settled keeps every observation the
// Await started.
func TestHorizonAwaitKeepsNoObservationItHasAnsweredPastAsItsOwn(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db := &scriptedHorizonDB{}
	xid := uint64(100)
	db.observed = func() {
		xid++
		db.script = []scriptedObservation{{newest: 8, writer: 90, xid: xid}}
	}
	horizon := NewHorizon(db)
	fake := clocktest.New(horizonTestStart)
	horizon.clock = fake
	horizon.stallAfter = 24 * time.Hour // the stall warning is not under test
	own := &ownRuns{}
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		_, _ = horizon.awaitOf(ctx, own)
	}()
	const observations = 50
	for k := range observations + 1 {
		at := nextAwaitsWait(t, fake, fmt.Sprintf("Await's backoff %d while the writer holds its observation", k+1))
		if k == observations {
			break
		}
		fake.Set(at)
	}
	horizon.mu.Lock()
	kept, started := len(own.started), horizon.started
	horizon.mu.Unlock()
	if started < observations || kept != 0 {
		t.Fatalf("one Await that started %d observations kept %d of them as its own while it waited between two, want none: the list grows for as long as the writer holds it", started, kept)
	}
	cancel()
	testwait.Receive(t, "Await to return once its context ended", returned)
}

// A persist write decided before a Reset sends nothing once the Reset has moved the generation:
// the H it carries is the old log's.
func TestAPersistDecidedBeforeAResetWritesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db := &persistCountingDB{Pool: database.Pool}
	horizon := NewHorizon(db)
	newest := commitHorizonEvent(ctx, t, database)
	for horizon.Proven() < newest {
		if _, err := horizon.Safe(ctx); err != nil {
			t.Fatalf("observe: %v", err)
		}
	}
	horizon.mu.Lock()
	safe, safeAt, generation := horizon.safe, horizon.safeAt, horizon.generation
	horizon.persisting = true
	horizon.mu.Unlock()

	horizon.Reset()
	horizon.writePersisted(safe, safeAt, generation)
	if got := db.persists.Load(); got != 0 {
		t.Fatalf("a persist decided before a Reset sent %d writes after it, want none", got)
	}
	horizon.mu.Lock()
	persisting := horizon.persisting
	horizon.mu.Unlock()
	if persisting {
		t.Fatal("a persist skipped for a Reset left the Horizon persisting, so it would never persist again")
	}
}

// A persist write that reaches the database after a reset of the log, with the Horizon not yet
// Reset, writes nothing: the event now at H's id is the new log's, which does not carry the
// created_at H was observed with, so the old log's H is never stamped as a value of the new log
// that a later process would trust (Persisted).
func TestAPersistOfAnOldLogsHorizonWritesNothingAfterTheLogIsReset(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	horizon := NewHorizon(database.Pool)
	newest := commitHorizonEvent(ctx, t, database)
	for horizon.Proven() < newest {
		if _, err := horizon.Safe(ctx); err != nil {
			t.Fatalf("observe: %v", err)
		}
	}
	horizon.mu.Lock()
	safe, safeAt, generation := horizon.safe, horizon.safeAt, horizon.generation
	horizon.persisting = true
	horizon.mu.Unlock()
	if safeAt.IsZero() {
		t.Fatalf("H %d carries no created_at", safe)
	}

	resetEventLog(ctx, t, database)
	for range int(safe) + 1 {
		commitHorizonEvent(ctx, t, database)
	}
	horizon.writePersisted(safe, safeAt, generation)
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from event_horizon`).Scan(&rows); err != nil {
		t.Fatalf("count event_horizon: %v", err)
	}
	if rows != 0 {
		t.Fatalf("a persist of the old log's H %d after a reset wrote %d rows, want none", safe, rows)
	}
	if got, err := horizon.Persisted(ctx); err != nil || got != 0 {
		t.Fatalf("Persisted after a reset = %d, %v; want 0", got, err)
	}
}

// safeAfterTwoObservations answers H after two observations: a held first observation must be
// proven by the second once no older event writer is open.
func safeAfterTwoObservations(ctx context.Context, t *testing.T, horizon *Horizon) int64 {
	t.Helper()
	var safe int64
	for range 2 {
		var err error
		if safe, err = horizon.Safe(ctx); err != nil {
			t.Fatalf("Safe: %v", err)
		}
	}
	return safe
}

// An event write of another database can hold a table of the same oid, but no event id of this
// log. The database predicate, not the relation oid alone, must tell the two writers apart.
func TestHorizonDoesNotWaitOnATransactionInAnotherDatabase(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	other := storetest.Open(t)
	ctx := t.Context()
	var here, there uint32
	if err := database.Pool.QueryRow(ctx, `select 'events'::regclass::oid`).Scan(&here); err != nil {
		t.Fatal(err)
	}
	if err := other.Pool.QueryRow(ctx, `select 'events'::regclass::oid`).Scan(&there); err != nil {
		t.Fatal(err)
	}
	if here != there {
		t.Fatalf("the two events tables have oids %d and %d, so this test cannot prove the database predicate", here, there)
	}
	storetest.HoldTransactionIDInThePostgresDatabase(ctx, t)
	otherWriter, _ := openEventWriter(ctx, t, other)
	insertHorizonEvent(ctx, t, otherWriter)
	// A transaction id held here keeps the first step's backend-xid floor from answering, so the
	// read goes on to pg_locks.
	holdTransactionIDWithoutAnEvent(ctx, t, database)
	id := commitHorizonEvent(ctx, t, database)
	if safe := safeAfterTwoObservations(ctx, t, NewHorizon(database.Pool)); safe != id {
		t.Fatalf("Safe with another database's event write open = %d; want the committed id %d", safe, id)
	}
}

// An undated write lock proves nothing when the lock table is read. The first step's backend-xid
// floor may pass one by the writer invariant; a dated non-event transaction here forces the
// lock-table path.
func TestAWriteLockWithNoTransactionIDHoldsTheHorizonBack(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	horizon := NewHorizon(database.Pool)
	holdTransactionIDWithoutAnEvent(ctx, t, database)
	before, err := horizon.Mark(ctx)
	if err != nil {
		t.Fatal(err)
	}
	locker := lockEventsWithNoTransactionID(ctx, t, database, "row exclusive")
	id := commitHorizonEvent(ctx, t, database)
	if safe := safeAfterTwoObservations(ctx, t, horizon); safe >= id {
		t.Fatalf("Safe after two observations while an undated write lock is held = %d; want below %d", safe, id)
	}
	if floor, ok, err := horizon.WriterFloor(ctx, before); err != nil || ok {
		t.Fatalf("WriterFloor with an undated write lock = %d, %t, %v; want no mark to count", floor, ok, err)
	}
	if err := locker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if safe, err := horizon.Await(ctx); err != nil || safe < id {
		t.Fatalf("Await after the undated locker ended = %d, %v; want at least %d", safe, err, id)
	}
}

// Another lock mode alone draws no event id, with or without a transaction id: maintenance's
// ShareUpdateExclusiveLock is not the RowExclusiveLock every insert holds.
func TestALockOfAnotherModeHoldsNoEventID(t *testing.T) {
	t.Parallel()
	for _, dated := range []bool{false, true} {
		t.Run(fmt.Sprintf("dated=%t", dated), func(t *testing.T) {
			database := storetest.Open(t)
			ctx := t.Context()
			horizon := NewHorizon(database.Pool)
			holdTransactionIDWithoutAnEvent(ctx, t, database)
			locker := lockEventsWithNoTransactionID(ctx, t, database, "share update exclusive")
			if dated {
				if _, err := locker.Exec(ctx, `select pg_current_xact_id()`); err != nil {
					t.Fatal(err)
				}
			}
			id := commitHorizonEvent(ctx, t, database)
			if safe := safeAfterTwoObservations(ctx, t, horizon); safe != id {
				t.Fatalf("Safe with a share update exclusive lock = %d; want the committed id %d", safe, id)
			}
			mark, err := horizon.Mark(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if floor, ok, err := horizon.WriterFloor(ctx, mark); err != nil || !ok || floor != id {
				t.Fatalf("WriterFloor with a share update exclusive lock = %d, %t, %v; want the mark's %d", floor, ok, err, id)
			}
		})
	}
}

// An insert still holds RowExclusiveLock under a stronger lock, so narrowing the mode predicate
// must not lose it when its lock has left the fast-path lock table.
func TestAnInsertUnderAStrongerLockIsStillAnEventWriter(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	horizon := NewHorizon(database.Pool)
	committed := commitHorizonEvent(ctx, t, database)
	writer, _ := openEventWriter(ctx, t, database)
	if _, err := writer.Exec(ctx, `lock table events in share row exclusive mode`); err != nil {
		t.Fatal(err)
	}
	open := insertHorizonEvent(ctx, t, writer)
	mark, err := horizon.Mark(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if safe := safeAfterTwoObservations(ctx, t, horizon); safe >= committed {
		t.Fatalf("Safe with an insert under a stronger lock = %d; want below %d while event %d is open", safe, committed, open)
	}
	if floor, ok, err := horizon.WriterFloor(ctx, mark); err != nil || ok {
		t.Fatalf("WriterFloor with an insert under a stronger lock = %d, %t, %v; want no mark to count", floor, ok, err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if safe, err := horizon.Await(ctx); err != nil || safe < open {
		t.Fatalf("Await once the writer committed = %d, %v; want at least %d", safe, err, open)
	}
}

func lockEventsWithNoTransactionID(ctx context.Context, t *testing.T, database *store.Store, mode string) pgx.Tx {
	t.Helper()
	locker, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = locker.Rollback(context.Background()) })
	if _, err := locker.Exec(ctx, `lock table events in `+mode+` mode`); err != nil {
		t.Fatal(err)
	}
	var xid *string
	if err := locker.QueryRow(ctx, `select pg_current_xact_id_if_assigned()::text`).Scan(&xid); err != nil || xid != nil {
		t.Fatalf("locker's transaction id = %v, %v; want none or this test proves nothing", xid, err)
	}
	return locker
}

// oldestEventWriterSelect answers, as text, the oldest of eventWritersFrom's writers, as
// oldestEventWriterSQL's second step reads it (oldestWriter).
const oldestEventWriterSelect = `
	select (` + oldestWriter + `)::text from writers
`

// The two production reads of the event writers are constant expressions, which the write guards
// can read; each must stay eventWritersFrom of its own inputs, the reading the synthetic-lock tests
// build their reads from, and hold it once.
func TestTheConstantEventWriterReadsAreEventWritersFromTheirInputs(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ read, writers, locks, xmax string }{
		"StallHolderSQL":       {StallHolderSQL, stallEventWriters, "pg_locks", "pg_snapshot_xmax(pg_current_snapshot())"},
		"oldestEventWriterSQL": {oldestEventWriterSQL, observedEventWriters, "pg_locks", "(select nx::text::xid8 from snapshot_bounds)"},
	} {
		if want := eventWritersFrom(row.locks, row.xmax); row.writers != want {
			t.Errorf("%s's event writers are\n%s\nwant eventWritersFrom(%q, %q):\n%s", name, row.writers, row.locks, row.xmax, want)
		}
		if n := strings.Count(row.read, "with"+row.writers); n != 1 {
			t.Errorf("%s holds its event writers %d times, want once", name, n)
		}
	}
}

// Run the epoch-boundary cases over lock rows of the test's own: no test server stands
// at a multiple of 2^32, and a subtransaction's low bits can be below its parent's.
func TestTheOldestEventWriterIsDatedAcrossAnEpochBoundary(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const epoch = 1 << 32
	writeLock := func(vxid, mode string) string {
		return fmt.Sprintf(`('relation', (select oid from pg_database where datname = current_database()), 'events'::regclass::oid, null::xid, '%s', -7, '%s', true)`, vxid, mode)
	}
	idLock := func(vxid string, xid uint64) string {
		return fmt.Sprintf(`('transactionid', null::oid, null::oid, '%d'::xid, '%s', -7, 'ExclusiveLock', true)`, xid%epoch, vxid)
	}
	for _, row := range []struct {
		name  string
		xmax  uint64
		locks []string
		want  string
	}{
		{"a top id below 2^32 and a subtransaction past it", epoch + 150,
			[]string{writeLock("9/1", "RowExclusiveLock"), idLock("9/1", epoch-96), idLock("9/1", epoch+100)}, strconv.FormatUint(epoch-96, 10)},
		{"a writer above an xmax just below 2^32", epoch - 6,
			[]string{writeLock("9/1", "RowExclusiveLock"), idLock("9/1", epoch+200)}, strconv.FormatUint(epoch+200, 10)},
		{"two writers, the older in the epoch before xmax", 3*epoch + 10,
			[]string{writeLock("9/1", "RowExclusiveLock"), idLock("9/1", 3*epoch+5), writeLock("9/2", "RowExclusiveLock"), idLock("9/2", 3*epoch-1000)}, strconv.FormatUint(3*epoch-1000, 10)},
		{"an undated writer", epoch + 150,
			[]string{writeLock("9/1", "RowExclusiveLock"), idLock("9/2", epoch+100)}, "0"},
		{"another lock mode with no id", epoch + 150,
			[]string{writeLock("9/1", "ShareUpdateExclusiveLock")}, ""},
	} {
		locks := "(values " + strings.Join(row.locks, ", ") + ") as v(locktype, database, relation, transactionid, virtualtransaction, pid, mode, granted)"
		sql := "with" + eventWritersFrom(locks, fmt.Sprintf("'%d'::xid8", row.xmax)) + oldestEventWriterSelect
		var oldest *string
		if err := database.Pool.QueryRow(ctx, sql).Scan(&oldest); err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		got := ""
		if oldest != nil {
			got = *oldest
		}
		if got != row.want {
			t.Errorf("%s: oldest writer = %q, want %q", row.name, got, row.want)
		}
	}
}

// A prepared transaction is a writer only if it holds the event insert's lock. Hold a real event
// writer beside an older prepared non-event transaction: diagnosis must name the real writer,
// and its commit must let the horizon and the marks pass while the prepared transaction stays.
func TestAPreparedTransactionThatWritesNoEventHoldsNoHorizon(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	// The prepared transaction is two-phase commit, which the store's transaction refuses.
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the prepared transaction's connection: %v", err)
	}
	t.Cleanup(conn.Release)
	prepared, xid := openEventWriterOn(ctx, t, conn)
	gid := fmt.Sprintf("horizon-no-event-%d", xid)
	if _, err := prepared.Exec(ctx, `create table no_event_prepared (id int)`); err != nil {
		t.Fatal(err)
	}
	if _, err := prepared.Exec(ctx, "prepare transaction '"+gid+"'"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), "rollback prepared '"+gid+"'") })
	id := commitHorizonEvent(ctx, t, database)
	writer, _ := openEventWriter(ctx, t, database)
	if _, err := writer.Exec(ctx, `set local application_name = 'actual-event-writer'`); err != nil {
		t.Fatal(err)
	}
	open := insertHorizonEvent(ctx, t, writer)
	var kind, state, application, name, query string
	var pid int32
	var started *time.Time
	if err := database.Pool.QueryRow(ctx, StallHolderSQL).Scan(&kind, &pid, &started, &state, &application, &name, &query); err != nil {
		t.Fatal(err)
	}
	if kind != "backend" || application != "actual-event-writer" {
		t.Errorf("stall diagnosis named %s/%s, want the actual event writer, not the prepared non-event transaction", kind, application)
	}
	horizon := NewHorizon(database.Pool)
	if safe := safeAfterTwoObservations(ctx, t, horizon); safe >= id {
		t.Fatalf("Safe with a real event writer open = %d; want below %d", safe, id)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if safe := safeAfterTwoObservations(ctx, t, horizon); safe != open {
		t.Fatalf("Safe while only a prepared non-event transaction remains = %d; want %d", safe, open)
	}
	mark, err := horizon.Mark(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if floor, ok, err := horizon.WriterFloor(ctx, mark); err != nil || !ok || floor != open {
		t.Fatalf("WriterFloor with a prepared non-event transaction = %d, %t, %v; want the mark's %d", floor, ok, err, open)
	}
}
