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
	entry, err := h.state.Get("cursor")
	if err != nil {
		h.t.Fatalf("read the sweep's cursor: %v", err)
	}
	var cursor map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &cursor); err != nil {
		h.t.Fatalf("decode the sweep's cursor %q: %v", entry.Value(), err)
	}
	if _, held := cursor["checked"]; !held {
		h.t.Fatalf("the sweep's cursor %q names no lateness check", entry.Value())
	}
	checked, err := json.Marshal(h.clock.Now().Add(-ago))
	if err != nil {
		h.t.Fatal(err)
	}
	cursor["checked"] = checked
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

// requests counts the redelivery requests GitHub got for id.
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

// Once a day one running sweep lists back to its cursor less two minutes, past the 30 seconds
// below the newest attempt the sweep before judged, and asks for each failed delivery it finds
// there that no sweep has read. Here GitHub logs a failure below the newest attempt judged, a
// minute older than it, after the sweep that judged it, and a fresh failure. The day's check asks
// for both once: the late one under its own caller kind, logged with its lateness, and counted
// late on the summary line. The sweep after it lists back to the 30 seconds again.
func TestTheDailyCheckFindsAFailedAttemptTheLookBackMissed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	newest := h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	h.sweep(redeliver.Options{})
	h.ageCheck(redeliver.LatenessCheckEvery)

	h.clock.Advance(redeliver.Interval)
	late := h.webhook.RecordListedBelow(newest, githubtest.Attempt{GUID: "guid-late", Event: "workflow_job", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, newest.DeliveredAt.Add(-time.Minute))
	fresh := h.deliverAt("guid-fresh", "workflow_job", http.StatusServiceUnavailable, h.clock.Now().Add(-10*time.Second))
	github := &callerRecording{GitHub: h.client, callers: map[int64]string{}}
	sweeper := h.sweeper()
	sweeper.GitHub = github
	runningSweep(sweeper)

	if got := h.logs.count("webhook redelivery sweep", " lateness_check=true ", " late=1 ", " complete=true"); got != 1 {
		t.Fatalf("the day's check logged lateness_check=true late=1 complete=true %d times, want once:\n%s", got, h.logs)
	}
	if got := h.logs.count(lateLine, " guid=guid-late ", fmt.Sprintf(" delivery_id=%d ", late.ID), " lateness=1m0s ", " outcome=redelivered"); got != 1 {
		t.Fatalf("the day's check logged the late failure with lateness=1m0s %d times, want once:\n%s", got, h.logs)
	}
	if got := h.logs.count(lateLine); got != 1 {
		t.Fatalf("the day's check logged %d late failures, want only the one GitHub logged late:\n%s", got, h.logs)
	}
	if got := github.caller(late.ID); got != redeliver.LateCaller {
		t.Fatalf("the request for the late failure counts under caller %q, want %q", got, redeliver.LateCaller)
	}
	if got := github.caller(fresh.ID); got == redeliver.LateCaller || got == "" {
		t.Fatalf("the request for the fresh failure counts under caller %q, want the sweep's own", got)
	}

	h.clock.Advance(redeliver.Interval)
	runningSweep(h.sweeper())
	if got := h.logs.count("webhook redelivery sweep", " lateness_check=false ", " late=0 "); got != 1 {
		t.Fatalf("the sweep after the day's check logged lateness_check=false late=0 %d times, want once:\n%s", got, h.logs)
	}
	for _, delivery := range []githubtest.Delivery{late, fresh} {
		if got := h.requestsFor(delivery.ID); got != 1 {
			t.Fatalf("GitHub was asked for %s %d times over the two sweeps, want once: %v", delivery.GUID, got, h.requests())
		}
	}
}

// Every other sweep lists to 30 seconds below the newest attempt the sweep before judged, as
// before: the failure GitHub logged a minute below it is not read, not asked for and not counted.
func TestASweepOtherThanTheDailyCheckKeepsTheLookBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	newest := h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	h.sweep(redeliver.Options{})
	h.ageCheck(redeliver.LatenessCheckEvery - redeliver.Interval)

	h.clock.Advance(redeliver.Interval / 2)
	late := h.webhook.RecordListedBelow(newest, githubtest.Attempt{GUID: "guid-late", Event: "workflow_job", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, newest.DeliveredAt.Add(-time.Minute))
	fresh := h.deliverAt("guid-fresh", "workflow_job", http.StatusServiceUnavailable, h.clock.Now().Add(-10*time.Second))
	runningSweep(h.sweeper())

	if got := h.logs.count("webhook redelivery sweep", " lateness_check=false ", " late=0 "); got != 1 {
		t.Fatalf("a sweep less than a day after the last check logged lateness_check=false late=0 %d times, want once:\n%s", got, h.logs)
	}
	if got, want := h.requests(), []int64{fresh.ID}; !slices.Equal(got, want) {
		t.Fatalf("a sweep less than a day after the last check requested %v, want %v: the fresh failure, and not %s, a minute below the newest attempt judged", got, want, late.GUID)
	}
	if got := h.logs.count(lateLine); got != 0 {
		t.Fatalf("a sweep less than a day after the last check logged %d late failures, want none:\n%s", got, h.logs)
	}
}

// swallowing is GitHub that takes every redelivery request and logs no attempt for it yet, as GitHub
// does before its redelivery reaches the receiver.
type swallowing struct{ redeliver.GitHub }

func (swallowing) Redeliver(context.Context, int64) error { return nil }

// The day's check counts late only a failed delivery no sweep read: one a sweep already asked for
// lies in the stretch the check adds too, but it is asked for again as any due delivery is and is
// counted under the sweep's own caller kind, not late.
func TestTheDailyCheckDoesNotCountADeliveryASweepAlreadyRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	read := h.deliverAt("guid-read", "workflow_job", http.StatusServiceUnavailable, start.Add(-time.Minute))
	h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	h.sweepWith(swallowing{h.client})
	h.ageCheck(redeliver.LatenessCheckEvery)

	h.clock.Advance(redeliver.Interval)
	github := &callerRecording{GitHub: h.client, callers: map[int64]string{}}
	sweeper := h.sweeper()
	sweeper.GitHub = github
	runningSweep(sweeper)

	if got := h.logs.count("webhook redelivery sweep", " lateness_check=true ", " late=0 "); got != 1 {
		t.Fatalf("the day's check logged lateness_check=true late=0 %d times, want once:\n%s", got, h.logs)
	}
	if got := h.logs.count(lateLine); got != 0 {
		t.Fatalf("the day's check logged %d late failures, want none: the first sweep read the only one:\n%s", got, h.logs)
	}
	if got := github.caller(read.ID); got == redeliver.LateCaller || got == "" {
		t.Fatalf("the day's check asked for the delivery the first sweep read under caller %q, want the sweep's own", got)
	}
}

// A failed attempt the look-back missed of a delivery GitHub has an OK attempt for needs nothing:
// the day's check asks for nothing and counts nothing late. Here someone else had GitHub redeliver
// the late failure, and GitHub logged that OK attempt above the newest attempt judged.
func TestTheDailyCheckCountsNoDeliveryGitHubDelivered(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	newest := h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	h.sweep(redeliver.Options{})
	h.ageCheck(redeliver.LatenessCheckEvery)

	h.clock.Advance(redeliver.Interval)
	h.webhook.RecordListedBelow(newest, githubtest.Attempt{GUID: "guid-late", Event: "workflow_job", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, newest.DeliveredAt.Add(-time.Minute))
	h.deliverAt("guid-late", "workflow_job", http.StatusOK, h.clock.Now().Add(-5*time.Second))
	runningSweep(h.sweeper())

	if got := h.logs.count("webhook redelivery sweep", " lateness_check=true ", " late=0 "); got != 1 {
		t.Fatalf("the day's check logged lateness_check=true late=0 %d times, want once:\n%s", got, h.logs)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("the day's check requested %v, want nothing: GitHub delivered the late failure's delivery", got)
	}
}
