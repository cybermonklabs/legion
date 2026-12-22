package redeliver_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// sweepCount is the sweeps counter's count of one result (redeliver.SweepsMetric), as the registry
// writes it for a scrape. A result the counter has no series for fails the test: every result is
// declared at the counter's start, so a missing series is the counter not registered.
func (h *harness) sweepCount(result string) int64 {
	h.t.Helper()
	prefix := fmt.Sprintf("%s{result=%q} ", redeliver.SweepsMetric, result)
	for _, line := range strings.Split(string(h.registry.Text(redeliver.SweepsMetric)), "\n") {
		if value, found := strings.CutPrefix(line, prefix); found {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				h.t.Fatalf("the sweeps counter's sample %q holds no count: %v", line, err)
			}
			return count
		}
	}
	h.t.Fatalf("the sweeps counter has no series for %q; it holds:\n%s", result, h.registry.Text(redeliver.SweepsMetric))
	return 0
}

// The sweeps counter is the only series that says the sweep is alive: a listener whose sweep fails
// every run asks GitHub for nothing and loses every delivery it does not reach inside GitHub's 72
// hours, and its requests counter stays where it was rather than showing anything. So the counter
// holds all three results from the start, counts a sweep that read its whole listing as complete,
// one its decision cap cut short as cut_short, and one that could not open its bucket as failed.
// Fails if a result is uncounted or counted as another, which would leave an alert on complete
// either silent through an outage or firing through healthy sweeps.
func TestEachSweepCountsUnderItsResult(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, result := range []string{"complete", "cut_short", "failed"} {
		if count := h.sweepCount(result); count != 0 {
			t.Fatalf("before any sweep, %q counts %d, want 0 from the counter's start", result, count)
		}
	}

	h.fail("guid-complete", http.StatusInternalServerError, time.Second)
	sweeper := h.sweeper()
	sweeper.SweepAndReport(context.Background())
	if got, cut := h.sweepCount("complete"), h.sweepCount("cut_short"); got != 1 || cut != 0 {
		t.Fatalf("a sweep that read its whole listing counted complete=%d cut_short=%d, want 1 and 0", got, cut)
	}

	h.webhook.Limit(http.MethodGet, http.StatusForbidden, nil)
	limited := h.sweeper()
	limited.SweepAndReport(context.Background())
	if got := h.sweepCount("cut_short"); got != 1 {
		t.Fatalf("a sweep a rate limit cut short counted cut_short=%d, want 1", got)
	}

	shut := h.sweeper()
	shut.Open = func(context.Context) (bus.KeyValue, error) {
		return bus.KeyValue{}, errors.New("NATS is not connected")
	}
	shut.SweepAndReport(context.Background())
	if got := h.sweepCount("failed"); got != 1 {
		t.Fatalf("a sweep that could not open its bucket counted failed=%d, want 1", got)
	}
	if got := h.sweepCount("complete"); got != 1 {
		t.Fatalf("the failed sweep moved complete to %d, want it left at 1", got)
	}
}

// sweepLine is the one summary line (`webhook redelivery sweep`) logged after mark
// (logtest.Buffer.Len), failing the test when there is not exactly one.
func (h *harness) sweepLine(what string, mark int) string {
	h.t.Helper()
	var lines []string
	for line := range strings.Lines(h.logs.String()[mark:]) {
		if strings.Contains(line, `msg="webhook redelivery sweep"`) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		h.t.Fatalf("%s logged %d summary lines, want one:\n%s", what, len(lines), h.logs.String()[mark:])
	}
	return lines[0]
}

// A sweep the gate stops (Sweeper.Gate) asks GitHub nothing, and no later sweep asks anything
// either until a Dispatch of this release holds the lease of the sweep an earlier Dispatch ran: it
// is not a listing a later sweep takes up, as a cut_short sweep is. So it counts under a result of
// its own, gated, declared at 0 with the others (checkpoint gated-declared, gated-counted), and its
// summary line says gated=true and since when; once the sweeps have found the gate closed for more
// than five minutes, from the first of them on the sweeper's clock, that line is a WARN. Here one
// sweeper that waits for the gate sweeps with no gate written, two minutes later, and five minutes
// and a second after the first (checkpoint gated-warns); then with the gate open (checkpoint
// gate-open-sweeps), and once more after the gate closes, the first sweep of a new run of them
// (checkpoint gated-run-restarts).
func TestASweepTheGateStopsCountsAsGated(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if count := h.sweepCount("gated"); count != 0 {
		t.Fatalf("checkpoint gated-declared: before any sweep, gated counts %d, want 0 from the counter's start", count)
	}
	h.fail("guid-behind-the-gate", http.StatusServiceUnavailable, time.Second)
	sweeper := h.sweeper()
	sweeper.Gate = true
	first := h.clock.Now()
	for i, after := range []time.Duration{0, 2 * time.Minute, 5*time.Minute + time.Second} {
		h.clock.Set(first.Add(after))
		mark := h.logs.Len()
		sweeper.SweepAndReport(context.Background())
		if gated, cut := h.sweepCount("gated"), h.sweepCount("cut_short"); gated != int64(i+1) || cut != 0 {
			t.Fatalf("checkpoint gated-counted: %d sweeps the gate stopped counted gated=%d cut_short=%d, want %d and 0", i+1, gated, cut, i+1)
		}
		line := h.sweepLine(fmt.Sprintf("the sweep %s after the first the gate stopped", after), mark)
		level := "level=INFO"
		if after > 5*time.Minute {
			level = "level=WARN"
		}
		if !strings.Contains(line, level) || !strings.Contains(line, " gated=true") || !strings.Contains(line, "gated_since="+first.Format(time.RFC3339)) {
			t.Fatalf("checkpoint gated-warns: the sweep %s after the first the gate stopped logged %q, want %s with gated=true gated_since=%s", after, line, level, first.Format(time.RFC3339))
		}
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("the sweeps the gate stopped asked GitHub to redeliver %v, want nothing", got)
	}

	open := h.writeGate(h.clock.Now().Add(time.Hour), 0)
	mark := h.logs.Len()
	sweeper.SweepAndReport(context.Background())
	if line := h.sweepLine("the sweep with the gate open", mark); h.sweepCount("gated") != 3 || h.sweepCount("complete") != 1 || strings.Contains(line, "gated") || !strings.Contains(line, "level=INFO") {
		t.Fatalf("checkpoint gate-open-sweeps: the sweep with the gate open counted gated=%d complete=%d and logged %q, want 3, 1 and an INFO line with no gated", h.sweepCount("gated"), h.sweepCount("complete"), line)
	}

	h.writeGate(time.Time{}, open)
	h.clock.Advance(redeliver.Interval)
	again := h.clock.Now()
	mark = h.logs.Len()
	sweeper.SweepAndReport(context.Background())
	if line := h.sweepLine("the sweep after the gate closed again", mark); h.sweepCount("gated") != 4 || !strings.Contains(line, "level=INFO") || !strings.Contains(line, "gated_since="+again.Format(time.RFC3339)) {
		t.Fatalf("checkpoint gated-run-restarts: the sweep after the gate closed again counted gated=%d and logged %q, want 4 and an INFO line with gated_since=%s", h.sweepCount("gated"), line, again.Format(time.RFC3339))
	}
}
