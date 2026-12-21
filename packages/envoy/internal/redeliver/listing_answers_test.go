package redeliver_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// requireCostLine fails the test unless one pass line logged after mark (logtest.Buffer.Len)
// names listings listing requests, answers of them for the OK attempts (answer_requests), and
// complete.
func (h *harness) requireCostLine(what string, mark, listings, answers int, complete bool) {
	h.t.Helper()
	want := []string{`msg="webhook redelivery sweep"`, fmt.Sprintf(" listing_requests=%d ", listings),
		fmt.Sprintf(" answer_requests=%d ", answers), fmt.Sprintf(" complete=%t", complete)}
	logged := h.logs.String()[mark:]
	n := 0
	for line := range strings.Lines(logged) {
		if !slices.ContainsFunc(want, func(text string) bool { return !strings.Contains(line, text) }) {
			n++
		}
	}
	if n != 1 {
		h.t.Fatalf("%s: the pass line names listing_requests=%d, answer_requests=%d and complete=%t %d times, want once:\n%s",
			what, listings, answers, complete, n, logged)
	}
}

// requireDelivered fails the test unless the bucket's record of guid is closed as delivered.
func (h *harness) requireDelivered(what, guid string) {
	h.t.Helper()
	if got := h.record("", guid)["delivered"]; got != true {
		h.t.Fatalf("%s: the record of %s holds delivered %v, want true: %v", what, guid, got, h.record("", guid))
	}
}

// requestAnsweredOK lists one delivery that failed a second before an empty sweep's cursor and has
// a sweep ask GitHub for it, which GitHub answers OK at once, as its own redelivery does; it returns
// the failed attempt and the time of the request.
func (h *harness) requestAnsweredOK(guid string) (githubtest.Delivery, time.Time) {
	h.t.Helper()
	h.sweep()
	failed := h.fail(guid, http.StatusBadGateway, time.Second)
	if got := outcome(h.sweep(), guid); got != redeliver.Redelivered {
		h.t.Fatalf("the sweep that listed the failure: outcome %q, want %q", got, redeliver.Redelivered)
	}
	return failed, h.clock.Now()
}

// GitHub's answer to a redelivery request is a new attempt of the delivery: a failed one the
// listing of failed attempts shows, an OK one only GitHub's listing of OK attempts (status=success)
// does. So the sweep after a request reads the OK attempts back to that request, less
// listingLookback, and closes the record on the OK answer it finds there; the sweep after that, with
// no request awaiting its answer, lists the failed attempts alone again. Here the OK answer lies
// under two minutes of OK traffic at 28 a second: the sweep after the request sends 1 listing
// request for the failures and 34 for the 3,361 OK attempts since the request, and logs the
// delivery recovered; the sweep after that sends 1. A listing of every status sends 34 at each.
func TestTheSweepAfterARequestReadsItsOKAnswerAndTheNextListsFailuresAlone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed, requested := h.requestAnsweredOK("guid-recovers")

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	mark := h.logs.Len()
	runningSweep(h.sweeper())
	h.requireCostLine("the sweep after the request", mark, 35, 34, true)
	h.requireDelivered("the sweep after the request", failed.GUID)
	if got := h.logs.count("webhook delivery recovered", "guid="+failed.GUID); got != 1 {
		t.Fatalf("the sweep after the request logged the delivery recovered %d times, want once:\n%s", got, h.logs)
	}

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", h.clock.Now().Add(-redeliver.Interval), h.clock.Now())
	mark = h.logs.Len()
	runningSweep(h.sweeper())
	h.requireCostLine("the sweep with no request awaiting its answer", mark, 1, 0, true)
	h.requireAskedFor("three sweeps", failed)
}

// A failed answer is a failed attempt, which the sweep's own listing of failed attempts returns:
// the sweep after a request whose redelivery failed reads that answer there, asks GitHub for the
// delivery again once its backoff allows, and reads no OK attempt. Here GitHub's redelivery fails
// with 503 under two minutes of OK traffic: the sweep after the request sends 1 listing request,
// and GitHub is asked for the original attempt and then for the failed answer.
func TestAFailedAnswerIsReadFromTheFailedAttemptsAlone(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	h.sweep()
	failed := h.fail("guid-fails-again", http.StatusBadGateway, time.Second)
	h.sweep()
	requested := h.clock.Now()

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	mark := h.logs.Len()
	runningSweep(h.sweeper())
	h.requireCostLine("the sweep after the failed answer", mark, 1, 0, true)
	var answer int64
	for _, attempt := range h.webhook.Log() {
		if attempt.GUID == failed.GUID && attempt.Redelivery && answer == 0 {
			answer = attempt.ID
		}
	}
	if got, want := h.requests(), []int64{failed.ID, answer}; !slices.Equal(got, want) {
		t.Fatalf("GitHub was asked to redeliver %v, want %v: the failure and then its failed answer", got, want)
	}
}

// The answer to a request is read however long ago the request was: after a gap in the sweeps the
// sweep reads every OK attempt since it, and asks GitHub for nothing it has already delivered.
// Here 11 minutes pass with no sweep and 18,480 OK attempts at 28 a second over the request's OK
// answer: the sweep after the gap sends 1 listing request for the failures and 185 for the OK
// attempts, closes the record, and GitHub is asked for the delivery once in all.
func TestAnAnswerBehindAGapIsReadNotGivenUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed, requested := h.requestAnsweredOK("guid-behind-a-gap")

	h.clock.Advance(11 * time.Minute)
	h.deliverEvenly(18480, "workflow_job", requested, h.clock.Now())
	mark := h.logs.Len()
	runningSweep(h.sweeper())
	h.requireCostLine("the sweep after the gap", mark, 186, 185, true)
	h.requireDelivered("the sweep after the gap", failed.GUID)
	h.requireAskedFor("the sweep after the gap", failed)
}

// A listing of OK attempts that the page cap cuts short keeps its progress (answersProgress), and
// the record waits, asked for nothing, until a sweep has read for its answer; the next sweep reads
// the rest, from the page this one did not reach, and not the OK attempts GitHub logged since, which
// no request awaits. Here the cap is 20 pages and the answer lies under 34 pages of OK attempts: the
// sweep after the request reads 1 page of failures and 19 of OK attempts and stops; the sweep after
// that reads 1 and the last 15, finds the answer, closes the record and deletes the progress.
func TestAListingOfOKAttemptsTheCapCutsShortIsTakenUpByTheNextSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed, requested := h.requestAnsweredOK("guid-under-the-cap")
	capped := func() {
		sweeper := h.sweeper()
		sweeper.MaxListingPages = 20
		sweeper.SweepAndReport(t.Context())
	}

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	mark := h.logs.Len()
	capped()
	h.requireCostLine("the sweep the cap stopped", mark, 20, 19, false)
	if got := h.record("", failed.GUID)["delivered"]; got == true {
		t.Fatal("the sweep the cap stopped before the answer closed the record")
	}
	if _, err := h.state.Get("answers"); err != nil {
		t.Fatalf("the sweep the cap stopped left no answers progress: %v", err)
	}
	h.requireAskedFor("the sweep the cap stopped", failed)

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", h.clock.Now().Add(-redeliver.Interval), h.clock.Now())
	mark = h.logs.Len()
	capped()
	h.requireCostLine("the sweep that took the rest up", mark, 16, 15, true)
	h.requireDelivered("the sweep that took the rest up", failed.GUID)
	if _, err := h.state.Get("answers"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the sweep that finished the listing of OK attempts left its progress: %v", err)
	}
	h.requireAskedFor("the sweep that took the rest up", failed)
}

// An answer GitHub logs late is still read: the sweep counts a request's answer read only once the
// request is listingLookback older than the sweep's start, so a sweep that runs seconds after a
// request holds the delivery rather than give its answer up. Here GitHub logs the OK answer 15
// seconds after the request, and a sweep runs 10 seconds after it; the sweep two minutes on reads
// the answer and closes the record, and GitHub is asked for the delivery once.
func TestAnAnswerGitHubLogsAfterTheNextSweepBeganIsRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.sweep()
	failed := h.fail("guid-answered-late", http.StatusBadGateway, time.Second)
	h.sweep()
	requested := h.clock.Now()

	h.clock.Advance(10 * time.Second)
	h.sweep()
	h.webhook.Record(githubtest.Attempt{GUID: failed.GUID, Event: failed.Event, Payload: []byte(`{}`)}, "submitted", 7, http.StatusOK, requested.Add(15*time.Second))
	h.clock.Advance(redeliver.Interval)
	h.sweep()
	h.requireDelivered("the sweep after the late answer", failed.GUID)
	h.requireAskedFor("the sweeps around the late answer", failed)
}

// A record an older build wrote holds neither awaiting nor seen: that build read every answer from
// a listing of every status. Its last request's answer is read once all the same, from the time of
// that request, so a delivery GitHub delivered under it is closed and not asked for again. Here a
// request's OK answer lies under two minutes of OK traffic, and the record is rewritten as
// Dispatch's build leaves it before the next sweep.
func TestTheLastAnswerOfARecordAnOlderBuildWroteIsRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed, requested := h.requestAnsweredOK("guid-older-build")
	members := h.record("", failed.GUID)
	delete(members, "awaiting")
	delete(members, "seen")
	value, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.state.Put(redeliver.RecordKey("", failed.GUID), value); err != nil {
		t.Fatalf("rewrite the record as an older build leaves it: %v", err)
	}

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	h.sweep()
	h.requireDelivered("the sweep after the older build's request", failed.GUID)
	h.requireAskedFor("the sweep after the older build's request", failed)
}
