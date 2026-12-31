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

func (h *harness) closeRecord(guid string) {
	h.t.Helper()
	if _, err := h.state.Put(redeliver.RecordKey("", guid), []byte(`{"attempts":1,"delivered":true}`)); err != nil {
		h.t.Fatalf("close the record of %s: %v", guid, err)
	}
}

func (h *harness) failClosed(guid string, at time.Time) githubtest.Delivery {
	h.t.Helper()
	h.closeRecord(guid)
	return h.deliverAt(guid, "workflow_job", http.StatusServiceUnavailable, at)
}

func (h *harness) failClosedEvenly(n int, guid string, from, to time.Time) {
	h.t.Helper()
	h.closeRecord(guid)
	gap := to.Sub(from) / time.Duration(n)
	for i := range n {
		h.deliverAt(guid, "workflow_job", http.StatusServiceUnavailable, from.Add(time.Duration(i)*gap))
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

func TestASweepsMixedListingStaysWithinMainsRequestCount(t *testing.T) {
	t.Parallel()
	const budget = 5000
	for _, rate := range []struct {
		name      string
		perTenSec int
		listings  int
	}{
		{"today's 23.7 a second", 237, 57},
		{"workflow_job's 28 a second", 280, 68},
		{"both, 51.7 a second", 517, 125},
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
			if listings != rate.listings {
				t.Fatalf("one sweep sent %d listing requests for %d attempts, want the %d requests measured on main", listings, sinceCursor, rate.listings)
			}
			h.requireListingLine(listings, sinceCursor)
			if got := h.logs.count("webhook redelivery sweep", fmt.Sprintf(" app_calls=%d ", listings), " rate_resource=core ",
				fmt.Sprintf(" rate_limit=%d ", budget), fmt.Sprintf(" rate_remaining=%d ", budget-listings)); got != 1 {
				t.Fatalf("the pass line names app_calls=%d, rate_resource=core, rate_limit=%d and rate_remaining=%d %d times, want once:\n%s",
					listings, budget, budget-listings, got, h.logs)
			}
		})
	}
}

func TestASweepLeavesTwentyPercentOfTheAppsBudgetToItsOtherCalls(t *testing.T) {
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
		t.Fatalf("the sweep sent %d listing requests, want 40: ten requests remain and one is reserved for the due redelivery", len(firstSweep))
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

// The floor is 20% of the App's limit: an answer that leaves exactly that many requests lets the
// sweep go on, and one that leaves one fewer stops it. At GitHub's installation budget of 5,000 an
// hour the sweep stops with fewer than 1,000 requests left.
func TestTheSweepStopsBelowTwentyPercentOfTheAppsBudget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		limit, remaining int64
		stops            bool
	}{
		{5000, 1001, false},
		{5000, 1000, false},
		{5000, 999, true},
		{5000, 0, true},
		{50, 10, false},
		{50, 9, true},
	} {
		if got := redeliver.UnderBudgetFloor(row.limit, row.remaining); got != row.stops {
			t.Errorf("an answer leaving %d of %d requests: stops %t, want %t", row.remaining, row.limit, got, row.stops)
		}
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
	report, err := sweeper.Sweep(t.Context())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return report
}

func TestAtTwentyEightDeliveriesASecondADeliveryThatGotNoAnswerIsRedelivered(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	h.deliverEvenly(28*180, "workflow_job", now.Add(-4*time.Minute), now.Add(-time.Minute))
	unanswered := h.deliverAt("guid-no-answer", "workflow_job", 0, now.Add(-time.Minute))
	h.deliverEvenly(28*60, "workflow_job", now.Add(-time.Minute+time.Millisecond), now)

	report := h.sweep()
	if got := outcome(report, "guid-no-answer"); got != redeliver.Redelivered {
		t.Fatalf("the delivery that got no answer: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{unanswered.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
}

func TestAnInterruptedListingResumesAtItsFirstUnfinishedPage(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	cursor := h.cursor()
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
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
	slices.Reverse(failed)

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
	if got, want := h.requests(), ids(failed[:1]); !slices.Equal(got, want) {
		t.Fatalf("the interrupted listing sent redelivery requests %v, want %v: the failure on the page it read", got, want)
	}
	if pending := h.pendingOf(failed[0].GUID); pending == "" {
		t.Fatal("the interrupted listing did not persist the failed delivery on the page it read")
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

const (
	progressNotWritten = "webhook redelivery listing progress not written; the next sweep reads again what this one read"
	cursorNotWritten   = "webhook redelivery cursor not written"
)

// A sweep writes its listing progress after each page it reads. Once it has read the listing to
// the end, it writes its cursor and deletes its progress. A write that fails is logged and the sweep
// goes on. After a failed progress write, the next sweep reads again the pages the failed sweep read
// after its last progress write that landed. After a failed cursor write, it reads again every page
// the failed sweep read, because the sweep deletes its progress all the same. When every write
// lands, the next sweep reads again only the newest page, which every sweep reads. Here the listing
// has five pages. The failed sweep stops at a 502 on its fourth listing request, or it reads all
// five pages. Each failure on the pages is of a closed delivery, so GitHub gets no redelivery
// request.
func TestASweepAfterAFailedListingWriteReadsAgainOnlyPagesTheFailedSweepRead(t *testing.T) {
	t.Parallel()
	const pages, stopAfter = 5, 3
	for _, tc := range []struct {
		name          string
		call, key     string
		refuseFrom    int
		whole         bool
		warning       string
		gets, repeats int
	}{
		{name: "every write lands", gets: 3, repeats: 1},
		{name: "no progress write lands", call: "Put", key: "listing", refuseFrom: 1, warning: progressNotWritten, gets: 5, repeats: 3},
		{name: "the third progress write fails", call: "Put", key: "listing", refuseFrom: 3, warning: progressNotWritten, gets: 4, repeats: 2},
		{name: "the whole listing read and every write lands", whole: true, gets: 1, repeats: 1},
		{name: "the whole listing read and the cursor write fails", call: "Update", key: "cursor", refuseFrom: 1, whole: true, warning: cursorNotWritten, gets: pages, repeats: pages},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.sweep()
			start := h.clock.Now()
			h.clock.Advance(10 * time.Minute)
			h.failClosedEvenly(pages*100, "guid-closed-filler", start.Add(time.Minute), start.Add(6*time.Minute))

			failing := h.sweeper()
			if tc.call != "" {
				writes := 0
				failing, _ = h.sweeperOver(refusingCall{KeyValue: h.state.Legacy(), call: tc.call, prefix: tc.key, when: func() bool {
					writes++
					return writes >= tc.refuseFrom
				}})
			}
			before := len(h.webhook.ListingCursors())
			if !tc.whole {
				h.webhook.FailListingAfter(stopAfter, http.StatusBadGateway)
			}
			report, err := failing.Sweep(t.Context())
			sent := h.webhook.ListingCursors()[before:]
			read := sent
			if tc.whole {
				if err != nil || !report.Complete || len(sent) != pages {
					t.Fatalf("checkpoint setup: the sweep that read the whole listing answered %v, is complete=%t and sent %d listing requests, want no error, complete and %d",
						err, report.Complete, len(sent), pages)
				}
			} else {
				if err == nil || len(sent) != stopAfter+1 {
					t.Fatalf("checkpoint setup: the sweep whose listing request %d GitHub answered 502 answered %v after %d listing requests, want an error after %d",
						stopAfter+1, err, len(sent), stopAfter+1)
				}
				read = sent[:stopAfter]
			}
			for _, warning := range []string{progressNotWritten, cursorNotWritten} {
				n := h.logs.count(warning, "level=WARN")
				if want := warning == tc.warning; (n > 0) != want {
					t.Fatalf("checkpoint fault: the failed sweep logged %q %d times, want it logged=%t:\n%s", warning, n, want, h.logs)
				}
			}

			h.clock.Advance(30 * time.Second)
			before = len(h.webhook.ListingCursors())
			next := runSweep(t, h.sweeper())
			again := h.webhook.ListingCursors()[before:]
			repeats := 0
			for _, cursor := range again {
				if slices.Contains(read, cursor) {
					repeats++
				}
			}
			t.Logf("the next sweep sent %d listing requests, %d of them for pages the failed sweep read", len(again), repeats)
			if len(again) != tc.gets || repeats != tc.repeats {
				t.Errorf("checkpoint next-sweep-gets: the next sweep sent listing requests for the cursors %q, %d of them for pages the failed sweep read (%q), want %d requests and %d pages read again",
					again, repeats, read, tc.gets, tc.repeats)
			}
			if !next.Complete || len(h.requests()) != 0 {
				t.Errorf("the next sweep is complete=%t and GitHub got the redelivery requests %v, want complete and none", next.Complete, h.requests())
			}
			if got := h.cursor(); !got.Equal(h.clock.Now()) {
				t.Errorf("the next sweep wrote the cursor %s, want its start %s", got.Format(time.RFC3339), h.clock.Now().Format(time.RFC3339))
			}
		})
	}
}

func runManualSweep(t *testing.T, sweeper *redeliver.Sweeper, since time.Duration) redeliver.Report {
	t.Helper()
	report, err := sweeper.SweepSince(t.Context(), since, false)
	if err != nil {
		t.Fatalf("sweep given a window: %v", err)
	}
	return report
}

func TestASweepGivenAWindowListsToItsOwnBoundAndLeavesTheCursor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	cursor := h.cursor()
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	h.deliverAt("guid-too-old", "check_run", http.StatusServiceUnavailable, now.Add(-130*time.Minute))
	h.deliverEvenly(300, "check_run", now.Add(-125*time.Minute), now.Add(-110*time.Minute))
	older := h.deliverAt("guid-110m", "check_run", http.StatusServiceUnavailable, now.Add(-110*time.Minute))
	h.deliverEvenly(300, "check_run", now.Add(-109*time.Minute), now.Add(-90*time.Minute))
	newer := h.deliverAt("guid-90m", "check_run", http.StatusServiceUnavailable, now.Add(-90*time.Minute))
	h.deliverEvenly(300, "check_run", now.Add(-89*time.Minute), now)

	runManualSweep(t, h.sweeper(), 2*time.Hour)
	if got, want := h.requests(), []int64{newer.ID, older.ID}; !slices.Equal(got, want) {
		t.Fatalf("the sweep over two hours requested %v, want %v: both failures inside its window and none before it", got, want)
	}
	if got := h.cursor(); !got.Equal(cursor) {
		t.Fatalf("the sweep given a window moved the cursor from %s to %s", cursor.Format(time.RFC3339), got.Format(time.RFC3339))
	}
}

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
		if _, err := sweeper.SweepSince(t.Context(), 30*time.Minute, false); err != nil {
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
	h.putHold(h.clock.Now().Add(10 * time.Minute))
	if report := runManualSweep(t, h.sweeper(), 30*time.Minute); report.RateLimitedUntil.IsZero() || h.webhook.Listings() != 0 {
		t.Fatalf("the sweep inside its limit listed %d pages: %+v", h.webhook.Listings(), report)
	}
	h.clock.Advance(30 * time.Minute)
	runManualSweep(t, h.sweeper(), 30*time.Minute)
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("the sweep after the held one requested %v, want %v: the failure the held sweep's window owed", got, want)
	}
	if slices.Contains(h.keys(), "since") {
		t.Fatal("the sweep that read the owed window left the progress in the bucket")
	}
}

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
	if _, err := capped.SweepSince(t.Context(), 30*time.Minute, false); err == nil {
		t.Fatal("the sweep whose record scan met a garbled record returned no error")
	}
	if err := h.state.Delete("guid.guid-garbled"); err != nil {
		t.Fatalf("delete the garbled record: %v", err)
	}
	h.clock.Advance(30 * time.Minute)
	runManualSweep(t, h.sweeper(), 30*time.Minute)
	if got, want := h.requests(), []int64{older.ID, newer.ID}; !slices.Equal(got, want) {
		t.Fatalf("requests %v, want %v: both failures the failed sweep's window still owed, oldest first", got, want)
	}
}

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
	h.requireAskedFor("the sweep the cap cut", newest[1], newest[2], newest[3])
	h.clock.Advance(redeliver.Interval)
	h.cappedSweep(3)
	h.requireAskedFor("the sweep after the cut", newest[1], newest[2], newest[3], newest[0])
}
