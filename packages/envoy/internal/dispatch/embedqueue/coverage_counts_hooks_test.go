//go:build testhooks

package embedqueue

import (
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestTheFillBacksOffExponentiallyWithFullJitter holds R7o: with the backoff's random source
// injected and every fill made to fail before its first statement (FailCoverageFillsForTest), the
// loop logs each failure at ERROR and waits after it the injected fraction of its bound, the first
// bound 10 s and each later one twice the one before up to 10 minutes, never past them; no fold
// runs while no fill has ended.
//
//nolint:paralleltest // it makes every fill fail (FailCoverageFillsForTest, a count the whole process reads) and swaps the default logger (logtest.SetDefault).
func TestTheFillBacksOffExponentiallyWithFullJitter(t *testing.T) {
	database := storetest.Open(t)
	FailCoverageFillsForTest(1000)
	t.Cleanup(func() { FailCoverageFillsForTest(0) })
	drawn := []float64{0.5, 0.1, 0.999999, 0.75, 1e-9, 0.3}
	fake := clocktest.New(time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC))
	statements := &clockedStatements{clock: fake}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, statements, nil)}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	waits := runCountsUntilStopped(t, CountsDeps{Store: traced, backoffRandom: fractions(drawn...)}, fake,
		func(index int) bool { return index == 12 })

	if len(waits) != 13 {
		t.Fatalf("the loop waited %d times, want 13", len(waits))
	}
	requireBackoffWaits(t, waits, drawn)
	failed := passRecords(records, slog.LevelError, fillFailedLine)
	if len(failed) != len(waits) {
		t.Errorf("the loop logged %d failed fills, want one before each of its %d waits", len(failed), len(waits))
	}
	for _, record := range failed {
		if logged, _ := attrsOf(record)["error"].Any().(error); !errors.Is(logged, errFillMadeToFail) {
			t.Errorf("a failed fill's line logs %v, want the fill made to fail", logged)
		}
	}
	if folds := statements.of(foldDeltas); len(folds) != 0 {
		t.Errorf("the loop folded %d times while no fill had ended", len(folds))
	}
}
