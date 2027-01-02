package redeliver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/roundtrip"
)

const (
	lateLine       = "webhook redelivery cannot bring every delivery back in time"
	unfinishedLine = "webhook redelivery has not finished a pass"
	outageSection  = "An outage nobody planned"
	finishedKey    = "finished"
	githubKeeps    = 72 * time.Hour
	repeats        = 3
)

type slowListing struct {
	redeliver.GitHub
	clock *clocktest.Fake
	takes time.Duration
}

func (g slowListing) DeliveryPage(ctx context.Context, link string) (githubapp.DeliveryPage, error) {
	g.clock.Advance(g.takes)
	return g.GitHub.DeliveryPage(ctx, link)
}

type passingClock struct{ *clocktest.Fake }

func (c passingClock) Sleep(_ context.Context, d time.Duration) error {
	c.Advance(d)
	return nil
}

func (h *harness) sweeperTaking(listing time.Duration) *redeliver.Sweeper {
	sweeper := h.sweeper()
	sweeper.GitHub = slowListing{GitHub: h.client, clock: h.clock, takes: listing}
	sweeper.Clock = passingClock{h.clock}
	sweeper.MaxRequests, sweeper.Pace = repeats, time.Second
	return sweeper
}

func (h *harness) neverAskedFor(n int) {
	h.t.Helper()
	for i := range n {
		h.due(fmt.Sprintf("guid-never-%d", i), "pull_request", http.StatusServiceUnavailable, 0, time.Hour)
	}
}

func (h *harness) askedForOnce(n int, event string, ends time.Time) {
	h.t.Helper()
	for i := range n {
		h.due(fmt.Sprintf("guid-%s-%d-%d", event, ends.Unix(), i), event, http.StatusServiceUnavailable, 1, githubKeeps-ends.Sub(h.clock.Now()))
	}
}

func (h *harness) pass(sweeper *redeliver.Sweeper) redeliver.Report {
	h.t.Helper()
	report, err := sweeper.RunPass(h.t.Context())
	if err != nil {
		h.t.Fatalf("the pass ended in %v", err)
	}
	return report
}

func (h *harness) requireErrors(when string, want int) {
	h.t.Helper()
	if got := strings.Count(h.logs.String(), " level=ERROR "); got != want {
		h.t.Fatalf("%s the sweep had written %d ERROR lines, want %d:\n%s", when, got, want, h.logs)
	}
}

func (h *harness) requireLate(open int, needs time.Duration, lost int, firstLoss time.Time) {
	h.t.Helper()
	if lost == 0 {
		h.requireErrors("at the end of the pass", 0)
		return
	}
	h.requireErrors("at the end of the pass", 1)
	line := h.oneLine(lateLine)
	for name, want := range map[string]string{
		"level": "ERROR", "open": strconv.Itoa(open), "time_needed": needs.String(), "lost_at_least": strconv.Itoa(lost),
		"first_loss_at": firstLoss.Format(time.RFC3339),
	} {
		if got := lineAttr(line, name); got != want {
			h.t.Errorf("the line gives %s=%q, want %q: %s", name, got, want, line)
		}
	}
	if got := lineAttr(line, "follow"); !strings.Contains(got, outageSection) || !strings.Contains(got, "ci-lane.md") {
		h.t.Errorf("the line says to follow %q, want %q of ci-lane.md", got, outageSection)
	}
}

type unsentDeliveries struct {
	n     int
	event string
	left  time.Duration
}

func (h *harness) failedAgain(ends time.Time, state map[string]any) {
	h.t.Helper()
	failed := h.deliverAt("guid-failed-again", "push", http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	record := map[string]any{"attempts": 1, "refusals": 0, "first_delivered_at": ends.Add(-githubKeeps), "delivery": failed}
	maps.Copy(record, state)
	value, err := json.Marshal(record)
	if err != nil {
		h.t.Fatalf("encode the record of %s: %v", failed.GUID, err)
	}
	if _, err := h.state.Put("guid."+failed.GUID, value); err != nil {
		h.t.Fatalf("write the record of %s: %v", failed.GUID, err)
	}
}

func (h *harness) budgetResets(in time.Duration) {
	h.t.Helper()
	reset := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		answer, err := http.DefaultTransport.RoundTrip(r)
		if err == nil && answer.Header.Get("X-RateLimit-Reset") != "" {
			answer.Header.Set("X-RateLimit-Reset", strconv.FormatInt(h.clock.Now().Add(in).Unix(), 10))
		}
		return answer, err
	})
	client, err := githubapp.New(&auth.AppConfig{ClientID: clientID, PEM: h.pemText}, h.webhook.URL(), githubapp.WithHTTPClient(&http.Client{Transport: reset}),
		githubapptest.WithRateLimitClock(clocktest.WithNow(clock.Real(), h.clock.Now)))
	if err != nil {
		h.t.Fatalf("App client: %v", err)
	}
	h.client = client
}

func (h *harness) otherCallersSpendTheBudget() {
	h.t.Helper()
	const budget = 5
	h.webhook.SetRateBudget(budget)
	for range budget - 1 {
		if _, err := h.client.DeliveryPage(h.t.Context(), ""); err != nil {
			h.t.Fatalf("another caller's request: %v", err)
		}
	}
}

func TestABacklogThatCannotAllComeBackIsAnError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		listing time.Duration
		unsent  []unsentDeliveries
		stage   func(h *harness, ends time.Time)
		open    int
		needs   time.Duration
		lost    int
	}{
		{name: "(A1) five unsent and room for five", listing: time.Second,
			unsent: []unsentDeliveries{{5, "check_run", 10 * time.Second}}},
		{name: "(A2) six unsent and room for five", listing: time.Second,
			unsent: []unsentDeliveries{{6, "check_run", 10 * time.Second}}, open: 6, needs: 12 * time.Second, lost: 1},
		{name: "(A3) six commit statuses alone", listing: time.Second,
			unsent: []unsentDeliveries{{6, "status", 10 * time.Second}}, open: 6, needs: 12 * time.Second, lost: 1},
		{name: "(A4) a listing of nine seconds for each repeat", listing: 9 * time.Second,
			unsent: []unsentDeliveries{{3, "check_run", 10 * time.Second}}, open: 3, needs: 30 * time.Second, lost: 2},
		{name: "(A5) nothing unsent", listing: time.Second},
		{name: "(A6) six that end in ten seconds and six in ten hours", listing: time.Second,
			unsent: []unsentDeliveries{{6, "check_run", 10 * time.Second}, {6, "check_run", 10 * time.Hour}}, open: 12, needs: 24 * time.Second, lost: 1},
		{name: "five unsent and one that waits for its next request", listing: time.Second,
			unsent: []unsentDeliveries{{5, "check_run", 10 * time.Second}},
			stage: func(h *harness, ends time.Time) {
				h.failedAgain(ends, map[string]any{"next_attempt_at": h.clock.Now().Add(time.Hour)})
			},
			open: 6, needs: 12 * time.Second, lost: 1},
		{name: "five unsent and one that GitHub no longer has", listing: time.Second,
			unsent: []unsentDeliveries{{5, "check_run", 10 * time.Second}},
			stage:  func(h *harness, ends time.Time) { h.failedAgain(ends, map[string]any{"expired": true}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.sweptUpToNow()
			end := h.clock.Now().Add(repeats * (tc.listing + time.Second))
			h.neverAskedFor(repeats)
			for _, unsent := range tc.unsent {
				h.askedForOnce(unsent.n, unsent.event, end.Add(unsent.left))
			}
			if tc.stage != nil {
				tc.stage(h, end.Add(10*time.Second))
			}
			h.pass(h.sweeperTaking(repeats * tc.listing))
			if got, sent := h.clock.Now(), len(h.requests()); !got.Equal(end) || sent != repeats {
				t.Fatalf("the pass sent %d repeats and ended at %s, want %d at %s", sent, got, repeats, end)
			}
			h.requireLate(tc.open, tc.needs, tc.lost, end.Add(10*time.Second))
		})
	}

	limited := func(h *harness) {
		h.webhook.Limit(http.MethodPost, http.StatusTooManyRequests, http.Header{"Retry-After": {"60"}})
	}
	for _, tc := range []struct {
		name      string
		resets    time.Duration
		stop      func(*harness)
		firstPass bool
		unsent    int
		each      time.Duration
		lost      int
	}{
		{name: "(A7) five behind GitHub's limit", stop: limited, unsent: 5, each: 2 * time.Second},
		{name: "(A7) six behind GitHub's limit", stop: limited, unsent: 6, each: 2 * time.Second, lost: 1},
		{name: "(A7) five behind the share of other callers", resets: time.Minute, stop: (*harness).otherCallersSpendTheBudget, unsent: 5, each: 2 * time.Second},
		{name: "(A7) six behind the share of other callers", resets: time.Minute, stop: (*harness).otherCallersSpendTheBudget, unsent: 6, each: 2 * time.Second, lost: 1},
		{name: "six behind a budget that resets in five seconds", resets: 5 * time.Second, stop: (*harness).otherCallersSpendTheBudget, unsent: 6, each: 2 * time.Second, lost: 1},
		{name: "six in the first pass of a process", firstPass: true, stop: limited, unsent: 6, each: 1600 * time.Millisecond},
		{name: "seven in the first pass of a process", firstPass: true, stop: limited, unsent: 7, each: 1600 * time.Millisecond, lost: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			if tc.resets != 0 {
				h.budgetResets(tc.resets)
			}
			h.sweptUpToNow()
			const listing, full = repeats * time.Second, repeats * 2 * time.Second
			end, sent := h.clock.Now().Add(listing), 0
			if !tc.firstPass {
				end, sent = end.Add(full), repeats
				h.neverAskedFor(repeats)
			}
			ends := end.Add(70 * time.Second)
			h.askedForOnce(tc.unsent, "check_run", ends)
			sweeper := h.sweeperTaking(listing)
			if !tc.firstPass {
				h.pass(sweeper)
				h.requireErrors("after the full pass", 0)
			}
			if got := len(h.requests()); got != sent {
				t.Fatalf("the full pass sent %d repeats, want %d", got, sent)
			}

			tc.stop(h)
			h.pass(sweeper)
			if got := h.clock.Now(); !got.Equal(end) {
				t.Fatalf("the pass that stopped ended at %s, want %s", got, end)
			}
			h.requireLate(tc.unsent, (time.Duration(tc.unsent) * tc.each).Round(time.Second), tc.lost, ends)
		})
	}
}

func (h *harness) failedPass(sweeper *redeliver.Sweeper) {
	h.t.Helper()
	h.webhook.FailListingAfter(0, http.StatusBadGateway)
	if report, err := sweeper.RunPass(h.t.Context()); err == nil {
		h.t.Fatalf("the pass whose listing GitHub refused ended well: %+v", report)
	}
}

func (h *harness) requireUnfinished(when string, lines int, attr string, at time.Time) {
	h.t.Helper()
	h.requireErrors(when, lines)
	want := []string{" " + attr + "=" + at.Format(time.RFC3339), outageSection, "ci-lane.md"}
	if got := h.logs.count(unfinishedLine, want...); got != lines {
		h.t.Fatalf("%s the sweep had written %d lines %q with %v, want %d:\n%s", when, got, unfinishedLine, want, lines, h.logs)
	}
}

func TestASweepThatFinishesNoPassIsAnError(t *testing.T) {
	t.Parallel()

	t.Run("(A8) from two hours on until a pass finishes", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		sweeper := h.sweeper()
		h.pass(sweeper)
		finished := h.clock.Now()
		h.clock.Advance(2*time.Hour - time.Minute)
		h.failedPass(sweeper)
		h.requireErrors("a minute before two hours", 0)
		h.clock.Advance(time.Minute)
		h.failedPass(sweeper)
		h.requireUnfinished("at two hours", 1, "last_finished_at", finished)
		h.clock.Advance(redeliver.Interval)
		h.failedPass(sweeper)
		h.requireUnfinished("at the next pass", 2, "last_finished_at", finished)
		h.clock.Advance(redeliver.Interval)
		h.pass(sweeper)
		h.requireUnfinished("at the pass that finished", 3, "last_finished_at", finished)
		h.clock.Advance(redeliver.Interval)
		h.failedPass(sweeper)
		h.requireUnfinished("after a pass finished", 3, "last_finished_at", finished)
	})

	t.Run("(A8) after a restart from the stored time", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.pass(h.sweeper())
		finished := h.clock.Now()
		h.clock.Advance(time.Hour)
		restarted := h.sweeper()
		h.failedPass(restarted)
		h.clock.Advance(59 * time.Minute)
		h.failedPass(restarted)
		h.requireErrors("a minute before two hours", 0)
		h.clock.Advance(time.Minute)
		h.failedPass(restarted)
		h.requireUnfinished("two hours after the finished pass, an hour after the restart", 1, "last_finished_at", finished)
	})

	for _, tc := range []struct {
		name string
		lose func(*testing.T, *harness, *redeliver.Sweeper) *redeliver.Sweeper
	}{
		{"(A8) a stored time that is no time", func(t *testing.T, h *harness, sweeper *redeliver.Sweeper) *redeliver.Sweeper {
			if _, err := h.state.Put(finishedKey, []byte("yesterday")); err != nil {
				t.Fatalf("write over the stored time: %v", err)
			}
			return sweeper
		}},
		{"(A8) a stored time that NATS refuses to read", func(_ *testing.T, h *harness, _ *redeliver.Sweeper) *redeliver.Sweeper {
			sweeper, _ := h.sweeperOver(refusingCall{KeyValue: h.state.Legacy(), call: "Get", prefix: finishedKey})
			return sweeper
		}},
		{"no stored time", func(t *testing.T, h *harness, sweeper *redeliver.Sweeper) *redeliver.Sweeper {
			if err := h.state.Delete(finishedKey); err != nil {
				t.Fatalf("delete the stored time: %v", err)
			}
			return sweeper
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.pass(h.sweeper())
			if _, err := h.state.Get(finishedKey); err != nil {
				t.Fatalf("read the time that the finished pass stored: %v", err)
			}
			h.clock.Advance(time.Hour)
			restarted := tc.lose(t, h, h.sweeper())
			started := h.clock.Now()
			h.failedPass(restarted)
			h.clock.Advance(2*time.Hour - time.Minute)
			h.failedPass(restarted)
			h.requireErrors("a minute before two hours after the start", 0)
			h.clock.Advance(time.Minute)
			h.failedPass(restarted)
			h.requireUnfinished("two hours after the start", 1, "first_pass_at", started)
		})
	}

	t.Run("(A8) three hours of passes that each send a part", func(t *testing.T) {
		t.Parallel()
		const passes = 18
		h := newHarness(t)
		h.sweptUpToNow()
		h.neverAskedFor(passes + 2)
		sweeper := h.sweeper()
		sweeper.MaxRequests = 1
		for pass := range passes + 1 {
			if report := h.pass(sweeper); report.Complete {
				t.Fatalf("pass %d calls itself complete, want one that sent only a part: %+v", pass, report)
			}
			h.clock.Advance(3 * time.Hour / passes)
		}
		h.requireErrors("after three hours", 0)
	})

	t.Run("(A8) a limit of GitHub that ends within the two hours", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		sweeper := h.sweeper()
		h.pass(sweeper)
		h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"6600"}})
		for range 11 {
			h.clock.Advance(10 * time.Minute)
			if report := h.pass(sweeper); report.RateLimitedUntil.IsZero() {
				t.Fatalf("a pass under the limit was not held: %+v", report)
			}
		}
		h.webhook.Limit(http.MethodGet, 0, nil)
		// The sweep keeps GitHub's limit in its bucket's hold alone: the limit passes as it is deleted.
		if err := h.state.Delete("hold"); err != nil {
			t.Fatalf("pass the limit: %v", err)
		}
		h.clock.Advance(9 * time.Minute)
		h.pass(sweeper)
		h.clock.Advance(redeliver.Interval)
		h.pass(sweeper)
		h.requireErrors("after the limit", 0)
	})
}
