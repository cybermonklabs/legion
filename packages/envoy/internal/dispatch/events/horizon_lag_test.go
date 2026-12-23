package events

import (
	"context"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/logtest"
)

// TestHorizonLagMeasurementShowsAHeldWritersLag checks what an observation logs as the horizon's
// lag behind the head (LagMeasurement). The Horizon runs on a fake clock set an hour past the wall
// clock, so the event at the horizon is an hour old by it: a measurement that reported that event's
// age, rather than how long the horizon has been held, would read about 3,600,000 ms where the true
// lag is zero. With no writer held, lag_ids and lag_ms are zero. A writer holding a lower event id
// open while a higher one commits makes lag_ids positive; the first observation that sees it is
// itself the oldest unproven one, so its lag_ms is zero, and an observation one fake second later,
// the writer still open, reads lag_ms 1000 exactly. Once the writer ends both return to zero. Each
// observation runs on the test's goroutine (observe runs the flight it starts), so its line is in
// the log when Safe returns.
func TestHorizonLagMeasurementShowsAHeldWritersLag(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	commitHorizonEvent(ctx, t, database)

	logged := &logtest.Buffer{}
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

// TestHorizonLagMeasurementIsLoggedAtMostOnceASecond checks horizonLagEvery: observations at one
// fake moment, and one 999 ms later, log one line between them; the observation a full second after
// the first logs the second. Without the limit each of the four would log.
func TestHorizonLagMeasurementIsLoggedAtMostOnceASecond(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	commitHorizonEvent(ctx, t, database)

	logged := &logtest.Buffer{}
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

// newestLag returns the lag_ids and lag_ms of the newest LagMeasurement line in logged, and fails
// the test when there is none.
func newestLag(t *testing.T, logged *logtest.Buffer) (ids, ms int64) {
	t.Helper()
	var last string
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if strings.Contains(line, LagMeasurement) {
			last = line
		}
	}
	idsMatch, msMatch := lagIDsField.FindStringSubmatch(last), lagMsField.FindStringSubmatch(last)
	if idsMatch == nil || msMatch == nil {
		t.Fatalf("no lag line with lag_ids and lag_ms in the log:\n%s", logged.String())
	}
	ids, _ = strconv.ParseInt(idsMatch[1], 10, 64)
	ms, _ = strconv.ParseInt(msMatch[1], 10, 64)
	return ids, ms
}
