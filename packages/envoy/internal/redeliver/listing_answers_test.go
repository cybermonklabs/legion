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

func (h *harness) requireDelivered(what, guid string) {
	h.t.Helper()
	if got := h.record("", guid)["delivered"]; got != true {
		h.t.Fatalf("%s: the record of %s holds delivered %v, want true: %v", what, guid, got, h.record("", guid))
	}
}

func (h *harness) requestAnsweredOK(guid string) (githubtest.Delivery, time.Time) {
	h.t.Helper()
	h.sweep()
	failed := h.fail(guid, http.StatusBadGateway, time.Second)
	if got := outcome(h.sweep(), guid); got != redeliver.Redelivered {
		h.t.Fatalf("the sweep that listed the failure: outcome %q, want %q", got, redeliver.Redelivered)
	}
	return failed, h.clock.Now()
}

// An answer appears on an ordinary mixed page and adds no success-only GET.
func TestAnOKAnswerSettlesInTheOrdinaryMixedListing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed, requested := h.requestAnsweredOK("guid-recovers")

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	mark := h.logs.Len()
	runningSweep(h.sweeper())
	h.requireCostLine("the sweep after the request", mark, 34, 0, true)
	h.requireDelivered("the sweep after the request", failed.GUID)
	if got := h.logs.count("webhook delivery recovered", "guid="+failed.GUID); got != 1 {
		t.Fatalf("the sweep after the request logged the delivery recovered %d times, want once:\n%s", got, h.logs)
	}

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", h.clock.Now().Add(-redeliver.Interval), h.clock.Now())
	mark = h.logs.Len()
	runningSweep(h.sweeper())
	h.requireCostLine("the next sweep", mark, 68, 0, true)
	h.requireAskedFor("three sweeps", failed)
}

// The next retry names the failed redelivery attempt reported on the mixed page.
func TestAFailedAnswerIsReadFromTheMixedListing(t *testing.T) {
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
	h.requireCostLine("the sweep after the failed answer", mark, 34, 0, true)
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

// A gap in sweeps leaves the successful redelivery inside the ordinary cursor window.
func TestAnAnswerBehindAGapIsReadNotGivenUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed, requested := h.requestAnsweredOK("guid-behind-a-gap")

	h.clock.Advance(11 * time.Minute)
	h.deliverEvenly(18480, "workflow_job", requested, h.clock.Now())
	mark := h.logs.Len()
	runningSweep(h.sweeper())
	h.requireCostLine("the sweep after the gap", mark, 185, 0, true)
	h.requireDelivered("the sweep after the gap", failed.GUID)
	h.requireAskedFor("the sweep after the gap", failed)
}

// The capped mixed listing keeps a next link and the resumed pass uses that cursor exactly once.
func TestACappedMixedListingResumesAtItsSavedCursor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed, requested := h.requestAnsweredOK("guid-under-the-cap")
	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	mark := h.logs.Len()
	h.cappedSweep(30)
	h.requireCostLine("the sweep the cap stopped", mark, 30, 0, false)
	if got := h.record("", failed.GUID)["delivered"]; got == true {
		t.Fatal("the sweep the cap stopped before the answer closed the record")
	}
	kept := h.listingOwed()
	if len(kept) != 1 || cursorOf(t, kept[0]) == "" {
		t.Fatalf("the capped pass stored listing links %q, want one continuation", kept)
	}
	h.requireAskedFor("the sweep the cap stopped", failed)
	h.clock.Advance(redeliver.Interval)
	before := h.webhook.Listings()
	report := h.sweep()
	pages := h.webhook.ListingCursors()[before:]
	want := cursorOf(t, kept[0])
	reads := 0
	for _, cursor := range pages {
		if cursor == want {
			reads++
		}
	}
	if !report.Complete || reads != 1 || len(pages) != 34 || report.AnswerRequests != 0 {
		t.Fatalf("the resumed pass returned %+v with %d GETs and used saved cursor %q %d times, want all 34 pages and it exactly once", report, len(pages), want, reads)
	}
	h.requireDelivered("the resumed pass", failed.GUID)
	if owed := h.listingOwed(); len(owed) != 0 {
		t.Fatalf("the sweep that finished the listing left stretches owed: %q", owed)
	}
	h.requireAskedFor("the resumed pass", failed)
}

func (h *harness) cappedSweep(pages int) {
	h.t.Helper()
	sweeper := h.sweeper()
	sweeper.MaxListingPages = pages
	sweeper.SweepAndReport(h.t.Context())
}

func (h *harness) answerOK(failed githubtest.Delivery, at time.Time) {
	h.t.Helper()
	h.webhook.Record(githubtest.Attempt{GUID: failed.GUID, Event: failed.Event, Payload: []byte(`{}`)}, "submitted", 7, http.StatusOK, at)
}

// A late answer above a saved continuation is still visible from the newest page.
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
	if _, err := h.state.Get("listing"); err != nil {
		t.Fatalf("the sweep the cap stopped left no listing progress: %v", err)
	}
	h.answerOK(failed, h.clock.Now().Add(5*time.Second))

	h.clock.Advance(redeliver.Interval)
	h.cappedSweep(30)
	h.requireDelivered("the sweep after the answer", failed.GUID)
	h.requireAskedFor("the sweeps around the answer", failed)
}

// Both unfinished mixed stretches eventually expose their successful answers under the cap.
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
	if _, err := h.state.Get("listing"); err != nil {
		t.Fatalf("the first sweep the cap stopped left no listing progress: %v", err)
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
	if _, err := h.state.Get("listing"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the sweeps that finished both stretches left listing progress: %v", err)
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

// A refused request does not set an awaiting time and needs no extra listing.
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
	h.requireCostLine("the sweep after the refused request", mark, 34, 0, true)
}

// A two-page cap still lets the search reach the answer in an older stretch.
func TestOwedOKAttemptsEndUnderACapOfOnePageForThem(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed, requested := h.requestAnsweredOK("guid-under-a-small-cap")
	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(3360, "workflow_job", requested, h.clock.Now())
	h.cappedSweep(20)
	if _, err := h.state.Get("listing"); err != nil {
		t.Fatalf("the sweep the cap stopped left no listing progress: %v", err)
	}
	for range 40 {
		h.clock.Advance(redeliver.Interval)
		h.cappedSweep(2)
	}
	h.requireDelivered("forty sweeps capped at two pages", failed.GUID)
	h.requireAskedFor("forty sweeps capped at two pages", failed)
}

// A cap inside one mixed stretch keeps the others, with one accepted POST for each delivery.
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

// Both answers settle when the ordinary listing finishes the saved stretches.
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
	if _, err := h.state.Get("listing"); err != nil {
		t.Fatalf("the sweep capped at two pages left no listing progress: %v", err)
	}
	h.clock.Advance(redeliver.Interval)
	h.sweep()
	h.requireDelivered("checkpoint kept-stretch-read", first.GUID)
	h.requireDelivered("checkpoint kept-stretch-read", second.GUID)
	h.requireAskedFor("checkpoint asked-once", first, second)
}

// The saved discovery window covers a successful answer for a record indexed by an older build.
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
	if _, err := h.state.Get("listing"); err != nil {
		t.Fatalf("the sweep the cap stopped left no listing progress: %v", err)
	}
	h.clock.Advance(redeliver.Interval)
	h.sweep()
	h.requireDelivered("the sweep the older request fell due at", second.GUID)
	h.requireDelivered("the sweep that finished the saved window", older.GUID)
	h.requireAskedFor("the sweep that finished the saved window", older, second)
}

// A successful redelivery made by hand is visible before the sweep considers another request.
func TestADeliveryRedeliveredByHandIsNeverAskedForByTheSweep(t *testing.T) {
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
	if counts[byHand.ID] != 1 || counts[unrecovered.ID] != 1 || len(counts) != 2 {
		t.Fatalf("GitHub was asked to redeliver %v, want %d once (the person's request) and %d once",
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
		return 0
	})
	h.sweep()
	claimed := h.fail(claimedGUID, http.StatusBadGateway, time.Second)
	h.webhook.Refuse(claimed.ID, http.StatusUnprocessableEntity)
	if got := outcome(h.sweep(), claimedGUID); got != redeliver.RequestRefused {
		t.Fatalf("the sweep that first asked for %s: outcome %q, want %q", claimedGUID, got, redeliver.RequestRefused)
	}
	h.webhook.Refuse(claimed.ID, 0)
	h.clock.Advance(50 * time.Second)
	awaited := h.fail("guid-awaited-by-the-read", http.StatusBadGateway, time.Second)
	if got := outcome(h.sweep(), awaited.GUID); got != redeliver.Redelivered {
		t.Fatalf("the sweep that asked for %s: outcome %q, want %q", awaited.GUID, got, redeliver.Redelivered)
	}
	h.clock.Advance(time.Minute)

	first := h.sweeper()
	first.GitHub = &afterFirstPage{GitHub: h.client, status: "", then: func() {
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

// A slow GET does not advance the time at which the sweep observed the first page.
func TestTheTimeOfTheFirstMixedGETDeterminesWhichRequestsCanBeMarkedUnanswered(t *testing.T) {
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
	slow.GitHub = &afterFirstPage{GitHub: h.client, status: "", then: func() {
		h.clock.Advance(40 * time.Second)
	}}
	report, err := slow.Sweep(context.Background())
	if err != nil {
		t.Fatalf("the sweep with the slow listing: %v", err)
	}
	if report.ListingRequests != 1 || report.AnswerRequests != 0 || h.record("", failed.GUID)["unanswered"] != nil {
		t.Fatalf("the slow mixed GET returned %+v and left %v", report, h.record("", failed.GUID))
	}
	h.requireAskedFor("the sweeps before the retry is due", failed)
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

func (h *harness) listingOwed() []string {
	h.t.Helper()
	progress, _ := h.readListing()
	var owed []string
	for _, stretch := range progress.Owed {
		owed = append(owed, stretch.Next)
	}
	return owed
}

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

func cursorOf(t *testing.T, link string) string {
	t.Helper()
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse the page link %q: %v", link, err)
	}
	return parsed.Query().Get("cursor")
}

type okReads struct {
	redeliver.GitHub
	pages  int
	oldest time.Time
}

func (g *okReads) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	page, err := g.GitHub.DeliveryPage(ctx, status, link)
	if status == githubapp.Successes || status == "" {
		g.pages++
		for _, attempt := range page.Attempts {
			if g.oldest.IsZero() || attempt.DeliveredAt.Before(g.oldest) {
				g.oldest = attempt.DeliveredAt
			}
		}
	}
	return page, err
}

// The ordinary window holds four minutes of continuous traffic. Both timeouts and HTTP failures retry on their backoff.
func TestMixedTrafficKeepsTheRetryScheduleAndListingBound(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.clock.Set(time.Date(2026, time.January, 15, 10, 0, 0, 0, time.UTC))
	const timeoutGUID, failingGUID, recoveredGUID = "guid-timed-out", "guid-fails-every-time", "guid-recovers"
	h.webhook.SetRedeliver(func(attempt githubtest.Attempt) int {
		switch attempt.GUID {
		case timeoutGUID:
			return 0
		case failingGUID:
			return http.StatusServiceUnavailable
		default:
			return http.StatusOK
		}
	})
	const sweeps, perInterval = 40, 9000
	h.sweep()
	var timeoutAsked, failingAsked, recoveredAsked []int
	for n := 1; n <= sweeps; n++ {
		from := h.clock.Now()
		h.clock.Advance(redeliver.Interval)
		h.deliverEvenly(perInterval, "workflow_job", from, h.clock.Now())
		h.failClosed("guid-closed-still-failing", h.clock.Now().Add(-time.Second))
		switch n {
		case 1:
			h.fail(timeoutGUID, http.StatusBadGateway, time.Second)
		case 17:
			h.fail(failingGUID, http.StatusBadGateway, time.Second)
		case 25:
			h.fail(recoveredGUID, http.StatusBadGateway, time.Second)
		}
		before := len(h.requests())
		report := h.sweep()
		wantPages := 181
		if n == 1 {
			wantPages = 91
		}
		if report.ListingRequests != wantPages || report.AnswerRequests != 0 || !report.Complete || report.AppCalls != wantPages+len(h.requests())-before {
			t.Fatalf("pass %d returned %+v, want %d ordinary pages and one App call counted per GET and POST", n, report, wantPages)
		}
		for _, decision := range report.Decisions {
			if decision.Outcome != redeliver.Redelivered {
				continue
			}
			switch decision.GUID {
			case timeoutGUID:
				timeoutAsked = append(timeoutAsked, n)
			case failingGUID:
				failingAsked = append(failingAsked, n)
			case recoveredGUID:
				recoveredAsked = append(recoveredAsked, n)
			default:
				t.Fatalf("pass %d retried unexpected delivery %s", n, decision.GUID)
			}
		}
	}
	if want := []int{1, 2, 4, 8, 16, 31}; !slices.Equal(timeoutAsked, want) {
		t.Errorf("the timed-out delivery was asked for on passes %v, want %v", timeoutAsked, want)
	}
	if want := []int{17, 18, 20, 24, 32}; !slices.Equal(failingAsked, want) {
		t.Errorf("the 503 delivery was asked for on passes %v, want %v", failingAsked, want)
	}
	if want := []int{25}; !slices.Equal(recoveredAsked, want) {
		t.Errorf("the recovered delivery was asked for on passes %v, want %v", recoveredAsked, want)
	}
	h.requireDelivered("the mixed listing after the final retry", recoveredGUID)
}

// Before retrying a timed-out delivery under the explicit cap, the sweep can resume the mixed page that contains the timeout.
func TestAnUnfinishedMixedListingResumesBeforeAnUnansweredRetry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.sweep()
	failed := h.fail("guid-read-back-under-the-cap", http.StatusBadGateway, time.Second)
	h.sweep()
	requested := h.clock.Now()
	h.deliverEvenly(5000, "workflow_job", requested.Add(40*time.Second), requested.Add(80*time.Second))
	h.clock.Set(requested.Add(redeliver.Interval))
	capped := h.sweeper()
	capped.MaxListingPages = 30
	if report := runSweep(t, capped); report.Complete || report.ListingRequests != 30 {
		t.Fatalf("the first capped pass returned %+v, want 30 pages and unfinished work", report)
	}
	h.requireAskedFor("the first capped pass", failed)
	kept := h.listingOwed()
	if len(kept) != 1 || cursorOf(t, kept[0]) == "" {
		t.Fatalf("the first capped pass kept links %q, want one continuation", kept)
	}
	h.clock.Advance(redeliver.Interval)
	before := h.webhook.Listings()
	h.sweep()
	cursors := h.webhook.ListingCursors()[before:]
	if !slices.Contains(cursors, cursorOf(t, kept[0])) {
		t.Fatalf("the resumed pass read cursors %q and did not use %q", cursors, kept[0])
	}
	var timedOut int64
	for _, attempt := range h.webhook.Log() {
		if attempt.GUID == failed.GUID && attempt.Redelivery && attempt.DeliveredAt.Equal(requested) {
			timedOut = attempt.ID
		}
	}
	if got, want := h.requests(), []int64{failed.ID, timedOut}; timedOut == 0 || !slices.Equal(got, want) {
		t.Fatalf("requests %v, want the original and the timed-out attempt %v", got, want)
	}
}

// A mixed head can resume both previous failure-listing progress and previous success-listing progress. The link supplies its old status filter.
func TestSavedFilteredContinuationsKeepTheirExactLinks(t *testing.T) {
	t.Parallel()
	for _, status := range []githubapp.DeliveryStatus{githubapp.Failures, githubapp.Successes} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			now := h.clock.Now()
			h.sweep()
			failed := h.fail("guid-on-legacy-link", http.StatusBadGateway, 10*time.Minute)
			if status == githubapp.Successes {
				recordListingControlSuccess(t, h, failed, now.Add(-9*time.Minute))
				seedListingControlRecord(t, h, failed, now, map[string]any{
					"attempts": 1, "awaiting": now.Add(-9 * time.Minute), "last_attempt_at": now.Add(-9 * time.Minute), "next_attempt_at": now,
				})
				h.deliverEvenly(100, "workflow_job", now.Add(-8*time.Minute), now.Add(-7*time.Minute))
			} else {
				h.failClosedEvenly(100, "guid-filtered-fill", now.Add(-8*time.Minute), now.Add(-7*time.Minute))
			}
			page, err := h.client.DeliveryPage(t.Context(), status, "")
			if err != nil || page.Next == "" {
				t.Fatalf("seeding the legacy %s continuation returned %q and %v", status, page.Next, err)
			}
			owed := []map[string]any{{"next": page.Next, "bound": now.Add(-15 * time.Minute)}}
			if status == githubapp.Successes {
				putListingControlState(t, h, "answers", map[string]any{"top": now, "owed": owed})
			} else {
				putListingControlState(t, h, "listing", map[string]any{"at": now, "owed": owed})
			}
			reads := &listingLinks{GitHub: h.client}
			before := len(h.requests())
			report := h.sweepWith(reads)
			if !report.Complete || !slices.Equal(reads.links, []string{"", page.Next}) || !slices.Equal(reads.statuses, []githubapp.DeliveryStatus{"", status}) {
				t.Fatalf("report %+v, links %q and statuses %q, want a mixed head then the exact saved %s continuation %q", report, reads.links, reads.statuses, status, page.Next)
			}
			posts, wantOutcome := h.requests()[before:], redeliver.Redelivered
			wantPosts := []int64{failed.ID}
			if status == githubapp.Successes {
				wantPosts, wantOutcome = nil, redeliver.Delivered
				h.requireDelivered("the legacy success continuation", failed.GUID)
			}
			if !slices.Equal(posts, wantPosts) || outcome(report, failed.GUID) != wantOutcome {
				t.Fatalf("the legacy %s continuation sent POSTs %v and decided %q, want %v and %q", status, posts, outcome(report, failed.GUID), wantPosts, wantOutcome)
			}
		})
	}
}

type listingLinks struct {
	redeliver.GitHub
	links    []string
	statuses []githubapp.DeliveryStatus
}

func (r *listingLinks) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	r.links = append(r.links, link)
	r.statuses = append(r.statuses, status)
	return r.GitHub.DeliveryPage(ctx, status, link)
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
		return 0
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
	first.GitHub = &afterFirstPage{GitHub: h.client, status: "", then: func() {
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

// A slow POST does not move the mixed cursor past pages that the sweeper has not read.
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
			return http.StatusServiceUnavailable
		}
		return 0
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
	if reads.pages != 71 {
		t.Fatalf("the sweep after the slow one read %d mixed pages, want 71 down to the ordinary cursor overlap", reads.pages)
	}
	if got := len(h.requests()); got != 4 {
		t.Fatalf("the sweep after the slow one left %d accepted requests, want four", got)
	}
}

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
			stopped.GitHub = &afterFirstPage{GitHub: h.client, status: "", then: func() {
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
			stopped.GitHub = &afterFirstPage{GitHub: h.client, status: "", then: func() {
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

func requestNotSent(t *testing.T, stop, resume func(*harness) *redeliver.Sweeper) {
	t.Helper()
	h := newHarness(t)
	h.clock.Set(time.Date(2026, time.January, 15, 10, 0, 0, 0, time.UTC))
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	h.sweep()
	failed := h.fail("guid-request-not-sent", http.StatusBadGateway, time.Second)
	h.sweepWith(&noTimeoutAnswer{GitHub: h.client})
	requested := h.clock.Now()
	h.clock.Advance(40 * time.Second)
	if got := outcome(h.sweepWith(&noTimeoutAnswer{GitHub: h.client}), failed.GUID); got != redeliver.Waiting {
		t.Fatalf("the sweep at 40 s, which finds no answer: outcome %q, want %q", got, redeliver.Waiting)
	}
	marked := h.recordTime(failed.GUID, "unanswered")

	h.clock.Set(requested.Add(redeliver.Interval))
	stopped := stop(h)
	stopped.GitHub = &noTimeoutAnswer{GitHub: stopped.GitHub}
	report, err := stopped.Sweep(context.Background())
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

// A late answer on a page already passed by a capped sweep is found on the next mixed head.
func TestTheNextMixedHeadFindsAnAnswerListedOnAnAlreadyReadPage(t *testing.T) {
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
	if owed := h.listingOwed(); len(owed) == 0 || owed[0] == "" {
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
	answer := h.webhook.RecordListedBelow(newer, githubtest.Attempt{GUID: second.GUID, Event: second.Event, Payload: []byte(`{}`)},
		"submitted", 7, http.StatusOK, at(65))

	h.deliverEvenly(3000, "workflow_job", at(120), at(240))
	h.clock.Set(at(240))
	next := h.sweepWith(&listedRedelivery{GitHub: h.client, id: answer.ID})
	var timedOut int64
	for _, attempt := range h.webhook.Log() {
		if attempt.GUID == first.GUID && attempt.Redelivery && attempt.DeliveredAt.Equal(start) {
			timedOut = attempt.ID
		}
	}
	want := []int64{first.ID, second.ID, timedOut}
	if timedOut == 0 || !slices.Equal(h.requests(), want) || outcome(next, second.GUID) != redeliver.Delivered {
		t.Fatalf("the sweep at 10:04:00 sent %v and decided the late answer %q, want %v and delivered", h.requests(), outcome(next, second.GUID), want)
	}

	h.deliverEvenly(3000, "workflow_job", at(240), at(360))
	h.clock.Set(at(360))
	h.sweep()
	h.requireDelivered("checkpoint late-answer-read: the sweep at 10:06:00", second.GUID)
	if got := h.requests(); !slices.Equal(got, want) {
		t.Fatalf("requests through 10:06:00 were %v, want %v", got, want)
	}
}

type noTimeoutAnswer struct{ redeliver.GitHub }

func (g *noTimeoutAnswer) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	page, err := g.GitHub.DeliveryPage(ctx, status, link)
	page.Attempts = slices.DeleteFunc(page.Attempts, func(a githubapp.Delivery) bool {
		return a.Redelivery && a.StatusCode == 0
	})
	return page, err
}

type listedRedelivery struct {
	redeliver.GitHub
	id int64
}

func (g *listedRedelivery) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	page, err := g.GitHub.DeliveryPage(ctx, status, link)
	for i := range page.Attempts {
		if page.Attempts[i].ID == g.id {
			page.Attempts[i].Redelivery = true
		}
	}
	return page, err
}
