package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestHorizonLagMeasurementShowsAHeldWritersLag(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	commitHorizonEvent(ctx, t, database)

	logged := &storetest.LockedLog{}
	horizon := NewHorizon(database.Pool)
	fake := clocktest.New(time.Now().Add(time.Hour))
	horizon.clock = fake
	horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
	observe := func(what string) (ids, ms int64) {
		t.Helper()
		if _, err := horizon.Safe(ctx); err != nil {
			t.Fatalf("Safe (%s): %v", what, err)
		}
		return newestLag(t, logged)
	}

	if ids, ms := observe("no writer held"); ids != 0 || ms != 0 {
		t.Fatalf("with no writer held and an hour-old event at the horizon, lag_ids=%d lag_ms=%d, want 0 and 0:\n%s", ids, ms, logged.String())
	}

	holder, _ := openEventWriter(ctx, t, database)
	held := insertHorizonEvent(ctx, t, holder)
	head := commitHorizonEvent(ctx, t, database)
	if head <= held {
		t.Fatalf("the committed id %d is not above the held id %d", head, held)
	}
	fake.Advance(time.Second)
	if ids, ms := observe("the first observation of the held writer"); ids <= 0 || ms != 0 {
		t.Fatalf("the first observation with id %d held open and the head at %d read lag_ids=%d lag_ms=%d, want a positive lag_ids and lag_ms 0:\n%s",
			held, head, ids, ms, logged.String())
	}
	fake.Advance(time.Second)
	ids, ms := observe("one second into the held writer")
	if ids <= 0 || ms != 1000 {
		t.Fatalf("one fake second after the horizon was first held, lag_ids=%d lag_ms=%d, want a positive lag_ids and lag_ms 1000:\n%s",
			ids, ms, logged.String())
	}
	t.Logf("held writer lag: lag_ids=%d lag_ms=%d (held=%d head=%d)", ids, ms, held, head)

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("end the held writer: %v", err)
	}
	fake.Advance(time.Second)
	if ids, ms := observe("after the writer ends"); ids != 0 || ms != 0 {
		t.Fatalf("after the writer ends, lag_ids=%d lag_ms=%d, want 0 and 0:\n%s", ids, ms, logged.String())
	}
}

func TestHorizonLagMeasurementIsLoggedAtMostOnceASecond(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	commitHorizonEvent(ctx, t, database)

	logged := &storetest.LockedLog{}
	horizon := NewHorizon(database.Pool)
	fake := clocktest.New(time.Now())
	horizon.clock = fake
	horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
	for step, move := range []time.Duration{0, 0, 999 * time.Millisecond, time.Millisecond} {
		fake.Advance(move)
		if _, err := horizon.Safe(ctx); err != nil {
			t.Fatalf("Safe at step %d: %v", step+1, err)
		}
	}
	if got := strings.Count(logged.String(), LagMeasurement); got != 2 {
		t.Fatalf("four observations at +0, +0, +999 ms and +1 s logged %d lag lines, want 2:\n%s", got, logged.String())
	}
}

var (
	lagIDsField = regexp.MustCompile(`\blag_ids=(-?\d+)`)
	lagMsField  = regexp.MustCompile(`\blag_ms=(-?\d+)`)
)

func newestLag(t *testing.T, logged *storetest.LockedLog) (ids, ms int64) {
	t.Helper()
	var last string
	if lines := lagLines(logged, "events"); len(lines) > 0 {
		last = lines[len(lines)-1]
	}
	idsMatch, msMatch := lagIDsField.FindStringSubmatch(last), lagMsField.FindStringSubmatch(last)
	if idsMatch == nil || msMatch == nil {
		t.Fatalf("no lag line with lag_ids and lag_ms in the log:\n%s", logged.String())
	}
	ids, _ = strconv.ParseInt(idsMatch[1], 10, 64)
	ms, _ = strconv.ParseInt(msMatch[1], 10, 64)
	return ids, ms
}

func lagLines(logged *storetest.LockedLog, horizon string) []string {
	return slices.DeleteFunc(strings.Split(logged.Lines(LagMeasurement), "\n"), func(line string) bool {
		return !strings.Contains(line+" ", " horizon="+horizon+" ")
	})
}

func wantLongest(t *testing.T, line string, acquire, observe, persist time.Duration) {
	t.Helper()
	want := fmt.Sprintf(" acquire_max_ms=%d observe_max_ms=%d persist_max_ms=%d", acquire.Milliseconds(), observe.Milliseconds(), persist.Milliseconds())
	if !strings.HasSuffix(line, want) {
		t.Errorf("the lag line is %q, want it to end%s", line, want)
	}
}

func takes(fake *clocktest.Fake, spans ...time.Duration) func() {
	return func() {
		if len(spans) > 0 {
			fake.Advance(spans[0])
			spans = spans[1:]
		}
	}
}

func TestHorizonLagLineCountsTheCallsOfObservationsThatFailed(t *testing.T) {
	t.Parallel()
	refused := errors.New("connection refused")
	seen := scriptedObservation{newest: 8, newestAt: horizonTestStart, xid: 101, selfProves: true}
	for _, tc := range []struct {
		name             string
		script           []scriptedObservation
		acquires, takes  []time.Duration
		connect          func(ctx context.Context, leave func()) error
		acquire, observe time.Duration
	}{
		{
			name:     "in their statements",
			script:   []scriptedObservation{{err: refused}, {err: refused}, seen},
			acquires: []time.Duration{time.Second, 2 * time.Second},
			takes:    []time.Duration{4 * time.Second, 3 * time.Second},
			connect:  func(context.Context, func()) error { return nil },
			acquire:  2 * time.Second, observe: 4 * time.Second,
		},
		{
			name:     "to get a connection",
			script:   []scriptedObservation{seen},
			acquires: []time.Duration{6 * time.Second, time.Second},
			connect:  func(context.Context, func()) error { return refused },
			acquire:  6 * time.Second,
		},
		{
			name:     "as their starter left before they had a connection",
			script:   []scriptedObservation{seen},
			acquires: []time.Duration{3 * time.Second},
			connect:  func(ctx context.Context, leave func()) error { leave(); return ctx.Err() },
			acquire:  3 * time.Second,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(horizonTestStart)
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			acquiring := takes(fake, tc.acquires...)
			db := &scriptedHorizonDB{script: tc.script, observed: takes(fake, tc.takes...)}
			db.acquiring = func(ctx context.Context) error {
				acquiring()
				return tc.connect(ctx, leave)
			}
			horizon := NewHorizon(db)
			horizon.clock = fake
			logged := &storetest.LockedLog{}
			horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
			for number := range tc.acquires {
				if _, err := horizon.Safe(ctx); err == nil {
					t.Fatalf("observation %d did not fail", number+1)
				}
			}
			waitForNoObservation(t, horizon)
			db.acquiring = nil
			if _, err := horizon.Safe(t.Context()); err != nil {
				t.Fatalf("the observation after those that failed: %v", err)
			}
			lines := lagLines(logged, "events")
			if len(lines) != 1 {
				t.Fatalf("one observation that succeeded logged %d lag lines, want 1:\n%s", len(lines), logged.String())
			}
			wantLongest(t, lines[0], tc.acquire, tc.observe, 0)
		})
	}
}

func TestHorizonLagLineCountsTheObservationsBetweenTwoLines(t *testing.T) {
	t.Parallel()
	const longer = 7 * horizonLagEvery / 10
	seen := scriptedObservation{newest: 8, newestAt: horizonTestStart, xid: 101, selfProves: true}
	fake := clocktest.New(horizonTestStart)
	horizon := NewHorizon(&scriptedHorizonDB{script: []scriptedObservation{seen, seen, seen}, observed: takes(fake, 0, longer, horizonLagEvery-longer)})
	horizon.clock = fake
	logged := &storetest.LockedLog{}
	horizon.logger = slog.New(slog.NewTextHandler(logged, nil))
	for number := range 3 {
		if _, err := horizon.Safe(t.Context()); err != nil {
			t.Fatalf("observation %d: %v", number+1, err)
		}
	}
	lines := lagLines(logged, "events")
	if len(lines) != 2 {
		t.Fatalf("observations that ended at +0, +%s and +%s logged %d lag lines, want 2:\n%s", longer, horizonLagEvery, len(lines), logged.String())
	}
	wantLongest(t, lines[1], 0, longer, 0)
}

func waitForNoObservation(t *testing.T, horizon *Horizon) {
	t.Helper()
	testwait.Until(t, "the observation in flight to end", func() (uint64, bool) {
		inFlight, _, _, _ := flightState(horizon)
		return inFlight, inFlight == 0
	})
}
