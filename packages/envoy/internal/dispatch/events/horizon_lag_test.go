package events

import (
	"context"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestHorizonLagMeasurementShowsAHeldWritersLag checks that an observation logs the horizon's lag
// behind the head (LagMeasurement), that a writer holding a lower event id open while a higher one
// commits makes the lag positive, and that once that writer ends the next measurement returns the
// lag to zero. The positive case is the control: without a held writer the lag is zero, so a line
// showing a positive lag_ids can come only from the open writer that holds the horizon back.
func TestHorizonLagMeasurementShowsAHeldWritersLag(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	// A base committed event gives the horizon a safe point with a created_at. The sleep makes that
	// event measurably old, so a measurement that reported the event's age rather than the lag
	// would show a non-zero lag_ms here, where the true lag is zero.
	commitHorizonEvent(ctx, t, database)
	time.Sleep(60 * time.Millisecond)

	logged := &storetest.LockedLog{}
	horizon := NewHorizon(database.Pool)
	horizon.logger = slog.New(slog.NewTextHandler(logged, nil))

	// Negative control: with no writer holding a lower id open, the horizon catches up to the head,
	// so the measurement reports lag_ids=0 and, though the event at the horizon is 60 ms old,
	// lag_ms=0.
	if _, err := horizon.Safe(ctx); err != nil {
		t.Fatalf("Safe: %v", err)
	}
	if ids, ms := waitForLagMeasurement(t, logged, 1); ids != 0 || ms != 0 {
		t.Fatalf("with no writer held and a 60 ms-old event at the horizon, lag_ids=%d lag_ms=%d, want 0 and 0:\n%s", ids, ms, logged.String())
	}

	// A writer takes a lower event id and holds it open; a separate transaction then commits a
	// higher id. The committed id is visible as the head, but the horizon cannot pass the held one.
	holder, _ := openEventWriter(ctx, t, database)
	held := insertHorizonEvent(ctx, t, holder)
	head := commitHorizonEvent(ctx, t, database)
	if head <= held {
		t.Fatalf("the committed id %d is not above the held id %d", head, held)
	}

	// The first observation while the writer is held enters the gap into the pending list, so its
	// own lag is still near zero. A second observation 60 ms later, with the writer still open,
	// finds that pending observation and reports how long the horizon has been held: a lag_ms above
	// zero that grows with the wait, not with the age of any event.
	forceNextLag(horizon)
	if _, err := horizon.Safe(ctx); err != nil {
		t.Fatalf("Safe while a writer is held: %v", err)
	}
	waitForLagMeasurement(t, logged, 2)
	time.Sleep(60 * time.Millisecond)
	forceNextLag(horizon)
	if _, err := horizon.Safe(ctx); err != nil {
		t.Fatalf("second Safe while a writer is held: %v", err)
	}
	ids, ms := waitForLagMeasurement(t, logged, 3)
	if ids <= 0 || ms <= 0 {
		t.Fatalf("with a writer holding id %d open and the head at %d, lag_ids=%d lag_ms=%d, want both positive:\n%s",
			held, head, ids, ms, logged.String())
	}
	t.Logf("held writer lag: lag_ids=%d lag_ms=%d (held=%d head=%d)", ids, ms, held, head)

	// The writer ends; the horizon advances to the head, and the next measurement returns to zero.
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("end the held writer: %v", err)
	}
	forceNextLag(horizon)
	if _, err := horizon.Safe(ctx); err != nil {
		t.Fatalf("Safe after the writer ends: %v", err)
	}
	if ids, ms := waitForLagMeasurement(t, logged, 4); ids != 0 || ms != 0 {
		t.Fatalf("after the writer ends, lag_ids=%d lag_ms=%d, want 0 and 0:\n%s", ids, ms, logged.String())
	}
}

// forceNextLag clears the rate-limit mark (same-package access) so the next observation logs its
// lag whatever the wall clock did since the last.
func forceNextLag(horizon *Horizon) {
	horizon.mu.Lock()
	horizon.lagLoggedAt = time.Time{}
	horizon.mu.Unlock()
}

var lagLine = regexp.MustCompile(`lag_ids=(-?\d+).*?lag_ms=(-?\d+)|lag_ms=(-?\d+).*?lag_ids=(-?\d+)`)

// waitForLagMeasurement waits for logged to hold at least want LagMeasurement lines and returns the
// lag_ids and lag_ms of the newest one.
func waitForLagMeasurement(t *testing.T, logged *storetest.LockedLog, want int) (ids, ms int64) {
	t.Helper()
	testwait.Until(t, strconv.Itoa(want)+" horizon lag measurements in the log", func() (int, bool) {
		got := strings.Count(logged.String(), LagMeasurement)
		return got, got >= want
	})
	var last string
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if strings.Contains(line, LagMeasurement) {
			last = line
		}
	}
	m := lagLine.FindStringSubmatch(last)
	if m == nil {
		t.Fatalf("no lag_ids/lag_ms in %q", last)
	}
	parse := func(s string) int64 { v, _ := strconv.ParseInt(s, 10, 64); return v }
	if m[1] != "" {
		return parse(m[1]), parse(m[2])
	}
	return parse(m[4]), parse(m[3])
}
