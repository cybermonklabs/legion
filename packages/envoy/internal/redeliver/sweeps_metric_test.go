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
