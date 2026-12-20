package redeliver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// ageCheck sets back the time the cursor says the last lateness check ran by ago, as a cursor a
// sweep wrote that long after the check reads. The cursor's other members stay as they were, byte
// for byte: a judged id read as a float64 would lose its last digits.
func (h *harness) ageCheck(ago time.Duration) {
	h.t.Helper()
	cursor := h.rawCursor()
	if _, held := cursor["checked"]; !held {
		h.t.Fatalf("the sweep's cursor %v names no lateness check", cursor)
	}
	checked, err := json.Marshal(h.clock.Now().Add(-ago))
	if err != nil {
		h.t.Fatal(err)
	}
	cursor["checked"] = checked
	h.putRawCursor(cursor)
}

// rawCursor is the cursor's members as the bucket holds them.
func (h *harness) rawCursor() map[string]json.RawMessage {
	h.t.Helper()
	entry, err := h.state.Get("cursor")
	if err != nil {
		h.t.Fatalf("read the sweep's cursor: %v", err)
	}
	var cursor map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &cursor); err != nil {
		h.t.Fatalf("decode the sweep's cursor %q: %v", entry.Value(), err)
	}
	return cursor
}

func (h *harness) putRawCursor(cursor map[string]json.RawMessage) {
	h.t.Helper()
	value, err := json.Marshal(cursor)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.state.Put("cursor", value); err != nil {
		h.t.Fatalf("write the sweep's cursor: %v", err)
	}
}

// callerRecording is GitHub that keeps the caller kind each redelivery request counts under
// (githubrate.CallerOf), by the attempt it asks for.
type callerRecording struct {
	redeliver.GitHub
	mu      sync.Mutex
	callers map[int64]string
}

func recordingCallers(github redeliver.GitHub) *callerRecording {
	return &callerRecording{GitHub: github, callers: map[int64]string{}}
}

func (g *callerRecording) Redeliver(ctx context.Context, id int64) error {
	g.mu.Lock()
	g.callers[id] = githubrate.CallerOf(ctx)
	g.mu.Unlock()
	return g.GitHub.Redeliver(ctx, id)
}

func (g *callerRecording) caller(id int64) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.callers[id]
}

// requireCaller fails the test unless the request for attempt counted under want, or, for want
// "", under the sweep's own caller kind.
func (g *callerRecording) requireCaller(t *testing.T, what string, attempt githubtest.Delivery, want string) {
	t.Helper()
	got := g.caller(attempt.ID)
	if want == "" && (got == redeliver.LateCaller || got == "") {
		t.Fatalf("the request for %s counts under caller %q, want the sweep's own", what, got)
	}
	if want != "" && got != want {
		t.Fatalf("the request for %s counts under caller %q, want %q", what, got, want)
	}
}

// runningSweepWith runs one sweep of the running loop, its summary line logged, with github as
// its GitHub.
func (h *harness) runningSweepWith(github redeliver.GitHub) {
	sweeper := h.sweeper()
	sweeper.GitHub = github
	runningSweep(sweeper)
}

// requestsFor counts the redelivery requests GitHub got for id.
func (h *harness) requestsFor(id int64) int {
	n := 0
	for _, requested := range h.requests() {
		if requested == id {
			n++
		}
	}
	return n
}

// lateLine is the message of the line a sweep logs for each failed attempt the look-back missed.
const lateLine = "webhook redelivery found a failed attempt the look-back missed"

// listedBelow records a failed attempt of guid that GitHub lists right below newer, at at, as an
// attempt GitHub logged after newer, below it.
func (h *harness) listedBelow(newer githubtest.Delivery, guid string, at time.Time) githubtest.Delivery {
	return h.webhook.RecordListedBelow(newer, githubtest.Attempt{GUID: guid, Event: "workflow_job", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, at)
}

// Once a day one running sweep lists back to its cursor less two minutes, past the 30 seconds
// below the newest attempt the sweep before judged, and asks for each failed delivery it finds
// there that no sweep has read. Here GitHub logs, after the sweep that judged the newest attempt,
// three failures below it: a minute older than it; then, below that one, 10 seconds older than it,
// past where the 30 seconds end though inside them by time; and below that, one whose GUID the
// bucket cannot key. GitHub also logs a failure above the newest attempt judged, five minutes
// older than it, which the 30 seconds read, and a fresh one. The day's check asks once for each
// failure it can key, the two late ones under their own caller kind, each logged with its
// lateness and counted late on the summary line, and leaves out the one it cannot key. The sweep
// after it is not a check.
func TestTheDailyCheckFindsAFailedAttemptTheLookBackMissed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	newest := h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	h.sweep(redeliver.Options{})
	h.ageCheck(24 * time.Hour)

	h.clock.Advance(redeliver.Interval)
	late := h.listedBelow(newest, "guid-late", newest.DeliveredAt.Add(-time.Minute))
	lateInside := h.listedBelow(late, "guid-late-inside", newest.DeliveredAt.Add(-10*time.Second))
	h.listedBelow(lateInside, "guid late unkeyable", newest.DeliveredAt.Add(-70*time.Second))
	above := h.deliverAt("guid-listed-above", "workflow_job", http.StatusServiceUnavailable, start.Add(-5*time.Minute))
	fresh := h.deliverAt("guid-fresh", "workflow_job", http.StatusServiceUnavailable, h.clock.Now().Add(-10*time.Second))
	github := recordingCallers(h.client)
	h.runningSweepWith(github)

	if got := h.logs.count("webhook redelivery sweep", " lateness_check=true ", " late=2 ", " complete=true"); got != 1 {
		t.Fatalf("the day's check logged lateness_check=true late=2 complete=true %d times, want once:\n%s", got, h.logs)
	}
	for _, want := range []struct {
		attempt  githubtest.Delivery
		lateness string
	}{{late, "1m0s"}, {lateInside, "10s"}} {
		if got := h.logs.count(lateLine, " guid="+want.attempt.GUID+" ", fmt.Sprintf(" delivery_id=%d ", want.attempt.ID), " lateness="+want.lateness+" ", " outcome=redelivered"); got != 1 {
			t.Fatalf("the day's check logged %s late with lateness=%s %d times, want once:\n%s", want.attempt.GUID, want.lateness, got, h.logs)
		}
		github.requireCaller(t, want.attempt.GUID, want.attempt, redeliver.LateCaller)
	}
	if got := h.logs.count(lateLine); got != 2 {
		t.Fatalf("the day's check logged %d late failures, want the two GitHub logged late:\n%s", got, h.logs)
	}
	github.requireCaller(t, "the failure listed above the newest judged attempt", above, "")
	github.requireCaller(t, "the fresh failure", fresh, "")
	if got := h.logs.count("webhook redelivery left out a delivery whose GUID the bucket cannot key"); got != 1 {
		t.Fatalf("the day's check left out the GUID it cannot key %d times, want once:\n%s", got, h.logs)
	}

	h.clock.Advance(redeliver.Interval)
	runningSweep(h.sweeper())
	if got := h.logs.count("webhook redelivery sweep", " lateness_check=false ", " late=0 "); got != 1 {
		t.Fatalf("the sweep after the day's check logged lateness_check=false late=0 %d times, want once:\n%s", got, h.logs)
	}
	for _, delivery := range []githubtest.Delivery{late, lateInside, above, fresh} {
		if got := h.requestsFor(delivery.ID); got != 1 {
			t.Fatalf("GitHub was asked for %s %d times over the two sweeps, want once: %v", delivery.GUID, got, h.requests())
		}
	}
}

// Every other sweep lists to 30 seconds below the newest attempt the sweep before judged: 23
// hours after the last check, the failure GitHub logged a minute below it is not read, not asked
// for and not counted.
func TestASweepOtherThanTheDailyCheckKeepsTheLookBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	newest := h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	h.sweep(redeliver.Options{})
	h.ageCheck(23 * time.Hour)

	h.clock.Advance(redeliver.Interval / 2)
	late := h.listedBelow(newest, "guid-late", newest.DeliveredAt.Add(-time.Minute))
	fresh := h.deliverAt("guid-fresh", "workflow_job", http.StatusServiceUnavailable, h.clock.Now().Add(-10*time.Second))
	runningSweep(h.sweeper())

	if got := h.logs.count("webhook redelivery sweep", " lateness_check=false ", " late=0 "); got != 1 {
		t.Fatalf("a sweep 23 hours after the last check logged lateness_check=false late=0 %d times, want once:\n%s", got, h.logs)
	}
	if got, want := h.requests(), []int64{fresh.ID}; !slices.Equal(got, want) {
		t.Fatalf("a sweep 23 hours after the last check requested %v, want %v: the fresh failure, and not %s, a minute below the newest attempt judged", got, want, late.GUID)
	}
	if got := h.logs.count(lateLine); got != 0 {
		t.Fatalf("a sweep 23 hours after the last check logged %d late failures, want none:\n%s", got, h.logs)
	}
}

// A cursor that names no lateness check, as an older build writes it, starts the day at the sweep
// that reads it: that sweep is no check, and its cursor names its own start as the last check.
func TestACursorWithoutACheckStartsTheDay(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, h.clock.Now().Add(-time.Second))
	h.sweep(redeliver.Options{})
	cursor := h.rawCursor()
	delete(cursor, "checked")
	h.putRawCursor(cursor)

	h.clock.Advance(redeliver.Interval)
	runningSweep(h.sweeper())
	if got := h.logs.count("webhook redelivery sweep", " lateness_check=false "); got != 1 {
		t.Fatalf("the sweep that read a cursor naming no check logged lateness_check=false %d times, want once:\n%s", got, h.logs)
	}
	var checked time.Time
	if err := json.Unmarshal(h.rawCursor()["checked"], &checked); err != nil || !checked.Equal(h.clock.Now()) {
		t.Fatalf("the cursor names %s (%v) as the last check, want the sweep's start %s", checked, err, h.clock.Now())
	}
}

// swallowing is GitHub that takes every redelivery request and logs no attempt for it yet, as GitHub
// does before its redelivery reaches the receiver.
type swallowing struct{ redeliver.GitHub }

func (swallowing) Redeliver(context.Context, int64) error { return nil }

// The day's check counts late only a failed attempt no sweep decided its delivery from: one a
// sweep already asked for lies in the stretch the check adds too, but it is asked for again as any
// due delivery is, under the sweep's own caller kind, and not counted late.
func TestTheDailyCheckDoesNotCountADeliveryASweepAlreadyRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	read := h.deliverAt("guid-read", "workflow_job", http.StatusServiceUnavailable, start.Add(-time.Minute))
	h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	h.sweepWith(swallowing{h.client})
	h.ageCheck(24 * time.Hour)

	h.clock.Advance(redeliver.Interval)
	github := recordingCallers(h.client)
	h.runningSweepWith(github)

	if got := h.logs.count("webhook redelivery sweep", " lateness_check=true ", " late=0 "); got != 1 {
		t.Fatalf("the day's check logged lateness_check=true late=0 %d times, want once:\n%s", got, h.logs)
	}
	if got := h.logs.count(lateLine); got != 0 {
		t.Fatalf("the day's check logged %d late failures, want none: the first sweep read the only one:\n%s", got, h.logs)
	}
	github.requireCaller(t, "the delivery the first sweep read", read, "")
}

// A failed redelivery attempt GitHub logs late is one the look-back missed too, though its
// delivery has a record: no sweep decided the delivery from it. Here a sweep asks for a delivery,
// and GitHub logs its failed redelivery a minute below the newest attempt judged.
func TestTheDailyCheckFindsALateFailedRedeliveryOfADeliveryWithARecord(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	h.deliverAt("guid-asked", "workflow_job", http.StatusServiceUnavailable, start.Add(-time.Minute))
	newest := h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	h.sweepWith(swallowing{h.client})
	h.ageCheck(24 * time.Hour)

	h.clock.Advance(redeliver.Interval)
	redelivery := h.listedBelow(newest, "guid-asked", newest.DeliveredAt.Add(-time.Minute))
	github := recordingCallers(h.client)
	h.runningSweepWith(github)

	if got := h.logs.count("webhook redelivery sweep", " lateness_check=true ", " late=1 "); got != 1 {
		t.Fatalf("the day's check logged lateness_check=true late=1 %d times, want once:\n%s", got, h.logs)
	}
	if got := h.logs.count(lateLine, " guid=guid-asked ", fmt.Sprintf(" delivery_id=%d ", redelivery.ID), " lateness=1m0s "); got != 1 {
		t.Fatalf("the day's check logged the late failed redelivery %d times, want once:\n%s", got, h.logs)
	}
	github.requireCaller(t, "the delivery of the late failed redelivery", redelivery, redeliver.LateCaller)
}

// A failed attempt a sweep listed while its delivery waited out its backoff is one the sweep
// decided the delivery from, though it asked for nothing: the day's check does not count it late.
// Here GitHub logs a failed redelivery 10 seconds after the first sweep, and the sweep a minute on
// lists it, with an OK attempt 40 seconds newer, and waits; the day's check then lists it past the
// 30 seconds below that OK attempt.
func TestTheDailyCheckDoesNotCountAFailedAttemptASweepListedWhileItsDeliveryWaited(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	h.deliverAt("guid-waiting", "workflow_job", http.StatusServiceUnavailable, start.Add(-time.Minute))
	h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	h.sweepWith(swallowing{h.client})

	h.clock.Advance(redeliver.Interval / 2)
	redelivery := h.deliverAt("guid-waiting", "workflow_job", http.StatusServiceUnavailable, start.Add(10*time.Second))
	h.deliverAt("guid-newer", "workflow_job", http.StatusOK, start.Add(50*time.Second))
	if got := outcome(h.sweep(redeliver.Options{}), "guid-waiting"); got != redeliver.Waiting {
		t.Fatalf("the sweep a minute on decided the delivery %q, want %q", got, redeliver.Waiting)
	}
	h.ageCheck(24 * time.Hour)

	h.clock.Advance(redeliver.Interval)
	github := recordingCallers(h.client)
	h.runningSweepWith(github)
	if got := h.logs.count("webhook redelivery sweep", " lateness_check=true ", " late=0 "); got != 1 {
		t.Fatalf("the day's check logged lateness_check=true late=0 %d times, want once:\n%s", got, h.logs)
	}
	github.requireCaller(t, "the delivery a sweep listed while it waited", redelivery, "")
}

// A failed attempt the look-back missed of a delivery GitHub has an OK attempt for is counted late
// and logged as delivered, and asked for by nobody. Here someone else had GitHub redeliver the late
// failure, and GitHub logged that OK attempt above the newest attempt judged.
func TestTheDailyCheckCountsALateFailureGitHubDeliveredAndAsksForNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	newest := h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	h.sweep(redeliver.Options{})
	h.ageCheck(24 * time.Hour)

	h.clock.Advance(redeliver.Interval)
	h.listedBelow(newest, "guid-late", newest.DeliveredAt.Add(-time.Minute))
	h.deliverAt("guid-late", "workflow_job", http.StatusOK, h.clock.Now().Add(-5*time.Second))
	runningSweep(h.sweeper())

	if got := h.logs.count("webhook redelivery sweep", " lateness_check=true ", " late=1 "); got != 1 {
		t.Fatalf("the day's check logged lateness_check=true late=1 %d times, want once:\n%s", got, h.logs)
	}
	if got := h.logs.count(lateLine, " guid=guid-late ", " outcome=delivered"); got != 1 {
		t.Fatalf("the day's check logged the delivered late failure %d times, want once:\n%s", got, h.logs)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("the day's check requested %v, want nothing: GitHub delivered the late failure's delivery", got)
	}
}

// A day's check that a failed listing request cuts short hands the rest of its listing to the next
// sweep as a check still: that sweep counts the failure the look-back missed late, logs it and asks
// for it under the late caller kind. Here 150 OK attempts lie above the newest attempt judged, and
// the late failure lies below them, on the second page, which GitHub fails the check's request for.
func TestADailyCheckCutShortIsFinishedByTheNextSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	newest := h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	h.sweep(redeliver.Options{})
	h.ageCheck(24 * time.Hour)

	h.clock.Advance(redeliver.Interval)
	late := h.listedBelow(newest, "guid-late", newest.DeliveredAt.Add(-time.Minute))
	h.deliverEvenly(150, "workflow_job", start, h.clock.Now())
	h.webhook.FailListingAfter(1, http.StatusBadGateway)
	runningSweep(h.sweeper())
	if got := h.logs.count("webhook redelivery sweep failed"); got != 1 {
		t.Fatalf("the check GitHub failed the second page of logged %d failed sweeps, want one:\n%s", got, h.logs)
	}

	h.clock.Advance(redeliver.Interval)
	github := recordingCallers(h.client)
	h.runningSweepWith(github)
	if got := h.logs.count("webhook redelivery sweep", " resumed=true ", " lateness_check=true ", " late=1 ", " complete=true"); got != 1 {
		t.Fatalf("the sweep that took up the check logged resumed=true lateness_check=true late=1 complete=true %d times, want once:\n%s", got, h.logs)
	}
	if got := h.logs.count(lateLine, " guid=guid-late ", " lateness=1m0s "); got != 1 {
		t.Fatalf("the late failure was logged %d times, want once:\n%s", got, h.logs)
	}
	github.requireCaller(t, "the late failure", late, redeliver.LateCaller)
	if got := h.requestsFor(late.ID); got != 1 {
		t.Fatalf("GitHub was asked for the late failure %d times, want once", got)
	}
}
