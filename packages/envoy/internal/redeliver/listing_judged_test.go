package redeliver_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
)

func (h *harness) requireAskedFor(what string, deliveries ...githubtest.Delivery) {
	h.t.Helper()
	want := make([]int64, 0, len(deliveries))
	for _, delivery := range deliveries {
		want = append(want, delivery.ID)
	}
	if got := h.requests(); !slices.Equal(got, want) {
		h.t.Fatalf("%s: GitHub was asked to redeliver %v, want %v: each once, in that order, and nothing else", what, got, want)
	}
}

// A stored judged failure leaves the entire ordinary cursor overlap eligible for discovery.
func TestAJudgedAttemptDoesNotShortenTheOrdinaryOverlap(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	const pages = 5
	h.failClosedEvenly(pages*100, "guid-closed-filler", start.Add(-2*time.Minute), start.Add(-35*time.Second))
	h.failClosed("guid-newest-judged", start.Add(-time.Second))
	if first := h.sweep(); !first.Complete || first.ListingRequests != pages+1 {
		t.Fatalf("the first sweep sent %d listing requests and is complete=%t, want %d requests and complete", first.ListingRequests, first.Complete, pages+1)
	}

	h.clock.Advance(redeliver.Interval)
	failed := h.deliverAt("guid-failed", "workflow_job", http.StatusServiceUnavailable, h.clock.Now().Add(-10*time.Second))
	before := h.webhook.Listings()
	report := h.sweep()
	listings := h.webhook.Listings() - before

	t.Logf("listing requests of the sweep after the first: %d; %d attempts lie since the first sweep's start less two minutes", listings, h.attemptsSince(start.Add(-2*time.Minute)))
	if listings != 6 || report.ListingRequests != 6 || report.DeliveriesInWindow != 502 {
		t.Fatalf("the sweep sent %d listing requests and read %d attempts, want six pages and 502 attempts", listings, report.DeliveriesInWindow)
	}
	h.requireAskedFor("the sweep after the first", failed)
}

type arrivingDuring struct {
	redeliver.GitHub
	arrive func()
}

func (g *arrivingDuring) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	page, err := g.GitHub.DeliveryPage(ctx, status, link)
	if g.arrive != nil {
		g.arrive()
		g.arrive = nil
	}
	return page, err
}

// A delivery that fails while a sweep reads the listing, after GitHub answered the sweep's first
// page, is not on any page that sweep reads. The next sweep lists it and asks for it, once: it is
// newer than the newest attempt the sweep before judged, which is on that sweep's first page. A
// failed attempt of a closed delivery GitHub logs a minute after the failure, also while the sweep
// reads, is no attempt that sweep judged either, so the next listing does not end above the
// failure.
func TestAFailedDeliveryThatArrivesDuringASweepIsFoundByTheNext(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	github := &arrivingDuring{GitHub: h.client}
	h.failClosed("guid-before", h.clock.Now().Add(-time.Second))
	h.sweepWith(github)

	h.clock.Advance(redeliver.Interval)
	h.failClosedEvenly(150, "guid-closed-filler", h.clock.Now().Add(-redeliver.Interval), h.clock.Now())
	var failed githubtest.Delivery
	github.arrive = func() {
		h.clock.Advance(20 * time.Second)
		failed = h.deliverAt("guid-arrived", "workflow_job", http.StatusServiceUnavailable, h.clock.Now())
		h.failClosed("guid-arrived-after", h.clock.Now().Add(time.Minute))
	}
	during := h.sweepWith(github)
	if during.ListingRequests < 2 {
		t.Fatalf("the sweep the delivery arrived during sent %d listing requests, want at least 2: it reads past the page GitHub answered before the delivery arrived", during.ListingRequests)
	}
	if outcome(during, "guid-arrived") != "" {
		t.Fatalf("the sweep the delivery arrived during decided it (%q), but GitHub logged it after that sweep's first page", outcome(during, "guid-arrived"))
	}

	h.clock.Advance(redeliver.Interval)
	if next := h.sweepWith(github); outcome(next, "guid-arrived") != redeliver.Redelivered {
		t.Fatalf("the next sweep decided the arrived delivery %q, want %q: %+v", outcome(next, "guid-arrived"), redeliver.Redelivered, next.Decisions)
	}
	h.requireAskedFor("the sweep after the delivery arrived", failed)
}

// A sweeper that starts again reads where the last complete sweep left off from the bucket, look-back
// included: a delivery that reached GitHub's log below the newest attempt that sweep judged, after
// it judged it, 20 seconds older than that attempt, is listed and asked for by the first sweep of
// the new sweeper. Without the look-back the listing would end at the newest judged attempt, above
// it, and nothing would ever list it again.
func TestASweeperThatStartsAgainFindsAFailedDeliveryInsideTheLookBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	h.failClosedEvenly(50, "guid-closed-filler", start.Add(-time.Minute), start.Add(-30*time.Second))
	newest := h.failClosed("guid-newest-judged", start.Add(-time.Second))
	h.sweep()

	late := h.webhook.RecordListedBelow(newest, githubtest.Attempt{GUID: "guid-late", Event: "workflow_job", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, newest.DeliveredAt.Add(-20*time.Second))
	h.clock.Advance(redeliver.Interval)
	report := h.sweep()
	if got := outcome(report, "guid-late"); got != redeliver.Redelivered {
		t.Fatalf("the restarted sweeper decided the late delivery %q, want %q: %+v", got, redeliver.Redelivered, report.Decisions)
	}
	h.requireAskedFor("the restarted sweeper's first sweep", late)
}

// A new ID with an out-of-window delivery time does not extend the ordinary discovery interval.
func TestANewerIDDoesNotExtendTheOrdinaryOverlap(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	h.failClosedEvenly(120, "guid-closed-filler", start.Add(-100*time.Second), start.Add(-40*time.Second))
	h.failClosed("guid-newest-judged", start.Add(-time.Second))
	h.sweep()

	h.clock.Advance(redeliver.Interval)
	h.deliverAt("guid-listed-above", "workflow_job", http.StatusServiceUnavailable, start.Add(-5*time.Minute))
	h.failClosed("guid-newer", h.clock.Now())
	report := h.sweep()
	if got := outcome(report, "guid-listed-above"); got != "" || len(h.requests()) != 0 {
		t.Fatalf("the sweep decided the out-of-window delivery %q and made requests %v", got, h.requests())
	}
	if report.ListingRequests != 1 || report.DeliveriesInWindow != 1 {
		t.Fatalf("the sweep sent %d listing requests and read %d attempts, want one page and one attempt before the boundary", report.ListingRequests, report.DeliveriesInWindow)
	}
}

// The next pass resumes a failed continuation and reaches a late failure inside the saved overlap.
func TestTheRestOfAnUnfinishedListingKeepsItsOrdinaryBound(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	newest := h.failClosed("guid-newest-judged", start.Add(-time.Second))
	h.sweep()

	h.clock.Advance(redeliver.Interval)
	failed := h.webhook.RecordListedBelow(newest, githubtest.Attempt{GUID: "guid-late", Event: "workflow_job", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, newest.DeliveredAt.Add(-20*time.Second))
	h.failClosed("guid-listed-above", start.Add(-100*time.Second))
	h.failClosedEvenly(150, "guid-closed-filler", start, h.clock.Now())
	h.webhook.FailListingAfter(1, http.StatusBadGateway)
	if _, err := h.sweeper().Sweep(t.Context()); err == nil {
		t.Fatal("the sweep whose second listing request GitHub answered 502 returned no error")
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("the interrupted sweep requested %v, want nothing: the one page it read holds no failure of an open delivery", got)
	}
	listing, _ := h.readListing()
	if len(listing.Owed) != 1 || !listing.Owed[0].Bound.Equal(start.Add(-redeliver.CursorOverlap)) ||
		listing.Owed[0].Judged != 0 || cursorOf(t, listing.Owed[0].Next) == "" {
		t.Fatalf("the bucket kept %+v, want a continuation with the ordinary bound and no judged limit", listing)
	}

	h.clock.Advance(redeliver.Interval)
	report := h.sweep()
	if !report.Complete || !report.Resumed {
		t.Fatalf("the sweep after the interrupted one is complete=%t and resumed=%t, want both: %+v", report.Complete, report.Resumed, report)
	}
	if got := outcome(report, "guid-late"); got != redeliver.Redelivered {
		t.Fatalf("the sweep that took up the rest of the listing decided the failure below the newest judged attempt %q, want %q: %+v", got, redeliver.Redelivered, report.Decisions)
	}
	h.requireAskedFor("the sweep that took up the rest of the listing", failed)
}

// A failure inside the held overlap can arrive above the unfinished continuation and is read from the new head.
func TestTheNewestAttemptsAfterAnUnfinishedListingReadALateFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	h.failClosed("guid-newest-judged", start.Add(-time.Second))
	h.sweep()

	h.clock.Advance(redeliver.Interval)
	interrupted := h.clock.Now()
	h.failClosedEvenly(150, "guid-closed-filler", start, interrupted)
	log := h.webhook.Log()
	newest := log[len(log)-1]
	h.webhook.FailListingAfter(1, http.StatusBadGateway)
	if _, err := h.sweeper().Sweep(t.Context()); err == nil {
		t.Fatal("the sweep whose second listing request GitHub answered 502 returned no error")
	}
	if got := h.readProgress().Judged; got != newest.ID {
		t.Fatalf("the bucket keeps the unfinished listing with judged %d, want %d, the newest attempt the interrupted sweep listed", got, newest.ID)
	}
	failed := h.deliverAt("guid-listed-above", "workflow_job", http.StatusServiceUnavailable, interrupted.Add(-time.Minute))

	h.clock.Advance(redeliver.Interval)
	report := h.sweep()
	if got := outcome(report, "guid-listed-above"); got != redeliver.Redelivered {
		t.Fatalf("the sweep after the interrupted one decided the failure GitHub listed above the newest judged attempt %q, want %q: %+v", got, redeliver.Redelivered, report.Decisions)
	}
	h.requireAskedFor("the sweep after the interrupted one", failed)
}

// The pass keeps the cursor metadata when its first page contains only attempts outside its window.
func TestAHeadThatReadsNothingKeepsTheCursorsJudgedAttempt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.failClosed("guid-newest-judged", h.clock.Now().Add(-time.Second))
	h.sweep()
	judged := h.judgedAt()

	h.clock.Advance(redeliver.Interval)
	h.putProgress(map[string]any{"at": h.clock.Now().Add(-time.Minute)})
	h.fail("guid-listed-above", http.StatusServiceUnavailable, 4*time.Minute)
	if report := h.sweep(); !report.Complete || len(h.requests()) != 0 {
		t.Fatalf("the sweep whose head ended at its first attempt is complete=%t and requested %v, want complete and nothing", report.Complete, h.requests())
	}
	if got := h.judgedAt(); !got.Equal(judged) {
		t.Fatalf("the sweep whose head read nothing wrote %s as the newest attempt judged, want the %s its cursor named", got, judged)
	}

	h.clock.Advance(redeliver.Interval)
	if got := outcome(h.sweep(), "guid-listed-above"); got != "" || len(h.requests()) != 0 {
		t.Fatalf("the next ordinary sweep decided an out-of-window failure %q and made requests %v", got, h.requests())
	}
}

// A stretch an earlier sweep owed whose page this sweep cannot read is read instead from the head's
// last page down to the stretch's own end, judged attempt included: an attempt GitHub lists above
// that attempt is read whatever its time. Here the stretch names a page GitHub refuses, ends four
// minutes back and names an attempt six minutes back, and a failure five minutes back, listed above
// that attempt, lies past the head's end by time.
func TestAStretchThatCannotBeTakenUpKeepsItsJudgedAttempt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	earlier := h.deliverAt("guid-earlier", "check_run", http.StatusOK, now.Add(-6*time.Minute))
	failed := h.deliverAt("guid-after-earlier", "check_run", http.StatusServiceUnavailable, now.Add(-5*time.Minute))
	h.putProgress(map[string]any{"at": now.Add(-time.Minute), "owed": []map[string]any{{
		"next":   h.webhook.URL() + "/app/hook/deliveries?per_page=100&cursor=v1_gone",
		"bound":  now.Add(-4 * time.Minute),
		"judged": earlier.ID,
	}}})

	report := h.sweep()
	h.requireAskedFor("the sweep that gave up the stretch", failed)
	if !report.Complete {
		t.Fatalf("the sweep is not complete: %+v", report)
	}
	if got := h.logs.count("webhook redelivery cannot take up the listing an earlier sweep left unfinished; it reads on from the newest attempts instead"); got != 1 {
		t.Fatalf("the sweep said %d times that it gave up the listing, want once:\n%s", got, h.logs)
	}
}

// Two stretches sweeps cut short in turn left owed are read as one, down past the end of each:
// below the older bound, and no newer by id than the older judged attempt of the two. Here the newer
// stretch ends four minutes back and names an attempt eight minutes back, the older one ends five
// minutes back and names an attempt ten minutes back, and a failure nine minutes back lies between
// the two attempts, so only the older judged attempt reads it.
func TestTwoStretchesOwedAreReadDownToTheOlderJudgedAttempt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	older := h.deliverAt("guid-older-judged", "check_run", http.StatusOK, now.Add(-10*time.Minute))
	failed := h.deliverAt("guid-between", "check_run", http.StatusServiceUnavailable, now.Add(-9*time.Minute))
	newer := h.deliverAt("guid-newer-judged", "check_run", http.StatusOK, now.Add(-8*time.Minute))
	h.putProgress(map[string]any{"at": now.Add(-time.Minute), "owed": []map[string]any{
		{"next": "", "bound": now.Add(-4 * time.Minute), "judged": newer.ID},
		{"next": "", "bound": now.Add(-5 * time.Minute), "judged": older.ID},
	}})

	report := h.sweep()
	h.requireAskedFor("the sweep that took up both stretches", failed)
	if !report.Complete || !report.Resumed {
		t.Fatalf("the sweep that took up both stretches is complete=%t and resumed=%t, want both: %+v", report.Complete, report.Resumed, report)
	}
}

type listingNothingOnce struct {
	redeliver.GitHub
	empty bool
}

func (g *listingNothingOnce) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	if g.empty {
		g.empty = false
		return githubapp.DeliveryPage{}, nil
	}
	return g.GitHub.DeliveryPage(ctx, status, link)
}

// An empty page leaves the judged metadata intact. The following pass still recovers failures inside its ordinary overlap.
func TestASweepThatListsNothingKeepsTheNewestAttemptJudged(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	github := &listingNothingOnce{GitHub: h.client}
	start := h.clock.Now()
	h.failClosed("guid-newest-judged", start.Add(-time.Second))
	h.sweepWith(github)
	judged := h.judgedAt()

	failed := h.deliverAt("guid-after-judged", "workflow_job", http.StatusServiceUnavailable, start.Add(5*time.Minute+10*time.Second))
	h.clock.Advance(6 * time.Minute)
	github.empty = true
	if report := h.sweepWith(github); !report.Complete || report.ListingRequests != 1 {
		t.Fatalf("the sweep GitHub listed nothing is complete=%t with %d listing requests, want complete with 1", report.Complete, report.ListingRequests)
	}
	if got := h.judgedAt(); !got.Equal(judged) {
		t.Fatalf("the sweep GitHub listed nothing wrote %s as the newest attempt judged, want the %s its cursor named", got, judged)
	}

	h.clock.Advance(redeliver.Interval)
	if got := outcome(h.sweepWith(github), "guid-after-judged"); got != redeliver.Redelivered {
		t.Fatalf("the sweep after the one GitHub listed nothing decided the failure %q, want %q", got, redeliver.Redelivered)
	}
	h.requireAskedFor("the sweep after the one GitHub listed nothing", failed)
}
