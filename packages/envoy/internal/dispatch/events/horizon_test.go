//go:build testhooks

package events

import (
	"context"
	"encoding/json"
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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestHorizonProvesAnObservationOnlyFromALaterSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := &scriptedHorizonDB{script: []scriptedObservation{
		{newest: 8, writer: 101, xid: 102},
		{newest: 8, writer: 101, xid: 103},
		{newest: 9, writer: 104, xid: 104},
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
		safe              int64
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

var horizonTestStart = time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)

type awaitedHorizon struct {
	safe int64
	err  error
}

func startAwait(ctx context.Context, horizon *Horizon) <-chan awaitedHorizon {
	awaited := make(chan awaitedHorizon, 1)
	go func() {
		safe, err := horizon.Await(ctx)
		awaited <- awaitedHorizon{safe: safe, err: err}
	}()
	return awaited
}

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

func nextAwaitsWait(t *testing.T, fake *clocktest.Fake, what string) time.Time {
	t.Helper()
	at, _ := awaitsWait(fake, fake.AwaitArmedWhere(t, what, func(armed []time.Time) bool {
		_, ok := awaitsWait(fake, armed)
		return ok
	}))
	return at
}

func awaitsWait(fake *clocktest.Fake, armed []time.Time) (time.Time, bool) {
	now := fake.Now()
	for _, at := range armed {
		if at.Sub(now) <= horizonBackoffMax {
			return at, true
		}
	}
	return time.Time{}, false
}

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
		horizon.stallAfter = 24 * time.Hour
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

func TestHorizonAwaitWakesWhenAnotherCallerProvesItsObservation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	db := &scriptedHorizonDB{script: []scriptedObservation{
		{newest: 8, writer: 90, xid: 101},
		{newest: 8, writer: 90, xid: 102},
		{newest: 8, xid: 103, selfProves: true},
	}}
	horizon := NewHorizon(db)
	fake := clocktest.New(horizonTestStart)
	horizon.clock = fake
	awaited := startAwait(ctx, horizon)
	nextAwaitsWait(t, fake, "Await's backoff while the older writer is open")
	if gap := horizon.Gap(); gap != GapHeld {
		t.Fatalf("gap while the writer is open = %v, want held", gap)
	}
	if safe, err := horizon.Safe(ctx); err != nil || safe != 8 {
		t.Fatalf("another caller's Safe after the writer ends = %d, %v; want 8", safe, err)
	}
	answer := testwait.Receive(t, "Await to answer the shared proof without advancing its backoff clock", awaited)
	if answer.err != nil || answer.safe != 8 {
		t.Fatalf("Await after the shared proof = %d, %v; want 8", answer.safe, answer.err)
	}
	if now := fake.Now(); !now.Equal(horizonTestStart) {
		t.Fatalf("Await needed its clock to move to %v before answering the shared proof", now)
	}
}

func TestHorizonAwaitKeepsWaitingThroughAProofBelowItsBoundary(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	horizon := NewHorizon(&scriptedHorizonDB{script: []scriptedObservation{
		{newest: 5, writer: 90, xid: 101},
		{newest: 8, writer: 90, xid: 102},
		{newest: 8, writer: 102, xid: 103},
		{newest: 8, xid: 104, selfProves: true},
	}})
	fake := clocktest.New(horizonTestStart)
	horizon.clock = fake
	if safe, err := horizon.Safe(ctx); err != nil || safe != 0 {
		t.Fatalf("Safe while the older writer is open = %d, %v; want 0", safe, err)
	}
	awaited := startAwait(ctx, horizon)
	backoff := nextAwaitsWait(t, fake, "Await's backoff while the older writer is open")
	fake.Advance((backoff.Sub(fake.Now())) / 2)
	if safe, err := horizon.Safe(ctx); err != nil || safe != 5 {
		t.Fatalf("Safe once only the observation before Await's call is proven = %d, %v; want 5", safe, err)
	}
	testwait.UntilBeforeAnswer(t, "Await to wait again after a proof below its boundary", "Await", awaited, func() (struct{}, bool) {
		horizon.mu.Lock()
		defer horizon.mu.Unlock()
		return struct{}{}, horizon.provenChanged != nil
	})
	if at := nextAwaitsWait(t, fake, "Await's backoff after a proof below its boundary"); !at.Equal(backoff) {
		t.Fatalf("a proof below Await's boundary moved its backoff from %v to %v", backoff, at)
	}
	if safe, err := horizon.Safe(ctx); err != nil || safe != 8 {
		t.Fatalf("Safe once the writer ended = %d, %v; want 8", safe, err)
	}
	if answer := testwait.Receive(t, "Await to answer the proof of its own observation", awaited); answer.err != nil || answer.safe != 8 {
		t.Fatalf("Await = %d, %v; want 8", answer.safe, answer.err)
	}
}

func TestHorizonAwaitWakesOnAProofOfTheLogAfterAReset(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	horizon := NewHorizon(&scriptedHorizonDB{script: []scriptedObservation{
		{newest: 8, writer: 90, xid: 101},
		{newest: 8, writer: 90, xid: 102},
		{newest: 1, xid: 103, selfProves: true},
	}})
	fake := clocktest.New(horizonTestStart)
	horizon.clock = fake
	awaited := startAwait(ctx, horizon)
	nextAwaitsWait(t, fake, "Await's backoff while the older writer is open")
	horizon.Reset()
	if safe, err := horizon.Safe(ctx); err != nil || safe != 1 {
		t.Fatalf("Safe on the log after the Reset = %d, %v; want 1", safe, err)
	}
	if answer := testwait.Receive(t, "Await to answer the new log's proof", awaited); answer.err != nil || answer.safe != 1 {
		t.Fatalf("Await across a Reset = %d, %v; want 1, the new log's horizon", answer.safe, answer.err)
	}
}

func TestHorizonAwaitKeepsASharedProofPastANewerFailureAtItsErrorBound(t *testing.T) {
	t.Parallel()
	for _, cancellation := range []string{"none", "before resume", "at the error bound"} {
		t.Run(cancellation, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			refused := errors.New("the horizon observation failed")
			horizon := NewHorizon(&scriptedHorizonDB{script: []scriptedObservation{
				{err: refused},
				{err: refused},
				{newest: 8, xid: 103, selfProves: true},
				{err: refused},
			}})
			fake := clocktest.New(horizonTestStart)
			var cancelAtNow atomic.Bool
			horizon.clock = clocktest.WithNow(fake, func() time.Time {
				if cancelAtNow.CompareAndSwap(true, false) {
					cancel()
				}
				return fake.Now()
			})
			horizon.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
			entered, release := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(release) })
			t.Cleanup(resume)
			var starts atomic.Int32
			horizon.afterObservationStarted = func() {
				if starts.Add(1) == 2 {
					close(entered)
					<-release
				}
			}
			awaited := startAwait(ctx, horizon)
			fake.Set(nextAwaitsWait(t, fake, "Await's first failed observation to back off"))
			testwait.Receive(t, "Await to start its second failed observation", entered)
			waitForEndedObservation(t, horizon, 2)
			if safe, err := horizon.Safe(ctx); err != nil || safe != 8 {
				t.Fatalf("another caller's proof = %d, %v; want 8", safe, err)
			}
			if _, err := horizon.Safe(ctx); !errors.Is(err, refused) {
				t.Fatalf("the newer failed observation = %v; want %v", err, refused)
			}
			fake.Advance(horizonAwaitFailFor)
			switch cancellation {
			case "before resume":
				cancel()
			case "at the error bound":
				cancelAtNow.Store(true)
			}
			resume()
			answer := testwait.Receive(t, "Await to honor its caller and the shared proof at the failure bound", awaited)
			if cancellation != "none" {
				if !errors.Is(answer.err, context.Canceled) {
					t.Fatalf("cancelled Await = %d, %v; want the caller's cancellation", answer.safe, answer.err)
				}
			} else if answer.err != nil || answer.safe != 8 {
				t.Fatalf("Await after a shared proof and newer failure = %d, %v; want 8", answer.safe, answer.err)
			}
		})
	}
}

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
			horizon.stallAfter = 24 * time.Hour
			xid := func(i int) uint64 { return uint64(1000 + 10*i) }
			for i := range window + 4000 {
				fake.Advance(10 * time.Millisecond)
				writer := xid(0)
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
	horizon.stallAfter = 24 * time.Hour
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

func TestHorizonRunsOneStallDiagnosisAtATime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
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
	horizon.stallAfter = 0
	horizon.warnEvery = 0
	horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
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
	testwait.Until(t, "the first stall diagnosis to clear its flag after logging its warning", func() (bool, bool) {
		horizon.mu.Lock()
		diagnosing := horizon.diagnosing
		horizon.mu.Unlock()
		return diagnosing, !diagnosing
	})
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
	horizon.stallAfter = 24 * time.Hour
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

	writer, writerXid := openEventWriter(ctx, t, database)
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
	gid := fmt.Sprintf("horizon-test-%d", writerXid)
	if _, err := writer.Exec(ctx, "prepare transaction '"+gid+"'"); err != nil {
		t.Fatalf("prepare the event writer's transaction: %v", err)
	}
	t.Cleanup(func() { _, _ = database.Pool.Exec(context.Background(), "rollback prepared '"+gid+"'") })
	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("release the gate: %v", err)
	}
	got := <-answered
	if got.err != nil || got.safe >= open {
		t.Fatalf("Safe of an observation during whose read the writer of event %d prepared = %d, %v; want below %d (event %d committed above it)",
			open, got.safe, got.err, open, committed)
	}
	requireHorizonBelow(ctx, t, horizon, open)
	if _, err := database.Pool.Exec(ctx, "commit prepared '"+gid+"'"); err != nil {
		t.Fatalf("commit the prepared event write: %v", err)
	}
	if safe, err := horizon.Await(ctx); err != nil || safe < committed {
		t.Fatalf("Await once the prepared write committed = %d, %v; want at least %d", safe, err, committed)
	}
}

type observationAnswer struct {
	safe int64
	err  error
}

func safeInBackground(ctx context.Context, horizon *Horizon) <-chan observationAnswer {
	answered := make(chan observationAnswer, 1)
	go func() {
		safe, err := horizon.Safe(ctx)
		answered <- observationAnswer{safe, err}
	}()
	return answered
}

type observeAnswer struct {
	number uint64
	err    error
}

func observeInto(ctx context.Context, horizon *Horizon, after uint64, answers chan<- observeAnswer) {
	number, _, err := horizon.observe(ctx, after, &ownRuns{})
	answers <- observeAnswer{number, err}
}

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

const pausedObservationLock = 4913

const observerXactIDCall = "pg_current_xact_id_if_assigned()"

const pausedXactIDFunction = "horizon_test_paused_xact_id"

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

type poolConn struct {
	HorizonConn
	send func(ctx context.Context, conn HorizonConn, batch *pgx.Batch) pgx.BatchResults
}

func (c poolConn) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return c.send(ctx, c.HorizonConn, batch)
}

func acquirePoolConn(ctx context.Context, pool *store.Pool, send func(context.Context, HorizonConn, *pgx.Batch) pgx.BatchResults) (poolConn, error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return poolConn{}, err
	}
	return poolConn{HorizonConn: conn, send: send}, nil
}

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
		hole := writerXid >= xmax && visible >= higherID
		if !hole && attempt < attempts {
			if err := writer.Commit(ctx); err != nil {
				t.Fatalf("commit T: %v", err)
			}
			continue
		}
		t.Logf("xmax hole reproduced: %v on attempt %d (snapshot xmax %d sees id %d; T holds xid %d and id %d)",
			hole, attempt, xmax, visible, writerXid, lowerID)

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
	if safe, err := horizon.Safe(ctx); err != nil || safe > head {
		t.Fatalf("Safe right after Reset = %d, %v; want no more than the new log's head %d", safe, err, head)
	}
	if safe, err := horizon.Await(ctx); err != nil || safe != head {
		t.Fatalf("Await after Reset = %d, %v; want the new head %d", safe, err, head)
	}
}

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
	testwait.Until(t, "the observation to read the log and commit, or Safe to answer early", func() (bool, bool) {
		select {
		case <-gated.observed:
			return true, true
		case err := <-done:
			t.Fatalf("Safe answered before its observation reached the reset gate: %v", err)
		default:
		}
		return false, false
	})
	resetEventLog(ctx, t, database)
	head := commitHorizonEvent(ctx, t, database)
	horizon.Reset()
	close(gated.release)
	if err := testwait.Receive(t, "Safe across the reset to answer after the gate opens", done); err != nil {
		t.Fatalf("Safe across the reset: %v", err)
	}
	if safe, err := horizon.Await(ctx); err != nil || safe != head {
		t.Fatalf("Await after Reset = %d, %v; want the new head %d", safe, err, head)
	}
}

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

func TestHorizonConcurrentSafeCallsShareAnObservation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	counting := &countingHorizonDB{Pool: database.Pool, entered: make(chan struct{}), release: make(chan struct{})}
	horizon := newHeldHorizon(counting)

	const callers = 8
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
	if observations := counting.batches.Load(); observations != 2 {
		t.Fatalf("%d concurrent Safe calls ran %d observations, want 2: the one in flight when %d of them called, and the next, which those %d share", callers, observations, callers-1, callers-1)
	}
}

func heldScriptedHorizonDB(script ...scriptedObservation) (db *scriptedHorizonDB, observations *atomic.Int32, entered, release chan struct{}) {
	first := newObservationHold()
	db, observations = holdingScriptedHorizonDB(map[int32]observationHold{1: first}, script...)
	return db, observations, first.entered, first.release
}

type observationHold struct {
	entered, release chan struct{}
}

func newObservationHold() observationHold {
	return observationHold{entered: make(chan struct{}), release: make(chan struct{})}
}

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

func newHeldHorizon[C HorizonConn](db HorizonDB[C]) *Horizon {
	horizon := NewHorizon(db)
	horizon.clock = clocktest.New(horizonTestStart)
	return horizon
}

type recordingHorizonDB struct {
	*scriptedHorizonDB
	sent   chan context.Context
	closed chan struct{}
}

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

type closeRecordingResults struct {
	pgx.BatchResults
	closed chan<- struct{}
}

func (r *closeRecordingResults) Close() error {
	err := r.BatchResults.Close()
	r.closed <- struct{}{}
	return err
}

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

func TestHorizonACallerAcrossAResetAnswersFromAnObservationOfTheNewGeneration(t *testing.T) {
	t.Parallel()
	const newEvent = 1
	for _, c := range []struct {
		name            string
		reset, inFlight bool
		other, held     int64
		observations    int32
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
					{newest: 8, xid: 101, selfProves: true},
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

func TestHorizonACallerAfterAResetTakesNoObservationTheResetDiscarded(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name               string
		reset, inFlight    bool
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

func TestHorizonCallersPassOverAnObservationPastItsBound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hung, second := newObservationHold(), newObservationHold()
	woken := make(chan struct{})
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

func TestHorizonCallersTakeAnAnswerPastAnObservationThatStaysHung(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hung := newObservationHold()
	release := sync.OnceFunc(func() { close(hung.release) })
	t.Cleanup(release)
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

func TestHorizonACallerThatPassesOverAnObservationLogsItsLag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		before  []scriptedObservation
		acquire time.Duration
		gap     time.Duration
		fields  string
		safe    int64
	}{
		{
			name:   "past a proven horizon",
			before: []scriptedObservation{{newest: 3, newestAt: horizonTestStart.Add(-time.Minute), xid: 100, selfProves: true}, {newest: 5, writer: 100, xid: 101}},
			gap:    2 * time.Second,
			fields: "lag_ms=12000 newest=5 horizon=events passed_over=true lag_ids=2 safe_horizon=3 acquire_max_ms=0 observe_max_ms=0 persist_max_ms=0",
			safe:   3,
		},
		{
			name:    "before the first proven horizon",
			before:  []scriptedObservation{{newest: 5, writer: 100, xid: 101}},
			acquire: 3 * time.Second,
			gap:     time.Second,
			fields:  "lag_ms=11000 newest=5 horizon=events passed_over=true acquire_max_ms=3000 observe_max_ms=0 persist_max_ms=0",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			passed, next := newObservationHold(), newObservationHold()
			releasePassed := sync.OnceFunc(func() { close(passed.release) })
			releaseNext := sync.OnceFunc(func() { close(next.release) })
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
				scriptedObservation{newest: 8, newestAt: horizonTestStart, xid: 102, selfProves: true},
				scriptedObservation{newest: 9, newestAt: horizonTestStart, xid: 103, selfProves: true})
			db, _ := holdingScriptedHorizonDB(map[int32]observationHold{number: passed, number + 1: next}, script...)
			horizon := NewHorizon(db)
			fake := clocktest.New(horizonTestStart)
			acquiring := takes(fake, tc.acquire)
			db.acquiring = func(context.Context) error { acquiring(); return nil }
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
			bound := horizonTestStart.Add(tc.acquire + tc.gap + horizonObservationBound)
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
			lines := lagLines(logged, "events")
			wantLongest(t, lines[len(lines)-1], 0, 0, 0)
			releasePassed()
			testwait.Receive(t, "the passed-over observation's run to end", held.finished)
		})
	}
}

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

type passOverRig struct {
	horizon *Horizon
	fake    *clocktest.Fake
	first   *horizonFlight
	answers chan observeAnswer
	logged  *storetest.LockedLog
	batches *atomic.Int32
}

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

func (rig passOverRig) passTheBound(t *testing.T) {
	t.Helper()
	bound := horizonTestStart.Add(horizonObservationBound)
	rig.fake.AwaitArmedAt(t, "the first observation's bound", bound)
	rig.fake.Set(bound)
}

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

func TestHorizonAwaitBacksOffOnceForObservationsItsGapCheckRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, observations, entered, release := heldScriptedHorizonDB(
		scriptedObservation{newest: 8, writer: 100, xid: 101},
		scriptedObservation{newest: 8, writer: 100, xid: 102},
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
	receiveBeforeTheDeadline(t, "Await to read the count at its boundary", counted)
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

type stallRig struct {
	database *store.Store
	horizon  *Horizon
	logged   *storetest.LockedLog
}

func newStallRig(ctx context.Context, t *testing.T) stallRig {
	t.Helper()
	rig := stallRig{database: storetest.Open(t), logged: &storetest.LockedLog{}}
	commitHorizonEvent(ctx, t, rig.database)
	rig.horizon = NewHorizon(rig.database.Pool)
	rig.horizon.stallAfter, rig.horizon.warnEvery = 0, 0
	rig.horizon.logger = slog.New(slog.NewJSONHandler(rig.logged, nil))
	return rig
}

func (r stallRig) wantWarning(ctx context.Context, t *testing.T, want map[string]any) {
	t.Helper()
	var newest string
	var lacks []string
	for range 20 {
		seen := strings.Count(r.logged.String(), StallWarning)
		testwait.Until(t, "one more stall warning", func() (int, bool) {
			if _, err := r.horizon.Safe(ctx); err != nil {
				t.Fatalf("Safe: %v", err)
			}
			got := strings.Count(r.logged.String(), StallWarning)
			return got, got > seen
		})
		lines := strings.Split(strings.TrimSpace(r.logged.Lines(StallWarning)), "\n")
		newest = lines[len(lines)-1]
		var decoded map[string]any
		if err := json.Unmarshal([]byte(newest), &decoded); err != nil {
			t.Fatalf("decode the stall warning %s: %v", newest, err)
		}
		lacks = nil
		for field, value := range want {
			if got := warningField(decoded, field); got != warned(value) {
				lacks = append(lacks, fmt.Sprintf("%s=%v, want %v", field, got, warned(value)))
			}
		}
		if len(lacks) == 0 {
			t.Log(newest)
			return
		}
	}
	slices.Sort(lacks)
	t.Fatalf("20 stall warnings lack what holds the log back; the newest says\n%s\nin %s", strings.Join(lacks, "\n"), newest)
}

func warningField(decoded map[string]any, field string) any {
	var value any = decoded
	for name := range strings.SplitSeq(field, ".") {
		group, isGroup := value.(map[string]any)
		if !isGroup {
			return nil
		}
		value = group[name]
	}
	if text, isText := value.(string); isText {
		if at, err := time.Parse(time.RFC3339Nano, text); err == nil {
			return warned(at)
		}
	}
	return value
}

func warned(value any) any {
	switch value := value.(type) {
	case time.Time:
		return value.UTC().Format(time.RFC3339Nano)
	case uint32:
		return float64(value)
	}
	return value
}

func (r stallRig) activity(ctx context.Context, t *testing.T, pid uint32) (began, queried, changed time.Time) {
	t.Helper()
	if err := r.database.Pool.QueryRow(ctx, `select xact_start, query_start, state_change from pg_stat_activity where pid = $1`, pid).
		Scan(&began, &queried, &changed); err != nil {
		t.Fatalf("read what backend %d does: %v", pid, err)
	}
	return began, queried, changed
}

func (r stallRig) unboundedWriter(ctx context.Context, t *testing.T) pgx.Tx {
	t.Helper()
	writer, _ := openEventWriter(ctx, t, r.database)
	if _, err := writer.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		t.Fatalf("lift the writer's statement timeout: %v", err)
	}
	insertHorizonEvent(ctx, t, writer)
	return writer
}

func (r stallRig) busyWriter(ctx context.Context, t *testing.T, statement, does string) uint32 {
	t.Helper()
	writer := r.unboundedWriter(ctx, t)
	pid := writer.Conn().PgConn().PID()
	ended := make(chan error, 1)
	go func() {
		_, err := writer.Exec(context.Background(), statement)
		ended <- err
	}()
	t.Cleanup(func() {
		if _, err := r.database.Pool.Exec(context.Background(), `select pg_cancel_backend($1)`, pid); err != nil {
			t.Errorf("cancel the writer's statement: %v", err)
		}
		testwait.Receive(t, "the writer's statement to end", ended)
	})
	testwait.Until(t, "the writer to be busy with "+statement, func() (string, bool) {
		var doing string
		var busy bool
		if err := r.database.Pool.QueryRow(ctx, `
			select concat_ws(' ', state, wait_event, query), query = $2 and state = 'active' and coalesce(wait_event, '') = $3
			from pg_stat_activity where pid = $1`, pid, statement, does).Scan(&doing, &busy); err != nil {
			t.Fatalf("read what the writer does: %v", err)
		}
		return doing, busy
	})
	return pid
}

func TestHorizonStallWarningNamesTheLockAndTheBackendThatBlocksTheHolder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := newStallRig(ctx, t)
	rig.horizon.Named("block_index")
	if _, err := rig.database.Pool.Exec(ctx, `create table contended (id int)`); err != nil {
		t.Fatalf("create the table two transactions lock: %v", err)
	}
	holder := rig.unboundedWriter(ctx, t)
	blocker, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that blocks: %v", err)
	}
	t.Cleanup(func() { _ = blocker.Rollback(context.Background()) })
	if _, err := blocker.Exec(ctx, `lock table contended in access exclusive mode`); err != nil {
		t.Fatalf("take the lock that blocks: %v", err)
	}
	holderPID, blockerPID := holder.Conn().PgConn().PID(), blocker.Conn().PgConn().PID()
	answered := make(chan error, 1)
	go func() {
		_, err := holder.Exec(context.Background(), `lock table contended in access share mode`)
		answered <- err
	}()
	early := false
	defer func() {
		_ = blocker.Rollback(context.Background())
		if !early {
			testwait.Receive(t, "the holder to take the lock", answered)
		}
	}()
	if err, early = storetest.WaitForQueuedBehind(t, blocker, holderPID, answered); early {
		t.Fatalf("the holder did not wait for the lock: %v", err)
	}
	const statement = `select 'the last statement of the backend that blocks'`
	if _, err := blocker.Exec(ctx, statement); err != nil {
		t.Fatalf("give the backend that blocks a statement: %v", err)
	}
	began, queried, changed := rig.activity(ctx, t, holderPID)
	blockerBegan, _, _ := rig.activity(ctx, t, blockerPID)
	rig.wantWarning(ctx, t, map[string]any{
		"horizon": "block_index", "pid": holderPID, "xact_start": began, "query_start": queried, "state_change": changed,
		"wait_event_type": "Lock", "wait_event": "relation", "waits_for": nil,
		"blocked_by.1.pid": blockerPID, "blocked_by.1.state": "idle in transaction", "blocked_by.1.xact_start": blockerBegan,
		"blocked_by.1.query": statement, "blocked_by.2": nil,
	})
}

func TestHorizonStallWarningSaysThatNoBackendBlocksTheHolder(t *testing.T) {
	t.Parallel()
	t.Run("asleep", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		rig := newStallRig(ctx, t)
		pid := rig.busyWriter(ctx, t, `select pg_sleep(3600)`, "PgSleep")
		_, queried, changed := rig.activity(ctx, t, pid)
		rig.wantWarning(ctx, t, map[string]any{
			"horizon": "events", "pid": pid, "query_start": queried, "state_change": changed,
			"wait_event_type": "Timeout", "wait_event": "PgSleep", "waits_for": nil, "blocked_by": "no backend",
		})
	})
	t.Run("waiting for its client", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		rig := newStallRig(ctx, t)
		holder, _ := openEventWriter(ctx, t, rig.database)
		insertHorizonEvent(ctx, t, holder)
		rig.wantWarning(ctx, t, map[string]any{
			"pid": holder.Conn().PgConn().PID(), "state": "idle in transaction",
			"wait_event_type": "Client", "wait_event": "ClientRead", "waits_for": nil, "blocked_by": "no backend",
		})
	})
	t.Run("prepared", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		rig := newStallRig(ctx, t)
		writer, xid := openEventWriter(ctx, t, rig.database)
		if _, err := writer.Exec(ctx, `lock table events in row exclusive mode`); err != nil {
			t.Fatalf("take the lock of an event writer: %v", err)
		}
		gid := fmt.Sprintf("horizon-stall-%d", xid)
		if _, err := writer.Exec(ctx, "prepare transaction '"+gid+"'"); err != nil {
			t.Fatalf("prepare the event writer: %v", err)
		}
		t.Cleanup(func() { _, _ = rig.database.Pool.Exec(context.Background(), "rollback prepared '"+gid+"'") })
		rig.wantWarning(ctx, t, map[string]any{
			"holder": "prepared", "pid": uint32(0), "waits_for": "commit prepared or rollback prepared",
			"wait_event_type": nil, "query_start": nil, "blocked_by": nil,
		})
	})
}

func TestHorizonStallWarningSaysThatARunningHolderWaitsForNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := newStallRig(ctx, t)
	pid := rig.busyWriter(ctx, t, `do $$ begin loop end loop; end $$`, "")
	_, queried, _ := rig.activity(ctx, t, pid)
	rig.wantWarning(ctx, t, map[string]any{
		"holder": "backend", "pid": pid, "state": "active", "query_start": queried,
		"waits_for": "nothing", "wait_event_type": nil, "wait_event": nil, "blocked_by": nil,
	})
}

func TestHorizonStallWarningNamesTheWriterThatBeganFirst(t *testing.T) {
	t.Parallel()
	for _, dated := range []bool{true, false} {
		t.Run(fmt.Sprintf("older has a transaction id=%t", dated), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			rig := newStallRig(ctx, t)
			write := func(dated bool) uint32 {
				if !dated {
					return lockEventsWithNoTransactionID(ctx, t, rig.database, "row exclusive").Conn().PgConn().PID()
				}
				writer, _ := openEventWriter(ctx, t, rig.database)
				insertHorizonEvent(ctx, t, writer)
				return writer.Conn().PgConn().PID()
			}
			older := write(dated)
			write(!dated)
			began, _, _ := rig.activity(ctx, t, older)
			rig.wantWarning(ctx, t, map[string]any{"pid": older, "xact_start": began})
		})
	}
}

func waitForStallWarnings(t *testing.T, logged *storetest.LockedLog, want int) int {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d stall warnings in the log", want), func() (int, bool) {
		got := strings.Count(logged.String(), StallWarning)
		return got, got >= want
	})
}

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

func openEventWriter(ctx context.Context, t *testing.T, database *store.Store) (pgx.Tx, uint64) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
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

func commitHorizonEvent(ctx context.Context, t *testing.T, database *store.Store) int64 {
	t.Helper()
	tx, _ := openEventWriter(ctx, t, database)
	id := insertHorizonEvent(ctx, t, tx)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit event: %v", err)
	}
	return id
}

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

func resetEventLog(ctx context.Context, t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(ctx, `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
}

type scriptedHorizonDB struct {
	script    []scriptedObservation
	holder    func(dest ...any) error
	acquiring func(ctx context.Context) error
	observed  func()
}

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
	if id := insertHorizonEvent(ctx, t, holder); id <= mark.Newest {
		t.Fatalf("the holder's insert drew id %d, not above the mark's newest %d", id, mark.Newest)
	}
}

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

func isPersistBatch(batch *pgx.Batch) bool {
	return len(batch.QueuedQueries) == 1 && batch.QueuedQueries[0].SQL == persistHorizonSQL
}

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

type scriptHoldingPersistDB struct {
	*scriptedHorizonDB
	entered, release chan struct{}
	persistErr       error
}

func (db *scriptHoldingPersistDB) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	close(db.entered)
	<-db.release
	return &scriptedResults{err: db.persistErr}
}

type persistHeldHorizon struct {
	horizon        *Horizon
	db             *scriptHoldingPersistDB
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
		horizon: horizon, db: db, fake: fake, persistEntered: db.entered, awaited: make(chan struct{}, 1),
		releasePersist: sync.OnceFunc(func() { close(db.release) }),
	}
	t.Cleanup(rig.releasePersist)
	horizon.beforeOwnRunAwaited = func() { rig.awaited <- struct{}{} }
	return rig
}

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

type overdueStarter struct {
	persistHeldHorizon
	answers chan observeAnswer
	release func()
}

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

func (rig overdueStarter) waitsForTheRun(t *testing.T, answer string) {
	t.Helper()
	waitsForItsRun(t, rig.persistHeldHorizon, rig.answers, func(got observeAnswer) string {
		return fmt.Sprintf("observation %d (%v), %s,", got.number, got.err, answer)
	}, "the caller that started observation 1")
}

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
	horizon.stallAfter = 24 * time.Hour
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
	holdTransactionIDWithoutAnEvent(ctx, t, database)
	id := commitHorizonEvent(ctx, t, database)
	if safe := safeAfterTwoObservations(ctx, t, NewHorizon(database.Pool)); safe != id {
		t.Fatalf("Safe with another database's event write open = %d; want the committed id %d", safe, id)
	}
}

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

const oldestEventWriterSelect = `
	select (` + oldestWriter + `)::text from writers
`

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

func TestAPreparedTransactionThatWritesNoEventHoldsNoHorizon(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	prepared, xid := openEventWriter(ctx, t, database)
	gid := fmt.Sprintf("horizon-no-event-%d", xid)
	if _, err := prepared.Exec(ctx, `create table no_event_prepared (id int)`); err != nil {
		t.Fatal(err)
	}
	if _, err := prepared.Exec(ctx, "prepare transaction '"+gid+"'"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = database.Pool.Exec(context.Background(), "rollback prepared '"+gid+"'") })
	id := commitHorizonEvent(ctx, t, database)
	writer, _ := openEventWriter(ctx, t, database)
	if _, err := writer.Exec(ctx, `set local application_name = 'actual-event-writer'`); err != nil {
		t.Fatal(err)
	}
	open := insertHorizonEvent(ctx, t, writer)
	var kind, application string
	if err := database.Pool.QueryRow(ctx, `select kind, application_name from (`+StallHolderSQL+`) holder`).Scan(&kind, &application); err != nil {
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
