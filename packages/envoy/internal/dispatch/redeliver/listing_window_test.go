package redeliver_test

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
)

// deliverEvery records an OK attempt every gap from window ago up to now, oldest first, as GitHub
// records the attempts of an App webhook the receiver takes, and answers how many it recorded.
func (h *harness) deliverEvery(gap, window time.Duration) int {
	recorded := 0
	for ago := window; ago > 0; ago -= gap {
		h.webhook.Record(githubapptest.Attempt{GUID: fmt.Sprintf("guid-ok-%d", h.clock.Now().Add(-ago).UnixNano()), Event: "check_run", Payload: []byte(`{}`)},
			"completed", 7, http.StatusOK, h.clock.Now().Add(-ago))
		recorded++
	}
	return recorded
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

// A sweep with a cursor lists GitHub's deliveries back to its cursor less cursorOverlap and no
// further: GitHub pages the listing 100 attempts at a time, newest first, so the sweep sends one
// request for each hundred attempts since that moment and one more for the page that reaches past
// it. Here GitHub delivered an event every ten seconds for seventy minutes before the first sweep
// and for the interval after it, so the window Lookback names holds about four hundred attempts and
// the window back to the cursor two dozen. The running sweep's pass line names the requests it
// sent.
func TestASweepWithACursorListsOnlyBackToIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.deliverEvery(10*time.Second, 70*time.Minute)
	h.sweep(redeliver.Options{})
	cursor := h.cursor()
	if cursor.IsZero() {
		t.Fatal("the first sweep wrote no cursor")
	}
	h.clock.Advance(redeliver.Interval)
	h.deliverEvery(10*time.Second, redeliver.Interval)

	before := h.webhook.Listings()
	runningSweep(h.sweeper())
	listings := h.webhook.Listings() - before

	sinceCursor := h.attemptsSince(cursor.Add(-redeliver.CursorOverlap))
	inLookback := h.attemptsSince(h.clock.Now().Add(-redeliver.Lookback))
	t.Logf("listing requests of one sweep with a cursor: %d (%d attempts since its cursor less the overlap, %d inside Lookback)",
		listings, sinceCursor, inLookback)
	if want := sinceCursor/100 + 1; listings != want {
		t.Fatalf("one sweep with a cursor sent %d listing requests, want %d: the %d attempts since its cursor less the overlap, 100 to a page, and the page that reaches past them",
			listings, want, sinceCursor)
	}
	if got := h.logs.count("webhook redelivery sweep", fmt.Sprintf(" listing_requests=%d", listings), fmt.Sprintf(" listed_attempts=%d", sinceCursor)); got != 1 {
		t.Fatalf("the pass line names listing_requests=%d and listed_attempts=%d %d times, want once:\n%s", listings, sinceCursor, got, h.logs)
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
// brings the delivery back once its backoff is up. The running sweep waits an interval between
// sweeps, so each request is made by the first sweep at or after nine tenths of its backoff.
func TestAFailingDeliveryIsAskedForAgainOnItsBackoff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubapptest.Attempt) int { return http.StatusServiceUnavailable })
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
