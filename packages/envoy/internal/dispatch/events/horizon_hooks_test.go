//go:build testhooks

package events

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
	waiting := holdFirstConnection(db)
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

func holdFirstConnection(db *scriptedHorizonDB) (waiting <-chan struct{}) {
	held := make(chan struct{})
	var acquires atomic.Int32
	db.acquiring = func(ctx context.Context) error {
		if acquires.Add(1) > 1 {
			return nil
		}
		close(held)
		<-ctx.Done()
		return ctx.Err()
	}
	return held
}

func TestHorizonAStarterThatLeftTakesNoAnswerOfAnotherCaller(t *testing.T) {
	t.Parallel()
	for range 20 { // a starter that finds both its end and its observation's end picks either
		db, _ := holdingScriptedHorizonDB(nil, scriptedObservation{newest: 8, xid: 101, selfProves: true})
		waiting, held, released := holdFirstConnection(db), make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(released) })
		t.Cleanup(release)
		var starts atomic.Int32
		horizon := newHeldHorizon(db)
		horizon.afterObservationStarted = func() {
			if starts.Add(1) == 1 {
				close(held)
				<-released
			}
		}
		leaving, leave := context.WithCancel(t.Context())
		left, other := make(chan observeAnswer, 1), make(chan observeAnswer, 1)
		go observeInto(leaving, horizon, 0, left)
		testwait.Receive(t, "the starter to have started its observation", held)
		testwait.Receive(t, "the starter's observation to wait for a connection", waiting)
		leave()
		go observeInto(t.Context(), horizon, 0, other)
		got := testwait.Receive(t, "the other caller's observe to return", other)
		release()
		if got.err != nil {
			t.Fatalf("observe of the other caller = %v, want its own observation's answer", got.err)
		}
		if got := testwait.Receive(t, "the starter's observe to return", left); !errors.Is(got.err, context.Canceled) {
			t.Fatalf("observe of a starter that left = observation %d, %v; want its own cancellation", got.number, got.err)
		}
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

func TestHorizonAnObservationOnTheDatabaseRunsPastItsCallersCancellation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	observation := storetest.NewRunningStatements(pausedObservationStatement)
	db := &pausedHorizonDB{Pool: storetest.Traced(t, database.Pool, observation, nil)}
	gate := holdObservationGate(ctx, t, database)
	db.armed.Store(true)
	horizon := newHeldHorizon(db)
	parked := make(chan struct{}, 1)
	horizon.afterObservationParked = func() { parked <- struct{}{} }
	leave := startLeaving(ctx, t, "the observe of the caller that left while its observation waited on the database", func(ctx context.Context) error {
		_, _, err := horizon.observe(ctx, 0, &ownRuns{})
		return err
	})
	awaitObservationAtGate(t, gate, observation, nil, "between its two reads")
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
	first   *horizonFlight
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
	rig.first = rig.horizon.inFlight
	rig.horizon.mu.Unlock()
	bound := horizonTestStart.Add(horizonObservationBound)
	rig.fake.AwaitArmedAt(t, "observation 1's bound", bound)
	rig.fake.Set(bound)
	testwait.Receive(t, "observation 1 to go overdue at its bound", rig.first.overdue)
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

func TestHorizonAStarterThatLeftItsOverdueObservationTakesNoNewerAnswer(t *testing.T) {
	t.Parallel()
	for range 20 { // a starter that finds its end, its observation's end and its bound picks any of them
		starting, leave := context.WithCancel(t.Context())
		rig := startOverdueStarter(starting, t,
			scriptedObservation{newest: 8, xid: 102, selfProves: true},
			scriptedObservation{newest: 9, xid: 103, selfProves: true},
		)
		newer := make(chan observeAnswer, 1)
		go observeInto(t.Context(), rig.horizon, 1, newer)
		if got := testwait.Receive(t, "the caller that needs an observation above 1 to return", newer); got.err != nil || got.number != 2 {
			t.Fatalf("observe after observation 1 = observation %d, %v; want observation 2", got.number, got.err)
		}
		rig.releasePersist()
		testwait.Receive(t, "observation 1's run to end", rig.first.finished)
		leave()
		rig.release()
		if got := testwait.Receive(t, "the caller that started observation 1 to return", rig.answers); !errors.Is(got.err, context.Canceled) {
			t.Fatalf("observe of a starter that left its overdue observation = observation %d, %v; want its own cancellation", got.number, got.err)
		}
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
		safe, proven, err := rig.horizon.AwaitWithin(ctx, wait)
		answers <- awaitedHorizon{safe: safe, proven: proven, err: err}
	}()
	testwait.Receive(t, "observation 1's run to reach its persist write", rig.persistEntered)
	endWait()
	waitsForItsRun(t, rig, answers, func(got awaitedHorizon) string {
		return fmt.Sprintf("H %d (%v)", got.safe, got.err)
	}, "the call whose bounded wait ended")
	rig.releasePersist()
	if got := testwait.Receive(t, "the call to answer once observation 1's run has ended", answers); got.err != nil || got.safe != 9 || got.proven {
		t.Fatalf("AwaitWithin = H %d, proven %t, %v; want H 9 from observation 2, as Safe answers it, not proven within the wait", got.safe, got.proven, got.err)
	}
}

func TestHorizonLagLineNamesTheLongestCallOfEachStageSinceTheLineBefore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const acquire, observe, persist = 2 * time.Second, 3 * time.Second, 5 * time.Second
	seen := scriptedObservation{newest: 8, newestAt: horizonTestStart, xid: 101, selfProves: true}
	rig := newPersistHeldHorizon(t, nil, seen, seen, seen)
	logged := &storetest.LockedLog{}
	rig.horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
	acquiring := takes(rig.fake, acquire)
	rig.db.acquiring = func(context.Context) error { acquiring(); return nil }
	rig.db.observed = takes(rig.fake, observe)
	blocks := NewHorizon(&scriptedHorizonDB{script: []scriptedObservation{seen}}).Named("block_index")
	blocks.clock, blocks.logger = rig.fake, rig.horizon.logger

	first := safeInBackground(ctx, rig.horizon)
	testwait.Receive(t, "observation 1's persist write to start", rig.persistEntered)
	rig.fake.Advance(persist)
	rig.releasePersist()
	if got := testwait.Receive(t, "the caller that started observation 1 to return", first); got.err != nil {
		t.Fatalf("observation 1: %v", got.err)
	}
	if _, err := blocks.Safe(ctx); err != nil {
		t.Fatalf("the observation of the other horizon: %v", err)
	}
	for number := 2; number <= 3; number++ {
		if _, err := rig.horizon.Safe(ctx); err != nil {
			t.Fatalf("observation %d: %v", number, err)
		}
		rig.fake.Advance(horizonLagEvery)
	}

	lines := lagLines(logged, "events")
	if len(lines) != 3 {
		t.Fatalf("three observations a second or more apart logged %d lag lines, want 3:\n%s", len(lines), logged.String())
	}
	wantLongest(t, lines[0], acquire, observe, 0)
	wantLongest(t, lines[1], 0, 0, persist)
	wantLongest(t, lines[2], 0, 0, 0)
	others := lagLines(logged, "block_index")
	if len(others) != 1 {
		t.Fatalf("the other horizon's observation logged %d lag lines, want 1:\n%s", len(others), logged.String())
	}
	wantLongest(t, others[0], 0, 0, 0)
}

func TestHorizonLagLineCountsAWriteOfTheHorizonThatFailed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const persist = 5 * time.Second
	seen := scriptedObservation{newest: 8, newestAt: horizonTestStart, xid: 101, selfProves: true}
	rig := newPersistHeldHorizon(t, nil, seen, seen)
	rig.db.persistErr = errors.New("connection refused")
	logged := &storetest.LockedLog{}
	rig.horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
	first := safeInBackground(ctx, rig.horizon)
	testwait.Receive(t, "observation 1's persist write to start", rig.persistEntered)
	rig.fake.Advance(persist)
	rig.releasePersist()
	if got := testwait.Receive(t, "the caller that started observation 1 to return", first); got.err != nil {
		t.Fatalf("observation 1: %v", got.err)
	}
	if !strings.Contains(logged.String(), "could not persist the event horizon") {
		t.Fatalf("the write of the horizon did not fail:\n%s", logged.String())
	}
	if _, err := rig.horizon.Safe(ctx); err != nil {
		t.Fatalf("observation 2: %v", err)
	}
	lines := lagLines(logged, "events")
	if len(lines) != 2 {
		t.Fatalf("two observations %s apart logged %d lag lines, want 2:\n%s", persist, len(lines), logged.String())
	}
	wantLongest(t, lines[1], 0, 0, persist)
}

func TestHorizonLagLineCountsAPassedOverObservationOnceItEnds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hung := newObservationHold()
	rig := startPassOver(ctx, t, map[int32]observationHold{1: hung}, func() {},
		scriptedObservation{newest: 8, newestAt: horizonTestStart, xid: 101, selfProves: true},
		scriptedObservation{newest: 8, newestAt: horizonTestStart, xid: 102, selfProves: true},
		scriptedObservation{newest: 8, newestAt: horizonTestStart, xid: 103, selfProves: true},
	)
	rig.passTheBound(t)
	for i := range 2 {
		if got := testwait.Receive(t, fmt.Sprintf("caller %d of 2 to return past the hung observation", i+1), rig.answers); got.err != nil {
			t.Fatalf("observe past the hung observation: %v", got.err)
		}
	}
	rig.fake.Advance(horizonLagEvery)
	close(hung.release)
	testwait.Receive(t, "the hung observation's run to end", rig.first.finished)
	if _, err := rig.horizon.Safe(ctx); err != nil {
		t.Fatalf("the observation after the hung one ended: %v", err)
	}
	var passed, lines []string
	for _, line := range lagLines(rig.logged, "events") {
		if strings.Contains(line, "passed_over=true") {
			passed = append(passed, line)
		} else {
			lines = append(lines, line)
		}
	}
	if len(passed) != 1 || len(lines) != 2 {
		t.Fatalf("a pass-over and two observations that ended a second apart logged %d and %d lag lines, want 1 and 2:\n%s", len(passed), len(lines), rig.logged.String())
	}
	wantLongest(t, passed[0], 0, 0, 0)
	wantLongest(t, lines[0], 0, 0, 0)
	wantLongest(t, lines[1], 0, horizonObservationBound+horizonLagEvery, 0)
}
