package redeliver_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/githubtest"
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
// lists GitHub's attempts back to its cursor less cursorOverlap and no further: GitHub pages the
// listing 100 attempts at a time, newest first. Here GitHub delivered 500 events over the 66
// minutes Lookback names, and the cursor is one interval old, so its window holds about thirty of
// them: the sweep sends one listing request where a listing of Lookback sends five, one for each
// hundred attempts. Its own cursor then names the newest of them.
func TestASweepWhoseCursorNamesNoJudgedAttemptListsBackToTheCursor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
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
	if h.judgedAt().IsZero() {
		t.Fatal("the sweep that listed attempts wrote a cursor that names no judged attempt")
	}
}

// What a running sweep costs follows the deliveries since the newest attempt the sweep before it
// judged less 30 seconds, one listing request for each hundred of them and one for the page that
// reaches past them, and not the two minutes before that sweep's start, which a listing back to
// its cursor less cursorOverlap reads. The App webhook delivered 23.7 events a second in the 24
// hours to 2026-12-01T03:00Z, and workflow_job adds about 28 a second on the same webhook; here
// GitHub delivers at each rate from 150 seconds before the first sweep to the second, one interval
// later. GitHub names the App's budget in the X-RateLimit headers of each answer, and the pass line
// carries what the last answer said, with the App-signed calls the sweep made.
func TestASweepsListingCostFollowsTheDeliveriesSinceTheNewestItJudged(t *testing.T) {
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
			h.sweep(redeliver.Options{})
			cursor, judged := h.cursor(), h.judgedAt()
			if judged.IsZero() {
				t.Fatal("the first sweep's cursor names no judged attempt")
			}
			h.clock.Advance(redeliver.Interval)
			now := h.clock.Now()
			h.deliverEvenly(rate.perTenSec*int(redeliver.Interval/(10*time.Second)), "workflow_job", first, now)
			h.webhook.SetRateBudget(budget)

			sent := h.webhook.Listings()
			runningSweep(h.sweeper())
			listings := h.webhook.Listings() - sent

			inWindow := h.attemptsSince(judged.Add(-redeliver.ListingLookback))
			sinceCursor := h.attemptsSince(cursor.Add(-redeliver.CursorOverlap))
			sinceCursorRequests := sinceCursor/100 + 1
			t.Logf("%s: %d listing requests a sweep for the %d attempts since the newest judged one less 30 seconds, %d an hour at 30 sweeps; back to the cursor less two minutes it would be %d attempts and %d requests, %d an hour; %d of a budget of %d left after the sweep",
				rate.name, listings, inWindow, 30*listings, sinceCursor, sinceCursorRequests, 30*sinceCursorRequests, budget-listings, budget)
			if want := inWindow/100 + 1; listings != want {
				t.Fatalf("one sweep sent %d listing requests, want %d: one for each hundred of the %d attempts since the newest judged one less 30 seconds, and one for the page that reaches past them",
					listings, want, inWindow)
			}
			if listings >= sinceCursorRequests {
				t.Fatalf("one sweep sent %d listing requests, no fewer than the %d a listing back to the cursor less two minutes sends", listings, sinceCursorRequests)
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

// The listing spends the App's own budget, which its token mints and installation lookups spend
// too, so a sweep whose answers say less than a fifth of that budget is left stops listing and
// leaves the rest to the next sweep, which takes it up at the page this one stopped before. Here
// the budget is 50 calls, so the sweep stops once 9 are left: 40 listing requests and the
// redelivery request for the failure on the first page. Until GitHub's reset no sweep sends a
// request at all, since each would spend that fifth too.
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

	ratelimittest.PassLimits(t, h.database) // the limits are judged by the database's clock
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
	report, err := sweeper.Sweep(t.Context(), redeliver.Options{})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return report
}

// An attempt that got no HTTP answer has no status code from 400 to 599, so GitHub's
// status=failure filter leaves it out. The sweep reads every attempt of its window, whatever its
// status, so such a delivery is found among the hundreds of OK ones around it and redelivered.
func TestAtTwentyEightDeliveriesASecondADeliveryThatGotNoAnswerIsRedelivered(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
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

// A listing GitHub answers part way, and then fails, has decided the deliveries of the pages it
// finished. The cursor stays where it was, and the next sweep reads the newest attempts back to
// where the failed sweep began, then takes the listing up at the page that failed: each failed
// delivery is asked for once, none is skipped and none is asked for twice.
func TestAnInterruptedListingResumesAtItsFirstUnfinishedPage(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep(redeliver.Options{})
	cursor := h.cursor()
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	// 1,000 attempts over the last three minutes, oldest first, four of them failed: GitHub lists
	// the newest 100 on page 1, so the failures fall on pages 1, 4, 7 and 10.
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
	slices.Reverse(failed) // newest first, the order the listing reaches them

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
	if got, want := h.requests(), []int64{failed[0].ID}; !slices.Equal(got, want) {
		t.Fatalf("the interrupted sweep requested %v, want %v: the failed delivery of the one page it finished", got, want)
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

// An operator's sweep, and the old App's sweep a deployment runs beside the running one, list back
// to the window they are given and leave the running sweep's cursor where it was: here two hours,
// over a cursor one interval old.
func TestASweepGivenAWindowListsToItsOwnBoundAndLeavesTheCursor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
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

// A sweep given a window that stops at its request cap keeps where its listing stopped, apart
// from the running sweep's progress, and the next sweep given a window takes it up after its own
// window, down to the bound the stopped one had: a burst too large for one such sweep, which a
// window that has moved on no longer reaches, still has every failure asked for, each once. Here
// each sweep looks back 30 minutes, every 30 minutes, and asks for at most 50; 200 of 600
// deliveries failed 25 minutes before the first.
func TestASweepGivenAWindowThatStopsAtItsCapKeepsWhereItStopped(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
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

// A sweep given a window that a limit or a hold stops before it finishes a page owes its whole
// window, and keeps it, so the next sweep given a window reads it after its own: a hold longer than
// the gap between such sweeps loses no failure. It keeps the window's bound too, so the next sweep
// reads back to that bound and no further. Here each sweep looks back 30 minutes, every 30
// minutes, and the first meets a limit before it lists anything; one failure lies inside its
// window and one 10 minutes before it.
func TestASweepGivenAWindowStoppedBeforeItsFirstPageKeepsItsWindow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-before-the-window", http.StatusServiceUnavailable, 40*time.Minute)
	failed := h.fail("guid-held-over", http.StatusServiceUnavailable, 25*time.Minute)
	if err := h.limits.Record(t.Context(), "redelivery", 10*time.Minute); err != nil {
		t.Fatalf("record the sweep's limit: %v", err)
	}
	if report := h.sweep(redeliver.Options{Since: h.clock.Now().Add(-30 * time.Minute)}); report.RateLimitedUntil.IsZero() || h.webhook.Listings() != 0 {
		t.Fatalf("the sweep inside its limit listed %d pages: %+v", h.webhook.Listings(), report)
	}
	ratelimittest.PassLimits(t, h.database) // the limits are judged by the database's clock
	h.clock.Advance(30 * time.Minute)
	h.sweep(redeliver.Options{Since: h.clock.Now().Add(-30 * time.Minute)})
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("the sweep after the held one requested %v, want %v: the failure the held sweep's window owed, and not the one before that window", got, want)
	}
	if slices.Contains(h.keys(), "since") {
		t.Fatal("the sweep that read the owed window left the progress in the bucket")
	}
}

// The same when the sweep fails to read its records: a sweep given a window reads its records
// before its listing, so a scan that fails stops it before its first page, and it still keeps its
// whole window. Here a record the scan cannot decode fails it, and two deliveries failed; the cap
// of one request is never reached.
func TestASweepGivenAWindowWhoseRecordScanFailsKeepsItsWindow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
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

// A first sweep has no cursor, so it lists the 72 hours GitHub keeps: a delivery that failed a
// minute inside them is asked for, and one a minute outside them is listed by nothing.
func TestTheFirstSweepListsTheSeventyTwoHoursGitHubKeeps(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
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
