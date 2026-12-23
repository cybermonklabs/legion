package redeliver_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// deliverAt records an attempt GitHub made of event at at, which the receiver answered with code.
func (h *harness) deliverAt(guid, event string, code int, at time.Time) githubtest.Delivery {
	return h.webhook.Record(githubtest.Attempt{GUID: guid, Event: event, Payload: []byte(`{}`)}, "completed", 7, code, at)
}

// deliverEvenly records n OK attempts of event spread evenly from from up to, not including, to,
// oldest first, the first of them at from, as GitHub records them.
func (h *harness) deliverEvenly(n int, event string, from, to time.Time) {
	gap := to.Sub(from) / time.Duration(n)
	for i := range n {
		at := from.Add(time.Duration(i) * gap)
		h.deliverAt(fmt.Sprintf("guid-%s-%d", event, at.UnixNano()), event, http.StatusOK, at)
	}
}

// closeRecord writes the record of guid as an earlier sweep leaves a delivery it closed: delivered
// after one request.
func (h *harness) closeRecord(guid string) {
	h.t.Helper()
	if _, err := h.state.Put(redeliver.RecordKey("", guid), []byte(`{"attempts":1,"delivered":true}`)); err != nil {
		h.t.Fatalf("close the record of %s: %v", guid, err)
	}
}

// failClosed records a failed attempt GitHub made at at of guid, a delivery an earlier sweep closed,
// which the listing of failed attempts returns and a sweep asks GitHub for nothing of.
func (h *harness) failClosed(guid string, at time.Time) githubtest.Delivery {
	h.t.Helper()
	h.closeRecord(guid)
	return h.deliverAt(guid, "workflow_job", http.StatusServiceUnavailable, at)
}

// failClosedEvenly records n failed attempts of guid, a delivery an earlier sweep closed, spread
// evenly from from up to, not including, to, oldest first: pages of the listing of failed attempts
// that a sweep reads and asks GitHub for nothing of.
func (h *harness) failClosedEvenly(n int, guid string, from, to time.Time) {
	h.t.Helper()
	h.closeRecord(guid)
	gap := to.Sub(from) / time.Duration(n)
	for i := range n {
		h.deliverAt(guid, "workflow_job", http.StatusServiceUnavailable, from.Add(time.Duration(i)*gap))
	}
}

// attemptsSince counts the attempts GitHub's log holds that were made at or after since.
func (h *harness) attemptsSince(since time.Time) int {
	n := 0
	for _, attempt := range h.webhook.Log() {
		if !attempt.DeliveredAt.Before(since) {
			n++
		}
	}
	return n
}

// requireListingLine fails the test unless the running sweep's pass line names listings and
// inWindow once.
func (h *harness) requireListingLine(listings, inWindow int) {
	h.t.Helper()
	if got := h.logs.count("webhook redelivery sweep", fmt.Sprintf(" listing_requests=%d ", listings), fmt.Sprintf(" deliveries_in_window=%d ", inWindow)); got != 1 {
		h.t.Fatalf("the pass line names listing_requests=%d and deliveries_in_window=%d %d times, want once:\n%s", listings, inWindow, got, h.logs)
	}
}

// A sweep whose cursor names no judged attempt, since GitHub listed the sweep before it nothing,
// lists GitHub's failed attempts back to its cursor less cursorOverlap and no further: GitHub pages
// the listing 100 attempts at a time, newest first. Here GitHub logged 500 failed attempts of a
// delivery an earlier sweep closed over the 66 minutes Lookback names, and the cursor is one
// interval old, so its window holds about thirty of them: the sweep sends one listing request where
// a listing of Lookback sends five, one for each hundred attempts. Its own cursor then names the
// newest of them.
func TestASweepWhoseCursorNamesNoJudgedAttemptListsBackToTheCursor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	cursor := h.cursor()
	if cursor.IsZero() {
		t.Fatal("the first sweep wrote no cursor")
	}
	h.clock.Advance(redeliver.Interval)
	h.failClosedEvenly(500, "guid-closed-filler", h.clock.Now().Add(-redeliver.Lookback), h.clock.Now())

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
	if h.judgedAt().IsZero() {
		t.Fatal("the sweep that listed attempts wrote a cursor that names no judged attempt")
	}
}

// What a running sweep costs follows the failed attempts GitHub logged since the sweep before it,
// not the webhook's traffic: the sweep asks GitHub's listing for the failed attempts alone
// (status=failure), so it sends one listing request for each hundred of them and nearly always one
// in all, where a listing of every status sends one for each hundred attempts of any status since
// the newest judged one less 30 seconds, and one for the page that reaches past them. The App
// webhook delivered 23.7 events a second in the 24 hours to 2026-12-01T03:00Z, and workflow_job adds
// about 28 a second on the same webhook; here GitHub delivers at each rate, every attempt OK, from
// 150 seconds before the first sweep to the second, one interval later. GitHub names the App's
// budget in the X-RateLimit headers of each answer, and the pass line carries what the last answer
// said, with the App-signed calls the sweep made.
func TestASweepsListingCostFollowsTheFailuresNotTheTraffic(t *testing.T) {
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
			first := h.clock.Now()
			const before = 150 * time.Second
			h.deliverEvenly(rate.perTenSec*int(before/(10*time.Second)), "workflow_job", first.Add(-before), first)
			h.sweep()
			cursor := h.cursor()
			h.clock.Advance(redeliver.Interval)
			now := h.clock.Now()
			h.deliverEvenly(rate.perTenSec*int(redeliver.Interval/(10*time.Second)), "workflow_job", first, now)
			h.webhook.SetRateBudget(budget)

			sent := h.webhook.Listings()
			runningSweep(h.sweeper())
			listings := h.webhook.Listings() - sent

			sinceCursor := h.attemptsSince(cursor.Add(-redeliver.CursorOverlap))
			everyStatus := sinceCursor/100 + 1
			t.Logf("%s: %d listing requests a sweep, %d an hour at 30 sweeps; a listing of every status back to the cursor less two minutes reads %d attempts in %d requests, %d an hour; %d of a budget of %d left after the sweep",
				rate.name, listings, 30*listings, sinceCursor, everyStatus, 30*everyStatus, budget-listings, budget)
			if listings != 1 {
				t.Fatalf("one sweep sent %d listing requests, want 1: GitHub logged no failed attempt, and %d OK ones a listing of every status would read in %d requests",
					listings, sinceCursor, everyStatus)
			}
			h.requireListingLine(listings, 0)
			if got := h.logs.count("webhook redelivery sweep", fmt.Sprintf(" app_calls=%d ", listings), " rate_resource=core ",
				fmt.Sprintf(" rate_limit=%d ", budget), fmt.Sprintf(" rate_remaining=%d ", budget-listings)); got != 1 {
				t.Fatalf("the pass line names app_calls=%d, rate_resource=core, rate_limit=%d and rate_remaining=%d %d times, want once:\n%s",
					listings, budget, budget-listings, got, h.logs)
			}
		})
	}
}

// The listing spends the App's own budget, which its token mints and installation lookups spend
// too, so a sweep whose answers say less than a fifth of that budget is left stops listing and
// leaves the rest to the next sweep, which takes it up at the page this one stopped before. Here
// the budget is 50 calls, so the sweep stops once 9 are left: 40 listing requests, of failed
// attempts of a delivery an earlier sweep closed, and the redelivery request for the failure on the
// first page. Until GitHub's reset, an hour after the
// last answer, the sweep holds every sweep of its hook (holdForBudget), since each would spend
// that fifth too: the hold any rate limit sets, with no strike, since GitHub refused nothing.
func TestASweepLeavesAFifthOfTheAppsBudgetToItsOtherCalls(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	oldest := h.deliverAt("guid-oldest", "workflow_job", http.StatusServiceUnavailable, now.Add(-4*time.Minute+time.Second))
	h.failClosedEvenly(28*235, "guid-closed-filler", now.Add(-4*time.Minute+2*time.Second), now.Add(-time.Second))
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
	held := h.hold()
	if reset := now.Add(time.Hour); !held.Until.Equal(reset) || held.Strikes != 0 || !held.StruckAt.IsZero() {
		t.Fatalf("the sweep at the budget's floor held %+v, want until GitHub's reset %s and no strike", held, reset.Format(time.RFC3339))
	}

	h.clock.Advance(redeliver.Interval)
	listings := h.webhook.Listings()
	if report := h.sweep(); !report.RateLimitedUntil.Equal(held.Until) || h.webhook.Listings() != listings {
		t.Fatalf("a sweep before the budget's reset sent %d listing requests: %+v", h.webhook.Listings()-listings, report)
	}

	h.webhook.SetRateBudget(5000)
	h.clock.Advance(held.Until.Sub(h.clock.Now()))
	report := h.sweep()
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

// An answer that names no App budget leaves the floor nothing to judge, so the sweeper says so, at
// INFO, and goes on as one whose budget is unknown. It says so once for the sweeper's process:
// GitHub may answer every call of an App's JWT so, a lasting condition and not a fault, and a line
// every sweep would be 720 a day saying the same.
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
	report, err := sweeper.Sweep(t.Context())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return report
}

// A listing GitHub answers part way, and then fails, has decided the deliveries of the pages it
// finished. The cursor stays where it was, and the next sweep reads the newest attempts back to
// where the failed sweep began, then takes the listing up at the page that failed: each failed
// delivery is asked for once, none is skipped and none is asked for twice.
func TestAnInterruptedListingResumesAtItsFirstUnfinishedPage(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	cursor := h.cursor()
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	// 1,000 failed attempts over the last three minutes, oldest first, four of open deliveries and
	// the rest of one an earlier sweep closed: GitHub lists the newest 100 on page 1, so the four
	// fall on pages 1, 4, 7 and 10.
	h.closeRecord("guid-closed-filler")
	failedAt := map[int]bool{50: true, 350: true, 650: true, 950: true}
	var failed []githubtest.Delivery
	gap := 3 * time.Minute / 1000
	for slot := range 1000 {
		at := now.Add(-3*time.Minute + time.Duration(slot)*gap)
		if failedAt[slot] {
			failed = append(failed, h.deliverAt(fmt.Sprintf("guid-failed-%d", slot), "check_run", http.StatusServiceUnavailable, at))
			continue
		}
		h.deliverAt("guid-closed-filler", "check_run", http.StatusServiceUnavailable, at)
	}
	slices.Reverse(failed) // newest first, the order the listing reaches them

	before := len(h.webhook.ListingCursors())
	h.webhook.FailListingAfter(2, http.StatusBadGateway)
	if _, err := h.sweeper().Sweep(t.Context()); err == nil {
		t.Fatal("the sweep whose third listing request GitHub answered 502 returned no error")
	}
	firstSweep := h.webhook.ListingCursors()[before:]
	if len(firstSweep) != 3 {
		t.Fatalf("the interrupted sweep sent %d listing requests, want 3: two pages and the one that failed", len(firstSweep))
	}
	if got := h.cursor(); !got.Equal(cursor) {
		t.Fatalf("the interrupted sweep moved the cursor from %s to %s", cursor.Format(time.RFC3339), got.Format(time.RFC3339))
	}
	if got, want := h.requests(), []int64{failed[0].ID}; !slices.Equal(got, want) {
		t.Fatalf("the interrupted sweep requested %v, want %v: the failed delivery of the one page it finished", got, want)
	}

	h.clock.Advance(30 * time.Second)
	before = len(h.webhook.ListingCursors())
	report := h.sweep()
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

// A first sweep has no cursor, so it lists the 72 hours GitHub keeps: a delivery that failed a
// minute inside them is asked for, and one a minute outside them is listed by nothing.
func TestTheFirstSweepListsTheSeventyTwoHoursGitHubKeeps(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-past-github", http.StatusServiceUnavailable, 72*time.Hour+time.Minute)
	kept := h.fail("guid-github-keeps", http.StatusServiceUnavailable, 72*time.Hour-time.Minute)

	report := h.sweep()
	if want := h.clock.Now().Add(-72 * time.Hour); !report.Since.Equal(want) {
		t.Fatalf("the first sweep listed since %s, want %s, the 72 hours GitHub keeps", report.Since.Format(time.RFC3339), want.Format(time.RFC3339))
	}
	if got, want := h.requests(), []int64{kept.ID}; !slices.Equal(got, want) {
		t.Fatalf("the first sweep requested %v, want only the delivery inside the 72 hours %v", got, want)
	}
}

// A delivery GitHub delivered is never asked for again, however long its record waits for its
// next request. GitHub refuses the first two requests, which adds no attempt to its log, so the
// failed attempt has left every later listing by the time GitHub takes the third. The redelivery
// GitHub makes is a new attempt, newer than the cursor, and the sweep after it lists it and closes
// the record then, long before the record's next request would be due.
func TestADeliveredDeliveryIsNeverAskedForAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-delivered", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Refuse(failed.ID, http.StatusInternalServerError)

	delivered := false
	for end := h.clock.Now().Add(2 * time.Hour); h.clock.Now().Before(end); h.clock.Advance(redeliver.Interval) {
		if len(h.requests()) == 2 {
			h.webhook.Refuse(failed.ID, 0)
		}
		if outcome(h.sweep(), "guid-delivered") == redeliver.Delivered {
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

// A delivery whose redeliveries keep failing is asked for again on its backoff and not before:
// each failed redelivery is a new attempt the next sweep lists, and the record's index entry
// brings the delivery back once its backoff is up, after the cursor has passed every attempt it
// has. The running sweep waits an interval between sweeps, so each request is made by the first
// sweep at or after nine tenths of its backoff.
func TestAFailingDeliveryIsAskedForAgainOnItsBackoff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	h.fail("guid-failing", http.StatusServiceUnavailable, time.Minute)

	start := h.clock.Now()
	var asked, want []time.Duration
	due := start
	for at := start; at.Before(start.Add(130 * time.Minute)); at = at.Add(redeliver.Interval) {
		h.clock.Advance(at.Sub(h.clock.Now()))
		if !at.Before(due) {
			want = append(want, at.Sub(start))
			due = at.Add(nineTenths(redeliver.Backoff(len(want))))
		}
		before := len(h.requests())
		h.sweep()
		if len(h.requests()) > before {
			asked = append(asked, at.Sub(start))
		}
	}
	if !slices.Equal(asked, want) {
		t.Fatalf("requests made %v after the first sweep, want %v: each at the first sweep at or after nine tenths of its backoff", asked, want)
	}
}

// A sweep the cap cuts short leaves the rest of its listing to the next sweep, and the next sweep
// reads it even when the head it reads first holds more than a cap of failures: while a backlog is
// held, the head and the OK attempts take at most half the cap, and the backlog the rest. The head
// after a cut reads again every failure newer than the cut sweep's start less cursorOverlap, so
// without that a burst could fill the cap with failures already asked for, and the backlog would
// wait until the burst left the head. Here 400 failed attempts of four deliveries, a hundred each,
// come within a second, six seconds before a sweep capped at three pages, which asks for the three
// deliveries on its pages; the sweep two minutes on, the burst still inside its head, asks for the
// fourth, and GitHub is asked for each delivery once.
func TestABacklogIsReadUnderACapABurstInTheHeadWouldFill(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	var newest []githubtest.Delivery
	for i, guid := range []string{"guid-burst-oldest", "guid-burst-older", "guid-burst-newer", "guid-burst-newest"} {
		var last githubtest.Delivery
		for j := range 100 {
			last = h.fail(guid, http.StatusBadGateway, 6*time.Second-time.Duration(i*100+j)*2*time.Millisecond)
		}
		newest = append(newest, last)
	}
	h.cappedSweep(3)
	h.requireAskedFor("the sweep the cap cut", newest[3], newest[2], newest[1])
	h.clock.Advance(redeliver.Interval)
	h.cappedSweep(3)
	h.requireAskedFor("the sweep after the cut", newest[3], newest[2], newest[1], newest[0])
}
