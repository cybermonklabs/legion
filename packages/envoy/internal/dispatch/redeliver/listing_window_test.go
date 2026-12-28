package redeliver_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/redeliver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func (h *harness) deliverAt(guid, event string, code int, at time.Time) githubtest.Delivery {
	return h.webhook.Record(githubtest.Attempt{GUID: guid, Event: event, Payload: []byte(`{}`)}, "completed", 7, code, at)
}

func (h *harness) deliverEvenly(n int, event string, from, to time.Time) {
	gap := to.Sub(from) / time.Duration(n)
	for i := range n {
		at := from.Add(time.Duration(i) * gap)
		h.deliverAt(fmt.Sprintf("guid-%s-%d", event, at.UnixNano()), event, http.StatusOK, at)
	}
}

func (h *harness) attemptsSince(since time.Time) int {
	n := 0
	for _, attempt := range h.webhook.Log() {
		if !attempt.DeliveredAt.Before(since) {
			n++
		}
	}
	return n
}

func (h *harness) requireListingLine(listings, inWindow int) {
	h.t.Helper()
	if got := h.logs.count("webhook redelivery sweep", fmt.Sprintf(" listing_requests=%d ", listings), fmt.Sprintf(" deliveries_in_window=%d ", inWindow)); got != 1 {
		h.t.Fatalf("the pass line names listing_requests=%d and deliveries_in_window=%d %d times, want once:\n%s", listings, inWindow, got, h.logs)
	}
}

func TestASweepWithACursorListsBackOnlyToIt(t *testing.T) {
	t.Parallel()
	h := newHarnessWithoutRateStore(t)
	h.sweep(redeliver.Options{})
	cursor := h.cursor()
	if cursor.IsZero() {
		t.Fatal("the first sweep wrote no cursor")
	}
	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(500, "check_run", h.clock.Now().Add(-redeliver.Lookback), h.clock.Now())

	before := h.webhook.Listings()
	runningSweep(h.sweeper())
	listings := h.webhook.Listings() - before

	inWindow := h.attemptsSince(cursor.Add(-redeliver.CursorOverlap))
	inLookback := h.attemptsSince(h.clock.Now().Add(-redeliver.Lookback))
	t.Logf("listing requests of one sweep with a cursor: %d for %d attempts since its cursor less the overlap; %d attempts lie inside Lookback",
		listings, inWindow, inLookback)
	if listings != 1 {
		t.Fatalf("one sweep with a cursor sent %d listing requests, want 1: the %d attempts since its cursor less the overlap fit one page of 100", listings, inWindow)
	}
	h.requireListingLine(listings, inWindow)
}

func TestASweepsListingCostFollowsTheDeliveriesSinceItsCursor(t *testing.T) {
	t.Parallel()
	const budget = 5000
	for _, rate := range []struct {
		name      string
		perTenSec int
	}{
		{"today's 23.7 a second", 237},
		{"workflow_job's 28 a second", 280},
		{"both, 51.7 a second", 517},
	} {
		t.Run(rate.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.sweep(redeliver.Options{})
			cursor := h.cursor()
			h.clock.Advance(redeliver.Interval)
			const span = 70 * time.Minute
			now := h.clock.Now()
			h.deliverEvenly(rate.perTenSec*int(span/(10*time.Second)), "workflow_job", now.Add(-span), now)
			h.webhook.SetRateBudget(budget)

			before := h.webhook.Listings()
			runningSweep(h.sweeper())
			listings := h.webhook.Listings() - before

			inWindow := h.attemptsSince(cursor.Add(-redeliver.CursorOverlap))
			inLookback := h.attemptsSince(now.Add(-redeliver.Lookback))
			t.Logf("%s: %d listing requests a sweep for the %d attempts since the cursor less the overlap, %d an hour at 30 sweeps; %d attempts lie inside Lookback; %d of a budget of %d left after the sweep",
				rate.name, listings, inWindow, 30*listings, inLookback, budget-listings, budget)
			if want := inWindow/100 + 1; listings != want {
				t.Fatalf("one sweep sent %d listing requests, want %d: one for each hundred of the %d attempts since its cursor less the overlap, and one for the page that reaches past them",
					listings, want, inWindow)
			}
			h.requireListingLine(listings, inWindow)
			if got := h.logs.count("webhook redelivery sweep", fmt.Sprintf(" app_calls=%d ", listings), " rate_resource=core ",
				fmt.Sprintf(" rate_limit=%d ", budget), fmt.Sprintf(" rate_remaining=%d ", budget-listings)); got != 1 {
				t.Fatalf("the pass line names app_calls=%d, rate_resource=core, rate_limit=%d and rate_remaining=%d %d times, want once:\n%s",
					listings, budget, budget-listings, got, h.logs)
			}
		})
	}
}

func TestASweepLeavesAFifthOfTheAppsBudgetToItsOtherCalls(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep(redeliver.Options{})
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	oldest := h.deliverAt("guid-oldest", "workflow_job", http.StatusServiceUnavailable, now.Add(-4*time.Minute+time.Second))
	h.deliverEvenly(28*235, "workflow_job", now.Add(-4*time.Minute+2*time.Second), now.Add(-time.Second))
	newest := h.deliverAt("guid-newest", "workflow_job", http.StatusServiceUnavailable, now.Add(-time.Second))
	h.webhook.SetRateBudget(50)

	before := len(h.webhook.ListingCursors())
	runningSweep(h.sweeper())
	firstSweep := h.webhook.ListingCursors()[before:]
	if len(firstSweep) != 40 {
		t.Fatalf("the sweep sent %d listing requests, want 40: it stops once its answers say fewer than a fifth of the budget of 50 is left", len(firstSweep))
	}
	if got := h.logs.count("webhook redelivery sweep", " listing_requests=40 ", " app_calls=41 ", " rate_limit=50 ", " rate_remaining=9 ", " budget_stop=true ", " complete=false"); got != 1 {
		t.Fatalf("the pass line names the stop at the budget's floor %d times, want once:\n%s", got, h.logs)
	}
	if got, want := h.requests(), []int64{newest.ID}; !slices.Equal(got, want) {
		t.Fatalf("the sweep that stopped at the budget's floor requested %v, want %v", got, want)
	}

	h.clock.Advance(redeliver.Interval)
	listings := h.webhook.Listings()
	if report := h.sweep(redeliver.Options{}); report.RateLimitedUntil.IsZero() || h.webhook.Listings() != listings {
		t.Fatalf("a sweep before the budget's reset sent %d listing requests: %+v", h.webhook.Listings()-listings, report)
	}

	ratelimittest.PassLimits(t, h.database)
	h.webhook.SetRateBudget(5000)
	h.clock.Advance(redeliver.Interval)
	report := h.sweep(redeliver.Options{})
	if !report.Resumed {
		t.Fatalf("the next sweep took up no listing the stopped sweep left: %+v", report)
	}
	if !report.Complete {
		t.Fatalf("the sweep after the budget's reset is not complete: %+v", report)
	}
	if got, want := h.requests(), []int64{newest.ID, oldest.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v: each failure once", got, want)
	}
}

func TestASweepSaysWhenGitHubNamesNoBudget(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const msg = "webhook redelivery sweep got an answer that names no App budget; it cannot hold to the budget's floor until an answer does"
	h.fail("guid-failed", http.StatusServiceUnavailable, time.Minute)
	sweeper := h.sweeper()
	if got := outcome(runSweep(t, sweeper), "guid-failed"); got != redeliver.Redelivered {
		t.Fatalf("outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got := h.logs.count(msg, "level=INFO"); got != 1 {
		t.Fatalf("the sweep whose two answers named no budget said so at INFO %d times, want once:\n%s", got, h.logs)
	}
	for _, step := range []time.Duration{redeliver.Interval, time.Hour, 24 * time.Hour} {
		h.clock.Advance(step)
		runSweep(t, sweeper)
	}
	if got := h.logs.count(msg); got != 1 {
		t.Fatalf("the sweeper said so %d times over a day of sweeps, want once:\n%s", got, h.logs)
	}
}

func runSweep(t *testing.T, sweeper *redeliver.Sweeper) redeliver.Report {
	t.Helper()
	report, err := sweeper.Sweep(t.Context(), redeliver.Options{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return report
}

func TestAtTwentyEightDeliveriesASecondADeliveryThatGotNoAnswerIsRedelivered(t *testing.T) {
	t.Parallel()
	h := newHarnessWithoutRateStore(t)
	h.sweep(redeliver.Options{})
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	h.deliverEvenly(28*180, "workflow_job", now.Add(-4*time.Minute), now.Add(-time.Minute))
	unanswered := h.deliverAt("guid-no-answer", "workflow_job", 0, now.Add(-time.Minute))
	h.deliverEvenly(28*60, "workflow_job", now.Add(-time.Minute+time.Millisecond), now)

	report := h.sweep(redeliver.Options{})
	if got := outcome(report, "guid-no-answer"); got != redeliver.Redelivered {
		t.Fatalf("the delivery that got no answer: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{unanswered.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
}

func TestAnInterruptedListingResumesAtItsFirstUnfinishedPage(t *testing.T) {
	t.Parallel()
	h := newHarnessWithoutRateStore(t)
	h.sweep(redeliver.Options{})
	cursor := h.cursor()
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	failedAt := map[int]bool{50: true, 350: true, 650: true, 950: true}
	var failed []githubtest.Delivery
	gap := 3 * time.Minute / 1000
	for slot := range 1000 {
		at := now.Add(-3*time.Minute + time.Duration(slot)*gap)
		if failedAt[slot] {
			failed = append(failed, h.deliverAt(fmt.Sprintf("guid-failed-%d", slot), "check_run", http.StatusServiceUnavailable, at))
			continue
		}
		h.deliverAt(fmt.Sprintf("guid-ok-%d", slot), "check_run", http.StatusOK, at)
	}
	slices.Reverse(failed)

	before := len(h.webhook.ListingCursors())
	h.webhook.FailListingAfter(2, http.StatusBadGateway)
	if _, err := h.sweeper().Sweep(t.Context(), redeliver.Options{}); err == nil {
		t.Fatal("the sweep whose third listing request GitHub answered 502 returned no error")
	}
	firstSweep := h.webhook.ListingCursors()[before:]
	if len(firstSweep) != 3 {
		t.Fatalf("the interrupted sweep sent %d listing requests, want 3: two pages and the one that failed", len(firstSweep))
	}
	if got := h.cursor(); !got.Equal(cursor) {
		t.Fatalf("the interrupted sweep moved the cursor from %s to %s", cursor.Format(time.RFC3339), got.Format(time.RFC3339))
	}
	if got, want := h.requests(), ids(failed[:1]); !slices.Equal(got, want) {
		t.Fatalf("the interrupted listing sent redelivery requests %v, want %v: the failure on the page it read", got, want)
	}
	if pending := h.pendingOf(failed[0].GUID); pending == "" {
		t.Fatal("the interrupted listing did not persist the failed delivery on the page it read")
	}

	h.clock.Advance(30 * time.Second)
	before = len(h.webhook.ListingCursors())
	report := h.sweep(redeliver.Options{})
	secondSweep := h.webhook.ListingCursors()[before:]
	if slices.Index(secondSweep, firstSweep[2]) < 1 {
		t.Fatalf("the next sweep's listing requests carried the cursors %q, want %q, the page the interrupted sweep did not finish, read after the newest attempts", secondSweep, firstSweep[2])
	}
	if !report.Complete {
		t.Fatalf("the sweep that resumed the listing is not complete: %+v", report)
	}
	var want []int64
	for _, delivery := range failed {
		want = append(want, delivery.ID)
	}
	if got := h.requests(); !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v: each failed delivery once, newest first", got, want)
	}
	if got := h.cursor(); !got.Equal(h.clock.Now()) {
		t.Fatalf("the sweep that finished the listing wrote the cursor %s, want its start %s", got.Format(time.RFC3339), h.clock.Now().Format(time.RFC3339))
	}
}

func TestASweepGivenAWindowListsToItsOwnBoundAndLeavesTheCursor(t *testing.T) {
	t.Parallel()
	h := newHarnessWithoutRateStore(t)
	h.sweep(redeliver.Options{})
	cursor := h.cursor()
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	h.deliverAt("guid-too-old", "check_run", http.StatusServiceUnavailable, now.Add(-130*time.Minute))
	h.deliverEvenly(300, "check_run", now.Add(-125*time.Minute), now.Add(-110*time.Minute))
	older := h.deliverAt("guid-110m", "check_run", http.StatusServiceUnavailable, now.Add(-110*time.Minute))
	h.deliverEvenly(300, "check_run", now.Add(-109*time.Minute), now.Add(-90*time.Minute))
	newer := h.deliverAt("guid-90m", "check_run", http.StatusServiceUnavailable, now.Add(-90*time.Minute))
	h.deliverEvenly(300, "check_run", now.Add(-89*time.Minute), now)

	h.sweep(redeliver.Options{Since: now.Add(-2 * time.Hour)})
	if got, want := h.requests(), []int64{newer.ID, older.ID}; !slices.Equal(got, want) {
		t.Fatalf("the sweep over two hours requested %v, want %v: both failures inside its window and none before it", got, want)
	}
	if got := h.cursor(); !got.Equal(cursor) {
		t.Fatalf("the sweep given a window moved the cursor from %s to %s", cursor.Format(time.RFC3339), got.Format(time.RFC3339))
	}
}

func TestASweepGivenAWindowThatStopsAtItsCapKeepsWhereItStopped(t *testing.T) {
	t.Parallel()
	h := newHarnessWithoutRateStore(t)
	now := h.clock.Now()
	var burst []int64
	for i := range 600 {
		at := now.Add(-25*time.Minute + time.Duration(i)*100*time.Millisecond)
		if i%3 == 0 {
			burst = append(burst, h.deliverAt(fmt.Sprintf("guid-burst-%03d", i), "check_run", http.StatusServiceUnavailable, at).ID)
			continue
		}
		h.deliverAt(fmt.Sprintf("guid-fine-%03d", i), "check_run", http.StatusOK, at)
	}
	for range 5 {
		sweeper := h.sweeper()
		sweeper.MaxRequests = 50
		if _, err := sweeper.Sweep(t.Context(), redeliver.Options{Since: h.clock.Now().Add(-30 * time.Minute)}); err != nil {
			t.Fatalf("sweep given a window: %v", err)
		}
		h.clock.Advance(30 * time.Minute)
	}
	requests := h.requests()
	for _, id := range burst {
		if n := requested(requests, id); n != 1 {
			t.Fatalf("the burst's delivery %d was asked for %d times, want once", id, n)
		}
	}
	for _, key := range h.keys() {
		if key == "cursor" || key == "listing" {
			t.Fatalf("the sweeps given a window wrote %s, the running sweep's own", key)
		}
	}
}

func TestASweepGivenAWindowStoppedBeforeItsFirstPageKeepsItsWindow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-held-over", http.StatusServiceUnavailable, 25*time.Minute)
	if _, err := h.limits.Record(t.Context(), "redelivery", 10*time.Minute, githubrate.CauseOwnBackoff); err != nil {
		t.Fatalf("record the sweep's limit: %v", err)
	}
	if report := h.sweep(redeliver.Options{Since: h.clock.Now().Add(-30 * time.Minute)}); report.RateLimitedUntil.IsZero() || h.webhook.Listings() != 0 {
		t.Fatalf("the sweep inside its limit listed %d pages: %+v", h.webhook.Listings(), report)
	}
	ratelimittest.PassLimits(t, h.database)
	h.clock.Advance(30 * time.Minute)
	h.sweep(redeliver.Options{Since: h.clock.Now().Add(-30 * time.Minute)})
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("the sweep after the held one requested %v, want %v: the failure the held sweep's window owed", got, want)
	}
	if slices.Contains(h.keys(), "since") {
		t.Fatal("the sweep that read the owed window left the progress in the bucket")
	}
}

func TestASweepGivenAWindowWhoseRecordScanFailsKeepsItsWindow(t *testing.T) {
	t.Parallel()
	h := newHarnessWithoutRateStore(t)
	older := h.fail("guid-older", http.StatusServiceUnavailable, 26*time.Minute)
	newer := h.fail("guid-newer", http.StatusServiceUnavailable, 25*time.Minute)
	if _, err := h.state.Put("guid.guid-garbled", []byte("not a record")); err != nil {
		t.Fatalf("write the garbled record: %v", err)
	}
	capped := h.sweeper()
	capped.MaxRequests = 1
	if _, err := capped.Sweep(t.Context(), redeliver.Options{Since: h.clock.Now().Add(-30 * time.Minute)}); err == nil {
		t.Fatal("the sweep whose record scan met a garbled record returned no error")
	}
	if err := h.state.Delete("guid.guid-garbled"); err != nil {
		t.Fatalf("delete the garbled record: %v", err)
	}
	h.clock.Advance(30 * time.Minute)
	h.sweep(redeliver.Options{Since: h.clock.Now().Add(-30 * time.Minute)})
	if got, want := h.requests(), []int64{newer.ID, older.ID}; !slices.Equal(got, want) {
		t.Fatalf("requests %v, want %v: both failures the failed sweep's window still owed, newest first", got, want)
	}
}

func TestTheFirstSweepListsTheSeventyTwoHoursGitHubKeeps(t *testing.T) {
	t.Parallel()
	h := newHarnessWithoutRateStore(t)
	h.fail("guid-past-github", http.StatusServiceUnavailable, 72*time.Hour+time.Minute)
	kept := h.fail("guid-github-keeps", http.StatusServiceUnavailable, 72*time.Hour-time.Minute)

	report := h.sweep(redeliver.Options{})
	if want := h.clock.Now().Add(-72 * time.Hour); !report.Since.Equal(want) {
		t.Fatalf("the first sweep listed since %s, want %s, the 72 hours GitHub keeps", report.Since.Format(time.RFC3339), want.Format(time.RFC3339))
	}
	if got, want := h.requests(), []int64{kept.ID}; !slices.Equal(got, want) {
		t.Fatalf("the first sweep requested %v, want only the delivery inside the 72 hours %v", got, want)
	}
}

func TestADeliveredDeliveryIsNeverAskedForAgain(t *testing.T) {
	t.Parallel()
	h := newHarnessWithoutRateStore(t)
	failed := h.fail("guid-delivered", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Refuse(failed.ID, http.StatusInternalServerError)

	delivered := false
	for end := h.clock.Now().Add(2 * time.Hour); h.clock.Now().Before(end); h.clock.Advance(redeliver.Interval) {
		if len(h.requests()) == 2 {
			h.webhook.Refuse(failed.ID, 0)
		}
		if outcome(h.sweep(redeliver.Options{}), "guid-delivered") == redeliver.Delivered {
			delivered = true
		}
	}
	if got := len(h.requests()); got != 3 {
		t.Fatalf("redelivery requests %d, want 3: two GitHub refused and the one it took, and none after GitHub delivered it", got)
	}
	if !delivered {
		t.Fatalf("no sweep closed the delivery as %q:\n%s", redeliver.Delivered, h.logs)
	}
}

func TestAFailingDeliveryIsAskedForAgainOnItsBackoff(t *testing.T) {
	t.Parallel()
	h := newHarnessWithoutRateStore(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	h.fail("guid-failing", http.StatusServiceUnavailable, time.Minute)

	start := h.clock.Now()
	var asked, want []time.Duration
	due := start
	for at := start; at.Before(start.Add(130 * time.Minute)); at = at.Add(redeliver.Interval) {
		h.clock.Advance(at.Sub(h.clock.Now()))
		if !at.Before(due) {
			want = append(want, at.Sub(start))
			due = at.Add(duty.LeasePeriod(redeliver.Backoff(len(want))))
		}
		before := len(h.requests())
		h.sweep(redeliver.Options{})
		if len(h.requests()) > before {
			asked = append(asked, at.Sub(start))
		}
	}
	if !slices.Equal(asked, want) {
		t.Fatalf("requests made %v after the first sweep, want %v: each at the first sweep at or after nine tenths of its backoff", asked, want)
	}
}
