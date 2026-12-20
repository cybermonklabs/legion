package redeliver_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// requireAskedFor fails the test unless GitHub was asked to redeliver delivery, once and nothing
// else.
func (h *harness) requireAskedFor(what string, delivery githubtest.Delivery) {
	h.t.Helper()
	if got, want := h.requests(), []int64{delivery.ID}; !slices.Equal(got, want) {
		h.t.Fatalf("%s: GitHub was asked to redeliver %v, want %v: %s once and nothing else", what, got, want, delivery.GUID)
	}
}

// A running sweep lists only the attempts newer than the newest one the last complete sweep judged,
// and a look-back of 30 seconds below that one, and not the two minutes before that sweep's start.
// Here GitHub delivered five pages of OK attempts in the two minutes before the first sweep, up to
// 35 seconds before the newest attempt it judged, and one interval later a delivery fails. The next
// sweep asks for it after one listing request, where a listing back to the first sweep's start less
// two minutes reads all six pages again.
func TestASweepListsOnlyTheAttemptsSinceTheNewestOneItJudged(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	const pages = 5
	h.deliverEvenly(pages*100, "workflow_job", start.Add(-2*time.Minute), start.Add(-35*time.Second))
	h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	if first := h.sweep(redeliver.Options{}); !first.Complete || first.ListingRequests != pages+1 {
		t.Fatalf("the first sweep sent %d listing requests and is complete=%t, want %d requests and complete", first.ListingRequests, first.Complete, pages+1)
	}

	h.clock.Advance(redeliver.Interval)
	failed := h.deliverAt("guid-failed", "workflow_job", http.StatusServiceUnavailable, h.clock.Now().Add(-10*time.Second))
	before := h.webhook.Listings()
	report := h.sweep(redeliver.Options{})
	listings := h.webhook.Listings() - before

	t.Logf("listing requests of the sweep after the first: %d; %d attempts lie since the first sweep's start less two minutes", listings, h.attemptsSince(start.Add(-2*time.Minute)))
	if listings != 1 || report.ListingRequests != 1 {
		t.Fatalf("the sweep sent %d listing requests (its report says %d), want 1: the failed delivery and the newest attempt the first sweep judged are on the first page", listings, report.ListingRequests)
	}
	h.requireAskedFor("the sweep after the first", failed)
}

// arrivingDuring is GitHub's listing, with an attempt that reaches GitHub's log while a sweep reads
// the listing: arrive runs once, after GitHub has answered the first listing request after it is
// set. The sweep asks for its pages one after another on its own goroutine, which sets arrive too.
type arrivingDuring struct {
	redeliver.GitHub
	arrive func()
}

func (g *arrivingDuring) DeliveryPage(ctx context.Context, link string) (githubapp.DeliveryPage, error) {
	page, err := g.GitHub.DeliveryPage(ctx, link)
	if g.arrive != nil {
		g.arrive()
		g.arrive = nil
	}
	return page, err
}

// A delivery that fails while a sweep reads the listing, after GitHub answered the sweep's first
// page, is not on any page that sweep reads. The next sweep lists it and asks for it, once: it is
// newer than the newest attempt the sweep before judged, which is on that sweep's first page. An
// OK attempt GitHub logs a minute after the failure, also while the sweep reads, is no attempt that
// sweep judged either, so the next listing does not end above the failure.
func TestAFailedDeliveryThatArrivesDuringASweepIsFoundByTheNext(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	github := &arrivingDuring{GitHub: h.client}
	sweep := func() redeliver.Report {
		t.Helper()
		sweeper := h.sweeper()
		sweeper.GitHub = github
		report, err := sweeper.Sweep(context.Background(), redeliver.Options{})
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		return report
	}
	h.deliverAt("guid-before", "workflow_job", http.StatusOK, h.clock.Now().Add(-time.Second))
	sweep()

	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(150, "workflow_job", h.clock.Now().Add(-redeliver.Interval), h.clock.Now())
	var failed githubtest.Delivery
	github.arrive = func() {
		h.clock.Advance(20 * time.Second)
		failed = h.deliverAt("guid-arrived", "workflow_job", http.StatusServiceUnavailable, h.clock.Now())
		h.deliverAt("guid-arrived-after", "workflow_job", http.StatusOK, h.clock.Now().Add(time.Minute))
	}
	during := sweep()
	if during.ListingRequests < 2 {
		t.Fatalf("the sweep the delivery arrived during sent %d listing requests, want at least 2: it reads past the page GitHub answered before the delivery arrived", during.ListingRequests)
	}
	if outcome(during, "guid-arrived") != "" {
		t.Fatalf("the sweep the delivery arrived during decided it (%q), but GitHub logged it after that sweep's first page", outcome(during, "guid-arrived"))
	}

	h.clock.Advance(redeliver.Interval)
	if next := sweep(); outcome(next, "guid-arrived") != redeliver.Redelivered {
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
	h.deliverEvenly(50, "workflow_job", start.Add(-time.Minute), start.Add(-30*time.Second))
	newest := h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	h.sweep(redeliver.Options{})

	late := h.webhook.RecordListedBelow(newest, githubtest.Attempt{GUID: "guid-late", Event: "workflow_job", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, newest.DeliveredAt.Add(-20*time.Second))
	h.clock.Advance(redeliver.Interval)
	restarted := h.sweeper()
	report, err := restarted.Sweep(context.Background(), redeliver.Options{})
	if err != nil {
		t.Fatalf("the restarted sweeper's sweep: %v", err)
	}
	if got := outcome(report, "guid-late"); got != redeliver.Redelivered {
		t.Fatalf("the restarted sweeper decided the late delivery %q, want %q: %+v", got, redeliver.Redelivered, report.Decisions)
	}
	h.requireAskedFor("the restarted sweeper's first sweep", late)
}

// Should GitHub list an attempt above the newest one a sweep judged, by id, with a time older than
// that one's look-back, the next sweep still reads it and the attempts below it down to the newest
// one judged: the listing ends at an attempt that is both older than the look-back and no newer, by
// GitHub's id, than the newest attempt judged. The 120 OK attempts below the newest one judged,
// older than its look-back, are not read: the listing reads three attempts on one page.
func TestAnAttemptListedAboveTheNewestJudgedIsReadWhateverItsTime(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	h.deliverEvenly(120, "workflow_job", start.Add(-100*time.Second), start.Add(-40*time.Second))
	h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	h.sweep(redeliver.Options{})

	h.clock.Advance(redeliver.Interval)
	failed := h.deliverAt("guid-listed-above", "workflow_job", http.StatusServiceUnavailable, start.Add(-5*time.Minute))
	h.deliverAt("guid-newer", "workflow_job", http.StatusOK, h.clock.Now())
	report := h.sweep(redeliver.Options{})
	if got := outcome(report, "guid-listed-above"); got != redeliver.Redelivered {
		t.Fatalf("the sweep decided the delivery GitHub listed above the newest judged one %q, want %q: %+v", got, redeliver.Redelivered, report.Decisions)
	}
	h.requireAskedFor("the sweep after the first", failed)
	if report.ListingRequests != 1 || report.DeliveriesInWindow != 3 {
		t.Fatalf("the sweep sent %d listing requests and read %d attempts, want 1 and 3: the OK attempt above, the failure listed above the newest judged one, and that one",
			report.ListingRequests, report.DeliveriesInWindow)
	}
}

// A sweep that a failed listing request stops part way through its newest attempts leaves the rest
// of them to the next sweep ending where they would have ended, the newest attempt judged included:
// that sweep still reads an attempt GitHub lists above the newest one judged, whatever its time.
// Here the attempt is a failure a minute older than the newest attempt judged, past the look-back
// but inside the cursor less cursorOverlap, on the second page. The sweep that reads the first page
// fails at the second; the next one, whose own newest attempts end at that failure by time, since
// it lists back to the interrupted sweep's start less cursorOverlap, takes up the second page and
// asks for it.
func TestTheRestOfAnUnfinishedListingStillReadsAnAttemptListedAboveTheNewestJudged(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	h.sweep(redeliver.Options{})

	h.clock.Advance(redeliver.Interval)
	failed := h.deliverAt("guid-listed-above", "workflow_job", http.StatusServiceUnavailable, start.Add(-time.Minute))
	h.deliverEvenly(150, "workflow_job", start, h.clock.Now())
	h.webhook.FailListingAfter(1, http.StatusBadGateway)
	if _, err := h.sweeper().Sweep(t.Context(), redeliver.Options{}); err == nil {
		t.Fatal("the sweep whose second listing request GitHub answered 502 returned no error")
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("the interrupted sweep requested %v, want nothing: the one page it read holds no failure", got)
	}

	h.clock.Advance(redeliver.Interval)
	report := h.sweep(redeliver.Options{})
	if !report.Complete || !report.Resumed {
		t.Fatalf("the sweep after the interrupted one is complete=%t and resumed=%t, want both: %+v", report.Complete, report.Resumed, report)
	}
	if got := outcome(report, "guid-listed-above"); got != redeliver.Redelivered {
		t.Fatalf("the sweep that took up the rest of the listing decided the delivery GitHub listed above the newest judged one %q, want %q: %+v", got, redeliver.Redelivered, report.Decisions)
	}
	h.requireAskedFor("the sweep that took up the rest of the listing", failed)
}

// listingNothingOnce is GitHub's listing, which answers the first listing request after empty is
// set with a page of no attempts and no next page, as GitHub answers a hook with no attempts.
type listingNothingOnce struct {
	redeliver.GitHub
	empty bool
}

func (g *listingNothingOnce) DeliveryPage(ctx context.Context, link string) (githubapp.DeliveryPage, error) {
	if g.empty {
		g.empty = false
		return githubapp.DeliveryPage{}, nil
	}
	return g.GitHub.DeliveryPage(ctx, link)
}

// A sweep whose listing returns nothing keeps the newest attempt its cursor named as judged, and
// the next sweep lists every attempt GitHub lists above that one, however old its time is beside
// the cursor less cursorOverlap. Here a delivery fails 10 seconds after the newest attempt the
// first sweep judged, the second sweep, six minutes on, gets an empty page, and the third, two
// minutes after that, asks for the failure.
func TestASweepThatListsNothingKeepsTheNewestAttemptJudged(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	github := &listingNothingOnce{GitHub: h.client}
	sweep := func() redeliver.Report {
		t.Helper()
		sweeper := h.sweeper()
		sweeper.GitHub = github
		report, err := sweeper.Sweep(t.Context(), redeliver.Options{})
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		return report
	}
	start := h.clock.Now()
	h.deliverAt("guid-newest-judged", "workflow_job", http.StatusOK, start.Add(-time.Second))
	sweep()
	judged := h.judgedAt()

	failed := h.deliverAt("guid-after-judged", "workflow_job", http.StatusServiceUnavailable, start.Add(10*time.Second))
	h.clock.Advance(6 * time.Minute)
	github.empty = true
	if report := sweep(); !report.Complete || report.ListingRequests != 1 {
		t.Fatalf("the sweep GitHub listed nothing is complete=%t with %d listing requests, want complete with 1", report.Complete, report.ListingRequests)
	}
	if got := h.judgedAt(); !got.Equal(judged) {
		t.Fatalf("the sweep GitHub listed nothing wrote %s as the newest attempt judged, want the %s its cursor named", got, judged)
	}

	h.clock.Advance(redeliver.Interval)
	if got := outcome(sweep(), "guid-after-judged"); got != redeliver.Redelivered {
		t.Fatalf("the sweep after the one GitHub listed nothing decided the failure %q, want %q", got, redeliver.Redelivered)
	}
	h.requireAskedFor("the sweep after the one GitHub listed nothing", failed)
}
