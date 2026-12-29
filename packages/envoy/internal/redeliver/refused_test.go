package redeliver_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// The listener answers 400 to a delivery it refuses as sent, its headers or its complete body,
// which each redelivery of it meets again; but a listener of an older build, or a proxy in front of
// it, answers 400 to a body it did not receive whole too, which a redelivery gets through. So the
// sweep closes no delivery on a 400: it asks for it as for one answered 422, an hour after its
// attempt at the soonest, then an hour after that request, and so on doubling. Here the attempt is
// such a cut-short body, refused 400, and the first redelivery is refused 400 again.
func TestADeliveryTheListenerRefused400IsAskedForSlowlyAndNeverClosed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusBadRequest })
	failed := h.fail("guid-400", http.StatusBadRequest, time.Minute)

	if got := outcome(h.sweep(), "guid-400"); got != redeliver.Waiting {
		t.Fatalf("a minute after the 400: outcome %q, want %q: a 400 closes nothing", got, redeliver.Waiting)
	}
	due := failed.DeliveredAt.Add(time.Hour)
	if got := h.recordTime("guid-400", "next_attempt_at"); !got.Equal(due) {
		t.Fatalf("the record holds next_attempt_at %s, want %s, an hour after the 400", got, due)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("redelivery requests %v before the 400's hour, want none", got)
	}
	for i, wait := range []time.Duration{time.Hour, 2 * time.Hour} {
		h.clock.Set(due)
		if got := outcome(h.sweep(), "guid-400"); got != redeliver.Redelivered {
			t.Fatalf("request %d, due at %s: outcome %q, want %q", i+1, due, got, redeliver.Redelivered)
		}
		if got := len(h.requests()); got != i+1 {
			t.Fatalf("requests by %s = %d, want %d", due, got, i+1)
		}
		due = due.Add(wait)
		if got := h.recordTime("guid-400", "next_attempt_at"); !got.Equal(due) {
			t.Fatalf("after request %d the record holds next_attempt_at %s, want %s, %s after it", i+1, got, due, wait)
		}
	}
	if record := h.record("", "guid-400"); record["delivered"] == true || record["expired"] == true {
		t.Fatalf("the record of a delivery refused 400 is closed: %v", record)
	}
}

// The listener answers 422 to a refusal that holds until a state or a setting changes, such as a
// head's CI record past its bound, so a request soon after it is refused again. The sweep asks for
// such a delivery an hour after its attempt at the soonest, and after each request waits an hour
// that doubles with each request up to 24 hours. Here every redelivery is refused 422 again.
func TestADeliveryTheListenerRefused422IsAskedForAnHourAfterItsAttemptThenOnADoublingWait(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusUnprocessableEntity })
	failed := h.fail("guid-for-now", http.StatusUnprocessableEntity, time.Minute)

	if got := outcome(h.sweep(), "guid-for-now"); got != redeliver.Waiting {
		t.Fatalf("a minute after the refused attempt: outcome %q, want %q", got, redeliver.Waiting)
	}
	due := failed.DeliveredAt.Add(time.Hour)
	if got := h.recordTime("guid-for-now", "next_attempt_at"); !got.Equal(due) {
		t.Fatalf("the record holds next_attempt_at %s, want %s, an hour after the refused attempt", got, due)
	}
	for i, wait := range []time.Duration{time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 16 * time.Hour, 24 * time.Hour} {
		h.clock.Set(due.Add(-time.Second))
		if got := outcome(h.sweep(), "guid-for-now"); got != redeliver.Waiting {
			t.Fatalf("a second before request %d is due at %s: outcome %q, want %q", i+1, due, got, redeliver.Waiting)
		}
		h.clock.Set(due)
		if got := outcome(h.sweep(), "guid-for-now"); got != redeliver.Redelivered {
			t.Fatalf("request %d, due at %s: outcome %q, want %q", i+1, due, got, redeliver.Redelivered)
		}
		if got := len(h.requests()); got != i+1 {
			t.Fatalf("requests by %s = %d, want %d", due, got, i+1)
		}
		due = due.Add(wait)
		if got := h.recordTime("guid-for-now", "next_attempt_at"); !got.Equal(due) {
			t.Fatalf("after request %d the record holds next_attempt_at %s, want %s, %s after it", i+1, got, due, wait)
		}
	}
	h.clock.Set(due.Add(-time.Second))
	h.sweep()
	if got := len(h.requests()); got != 6 {
		t.Fatalf("requests %d before the seventh is due, want 6", got)
	}
	if got, want := h.recordTime("guid-for-now", "next_attempt_at"), due; !got.Equal(want) {
		t.Fatalf("the record holds next_attempt_at %s, want %s", got, want)
	}
}

// A sweep sends at most two requests for deliveries the listener answered 400 or 422, together;
// each other such delivery due then waits an hour more, with next_attempt_at written, so the index
// brings it back. A delivery that failed another way is asked for as before. This bounds what the
// refusals cost: at most two requests a sweep, so at most 68 an hour at the shortest wait between
// sweeps (108 seconds), all inside the hook's hourly call allowance.
func TestASweepAsksForAtMostTwoDeliveriesTheListenerRefused400Or422(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusUnprocessableEntity })
	refused := map[string]int{
		"guid-400-a": http.StatusBadRequest, "guid-400-b": http.StatusBadRequest,
		"guid-422-a": http.StatusUnprocessableEntity, "guid-422-b": http.StatusUnprocessableEntity,
	}
	for guid, code := range refused {
		h.fail(guid, code, 2*time.Hour)
	}
	h.fail("guid-503", http.StatusServiceUnavailable, 2*time.Hour)

	report := h.sweep()
	now := h.clock.Now()
	var asked, waiting []string
	for guid := range refused {
		switch got := outcome(report, guid); got {
		case redeliver.Redelivered:
			asked = append(asked, guid)
		case redeliver.Waiting:
			waiting = append(waiting, guid)
			if at := h.recordTime(guid, "next_attempt_at"); !at.Equal(now.Add(time.Hour)) {
				t.Errorf("%s waits with next_attempt_at %s, want %s, an hour after the sweep", guid, at, now.Add(time.Hour))
			}
		default:
			t.Fatalf("%s: outcome %q, want %q or %q", guid, got, redeliver.Redelivered, redeliver.Waiting)
		}
	}
	if len(asked) != 2 || len(waiting) != 2 {
		t.Fatalf("the sweep asked for %v and left %v waiting, want 2 of each", asked, waiting)
	}
	if got := outcome(report, "guid-503"); got != redeliver.Redelivered {
		t.Fatalf("guid-503: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got := len(h.requests()); got != 3 {
		t.Fatalf("requests %d, want 3", got)
	}

	h.clock.Advance(redeliver.Interval)
	h.sweep()
	if got := len(h.requests()); got != 3 {
		t.Fatalf("requests after the next sweep %d, want 3: no delivery refused 400 or 422 is due again yet", got)
	}
}

// A record names the newest failed attempt of its delivery from the sweep that lists it on, so when
// the index alone brings the delivery back, the sweep decides it from that attempt. Here a delivery
// fails 503 and its redelivery is refused 422; the sweep that lists the 422 leaves it an hour; a
// failure of a closed delivery then moves the newest judged attempt above it, so the listing no
// longer reaches the 422; and when the 422's hour is up, the index brings the delivery back and the
// sweep asks GitHub for the 422's attempt, not for the 503's on the 503's shorter backoff.
func TestARecordNamesItsNewestFailedAttemptForTheIndexToBringBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusUnprocessableEntity })
	first := h.fail("guid-refused-later", http.StatusServiceUnavailable, time.Minute)
	if got := outcome(h.sweep(), "guid-refused-later"); got != redeliver.Redelivered {
		t.Fatalf("the sweep over the 503: outcome %q, want %q", got, redeliver.Redelivered)
	}
	log := h.webhook.Log()
	refused := log[len(log)-1]
	if refused.GUID != "guid-refused-later" || refused.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("GitHub's newest attempt is %s answered %d, want guid-refused-later's redelivery answered 422", refused.GUID, refused.StatusCode)
	}

	h.clock.Advance(redeliver.Interval)
	if got := outcome(h.sweep(), "guid-refused-later"); got != redeliver.Waiting {
		t.Fatalf("the sweep over the 422: outcome %q, want %q, an hour after the 422", got, redeliver.Waiting)
	}

	h.clock.Advance(redeliver.Interval)
	h.failClosed("guid-newer-closed", h.clock.Now().Add(-time.Second))
	due := refused.DeliveredAt.Add(time.Hour)
	listed := 0
	for h.clock.Now().Before(due) {
		if outcome(h.sweep(), "guid-refused-later") != "" {
			listed++
		}
		if got := h.requests(); len(got) != 1 {
			t.Fatalf("GitHub was asked for %v before the 422's hour was up, want only the 503's first request", got)
		}
		h.clock.Advance(min(redeliver.Interval, due.Sub(h.clock.Now())))
	}
	if listed > 1 {
		t.Fatalf("%d sweeps decided the delivery before its hour was up, want at most the first: the listing still reaches the 422", listed)
	}
	if got := outcome(h.sweep(), "guid-refused-later"); got != redeliver.Redelivered {
		t.Fatalf("the sweep at the 422's hour: outcome %q, want %q:\n%s", got, redeliver.Redelivered, h.logs)
	}
	if got, want := h.requests(), []int64{first.ID, refused.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v, the 503's and then the 422's attempt", got, want)
	}
}

// The slow schedule of a delivery the listener refused 400 or 422 ends redeliver.LastCallsWithin
// before GitHub stops keeping it: after that the delivery is asked for again on the ordinary
// schedule, so a refusal whose cause cleared, as a setting set right, still gets the delivery through
// before it expires. Here a delivery that failed 503 has twenty minutes left; the listener refuses
// its redelivery 422, and takes the next.
func TestADeliveryTheListenerRefused422NearItsExpiryIsAskedForAgainBeforeItExpires(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusUnprocessableEntity })
	failed := h.fail("guid-refused-near-expiry", http.StatusServiceUnavailable, 72*time.Hour-20*time.Minute)
	if got := outcome(h.sweep(), failed.GUID); got != redeliver.Redelivered {
		t.Fatalf("the first sweep: outcome %q, want %q", got, redeliver.Redelivered)
	}
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusOK })
	for range 8 {
		if h.record("", failed.GUID)["delivered"] == true {
			break
		}
		h.clock.Advance(redeliver.Interval)
		h.sweep()
	}
	if got := len(h.requests()); got != 2 {
		t.Fatalf("redelivery requests %v, want 2: the delivery the listener refused was not asked for again before it expired", h.requests())
	}
	h.requireDelivered("the sweeps before the delivery expires", failed.GUID)
}
