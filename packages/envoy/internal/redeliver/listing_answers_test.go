package redeliver_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// requireCostLine fails the test unless one pass line logged after mark (logtest.Buffer.Len)
// names listings listing requests, answers of them for the OK attempts (answer_requests), and
// complete=true.
func (h *harness) requireCostLine(what string, mark, listings, answers int) {
	h.t.Helper()
	want := []string{`msg="webhook redelivery sweep"`, fmt.Sprintf(" listing_requests=%d ", listings),
		fmt.Sprintf(" answer_requests=%d ", answers), " complete=true"}
	logged := h.logs.String()[mark:]
	n := 0
	for line := range strings.Lines(logged) {
		if !slices.ContainsFunc(want, func(text string) bool { return !strings.Contains(line, text) }) {
			n++
		}
	}
	if n != 1 {
		h.t.Fatalf("%s: the pass line names listing_requests=%d, answer_requests=%d and complete=true %d times, want once:\n%s",
			what, listings, answers, n, logged)
	}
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
	h.sweep()
	failed := h.fail("guid-recovers", http.StatusBadGateway, time.Second)
	if got := outcome(h.sweep(), "guid-recovers"); got != redeliver.Redelivered {
		t.Fatalf("the sweep that listed the failure: outcome %q, want %q", got, redeliver.Redelivered)
	}
	requested := h.clock.Now()

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	mark := h.logs.Len()
	report := h.sweep()
	if got := outcome(report, "guid-recovers"); got != redeliver.Delivered {
		t.Fatalf("the sweep after the request: outcome %q, want %q from GitHub's OK answer", got, redeliver.Delivered)
	}
	h.requireCostLine("the sweep after the request", mark, 35, 34)
	if got := h.logs.count("webhook delivery recovered", "guid="+failed.GUID); got != 1 {
		t.Fatalf("the sweep after the request logged the delivery recovered %d times, want once:\n%s", got, h.logs)
	}

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", h.clock.Now().Add(-redeliver.Interval), h.clock.Now())
	mark = h.logs.Len()
	h.sweep()
	h.requireCostLine("the sweep with no request awaiting its answer", mark, 1, 0)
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
	if got := outcome(h.sweep(), "guid-fails-again"); got != redeliver.Redelivered {
		t.Fatalf("the sweep after the failed answer: outcome %q, want %q", got, redeliver.Redelivered)
	}
	h.requireCostLine("the sweep after the failed answer", mark, 1, 0)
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

// After a gap in the sweeps, the answer to a request can lie under more OK attempts than one sweep
// should read for it. A sweep reads GitHub's OK attempts back no further than ten minutes
// (answersReach) for an answer: one to an older request is given up with a WARN that says a later
// request may deliver the delivery twice, and the record is asked for again once its backoff
// allows, since a delivery asked for twice is better than one lost. Here GitHub logged no answer
// at all (a status code in neither listing), and the next sweep runs 11 minutes after the request.
func TestAnAnswerOlderThanTheReachIsGivenUpWithAWarning(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.sweep()
	failed := h.fail("guid-unanswered", http.StatusBadGateway, time.Second)
	h.sweep()

	h.clock.Advance(11 * time.Minute)
	mark := h.logs.Len()
	if got := outcome(h.sweep(), "guid-unanswered"); got != redeliver.Redelivered {
		t.Fatalf("the sweep 11 minutes after the request: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got := h.logs.count("webhook redelivery read no answer to its request; asking GitHub again may deliver it twice", "guid="+failed.GUID, "level=WARN"); got != 1 {
		t.Fatalf("the sweep logged the given-up answer %d times, want one WARN:\n%s", got, h.logs)
	}
	h.requireCostLine("the sweep after the gap", mark, 1, 0)
}
