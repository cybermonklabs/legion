package redeliver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
// that reads 1 and the last 15, finds the answer, closes the record and deletes the progress.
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
	if _, err := h.state.Get("answers"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the sweep that finished the listing of OK attempts left its progress: %v", err)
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
// the sweep that would ask again reads every OK attempt since first. Here a sweep 40 seconds after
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
// next one is due. In the test above the sweeps after the first stretch ends lower the stretch from
// the newest page to the oldest request awaiting its answer, which reads the answer again however
// the cut left the stretches; here only the stretch the cut kept holds it before that sweep finds
// every stretch read and the second request's next one due.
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

// An answer below every stretch a cut listing of OK attempts still owes is read all the same: the
// oldest owed stretch is lowered to the oldest request awaiting its answer, less listingLookback.
// Such a request was not due when the cut sweep began, as the last request of a record an older
// build wrote, which the back-fill indexes at its next request's time. Here that request's OK
// answer lies a minute below a request the cut sweep read for under two minutes of OK traffic, and
// it falls due after the cut; the sweep after reads both answers, closes both records, and GitHub
// is asked for each delivery once.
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
	h.requireDelivered("the sweep the older request fell due at", older.GUID)
	h.requireDelivered("the sweep the older request fell due at", second.GUID)
	h.requireAskedFor("the sweep the older request fell due at", older, second)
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
// however late: a read that finds no answer leaves the record awaiting from its request, so each
// read goes back to the request less listingLookback until a sweep settles the delivery, whether
// the look-back is widened or not. Here the request is at 0 s and GitHub's OK answer at 5 s; a
// sweep at 40 s finds no answer, GitHub lists the answer at 41 s below an OK attempt of 20 s, and
// the sweep at 108 s, when the next request is due, reads it, closes the record and asks GitHub for
// nothing. A record that awaited from the sweep at 40 s would be read back only to 10 s, which ends
// that listing at the answer, and the delivery would be asked for again.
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
