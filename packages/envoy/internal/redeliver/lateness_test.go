package redeliver_test

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// widenedLine is the line a sweep logs when it widens the look-back (widenedUntil).
const widenedLine = "webhook redelivery widened its look-back: GitHub logged a failed attempt later than the look-back allows for"

// judgedFirst records a failed attempt, a second before now, of a delivery an earlier sweep closed,
// and runs the first sweep, which judges it, asks GitHub for nothing, and writes a cursor that
// measures; it returns that attempt.
func (h *harness) judgedFirst() githubtest.Delivery {
	h.t.Helper()
	newest := h.failClosed("guid-newest-judged", h.clock.Now().Add(-time.Second))
	if report := h.sweep(); !report.Complete {
		h.t.Fatalf("the first sweep is not complete: %+v", report)
	}
	if cursor := h.readCursor(); cursor.Judged == nil || !cursor.Measured {
		h.t.Fatalf("the first sweep's cursor names no judged attempt or is not marked measured: %+v", cursor)
	}
	return newest
}

// lateBelow records a failed attempt of guid that GitHub lists right below newer, by older than
// newer: one GitHub logged after a listing had read newer, so that listing never saw it.
func (h *harness) lateBelow(newer githubtest.Delivery, guid string, by time.Duration) githubtest.Delivery {
	h.t.Helper()
	return h.webhook.RecordListedBelow(newer, githubtest.Attempt{GUID: guid, Event: "workflow_job", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, newer.DeliveredAt.Add(-by))
}

// A failed attempt GitHub logs below the newest attempt a complete sweep judged, after that sweep
// listed, is one no sweep decided its delivery from, so the next sweep counts it late (lateness):
// inside the look-back it is caught, in late_caught=, and max_lateness= is the look-back the
// listing needed to reach it, the judged attempt's time less its own. Here it is 10 seconds older
// than the judged attempt. It is asked for once, and the sweep after, which lists it again, counts
// nothing: the first wrote it to its record as seen. A sweep that counted from anything but the
// record's seen would count it again.
func TestAFailureGitHubLogsLateIsCaughtAndMeasured(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	newest := h.judgedFirst()
	late := h.lateBelow(newest, "guid-late", 10*time.Second)
	h.clock.Advance(redeliver.Interval)

	runningSweep(h.sweeper())
	measured := []string{" redelivered=1 ", " widened=false ", " late=0 ", " late_caught=1 ", " max_lateness=10s ", " complete=true"}
	if got := h.logs.count("webhook redelivery sweep", measured...); got != 1 {
		t.Fatalf("the summary line carries %v %d times, want once:\n%s", measured, got, h.logs)
	}
	h.requireAskedFor("the sweep after the late failure", late)
	if got := fmt.Sprint(h.record("", "guid-late")["seen"]); got != strconv.FormatInt(late.ID, 10) {
		t.Fatalf("the late delivery's record holds seen %s, want %d, the attempt the sweep decided it from", got, late.ID)
	}

	h.clock.Advance(redeliver.Interval)
	runningSweep(h.sweeper())
	if got := h.logs.count("webhook redelivery sweep", " late_caught=1 "); got != 1 {
		t.Fatalf("%d summary lines count a late failure, want the first sweep's alone:\n%s", got, h.logs)
	}
	h.requireAskedFor("the sweep after that", late)
}

// A failure a sweep has decided its delivery from is not late when a later sweep lists it again,
// whether or not the delivery has closed: the record's seen says a sweep decided it
// (record.decidedFrom). Here GitHub refuses the redelivery request, so the delivery stays open and
// GitHub logs no newer attempt of it. The sweep after the request reads for its answer, finds none,
// and leaves the record waiting out its backoff; the sweep after that lists the same failure again
// inside the look-back, and counts nothing late. A sweep that judged lateness by the record being
// closed alone would count the failure late on every sweep that lists it until its delivery
// closed. The sweeps come 30 and 20 seconds apart: two minutes apart, a listing would end at the
// sweep before's start less two minutes, above the failure, and never list it again.
func TestAFailureAnOpenRecordWasDecidedFromIsNotLateAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	newest := h.judgedFirst()
	late := h.lateBelow(newest, "guid-late-open", 10*time.Second)
	h.webhook.Refuse(late.ID, http.StatusUnprocessableEntity)
	h.clock.Advance(30 * time.Second)

	runningSweep(h.sweeper())
	if got := h.logs.count("webhook redelivery sweep", " late_caught=1 ", " complete=true"); got != 1 {
		t.Fatalf("the sweep after the late failure counted it late on %d summary lines, want one:\n%s", got, h.logs)
	}
	if got := fmt.Sprint(h.record("", "guid-late-open")["seen"]); got != strconv.FormatInt(late.ID, 10) {
		t.Fatalf("the refused delivery's record holds seen %s, want %d, the attempt the sweep decided it from", got, late.ID)
	}

	h.clock.Advance(30 * time.Second)
	h.sweep()
	if got := h.record("", "guid-late-open")["awaiting"]; got != nil {
		t.Fatalf("the sweep after the refused request left the record awaiting %v, want its answer read", got)
	}

	h.clock.Advance(20 * time.Second)
	runningSweep(h.sweeper())
	if got := h.logs.count("webhook redelivery sweep", " waiting=1 ", " late_caught=0 ", " max_lateness=0s ", " complete=true"); got != 1 {
		t.Fatalf("the sweep that listed the decided failure again, its record waiting, carries waiting=1 and late_caught=0 on %d summary lines, want one:\n%s", got, h.logs)
	}
	h.requireAskedFor("the sweeps over the refused delivery", late)
}

// A cursor an older build wrote carries no measured, and the records that build decided hold no
// seen, so every failed attempt below its judged one would read as late: the sweep that reads such
// a cursor measures nothing. Here the cursor is written again without measured, and the failure
// GitHub logs late is still asked for, from inside the look-back, and counted in nothing.
func TestACursorWithoutMeasuredMeasuresNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	newest := h.judgedFirst()
	h.rewriteCursor(func(members map[string]any) { delete(members, "measured") })
	late := h.lateBelow(newest, "guid-late", 10*time.Second)
	h.clock.Advance(redeliver.Interval)

	runningSweep(h.sweeper())
	unmeasured := []string{" redelivered=1 ", " late=0 ", " late_caught=0 ", " max_lateness=0s ", " complete=true"}
	if got := h.logs.count("webhook redelivery sweep", unmeasured...); got != 1 {
		t.Fatalf("the summary line carries %v %d times, want once:\n%s", unmeasured, got, h.logs)
	}
	h.requireAskedFor("the sweep after a cursor without measured", late)
	if !h.readCursor().Measured {
		t.Fatal("the complete sweep wrote a cursor not marked measured")
	}
}

// A sweep after an unfinished listing measures nothing: the attempts that listing did not reach lie
// below the newest one it judged, and no sweep decided them, though GitHub logged them on time.
// Here GitHub logs a failure on time, then 150 failed attempts of a delivery an earlier sweep
// closed, and the sweep after the first reads one page and fails at the second, so it never reaches
// the failure. The sweep after it takes the listing up, asks for the failure, and counts it in
// nothing.
func TestASweepAfterAnUnfinishedListingMeasuresNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.judgedFirst()
	start := h.clock.Now()
	h.clock.Advance(redeliver.Interval)
	onTime := h.deliverAt("guid-on-time", "workflow_job", http.StatusServiceUnavailable, start.Add(time.Second))
	h.failClosedEvenly(150, "guid-closed-filler", start.Add(2*time.Second), h.clock.Now())
	h.webhook.FailListingAfter(1, http.StatusBadGateway)
	if _, err := h.sweeper().Sweep(t.Context()); err == nil {
		t.Fatal("the sweep whose second listing request GitHub answered 502 returned no error")
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("the interrupted sweep requested %v, want nothing: the one page it read holds no failure of an open delivery", got)
	}

	h.clock.Advance(redeliver.Interval)
	runningSweep(h.sweeper())
	unmeasured := []string{" resumed=true ", " redelivered=1 ", " late=0 ", " late_caught=0 ", " max_lateness=0s ", " complete=true"}
	if got := h.logs.count("webhook redelivery sweep", unmeasured...); got != 1 {
		t.Fatalf("the summary line carries %v %d times, want once:\n%s", unmeasured, got, h.logs)
	}
	h.requireAskedFor("the sweep that took up the unfinished listing", onTime)
}

// A sweep that finds a failed attempt GitHub logged later than half the look-back (widenAt, 15
// seconds) widens the look-back for a day (widenFor): it writes widened_until into its cursor and
// says so once, at WARN. One 16 seconds late widens it; one 14 seconds late, under the bound, does
// not. Every sweep of the day after the widening is widened, and the first sweep 24 hours on is not.
func TestALatenessPastHalfTheLookBackWidensItForADay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		lateness time.Duration
		widens   bool
	}{
		{16 * time.Second, true},
		{14 * time.Second, false},
	} {
		t.Run(tc.lateness.String(), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			newest := h.judgedFirst()
			late := h.lateBelow(newest, "guid-late", tc.lateness)
			h.clock.Advance(redeliver.Interval)
			measuring := h.clock.Now()

			report := h.sweep()
			if got := outcome(report, "guid-late"); got != redeliver.Redelivered {
				t.Fatalf("the late delivery's outcome %q, want %q", got, redeliver.Redelivered)
			}
			if report.LateCaught != 1 || report.MaxLateness != tc.lateness || report.Widened {
				t.Fatalf("the sweep counted %d late failures caught, a most lateness of %s and widened=%t; want 1, %s and false",
					report.LateCaught, report.MaxLateness, report.Widened, tc.lateness)
			}
			h.requireAskedFor("the sweep that measured the late failure", late)
			until := h.readCursor().WidenedUntil
			if !tc.widens {
				if !until.IsZero() || h.logs.count(widenedLine) != 0 {
					t.Fatalf("a failure %s late widened the look-back until %s, logging it %d times; want no widening", tc.lateness, until, h.logs.count(widenedLine))
				}
				return
			}
			if want := measuring.Add(24 * time.Hour); !until.Equal(want) {
				t.Fatalf("the cursor says the look-back is widened until %s, want %s, a day after the sweep that found the failure", until.Format(time.RFC3339), want.Format(time.RFC3339))
			}
			if got := h.logs.count(widenedLine, "level=WARN", " max_lateness=16s ", " widen_at=15s "); got != 1 {
				t.Fatalf("the widening logged %d times, want once:\n%s", got, h.logs)
			}

			h.clock.Advance(until.Add(-time.Second).Sub(h.clock.Now()))
			if report := h.sweep(); !report.Widened {
				t.Fatalf("the sweep a second before the widening ends is not widened: %+v", report)
			}
			h.clock.Advance(time.Second)
			if report := h.sweep(); report.Widened {
				t.Fatalf("the sweep 24 hours after the widening is still widened: %+v", report)
			}
			if got := h.logs.count(widenedLine); got != 1 {
				t.Fatalf("the widening logged %d times over the day, want once:\n%s", got, h.logs)
			}
		})
	}
}

// A sweep that finds a failed attempt later than widenAt widens the look-back even when it does not
// finish: a sweep cut short writes no cursor, and the failure it decided now holds its seen, so no
// later sweep would count it late again and widen. Here GitHub logs a failure 16 seconds below the
// judged attempt and then rate-limits the request for it, which stops the sweep; the cursor says
// the look-back is widened for a day from that sweep.
func TestASweepCutShortStillWidensTheLookBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	newest := h.judgedFirst()
	h.lateBelow(newest, "guid-late-limited", 16*time.Second)
	h.clock.Advance(redeliver.Interval)
	measuring := h.clock.Now()
	h.webhook.Limit(http.MethodPost, http.StatusForbidden, nil)

	report := h.sweep()
	if report.Complete || report.MaxLateness != 16*time.Second {
		t.Fatalf("the sweep the limit stopped is complete=%t with a most lateness of %s, want false and 16s", report.Complete, report.MaxLateness)
	}
	if until, want := h.readCursor().WidenedUntil, measuring.Add(24*time.Hour); !until.Equal(want) {
		t.Fatalf("the cursor says the look-back is widened until %s, want %s, a day after the cut-short sweep that found the failure",
			until.Format(time.RFC3339), want.Format(time.RFC3339))
	}
}

// The widening a sweep measured outlives a cursor another sweep writes between this one's read
// and its write: the cursor is read again and widened, and the other sweep's cursor otherwise
// stands. Without that, the measuring failure now holds its seen, no later sweep would measure it
// again, and the look-back would stay narrow. Here the other sweep's cursor moves at on a minute
// and names no widening.
func TestAWideningOutlivesACursorWrittenMeanwhile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.judgedFirst()
	peerAt := h.clock.Now().Add(time.Minute).UTC().Truncate(time.Second)
	until := h.clock.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	err := h.sweeper().WidenCursorRacing(t.Context(), until, func() {
		h.rewriteCursor(func(members map[string]any) {
			members["at"] = peerAt.Format(time.RFC3339)
			delete(members, "widened_until")
		})
	})
	if err != nil {
		t.Fatalf("widen the cursor: %v", err)
	}
	cursor := h.readCursor()
	if !cursor.WidenedUntil.Equal(until) || !cursor.At.Equal(peerAt) {
		t.Fatalf("the cursor is at %s widened until %s, want the other sweep's %s widened until %s",
			cursor.At.Format(time.RFC3339), cursor.WidenedUntil.Format(time.RFC3339), peerAt.Format(time.RFC3339), until.Format(time.RFC3339))
	}
}

// A complete sweep whose cursor write meets another sweep's cursor still widens the look-back: its
// own cursor is dropped, and the widening it measured is written into the other's (widenCursor).
// Here GitHub logs a failure 16 seconds below the judged attempt, and another sweep writes its
// cursor, a minute on and with no widening, while this one asks GitHub for that failure's delivery.
func TestACompleteSweepWhoseCursorWriteLostStillWidens(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	newest := h.judgedFirst()
	late := h.lateBelow(newest, "guid-late-raced", 16*time.Second)
	h.clock.Advance(redeliver.Interval)
	measuring := h.clock.Now()
	peerAt := measuring.Add(time.Minute).UTC().Truncate(time.Second)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int {
		h.rewriteCursor(func(members map[string]any) {
			members["at"] = peerAt.Format(time.RFC3339)
			delete(members, "widened_until")
		})
		return http.StatusOK
	})

	report := h.sweep()
	if !report.Complete || report.MaxLateness != 16*time.Second {
		t.Fatalf("the sweep is complete=%t with a most lateness of %s, want true and 16s", report.Complete, report.MaxLateness)
	}
	h.requireAskedFor("the sweep whose cursor write lost", late)
	cursor := h.readCursor()
	if want := measuring.Add(24 * time.Hour); !cursor.WidenedUntil.Equal(want) || !cursor.At.Equal(peerAt) {
		t.Fatalf("the cursor is at %s widened until %s, want the other sweep's %s widened until %s",
			cursor.At.Format(time.RFC3339), cursor.WidenedUntil.Format(time.RFC3339), peerAt.Format(time.RFC3339), want.Format(time.RFC3339))
	}
}

// While the look-back is widened, the newest attempts are listed back to the cursor less two
// minutes (cursorOverlap), not 30 seconds below the judged attempt, so a failure GitHub logged a
// minute below the judged attempt is listed, though the look-back would have ended the listing
// above it: one the look-back missed. It is decided as any other and asked for once, counted in
// late=, logged at WARN with lateness=1m0s and its outcome, and its request is counted under the
// caller webhook_redelivery_late (redeliver.LateCaller). Such a failure needs more than widenAt,
// so it moves the widening on a day from this sweep, without saying so again. The control, not
// widened, lists back 30 seconds below the judged attempt and never reaches the failure.
func TestAWidenedSweepFindsAFailureTheLookBackMissed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		widened bool
	}{
		{"widened", true},
		{"control_not_widened", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			newest := h.judgedFirst()
			cursorAt := h.cursor()
			if tc.widened {
				h.rewriteCursor(func(members map[string]any) {
					members["widened_until"] = cursorAt.Add(24 * time.Hour).Format(time.RFC3339)
				})
			}
			missed := h.lateBelow(newest, "guid-missed", time.Minute)
			h.clock.Advance(redeliver.Interval)
			sweptAt := h.clock.Now()

			runningSweep(h.sweeper())
			if !tc.widened {
				since := newest.DeliveredAt.Add(-redeliver.ListingLookback)
				line := []string{" since=" + since.Format(time.RFC3339) + " ", " widened=false ", " late=0 "}
				if got := h.logs.count("webhook redelivery sweep", line...); got != 1 {
					t.Fatalf("the summary line carries %v %d times, want once:\n%s", line, got, h.logs)
				}
				if got := h.requests(); len(got) != 0 {
					t.Fatalf("the sweep that was not widened asked GitHub for %v, want nothing: the look-back ends above the failure", got)
				}
				return
			}
			since := cursorAt.Add(-redeliver.CursorOverlap)
			line := []string{
				" since=" + since.Format(time.RFC3339) + " ", " redelivered=1 ",
				" widened=true ", " late=1 ", " late_caught=0 ", " max_lateness=1m0s ", " complete=true",
			}
			if got := h.logs.count("webhook redelivery sweep", line...); got != 1 {
				t.Fatalf("the summary line carries %v %d times, want once:\n%s", line, got, h.logs)
			}
			missedLine := []string{"level=WARN", " guid=guid-missed ", " lateness=1m0s ", " lookback=30s ", " outcome=redelivered"}
			if got := h.logs.count("webhook redelivery found a failed attempt the look-back missed", missedLine...); got != 1 {
				t.Fatalf("the missed failure logged %d times with %v, want once:\n%s", got, missedLine, h.logs)
			}
			h.requireAskedFor("the widened sweep", missed)
			if late, own := h.requestCount("redeliver", redeliver.LateCaller), h.requestCount("redeliver", redeliver.Caller); late != 1 || own != 0 {
				t.Fatalf("the missed failure's request counted %d times under %s and %d under %s, want once under %s alone",
					late, redeliver.LateCaller, own, redeliver.Caller, redeliver.LateCaller)
			}
			if got := h.requestCount("list", redeliver.LateCaller); got != 0 {
				t.Fatalf("%d listing requests counted under %s, want none: a listing is no request for a missed failure", got, redeliver.LateCaller)
			}
			if until, want := h.readCursor().WidenedUntil, sweptAt.Add(24*time.Hour); !until.Equal(want) {
				t.Fatalf("the cursor says the look-back is widened until %s, want %s, a day after the sweep that found the missed failure", until.Format(time.RFC3339), want.Format(time.RFC3339))
			}
			if got := h.logs.count(widenedLine); got != 0 {
				t.Fatalf("a sweep already widened said it widened the look-back %d times, want none:\n%s", got, h.logs)
			}
		})
	}
}

// A delivery whose next request is not due yet waits, and its record still takes the newest failed
// attempt the sweep decided it from as seen: the write a measure of GitHub's lateness costs. Here
// GitHub redelivers the delivery as another failed attempt, and the sweep a minute on, inside the
// backoff, writes that attempt's id. A record left at the first attempt would make a later sweep
// read the second as late.
func TestADeliveryThatWaitsKeepsItsNewestFailedAttemptAsSeen(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	failed := h.fail("guid-waits", http.StatusServiceUnavailable, 10*time.Second)
	if got := outcome(h.sweep(), "guid-waits"); got != redeliver.Redelivered {
		t.Fatalf("the first sweep's outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got := fmt.Sprint(h.record("", "guid-waits")["seen"]); got != strconv.FormatInt(failed.ID, 10) {
		t.Fatalf("the record holds seen %s after the request, want %d, the attempt it named", got, failed.ID)
	}
	log := h.webhook.Log()
	redelivery := log[len(log)-1]
	if redelivery.GUID != "guid-waits" || redelivery.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GitHub's newest attempt is %+v, want the failed redelivery of guid-waits", redelivery)
	}

	h.clock.Advance(time.Minute)
	if got := outcome(h.sweep(), "guid-waits"); got != redeliver.Waiting {
		t.Fatalf("the sweep inside the backoff: outcome %q, want %q", got, redeliver.Waiting)
	}
	record := h.record("", "guid-waits")
	if got := fmt.Sprint(record["seen"]); got != strconv.FormatInt(redelivery.ID, 10) {
		t.Fatalf("the waiting record holds seen %s, want %d, the newest failed attempt the sweep decided it from", got, redelivery.ID)
	}
	if got := fmt.Sprint(record["attempts"]); got != "1" {
		t.Fatalf("the waiting record holds %s attempts, want the one request", got)
	}
}

// Every request a sweep sends GitHub is counted (redeliver.RequestsMetric): each page of its
// listing under call="list" and each redelivery request under call="redeliver", refused ones among
// them, all under caller="webhook_redelivery". Here a first sweep lists two pages, 150 failed
// attempts of a delivery an earlier sweep closed and two failures, and asks for both failures, one
// of which GitHub refuses.
func TestASweepCountsItsListingPagesAndRedeliveryRequests(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.failClosedEvenly(150, "guid-closed-filler", h.clock.Now().Add(-time.Minute), h.clock.Now())
	h.fail("guid-accepted", http.StatusServiceUnavailable, 2*time.Minute)
	refused := h.fail("guid-refused", http.StatusServiceUnavailable, 2*time.Minute)
	h.webhook.Refuse(refused.ID, http.StatusUnprocessableEntity)

	report := h.sweep()
	if report.ListingRequests != 2 || len(h.requests()) != 2 {
		t.Fatalf("the sweep sent %d listing requests and %d redelivery requests, want 2 and 2", report.ListingRequests, len(h.requests()))
	}
	for _, want := range []struct {
		call, caller string
		count        int64
	}{
		{"list", redeliver.Caller, 2},
		{"redeliver", redeliver.Caller, 2},
		{"list", redeliver.LateCaller, 0},
		{"redeliver", redeliver.LateCaller, 0},
	} {
		if got := h.requestCount(want.call, want.caller); got != want.count {
			t.Errorf("the requests counter holds %d for call=%q caller=%q, want %d:\n%s", got, want.call, want.caller, want.count,
				h.registry.Text(redeliver.RequestsMetric))
		}
	}
}
