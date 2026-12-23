package redeliver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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
// that reads 1 and the last 15, finds the answer, closes the record and keeps no stretch owed.
func TestAListingOfOKAttemptsTheCapCutsShortIsTakenUpByTheNextSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed, requested := h.requestAnsweredOK("guid-under-the-cap")

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	mark := h.logs.Len()
	h.cappedSweep(30)
	h.requireCostLine("the sweep the cap stopped", mark, 30, 29, false)
	if got := h.record("", failed.GUID)["delivered"]; got == true {
		t.Fatal("the sweep the cap stopped before the answer closed the record")
	}
	if _, err := h.state.Get("answers"); err != nil {
		t.Fatalf("the sweep the cap stopped left no answers progress: %v", err)
	}
	h.requireAskedFor("the sweep the cap stopped", failed)

	h.clock.Advance(redeliver.Interval)
	mark = h.logs.Len()
	h.cappedSweep(30)
	h.requireCostLine("the sweep that took the rest up", mark, 15, 14, true)
	h.requireDelivered("the sweep that took the rest up", failed.GUID)
	if owed := h.answersOwed(); len(owed) != 0 {
		t.Fatalf("the sweep that finished the listing of OK attempts left stretches owed: %+v", owed)
	}
	h.requireAskedFor("the sweep that took the rest up", failed)
}

// cappedSweep runs one running sweep that reads at most pages pages of GitHub's listings.
func (h *harness) cappedSweep(pages int) {
	h.t.Helper()
	sweeper := h.sweeper()
	sweeper.MaxListingPages = pages
	sweeper.SweepAndReport(h.t.Context())
}

// answerOK records GitHub's OK answer to a request for failed's delivery, at at.
func (h *harness) answerOK(failed githubtest.Delivery, at time.Time) {
	h.t.Helper()
	h.webhook.Record(githubtest.Attempt{GUID: failed.GUID, Event: failed.Event, Payload: []byte(`{}`)}, "submitted", 7, http.StatusOK, at)
}

// A listing of OK attempts a cap cut short is taken up from its newest attempts first, down to the
// start of the sweep that cut it, and then from the page it did not reach: an OK answer GitHub
// logged after that sweep began lies above the page it kept, and a sweep that read only from that
// page would never read it, find no answer, and ask GitHub for the delivery again. Here GitHub
// logs the answer five seconds after the capped sweep began, and no other request awaits.
func TestAnOKAnswerLoggedAboveTheKeptPageIsRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.sweep()
	failed := h.fail("guid-answered-above", http.StatusBadGateway, time.Second)
	h.sweep()
	requested := h.clock.Now()

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	h.cappedSweep(30)
	if _, err := h.state.Get("answers"); err != nil {
		t.Fatalf("the sweep the cap stopped left no answers progress: %v", err)
	}
	h.answerOK(failed, h.clock.Now().Add(5*time.Second))

	h.clock.Advance(redeliver.Interval)
	h.cappedSweep(30)
	h.requireDelivered("the sweep after the answer", failed.GUID)
	h.requireAskedFor("the sweeps around the answer", failed)
}

// Two stretches of OK attempts left unfinished both keep their progress, and each sweep reads on
// in both under the cap, so both answers are read and neither delivery is asked for again, however
// many sweeps it takes. Here the cap is 20 pages: one request's answer lies under two minutes of
// OK traffic at 28 a second, a second request is made by the sweep that cap stops, and two more
// minutes of traffic follow, so the sweep after reads its newest attempts down to where the first
// cut sweep began and is cut there too; then the traffic stops.
func TestTwoUnfinishedStretchesOfOKAttemptsAreBothReadUnderTheCap(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.sweep()
	first := h.fail("guid-first", http.StatusBadGateway, time.Second)
	h.sweep()
	requested := h.clock.Now()
	h.answerOK(first, requested.Add(time.Second))

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	second := h.fail("guid-second", http.StatusBadGateway, time.Second)
	h.cappedSweep(20)
	if _, err := h.state.Get("answers"); err != nil {
		t.Fatalf("the first sweep the cap stopped left no answers progress: %v", err)
	}
	h.requireAskedFor("the sweep that asked for the second", first, second)
	cut := h.clock.Now()
	h.answerOK(second, cut.Add(time.Second))
	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", cut, h.clock.Now())

	for range 8 {
		h.cappedSweep(20)
		h.clock.Advance(redeliver.Interval)
	}
	h.requireDelivered("eight sweeps after the traffic stopped", first.GUID)
	h.requireDelivered("eight sweeps after the traffic stopped", second.GUID)
	if _, err := h.state.Get("answers"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the sweeps that finished both stretches left answers progress: %v", err)
	}
	h.requireAskedFor("eight sweeps after the traffic stopped", first, second)
}

// A read that finds no answer to a request does not settle that the request went unanswered while
// the next request is not yet due: GitHub may log the answer later, and a listing of every status
// would see it at any sweep before the next request. So the record awaits on from its request, and
// the sweep that would ask again reads back to it first. Here a sweep 40 seconds after
// the request reads nothing, GitHub logs the OK answer at 45 seconds, and the sweep at two minutes,
// the next request due, reads it and asks GitHub for nothing.
func TestAnAnswerLoggedAfterAReadThatFoundNoneIsReadBeforeTheNextRequest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.sweep()
	failed := h.fail("guid-answered-later", http.StatusBadGateway, time.Second)
	h.sweep()
	requested := h.clock.Now()

	h.clock.Advance(40 * time.Second)
	h.sweep()
	h.answerOK(failed, requested.Add(45*time.Second))
	h.clock.Advance(80 * time.Second)
	h.sweep()
	h.requireDelivered("the sweep the next request was due at", failed.GUID)
	h.requireAskedFor("the sweeps around the late answer", failed)
}

// A request GitHub refused with a status sent nothing, so there is no answer to read: the sweep
// after it lists the failed attempts alone. Here GitHub refuses the request with 422 under two
// minutes of OK traffic at 28 a second, and the sweep after it sends one listing request.
func TestARefusedRequestAwaitsNoAnswer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	failed := h.fail("guid-refused", http.StatusBadGateway, time.Second)
	h.webhook.Refuse(failed.ID, http.StatusUnprocessableEntity)
	h.sweep()
	requested := h.clock.Now()
	if got := h.record("", failed.GUID)["awaiting"]; got != nil {
		t.Fatalf("the refused request's record awaits %v, want no answer awaited", got)
	}

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	mark := h.logs.Len()
	runningSweep(h.sweeper())
	h.requireCostLine("the sweep after the refused request", mark, 1, 0, true)
}

// Under a cap that leaves a sweep one page for the OK attempts, the owed stretches still end: each
// sweep reads in them before its newest OK attempts, which a small cap would otherwise spend on
// every time. Here the answer lies under two minutes of OK traffic at 28 a second, a sweep capped at
// 20 pages leaves most of it owed, and every sweep after is capped at 2 pages, one for the failures
// and one for the OK attempts, with no more traffic; within 40 sweeps the record is closed and
// GitHub is asked for the delivery once.
func TestOwedOKAttemptsEndUnderACapOfOnePageForThem(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed, requested := h.requestAnsweredOK("guid-under-a-small-cap")
	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	h.cappedSweep(20)
	if _, err := h.state.Get("answers"); err != nil {
		t.Fatalf("the sweep the cap stopped left no answers progress: %v", err)
	}
	for range 40 {
		h.clock.Advance(redeliver.Interval)
		h.cappedSweep(2)
	}
	h.requireDelivered("forty sweeps capped at two pages", failed.GUID)
	h.requireAskedFor("forty sweeps capped at two pages", failed)
}

// A sweep the cap cuts inside a stretch it owed keeps owing every stretch after that one: its
// newest OK attempts, which it did not reach, hold the answers to the requests made since the
// stretch was cut, and the sweeps after read them once the stretches before end. Here a first
// request's answer lies under two minutes of OK traffic at 28 a second, the sweep capped at 20
// pages leaves most of it owed and asks GitHub for a second delivery, whose OK answer GitHub logs a
// second after that sweep, under two more minutes of OK traffic; every sweep after is capped at 2
// pages, which each spends inside the first stretch until it ends, so the second answer lies in
// the newest OK attempts of the first of them, which no later sweep's newest reach. Within 60
// sweeps both records are closed and GitHub is asked for each delivery once.
func TestACutInsideAnOwedStretchKeepsTheStretchesAfterIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	first, requested := h.requestAnsweredOK("guid-first-under-the-cap")
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	second := h.fail("guid-second-above-the-cut", http.StatusBadGateway, time.Second)
	h.cappedSweep(20)
	h.requireAskedFor("the sweep the cap cut", first, second)
	cut := h.clock.Now()
	h.answerOK(second, cut.Add(time.Second))
	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", cut, h.clock.Now())
	for range 60 {
		h.cappedSweep(2)
		h.clock.Advance(redeliver.Interval)
	}
	h.requireDelivered("sixty sweeps capped at two pages", first.GUID)
	h.requireDelivered("sixty sweeps capped at two pages", second.GUID)
	h.requireAskedFor("sixty sweeps capped at two pages", first, second)
}

// The stretches a cut inside an owed stretch keeps after it are read by the next sweep that has
// the pages: the newest OK attempts the cut sweep did not reach hold the answer to the request made
// since the owed stretch was cut, and a sweep that reads every stretch to its end reads that
// answer, closes the record and asks GitHub for nothing more. Here, as above, the second request's
// OK answer lies under two minutes of OK traffic above the first stretch, and a sweep capped at two
// pages cuts inside the first stretch; the sweep after it is not capped, and the second request's
// next one is due. In the test above the read back to the second request, once its next one is due,
// reads the answer again however the cut left the stretches; here only the stretch the cut kept
// holds it before that sweep finds every stretch read and the second request's next one due.
func TestTheSweepAfterACutReadsTheStretchesTheCutKept(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	first, requested := h.requestAnsweredOK("guid-first-under-the-cap")
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	second := h.fail("guid-second-above-the-cut", http.StatusBadGateway, time.Second)
	h.cappedSweep(20)
	h.requireAskedFor("the sweep the cap cut", first, second)
	cut := h.clock.Now()
	h.answerOK(second, cut.Add(time.Second))
	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", cut, h.clock.Now())
	h.cappedSweep(2)
	if _, err := h.state.Get("answers"); err != nil {
		t.Fatalf("the sweep capped at two pages left no answers progress: %v", err)
	}
	h.clock.Advance(redeliver.Interval)
	h.sweep()
	h.requireDelivered("checkpoint kept-stretch-read", first.GUID)
	h.requireDelivered("checkpoint kept-stretch-read", second.GUID)
	h.requireAskedFor("checkpoint asked-once", first, second)
}

// An answer below every stretch a cut listing of OK attempts still owes is read all the same: a
// request whose next one is due starts a read-back from GitHub's newest page down to that request,
// less listingLookback, whatever the owed stretches reach, once no other read-back is unfinished.
// Such a request was not due when the cut sweep began, as the last request of a record an older
// build wrote, which the back-fill indexes at its next request's time. Here that request's OK
// answer lies a minute below a second request, whose next one is due at the cut sweep, which reads
// back to it under two minutes of OK traffic until the cap cuts it. The older request falls due
// after the cut: the sweep after ends the second request's read-back, closes that record and holds
// the older one, which the read-back begun before it fell due does not serve (checkpoint
// older-waits); the sweep after that reads back to the older request, closes its record
// (checkpoint older-read), and GitHub is asked for each delivery once.
func TestAnAnswerBelowTheOwedStretchesIsRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	older, olderAt := h.requestAnsweredOK("guid-older-build-below")
	due := olderAt.Add(4 * time.Minute)
	members := h.record("", older.GUID)
	if err := h.state.Delete(members["pending"].(string)); err != nil {
		t.Fatalf("delete the entry of %s: %v", older.GUID, err)
	}
	delete(members, "awaiting")
	delete(members, "seen")
	members["next_attempt_at"] = due.UTC().Format(time.RFC3339Nano)
	members["pending"] = redeliver.PendingKey(due, older.GUID)
	value, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.state.Put(redeliver.RecordKey("", older.GUID), value); err != nil {
		t.Fatalf("rewrite the record as the back-fill leaves an older build's: %v", err)
	}
	if _, err := h.state.Put(redeliver.PendingKey(due, older.GUID), nil); err != nil {
		t.Fatalf("index the record at its next request: %v", err)
	}

	h.clock.Advance(time.Minute)
	second := h.fail("guid-awaiting-at-the-cut", http.StatusBadGateway, time.Second)
	h.sweep()
	requested := h.clock.Now()
	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	h.cappedSweep(20)
	if _, err := h.state.Get("answers"); err != nil {
		t.Fatalf("the sweep the cap stopped left no answers progress: %v", err)
	}
	h.clock.Advance(redeliver.Interval)
	h.sweep()
	h.requireDelivered("the sweep the older request fell due at", second.GUID)
	if got := h.record("", older.GUID)["delivered"]; got == true {
		t.Fatalf("checkpoint older-waits: the sweep the older request fell due at closed it on a read-back begun before it fell due")
	}
	h.requireAskedFor("checkpoint older-waits: the sweep the older request fell due at", older, second)
	h.clock.Advance(redeliver.Interval)
	h.sweep()
	h.requireDelivered("checkpoint older-read: the sweep after", older.GUID)
	h.requireAskedFor("checkpoint older-read: the sweep after", older, second)
}

// A person who asks GitHub to redeliver a failed delivery before any sweep decided it leaves an OK
// attempt the listing of failed attempts does not show, so the next sweep asks GitHub for that
// delivery once more: the one extra request the failure listing costs, which the bus drops by the
// delivery's GUID (the PR body says where). It is one request, not one a sweep: that request awaits
// its answer, and the sweep after reads the OK attempts and closes the record. Here a person
// redelivers one failure through GitHub's REST API, a second failure nobody redelivered is asked
// for once, and three sweeps ask GitHub for the first twice in all, the person's request and the
// sweep's, and for the second once.
func TestADeliveryRedeliveredByHandIsAskedForOnceMore(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	byHand := h.fail("guid-by-hand", http.StatusBadGateway, 2*time.Second)
	if err := h.client.Redeliver(t.Context(), byHand.ID); err != nil {
		t.Fatalf("the person's redelivery request: %v", err)
	}
	unrecovered := h.fail("guid-unrecovered", http.StatusBadGateway, time.Second)
	for range 3 {
		h.sweep()
		h.clock.Advance(redeliver.Interval)
	}
	counts := map[int64]int{}
	for _, id := range h.requests() {
		counts[id]++
	}
	if counts[byHand.ID] != 2 || counts[unrecovered.ID] != 1 || len(counts) != 2 {
		t.Fatalf("GitHub was asked to redeliver %v, want %d twice (the person's request and one sweep's) and %d once",
			h.requests(), byHand.ID, unrecovered.ID)
	}
	h.requireDelivered("three sweeps after the person's redelivery", byHand.GUID)
	h.requireDelivered("three sweeps after the person's redelivery", unrecovered.GUID)
}

// An answer GitHub logs late is still read: a sweep that runs seconds after a request settles
// nothing about it, since its read began under listingLookback after the request, and the sweep
// after reads the OK attempts down to the request less listingLookback. Here GitHub logs the OK
// answer 15 seconds after the request, and a sweep runs 10 seconds after it; the sweep two minutes
// on reads the answer and closes the record, and GitHub is asked for the delivery once.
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

// An OK answer GitHub lists late, below newer attempts, is read by the sweep that would ask again,
// however late: once the next request is due a sweep reads back to the request less
// listingLookback before it asks, whether the look-back is widened or not. Here the request is at
// 0 s and GitHub's OK answer at 5 s; a sweep at 40 s finds no answer, GitHub lists the answer at
// 41 s below an OK attempt of 20 s, and the sweep at 108 s, when the next request is due, reads it,
// closes the record and asks GitHub for nothing. A read that went back only to the sweep at 40 s,
// less listingLookback, to 10 s, would end that listing at the answer, and the delivery would be
// asked for again.
func TestAnOKAnswerGitHubListsLateIsReadBackToTheRequest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// GitHub logs no answer when it makes the redelivery; the test lists it below, later.
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.sweep()
	failed := h.fail("guid-listed-late", http.StatusBadGateway, time.Second)
	h.sweep()
	requested := h.clock.Now()
	if until := h.readCursor().WidenedUntil; !until.IsZero() {
		t.Fatalf("the look-back is widened until %s, and this test is of a look-back not widened", until.Format(time.RFC3339))
	}
	newer := h.deliverAt("guid-traffic-at-20s", "workflow_job", http.StatusOK, requested.Add(20*time.Second))

	h.clock.Advance(40 * time.Second)
	if got := outcome(h.sweep(), failed.GUID); got != redeliver.Waiting {
		t.Fatalf("the sweep at 40 s, which finds no answer: outcome %q, want %q", got, redeliver.Waiting)
	}
	h.clock.Advance(time.Second)
	h.webhook.RecordListedBelow(newer, githubtest.Attempt{GUID: failed.GUID, Event: failed.Event, Payload: []byte(`{}`)},
		"submitted", 7, http.StatusOK, requested.Add(5*time.Second))

	h.clock.Advance(67 * time.Second)
	h.sweep()
	h.requireDelivered("checkpoint late-answer-read: the sweep at 108 s", failed.GUID)
	h.requireAskedFor("checkpoint late-answer-asked-once: the sweeps up to 108 s", failed)
}

// afterFirstPage is the App webhook API with then run once, right after GitHub answers the first
// page of its listing of status.
type afterFirstPage struct {
	redeliver.GitHub
	status githubapp.DeliveryStatus
	once   sync.Once
	then   func()
}

func (g *afterFirstPage) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	page, err := g.GitHub.DeliveryPage(ctx, status, link)
	if status == g.status {
		g.once.Do(g.then)
	}
	return page, err
}

// A sweep's read of the OK attempts settles nothing about a request made after it began less
// listingLookback: GitHub may not have logged the answer to it yet. Here a first sweeper reads the
// OK attempts for one request's answer; after its first page a second sweeper claims another
// delivery, its index entry due, GitHub redelivers that one OK, and the second sweeper dies before
// it records GitHub's answer. The claim runs out before the first sweeper reaches the delivery, due
// by its index from before the read. The first sweeper holds it and asks GitHub nothing, and the
// sweep after reads the OK answer and closes it: GitHub is asked for the delivery by the request it
// refused first and by the dead sweeper's, and no more.
func TestARequestMadeDuringASweepsReadIsNotSettledByIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const claimedGUID = "guid-claimed-during-the-read"
	h.webhook.SetRedeliver(func(attempt githubtest.Attempt) int {
		if attempt.GUID == claimedGUID {
			return http.StatusOK
		}
		return 0 // GitHub logs no answer to the other request
	})
	h.sweep()
	// The delivery the second sweeper claims: GitHub refuses its first request, so it awaits no
	// answer, and its next request is due 108 s on, before the first sweeper begins.
	claimed := h.fail(claimedGUID, http.StatusBadGateway, time.Second)
	h.webhook.Refuse(claimed.ID, http.StatusUnprocessableEntity)
	if got := outcome(h.sweep(), claimedGUID); got != redeliver.RequestRefused {
		t.Fatalf("the sweep that first asked for %s: outcome %q, want %q", claimedGUID, got, redeliver.RequestRefused)
	}
	h.webhook.Refuse(claimed.ID, 0)
	// The request whose answer the first sweeper reads for, 60 s before it begins; its next request
	// is due 48 s after it begins.
	h.clock.Advance(50 * time.Second)
	awaited := h.fail("guid-awaited-by-the-read", http.StatusBadGateway, time.Second)
	if got := outcome(h.sweep(), awaited.GUID); got != redeliver.Redelivered {
		t.Fatalf("the sweep that asked for %s: outcome %q, want %q", awaited.GUID, got, redeliver.Redelivered)
	}
	h.clock.Advance(time.Minute)

	first := h.sweeper()
	first.GitHub = &afterFirstPage{GitHub: h.client, status: githubapp.Successes, then: func() {
		h.clock.Advance(5 * time.Second)
		h.sweepAndDie(true)
		h.clock.Advance(claimDeadline + time.Second)
	}}
	if _, err := first.Sweep(context.Background()); err != nil {
		t.Fatalf("the first sweeper's sweep: %v", err)
	}
	if got, want := h.requests(), []int64{claimed.ID, awaited.ID, claimed.ID}; !slices.Equal(got, want) {
		t.Fatalf("checkpoint claim-during-read-held: GitHub was asked to redeliver %v, want %v: the refused request, the awaited one and the dead sweeper's, and nothing from the first sweeper", got, want)
	}

	h.clock.Advance(time.Minute)
	h.sweep()
	h.requireDelivered("checkpoint claim-during-read-closed: the sweep after", claimedGUID)
	asked := 0
	for _, id := range h.requests() {
		if id == claimed.ID {
			asked++
		}
	}
	if asked != 2 {
		t.Fatalf("checkpoint claim-during-read-closed: GitHub was asked for %s %d times, want 2 (%v)", claimedGUID, asked, h.requests())
	}
}

// What a read of the OK attempts settles is measured from the moment the read began, not from the
// sweep's start: GitHub logs a request's answer within listingLookback of it whenever the sweep
// began. Here a request is made 5 seconds before a sweep whose listing of failed attempts takes 40
// seconds, so its read of the OK attempts begins 45 seconds after the request: that read settles
// that no answer came yet, and the record waits for its next request. Measured from the sweep's
// start, the request would be under listingLookback old and the record held.
func TestAReadSettlesARequestListingLookbackOlderThanTheReadItself(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.sweep()
	failed := h.fail("guid-requested-before-a-slow-head", http.StatusBadGateway, time.Second)
	if got := outcome(h.sweep(), failed.GUID); got != redeliver.Redelivered {
		t.Fatalf("the sweep that asked for %s: outcome %q, want %q", failed.GUID, got, redeliver.Redelivered)
	}
	h.clock.Advance(5 * time.Second)

	slow := h.sweeper()
	slow.GitHub = &afterFirstPage{GitHub: h.client, status: githubapp.Failures, then: func() {
		h.clock.Advance(40 * time.Second)
	}}
	report, err := slow.Sweep(context.Background())
	if err != nil {
		t.Fatalf("the sweep with the slow listing: %v", err)
	}
	if got := outcome(report, failed.GUID); got != redeliver.Waiting {
		t.Fatalf("checkpoint read-start-settles: the sweep whose read began 45 s after the request: outcome %q, want %q", got, redeliver.Waiting)
	}
	h.requireAskedFor("checkpoint read-start-settles: the sweeps", failed)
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

// storedAnswers is the progress of the listing of OK attempts the bucket holds (answersProgress):
// when the last read began, and each stretch still owed.
type storedAnswers struct {
	Top  time.Time `json:"top"`
	Owed []struct {
		Next  string    `json:"next"`
		Bound time.Time `json:"bound"`
	} `json:"owed"`
}

// readAnswersProgress reads the progress of the listing of OK attempts, the zero value when the
// bucket holds none.
func (h *harness) readAnswersProgress() storedAnswers {
	h.t.Helper()
	entry, err := h.state.Get("answers")
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return storedAnswers{}
	}
	if err != nil {
		h.t.Fatalf("read the answers progress: %v", err)
	}
	var progress storedAnswers
	if err := json.Unmarshal(entry.Value(), &progress); err != nil {
		h.t.Fatalf("decode the answers progress %q: %v", entry.Value(), err)
	}
	return progress
}

// answersOwed is the page link of each stretch of OK attempts the bucket's progress still owes,
// empty for a stretch from the newest page.
func (h *harness) answersOwed() []string {
	h.t.Helper()
	var owed []string
	for _, stretch := range h.readAnswersProgress().Owed {
		owed = append(owed, stretch.Next)
	}
	return owed
}

// recordTime is the time the record of guid holds under name, zero when it holds none.
func (h *harness) recordTime(guid, name string) time.Time {
	h.t.Helper()
	text, _ := h.record("", guid)[name].(string)
	if text == "" {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		h.t.Fatalf("the record of %s holds %s %q: %v", guid, name, text, err)
	}
	return at
}

// cursorOf is the cursor a page link of the fake's listing carries.
func cursorOf(t *testing.T, link string) string {
	t.Helper()
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse the page link %q: %v", link, err)
	}
	return parsed.Query().Get("cursor")
}

// okReads is the App webhook API with a count of the pages of GitHub's OK attempts the sweep it
// serves read, and the oldest OK attempt those pages held.
type okReads struct {
	redeliver.GitHub
	pages  int
	oldest time.Time
}

func (g *okReads) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	page, err := g.GitHub.DeliveryPage(ctx, status, link)
	if status == githubapp.Successes {
		g.pages++
		for _, attempt := range page.Attempts {
			if g.oldest.IsZero() || attempt.DeliveredAt.Before(g.oldest) {
				g.oldest = attempt.DeliveredAt
			}
		}
	}
	return page, err
}

// A request whose answer GitHub never lists costs two reads of the OK attempts under heavy
// traffic: the sweep after it reads the OK attempts since the last read began, less
// listingLookback, and once its next request is due a sweep reads back to the request itself,
// less listingLookback, before it asks again. No sweep between those two goes back to the request,
// and a read-back a cap cuts short holds the next request until a later sweep has read the rest.
// Here GitHub logs 4,500 OK attempts a minute and a failure of a delivery an earlier sweep closed
// before each sweep; one delivery's redeliveries get an answer no listing returns, as GitHub logs
// a redelivery the receiver never answered; a second delivery, failing first before sweep 17, has
// every redelivery fail with 503, so from its third request on its index brings it in after the
// sweep's read of the OK attempts; and a third, failing before sweep 25, is redelivered OK. Over 40
// sweeps two minutes apart:
//
//   - GitHub is charged at most 3,849 listing requests, one page of failures a sweep, 40, and the
//     pages of OK attempts this rule reads: for the first delivery the read after each request,
//     113 pages for 150 seconds of OK attempts, and the read-back at its next request's time, 113
//     pages after the first request, 203, 383, 743 and 1,373 after the next four, the last two over
//     two and three sweeps under the cap of 600 with the newest OK attempts read again in the last
//     of them; and for the third delivery the read-back of 113 pages at its next request's time,
//     which closes it, with no last read to go back to (checkpoint get-bound). A sweep that read
//     back to the request at every sweep until the next request was due charges more than three
//     times that.
//   - no sweep after the read that follows a request and before the next request's time lists an
//     OK attempt as old as the request (checkpoint no-early-read-back);
//   - the first delivery is asked for again only at or after its next request's time, once the
//     sweeps since that time have listed an OK attempt older than its request less
//     listingLookback (checkpoint asked-after-read-back), at sweeps 1, 2, 4, 8, 17 and 34
//     (checkpoint unlisted-schedule);
//   - the second delivery is asked for at each of its due times, sweeps 17, 18, 20, 24 and 32,
//     sweep 32 a read-back the cap cuts (checkpoint failing-not-starved), and the third once, at
//     sweep 25, and is closed (checkpoint recovered-once).
func TestAnAnswerGitHubNeverListsIsReadBackOnlyWhenItsNextRequestIsDue(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.clock.Set(time.Date(2026, time.January, 15, 10, 0, 0, 0, time.UTC))
	const unlistedGUID, failingGUID, recoveredGUID, closedGUID = "guid-answer-never-listed", "guid-fails-every-time", "guid-recovers", "guid-closed-still-failing"
	h.webhook.SetRedeliver(func(attempt githubtest.Attempt) int {
		switch attempt.GUID {
		case unlistedGUID:
			return 0 // GitHub logs an attempt with no status code, which neither listing returns
		case failingGUID:
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	})
	const sweeps, perInterval, bound = 40, 9_000, 3_849
	h.sweep()
	listed := h.webhook.Listings()
	var unlisted, recovered githubtest.Delivery
	var unlistedAsked, failingAsked, recoveredAsked []int
	var askedAt, nextAt time.Time
	askedIn, okPages, reachedBack := 0, 0, false
	var perSweep []string
	for n := 1; n <= sweeps; n++ {
		from := h.clock.Now()
		h.clock.Advance(redeliver.Interval)
		now := h.clock.Now()
		h.deliverEvenly(perInterval, "workflow_job", from, now)
		h.failClosed(closedGUID, now.Add(-time.Second))
		switch n {
		case 1:
			unlisted = h.fail(unlistedGUID, http.StatusBadGateway, time.Second)
		case 17:
			h.fail(failingGUID, http.StatusBadGateway, time.Second)
		case 25:
			recovered = h.fail(recoveredGUID, http.StatusBadGateway, time.Second)
		}
		waiting := askedIn > 0 && n > askedIn+1 && now.Before(nextAt)
		reads := &okReads{GitHub: h.client}
		requested := len(h.requests())
		report := h.sweepWith(reads)
		okPages += reads.pages
		if reads.pages > 0 {
			perSweep = append(perSweep, fmt.Sprintf("%d:%d(complete=%t)", n, reads.pages, report.Complete))
		}
		if waiting && reads.pages > 0 && !reads.oldest.After(askedAt) {
			t.Errorf("checkpoint no-early-read-back: sweep %d, before the next request's time %s, listed an OK attempt of %s, as old as the request at %s",
				n, nextAt.Format(time.RFC3339), reads.oldest.Format(time.RFC3339), askedAt.Format(time.RFC3339))
		}
		if askedIn > 0 && !now.Before(nextAt) && reads.pages > 0 && reads.oldest.Before(askedAt.Add(-redeliver.ListingLookback)) {
			reachedBack = true
		}
		for _, id := range h.requests()[requested:] {
			if id == recovered.ID {
				recoveredAsked = append(recoveredAsked, n)
				continue
			}
			if id != unlisted.ID {
				failingAsked = append(failingAsked, n)
				continue
			}
			if askedIn > 0 && (now.Before(nextAt) || !reachedBack) {
				t.Errorf("checkpoint asked-after-read-back: sweep %d asked for %s again, its next request due %s, with no read since then back past its request at %s less listingLookback",
					n, unlistedGUID, nextAt.Format(time.RFC3339), askedAt.Format(time.RFC3339))
			}
			unlistedAsked = append(unlistedAsked, n)
			askedIn, reachedBack = n, false
			askedAt, nextAt = h.recordTime(unlistedGUID, "last_attempt_at"), h.recordTime(unlistedGUID, "next_attempt_at")
		}
	}
	charged := h.webhook.Listings() - listed
	t.Logf("checkpoint charged: %d listing requests over %d sweeps, %d of them for OK attempts; pages of OK attempts by sweep: %s",
		charged, sweeps, okPages, strings.Join(perSweep, " "))
	if charged > bound {
		t.Errorf("checkpoint get-bound: GitHub was charged %d listing requests over %d sweeps, want at most %d", charged, sweeps, bound)
	}
	if want := []int{1, 2, 4, 8, 17, 34}; !slices.Equal(unlistedAsked, want) {
		t.Errorf("checkpoint unlisted-schedule: %s was asked for at sweeps %v, want %v", unlistedGUID, unlistedAsked, want)
	}
	if want := []int{17, 18, 20, 24, 32}; !slices.Equal(failingAsked, want) {
		t.Errorf("checkpoint failing-not-starved: %s was asked for at sweeps %v, want %v", failingGUID, failingAsked, want)
	}
	if want := []int{25}; !slices.Equal(recoveredAsked, want) || h.record("", recoveredGUID)["delivered"] != true {
		t.Errorf("checkpoint recovered-once: %s was asked for at sweeps %v, want %v, and its record is %v, want it delivered", recoveredGUID, recoveredAsked, want, h.record("", recoveredGUID))
	}
}

// A read-back the cap cuts short keeps its progress, and the record is asked for again only once a
// sweep has read back to its request: each sweep after the cut takes the read up from the page the
// one before kept, not from the newest, and once the stretch back to the request has ended a cut of
// the newest OK attempts is not lowered to the request again, which would read the whole read-back
// once more. Here GitHub logs no answer to the request; a sweep 40 seconds after it finds none,
// which moves the record's index entry to its next request's time (checkpoint
// entry-at-next-request), and a sweep at 60 seconds finds the delivery waiting and reads no OK
// attempt for it (checkpoint waits-unread); 5,000 OK attempts follow, 50 pages, before the next
// request is due at 108 seconds, and 1,000 more before each later sweep; every sweep after is
// capped at 30 pages. The sweep at two minutes reads 29 pages of the read-back; the sweep at four
// minutes the other 21 and 8 of its newest OK attempts, where the cap cuts it; each asks GitHub for
// nothing (checkpoint cut-asks-nothing) and the next takes the read up from the page it kept
// (checkpoint resumed-from-progress). The sweep at six minutes reads the 3 pages left and its
// newest OK attempts, 13, and asks GitHub for the delivery a second time (checkpoint
// read-back-ends).
func TestAReadBackTheCapCutsShortIsTakenUpBeforeTheNextRequest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.clock.Set(time.Date(2026, time.January, 15, 10, 0, 0, 0, time.UTC))
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.sweep()
	failed := h.fail("guid-read-back-under-the-cap", http.StatusBadGateway, time.Second)
	h.sweep()
	requested := h.clock.Now()

	h.clock.Advance(40 * time.Second)
	if got := outcome(h.sweep(), failed.GUID); got != redeliver.Waiting {
		t.Fatalf("the sweep at 40 s, which finds no answer: outcome %q, want %q", got, redeliver.Waiting)
	}
	next := requested.Add(nineTenths(redeliver.Interval))
	if got, want := h.pendingOf(failed.GUID), redeliver.PendingKey(next, failed.GUID); got != want {
		t.Fatalf("checkpoint entry-at-next-request: the record names the index entry %q, want %q, at its next request's time", got, want)
	}
	h.clock.Set(requested.Add(time.Minute))
	if report := h.sweep(); outcome(report, failed.GUID) != redeliver.Waiting || report.AnswerRequests != 0 {
		t.Fatalf("checkpoint waits-unread: the sweep at 60 s decided %s %q after %d pages of OK attempts, want %q after none",
			failed.GUID, outcome(report, failed.GUID), report.AnswerRequests, redeliver.Waiting)
	}
	h.deliverEvenly(5000, "workflow_job", requested.Add(40*time.Second), requested.Add(80*time.Second))

	h.clock.Set(requested.Add(redeliver.Interval))
	h.cappedSweep(30)
	h.requireAskedFor("checkpoint cut-asks-nothing: the sweep at two minutes", failed)
	kept := h.answersOwed()
	if len(kept) == 0 || kept[0] == "" {
		t.Fatalf("checkpoint cut-keeps-progress: the sweep at two minutes keeps the stretches %q, want the page it did not reach first", kept)
	}
	for _, minutes := range []int{4, 6} {
		from := h.clock.Now()
		h.clock.Set(requested.Add(time.Duration(minutes) * time.Minute))
		h.deliverEvenly(1000, "workflow_job", from, h.clock.Now())
		before := len(h.webhook.ListingCursors())
		h.cappedSweep(30)
		cursors := h.webhook.ListingCursors()[before:]
		if want := cursorOf(t, kept[0]); len(cursors) < 2 || cursors[1] != want {
			t.Fatalf("checkpoint resumed-from-progress: the sweep at %d minutes read the listing at the cursors %q, want its first page of OK attempts at %q, the page the sweep before kept", minutes, cursors, want)
		}
		if minutes == 4 {
			h.requireAskedFor("checkpoint cut-asks-nothing: the sweep at four minutes", failed)
			if kept = h.answersOwed(); len(kept) == 0 || kept[0] == "" {
				t.Fatalf("checkpoint cut-keeps-progress: the sweep at four minutes keeps the stretches %q, want the page it did not reach first", kept)
			}
			continue
		}
		h.requireAskedFor("checkpoint read-back-ends: the sweep at six minutes", failed, failed)
	}
}

// A read-back the cap cuts short counts, when it ends, only for the requests it read down to: a
// request a sweep first finds while the read-back is unfinished, older than the one the read-back
// began for, is held until a read-back goes down to it. Here an older build asked GitHub for one
// delivery at 09:58:00 and GitHub answered OK at 09:58:05, and its record names no index entry; a
// second delivery is asked for at 10:00:00 and GitHub logs no answer. The sweep at 10:02:00 begins
// the second request's read-back down to 09:59:30 under OK traffic, and the cap cuts it. The
// back-fill then indexes the older record, due since 09:59:48. The sweep at 10:04:00 holds it
// while the read-back is unfinished; the sweep at 10:06:00 ends the read-back, which reached
// 09:59:30 and not the older request's 09:57:30, asks for the second delivery again and holds the
// older one (checkpoint older-not-served). That sweep is not complete: its cursor would move the
// next index read's floor to 10:04:00, above the older record's entry at 09:59, and no sweep would
// read the record again. The sweep at 10:08:00 reads back to the older request, finds its answer
// and closes the record without asking GitHub for it (checkpoint older-read).
func TestACarriedReadBackServesOnlyTheRequestsItReadsDownTo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Date(2026, time.January, 15, 10, 0, 0, 0, time.UTC)
	olderAt := start.Add(-2 * time.Minute)
	const olderGUID = "guid-older-build-unindexed"
	h.clock.Set(olderAt)
	olderFailed := h.fail(olderGUID, http.StatusBadGateway, 2*time.Hour)
	h.webhook.Record(githubtest.Attempt{GUID: olderGUID, Event: "pull_request_review", Payload: []byte(`{}`)},
		"submitted", 7, http.StatusOK, olderAt.Add(5*time.Second))
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.clock.Set(start)
	// The cursor an older build left at 10:00:00, so no sweep lists the two-hour-old failure.
	if _, err := h.state.Put("cursor", fmt.Appendf(nil, `{"at":%q}`, start.Format(time.RFC3339))); err != nil {
		t.Fatalf("write the cursor an older build left: %v", err)
	}
	h.sweep()
	olderDue := olderAt.Add(nineTenths(redeliver.Interval))
	older := map[string]any{
		"attempts": 1, "refusals": 0, "last_attempt_at": olderAt, "next_attempt_at": olderDue,
		"first_delivered_at": olderFailed.DeliveredAt, "delivery": olderFailed,
	}
	stored, err := json.Marshal(older)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.state.Create(redeliver.RecordKey("", olderGUID), stored); err != nil {
		t.Fatalf("write the record an older build wrote, with no index entry: %v", err)
	}

	second := h.fail("guid-read-back-begun-for", http.StatusBadGateway, time.Second)
	h.sweep()
	requested := h.clock.Now()
	h.clock.Advance(40 * time.Second)
	if got := outcome(h.sweep(), second.GUID); got != redeliver.Waiting {
		t.Fatalf("the sweep at 10:00:40, which finds no answer: outcome %q, want %q", got, redeliver.Waiting)
	}
	h.deliverEvenly(5000, "workflow_job", requested.Add(40*time.Second), requested.Add(80*time.Second))
	h.clock.Set(requested.Add(redeliver.Interval))
	h.cappedSweep(30)
	if kept := h.answersOwed(); len(kept) == 0 {
		t.Fatalf("the sweep at 10:02:00 keeps no unfinished read-back; the test needs the cap to cut it")
	}

	older["pending"] = redeliver.PendingKey(olderDue, olderGUID)
	if stored, err = json.Marshal(older); err != nil {
		t.Fatal(err)
	}
	if _, err := h.state.Put(redeliver.RecordKey("", olderGUID), stored); err != nil {
		t.Fatalf("rewrite the record as the back-fill leaves an older build's: %v", err)
	}
	if _, err := h.state.Put(redeliver.PendingKey(olderDue, olderGUID), nil); err != nil {
		t.Fatalf("index the record at its next request: %v", err)
	}
	for _, minutes := range []int{4, 6} {
		from := h.clock.Now()
		h.clock.Set(requested.Add(time.Duration(minutes) * time.Minute))
		h.deliverEvenly(1000, "workflow_job", from, h.clock.Now())
		h.cappedSweep(30)
	}
	if got := h.record("", olderGUID)["delivered"]; got == true {
		t.Fatalf("checkpoint older-not-served: the sweep at 10:06:00 closed %s, whose answer lies below the read-back", olderGUID)
	}
	h.requireAskedFor("checkpoint older-not-served: the sweep at 10:06:00, which ends the read-back down to 09:59:30", second, second)

	h.clock.Set(requested.Add(8 * time.Minute))
	h.sweep()
	h.requireDelivered("checkpoint older-read: the sweep at 10:08:00", olderGUID)
	h.requireAskedFor("checkpoint older-read: the sweep at 10:08:00", second, second)
}

// A delivery whose claim runs out between the sweep's read of its index and its decision awaits the
// answer to that claim's request, and is not asked for again until a read goes back to the claim:
// the sweep's read of the OK attempts went back only to the other request it was read for. The
// sweep holds the delivery, and the sweep after reads back to the claim, finds the OK answer GitHub
// logged to the dead sweeper's request and closes the record. Here a sweeper claims the delivery
// at 10:00:30, GitHub takes the request and logs it OK, and the sweeper dies; a sweep at 10:01:02
// asks for a second delivery; a sweep at 10:01:05 reads its index while the claim stands, reads the
// OK attempts for the second request down to 10:00:32, and during that read the claim runs out.
// Its read began 35 seconds after the claim, so the claim alone would settle that no answer came.
func TestADeliveryWhoseClaimRunsOutDuringTheReadIsReadBackToTheClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Date(2026, time.January, 15, 10, 0, 0, 0, time.UTC)
	h.clock.Set(start)
	const claimedGUID, laterGUID = "guid-claim-runs-out", "guid-asked-after-the-claim"
	h.webhook.SetRedeliver(func(attempt githubtest.Attempt) int {
		if attempt.GUID == claimedGUID {
			return http.StatusOK
		}
		return 0 // GitHub logs no answer to the other request
	})
	h.sweep()
	h.clock.Set(start.Add(30 * time.Second))
	claimed := h.fail(claimedGUID, http.StatusBadGateway, 20*time.Second)
	h.sweepAndDie(true)

	h.clock.Set(start.Add(62 * time.Second))
	later := h.fail(laterGUID, http.StatusBadGateway, time.Second)
	report := h.sweep()
	if got := outcome(report, claimedGUID); got != redeliver.ClaimedElsewhere {
		t.Fatalf("the sweep at 10:01:02: %s outcome %q, want %q", claimedGUID, got, redeliver.ClaimedElsewhere)
	}
	if got := outcome(report, laterGUID); got != redeliver.Redelivered {
		t.Fatalf("the sweep at 10:01:02: %s outcome %q, want %q", laterGUID, got, redeliver.Redelivered)
	}

	h.clock.Set(start.Add(65 * time.Second))
	first := h.sweeper()
	first.GitHub = &afterFirstPage{GitHub: h.client, status: githubapp.Successes, then: func() {
		h.clock.Advance(26 * time.Second)
	}}
	if _, err := first.Sweep(context.Background()); err != nil {
		t.Fatalf("the sweep at 10:01:05: %v", err)
	}
	if got, want := h.requests(), []int64{claimed.ID, later.ID}; !slices.Equal(got, want) {
		t.Fatalf("checkpoint claim-ran-out-held: GitHub was asked to redeliver %v, want %v: the dead sweeper's request and the second delivery's, and nothing from the sweep at 10:01:05", got, want)
	}

	h.clock.Set(start.Add(3 * time.Minute))
	h.sweep()
	h.requireDelivered("checkpoint claim-ran-out-closed: the sweep at 10:03:00", claimedGUID)
	asked := 0
	for _, id := range h.requests() {
		if id == claimed.ID {
			asked++
		}
	}
	if asked != 1 {
		t.Fatalf("checkpoint claim-ran-out-closed: GitHub was asked for %s %d times, want once (%v)", claimedGUID, asked, h.requests())
	}
}

// slowFirstRequest is the App webhook API with then run once, right after GitHub answers the first
// redelivery request of the sweep it serves.
type slowFirstRequest struct {
	redeliver.GitHub
	once sync.Once
	then func()
}

func (g *slowFirstRequest) Redeliver(ctx context.Context, deliveryID int64) error {
	err := g.GitHub.Redeliver(ctx, deliveryID)
	g.once.Do(g.then)
	return err
}

// The read after a request reads only the OK attempts GitHub logged since the last read began, less
// listingLookback, and not back to the request: the last read went back past it. Here two
// deliveries are asked for and GitHub logs no answer to either request but the first delivery's
// first, which fails; the sweep two minutes on asks for the first delivery again in its listing of
// failed attempts, where it finds that answer, and GitHub takes 40 seconds over that request, so
// the sweep's read of the OK attempts, for the second delivery, begins 40 seconds after it. With
// 25 OK attempts a second, the sweep two minutes after the slow one reads the OK attempts down to
// 10 seconds after the slow request, 38 pages (checkpoint since-last-read), where a read back to
// that request less listingLookback sends 48.
func TestTheReadAfterARequestReadsOnlySinceTheLastRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.clock.Set(time.Date(2026, time.January, 15, 10, 0, 0, 0, time.UTC))
	const headGUID, readForGUID = "guid-asked-in-the-head", "guid-read-for"
	var mu sync.Mutex
	asked := map[string]int{}
	h.webhook.SetRedeliver(func(attempt githubtest.Attempt) int {
		mu.Lock()
		defer mu.Unlock()
		asked[attempt.GUID]++
		if attempt.GUID == headGUID && asked[headGUID] == 1 {
			return http.StatusServiceUnavailable // a failed answer the next listing of failures returns
		}
		return 0 // GitHub logs no answer
	})
	h.sweep()
	inHead := h.fail(headGUID, http.StatusBadGateway, time.Second)
	readFor := h.fail(readForGUID, http.StatusBadGateway, time.Second)
	h.sweep()
	first := h.clock.Now()
	h.requireAskedFor("the first sweep", readFor, inHead)

	h.clock.Advance(redeliver.Interval)
	slowAt := h.clock.Now()
	h.deliverEvenly(3000, "workflow_job", first, slowAt)
	slow := h.sweeper()
	slow.GitHub = &slowFirstRequest{GitHub: h.client, then: func() { h.clock.Advance(40 * time.Second) }}
	report, err := slow.Sweep(context.Background())
	if err != nil {
		t.Fatalf("the slow sweep: %v", err)
	}
	if got := outcome(report, headGUID); got != redeliver.Redelivered {
		t.Fatalf("the slow sweep: %s outcome %q, want %q", headGUID, got, redeliver.Redelivered)
	}
	if got := outcome(report, readForGUID); got != redeliver.Redelivered {
		t.Fatalf("the slow sweep: %s outcome %q, want %q", readForGUID, got, redeliver.Redelivered)
	}

	h.clock.Set(slowAt.Add(160 * time.Second))
	h.deliverEvenly(4000, "workflow_job", slowAt, h.clock.Now())
	reads := &okReads{GitHub: h.client}
	h.sweepWith(reads)
	if reads.pages != 38 {
		t.Fatalf("checkpoint since-last-read: the sweep after the slow one read %d pages of OK attempts, down to %s, want 38, down to the slow sweep's read less listingLookback",
			reads.pages, reads.oldest.Format(time.RFC3339))
	}
	for _, guid := range []string{headGUID, readForGUID} {
		if h.record("", guid)["unanswered"] == nil {
			t.Fatalf("the sweep after the slow one left %s unmarked: %v", guid, h.record("", guid))
		}
	}
}

// putHold writes the hook's hold until until, as another sweep that met a rate limit strikes it.
func (h *harness) putHold(until time.Time) {
	h.t.Helper()
	value, err := json.Marshal(map[string]any{"until": until, "strikes": 1, "struck_at": h.clock.Now()})
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.state.Put("hold", value); err != nil {
		h.t.Fatalf("strike the hold until %s: %v", until.Format(time.RFC3339), err)
	}
}

// writeGate writes the App hook's gate until until, zero for a gate Dispatch closed, over revision,
// as Dispatch writes it, and answers the revision written.
func (h *harness) writeGate(until time.Time, revision uint64) uint64 {
	h.t.Helper()
	written, err := redeliver.WriteGate(h.state, "", redeliver.GateState{Until: until, Holder: "dispatch-test", Epoch: 7}, revision)
	if err != nil {
		h.t.Fatalf("write the gate until %s: %v", until.Format(time.RFC3339), err)
	}
	return written
}

// A request a sweep claims and then does not send leaves the record as it was before the sweep
// decided it: awaiting the answer to the request before, marked unanswered by the read that found
// none. The sweep's read-back found no answer, but GitHub may list one later, below newer attempts,
// and a request that never left settles nothing, so the sweep after reads back to that request
// again and closes the record on the answer. Here GitHub logs no answer to a request at 0 s, a sweep
// at 40 s finds none, and the sweep at two minutes, the next request due, reads back, finds none,
// claims the delivery and then does not send its request (checkpoint unsent-keeps-awaiting): a hold
// another sweep strikes after its read, the gate Dispatch closes after its read, or GitHub answering
// the request 429. GitHub then lists the request's OK answer, of 5 s, and the sweep at ten minutes
// closes the record (checkpoint unsent-closed) and asks GitHub for nothing
// (checkpoint unsent-asks-nothing).
func TestARequestThatIsNotSentLeavesTheRecordAwaitingItsAnswer(t *testing.T) {
	t.Parallel()
	t.Run("a hold another sweep strikes after the read", func(t *testing.T) {
		t.Parallel()
		requestNotSent(t, func(h *harness) *redeliver.Sweeper {
			stopped := h.sweeper()
			stopped.GitHub = &afterFirstPage{GitHub: h.client, status: githubapp.Successes, then: func() {
				h.putHold(h.clock.Now().Add(time.Minute))
			}}
			return stopped
		}, func(h *harness) *redeliver.Sweeper { return h.sweeper() })
	})
	t.Run("the gate Dispatch closes after the read", func(t *testing.T) {
		t.Parallel()
		var closed uint64
		requestNotSent(t, func(h *harness) *redeliver.Sweeper {
			stopped := h.sweeper()
			stopped.Gate = true
			open := h.writeGate(h.clock.Now().Add(time.Hour), 0)
			stopped.GitHub = &afterFirstPage{GitHub: h.client, status: githubapp.Successes, then: func() {
				closed = h.writeGate(time.Time{}, open)
			}}
			return stopped
		}, func(h *harness) *redeliver.Sweeper {
			resumed := h.sweeper()
			resumed.Gate = true
			h.writeGate(h.clock.Now().Add(time.Hour), closed)
			return resumed
		})
	})
	t.Run("GitHub answers the request 429", func(t *testing.T) {
		t.Parallel()
		requestNotSent(t, func(h *harness) *redeliver.Sweeper {
			h.webhook.Limit(http.MethodPost, http.StatusTooManyRequests, http.Header{"Retry-After": {"60"}})
			return h.sweeper()
		}, func(h *harness) *redeliver.Sweeper {
			h.webhook.Limit(http.MethodPost, 0, nil)
			return h.sweeper()
		})
	})
}

// requestNotSent runs TestARequestThatIsNotSentLeavesTheRecordAwaitingItsAnswer with the sweep at
// two minutes that stop makes and the sweep at ten minutes that resume makes.
func requestNotSent(t *testing.T, stop, resume func(*harness) *redeliver.Sweeper) {
	t.Helper()
	h := newHarness(t)
	h.clock.Set(time.Date(2026, time.January, 15, 10, 0, 0, 0, time.UTC))
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.sweep()
	failed := h.fail("guid-request-not-sent", http.StatusBadGateway, time.Second)
	h.sweep()
	requested := h.clock.Now()
	h.clock.Advance(40 * time.Second)
	if got := outcome(h.sweep(), failed.GUID); got != redeliver.Waiting {
		t.Fatalf("the sweep at 40 s, which finds no answer: outcome %q, want %q", got, redeliver.Waiting)
	}
	marked := h.recordTime(failed.GUID, "unanswered")

	h.clock.Set(requested.Add(redeliver.Interval))
	report, err := stop(h).Sweep(context.Background())
	if err != nil {
		t.Fatalf("the sweep at two minutes: %v", err)
	}
	if got := outcome(report, failed.GUID); got != redeliver.RateLimited {
		t.Fatalf("the sweep at two minutes: outcome %q, want %q", got, redeliver.RateLimited)
	}
	if awaiting, unanswered := h.recordTime(failed.GUID, "awaiting"), h.recordTime(failed.GUID, "unanswered"); !awaiting.Equal(requested) || !unanswered.Equal(marked) {
		t.Errorf("checkpoint unsent-keeps-awaiting: the record the sweep at two minutes put back awaits %s, marked unanswered %s; want %s and %s, as before that sweep: %v",
			awaiting.Format(time.RFC3339), unanswered.Format(time.RFC3339), requested.Format(time.RFC3339), marked.Format(time.RFC3339), h.record("", failed.GUID))
	}

	h.answerOK(failed, requested.Add(5*time.Second))
	h.clock.Set(requested.Add(10 * time.Minute))
	asked := len(h.requests())
	if _, err := resume(h).Sweep(context.Background()); err != nil {
		t.Fatalf("the sweep at ten minutes: %v", err)
	}
	if got := h.record("", failed.GUID)["delivered"]; got != true {
		t.Errorf("checkpoint unsent-closed: the sweep at ten minutes left the record %v, want it delivered", h.record("", failed.GUID))
	}
	if got := h.requests()[asked:]; len(got) != 0 {
		t.Errorf("checkpoint unsent-asks-nothing: the sweep at ten minutes asked GitHub to redeliver %v, want nothing", got)
	}
}

// A read-back trusts no page a read passed before the request it reads back for fell due: GitHub
// can list that request's answer late, below newer attempts, on a page such a read already passed.
// So a delivery that falls due while another's read-back is unfinished waits for the read-back
// after it, which reads from GitHub's newest page down to its request. Here GitHub logs no answer
// to any request, and OK traffic runs at 25 a second. The first delivery is asked for at 10:00:00,
// a sweep at 10:00:40 finds no answer, and its next request is due at 10:01:48; the second is asked
// for at 10:01:00, a sweep at 10:01:40 finds no answer, and its next request is due at 10:02:48. At
// 10:02:00 the first delivery's read-back, capped at 21 pages, passes the OK attempt of 10:01:06
// and stops at about 10:00:40. GitHub then lists the second request's OK answer, of 10:01:05,
// below that attempt, 56 seconds after it. At 10:04:00 the first read-back ends and the first
// delivery is asked for again, but not the second, whose next request fell due after that
// read-back began (checkpoint passed-pages-not-trusted); at 10:06:00 the second delivery's own
// read-back reads its answer and closes the record (checkpoint late-answer-read), and GitHub is
// asked for it once in all (checkpoint late-answer-asked-once).
func TestAReadBackReadsAgainThePagesAReadPassedBeforeItsRequestFellDue(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := time.Date(2026, time.January, 15, 10, 0, 0, 0, time.UTC)
	h.clock.Set(start)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.sweep()
	first := h.fail("guid-read-back-cut", http.StatusBadGateway, time.Second)
	h.sweep()
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }

	h.deliverEvenly(1000, "workflow_job", at(0), at(40))
	h.clock.Set(at(40))
	if got := outcome(h.sweep(), first.GUID); got != redeliver.Waiting {
		t.Fatalf("the sweep at 10:00:40, which finds no answer: outcome %q, want %q", got, redeliver.Waiting)
	}
	h.deliverEvenly(500, "workflow_job", at(40), at(60))
	h.clock.Set(at(60))
	second := h.fail("guid-answer-listed-late", http.StatusBadGateway, time.Second)
	h.sweep()
	h.requireAskedFor("the sweep at 10:01:00", first, second)
	h.deliverEvenly(1000, "workflow_job", at(60), at(100))
	h.clock.Set(at(100))
	if got := outcome(h.sweep(), second.GUID); got != redeliver.Waiting {
		t.Fatalf("the sweep at 10:01:40, which finds no answer: outcome %q, want %q", got, redeliver.Waiting)
	}
	h.deliverEvenly(500, "workflow_job", at(100), at(120))

	h.clock.Set(at(120))
	h.cappedSweep(21)
	h.requireAskedFor("the read-back the cap cut at 10:02:00", first, second)
	if owed := h.answersOwed(); len(owed) == 0 || owed[0] == "" {
		t.Fatalf("the read-back the cap cut at 10:02:00 keeps the stretches %q, want the page it did not reach first", owed)
	}
	var newer githubtest.Delivery
	for _, attempt := range h.webhook.Log() {
		if attempt.StatusCode == http.StatusOK && !attempt.DeliveredAt.Before(at(66)) {
			newer = attempt
			break
		}
	}
	h.clock.Set(at(121))
	h.webhook.RecordListedBelow(newer, githubtest.Attempt{GUID: second.GUID, Event: second.Event, Payload: []byte(`{}`)},
		"submitted", 7, http.StatusOK, at(65))

	h.deliverEvenly(3000, "workflow_job", at(120), at(240))
	h.clock.Set(at(240))
	h.sweep()
	h.requireAskedFor("checkpoint passed-pages-not-trusted: the sweep at 10:04:00", first, second, first)

	h.deliverEvenly(3000, "workflow_job", at(240), at(360))
	h.clock.Set(at(360))
	h.sweep()
	h.requireDelivered("checkpoint late-answer-read: the sweep at 10:06:00", second.GUID)
	h.requireAskedFor("checkpoint late-answer-asked-once: the sweeps up to 10:06:00", first, second, first)
}
