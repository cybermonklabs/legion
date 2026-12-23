package redeliver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testwait"
)

// failSpread records 1,000 failed attempts over the three minutes before now, oldest first: the
// slots of failed of open deliveries, and the rest of one an earlier sweep closed, which a sweep
// lists and asks GitHub for nothing of. It returns the open ones newest first, the order the
// listing reaches them. GitHub lists the newest 100 on page 1, so slot s falls on page
// (999-s)/100+1.
func (h *harness) failSpread(failed ...int) []githubtest.Delivery {
	now := h.clock.Now()
	gap := 3 * time.Minute / 1000
	h.closeRecord("guid-closed-filler")
	var deliveries []githubtest.Delivery
	for slot := range 1000 {
		at := now.Add(-3*time.Minute + time.Duration(slot)*gap)
		if slices.Contains(failed, slot) {
			deliveries = append(deliveries, h.deliverAt(fmt.Sprintf("guid-failed-%d", slot), "check_run", http.StatusServiceUnavailable, at))
			continue
		}
		h.deliverAt("guid-closed-filler", "check_run", http.StatusServiceUnavailable, at)
	}
	slices.Reverse(deliveries)
	return deliveries
}

func ids(deliveries []githubtest.Delivery) []int64 {
	var ids []int64
	for _, delivery := range deliveries {
		ids = append(ids, delivery.ID)
	}
	return ids
}

// After an outage, a sweep reads what failed since the last sweep, and asks again for the
// deliveries whose retry is due, before it reads on into the backlog an earlier sweep left: a
// burst larger than one sweep's requests must not hold back every newer failure and every due
// retry until it is worked off. The backlog is read after them, and a delivery whose request's OK
// answer GitHub has logged is closed by the sweep's listing of OK attempts before the backlog's
// older failure of it could ask for it again. Here a sweep asks for at most 50 deliveries. One
// delivery failed before the first sweep, which GitHub refused to redeliver; then, while no sweep
// ran, 200 deliveries failed among 400 failed attempts of a delivery an earlier sweep closed, about
// a third of each page; a sweep stops on the burst's second page, and one more delivery fails
// before the next.
func TestASweepReadsTheNewestAndTheDueRetriesBeforeTheBacklog(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sweep := func() redeliver.Report {
		t.Helper()
		sweeper := h.sweeper()
		sweeper.MaxRequests = 50
		report, err := sweeper.Sweep(t.Context())
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		return report
	}
	due := h.fail("guid-due", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Refuse(due.ID, http.StatusUnprocessableEntity)
	sweep()
	h.webhook.Refuse(due.ID, 0)
	start := h.clock.Now()
	var burst []int64
	h.closeRecord("guid-closed-filler")
	for i := range 600 {
		at := start.Add(30*time.Second + time.Duration(i)*100*time.Millisecond)
		if i%3 == 0 {
			burst = append(burst, h.deliverAt(fmt.Sprintf("guid-burst-%03d", i), "check_run", http.StatusServiceUnavailable, at).ID)
			continue
		}
		h.deliverAt("guid-closed-filler", "check_run", http.StatusServiceUnavailable, at)
	}
	h.clock.Advance(3 * redeliver.Interval)
	if report := sweep(); report.Complete {
		t.Fatal("the sweep over the burst finished it; the test needs a backlog")
	}

	h.clock.Advance(redeliver.Interval)
	fresh := h.fail("guid-new", http.StatusServiceUnavailable, 30*time.Second)
	before := len(h.requests())
	sweep()
	if got := h.requests()[before:]; len(got) < 2 || got[0] != fresh.ID || got[1] != due.ID {
		t.Fatalf("the sweep after the one the burst stopped asked for %v first, want %d, the newest failure, then %d, the due retry, before the backlog",
			got[:min(len(got), 3)], fresh.ID, due.ID)
	}
	for range 8 {
		h.clock.Advance(redeliver.Interval)
		sweep()
	}
	requests := h.requests()
	for _, id := range burst {
		if n := requested(requests, id); n != 1 {
			t.Fatalf("the burst's delivery %d was asked for %d times, want once: GitHub delivered it at the first", id, n)
		}
	}
}

// diesListing is the App webhook API as a sweeper sees it when its process is killed while it
// asks for the page at call number at: the request ends the sweeping goroutine
// (runtime.Goexit) before it reaches GitHub, so the sweep writes nothing it would once GitHub
// answered. link is the page that request named.
type diesListing struct {
	redeliver.GitHub
	at    int
	calls *int
	link  *string
}

func (d diesListing) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	*d.calls++
	if *d.calls == d.at {
		*d.link = link
		runtime.Goexit()
	}
	return d.GitHub.DeliveryPage(ctx, status, link)
}

// A sweep writes its listing's progress at each page it finishes, so one whose process dies part
// way leaves behind the pages it finished, and the next sweep takes up the listing at the page the
// dead one was asking for: the failure on its first page is asked for once, and the one on page 7
// once, by the sweep after.
func TestASweepThatDiesPartWayLeavesThePagesItFinished(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	h.clock.Advance(redeliver.Interval)
	failed := h.failSpread(950, 350)

	dying := h.sweeper()
	calls, link := 0, ""
	dying.GitHub = diesListing{GitHub: h.client, at: 4, calls: &calls, link: &link}
	returned := make(chan bool, 1)
	go func() {
		finished := false
		defer func() { returned <- finished }()
		_, _ = dying.Sweep(context.Background())
		finished = true
	}()
	if testwait.Receive(t, "the dying sweep's goroutine to end", returned) {
		t.Fatal("the dying sweep returned: it never asked for its fourth page")
	}
	parsed, err := url.Parse(link)
	if err != nil || parsed.Query().Get("cursor") == "" {
		t.Fatalf("the dying sweep's fourth request named the page %q, want a page link with a cursor (%v)", link, err)
	}
	if got, want := h.requests(), ids(failed[:1]); !slices.Equal(got, want) {
		t.Fatalf("the dying sweep requested %v, want %v: the failure on its first page", got, want)
	}

	h.clock.Advance(30 * time.Second)
	before := len(h.webhook.ListingCursors())
	if report := h.sweep(); !report.Complete || !report.Resumed {
		t.Fatalf("the sweep after the dead one: complete %t, resumed %t, want both", report.Complete, report.Resumed)
	}
	if cursors := h.webhook.ListingCursors()[before:]; slices.Index(cursors, parsed.Query().Get("cursor")) < 1 {
		t.Fatalf("the sweep after the dead one carried the cursors %q, want %q, the page the dead sweep was asking for, read after the newest attempts", cursors, parsed.Query().Get("cursor"))
	}
	if got, want := h.requests(), ids(failed); !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v: each failure once", got, want)
	}
}

// A listing whose progress names a page GitHub will not read, or one this client no longer
// follows, cannot be taken up, and neither can one GitHub answers with an error: a link that fails
// on every try would otherwise stop every sweep before its due deliveries and newer stretches,
// until the progress aged out of the bucket. The sweep gives it up, says so, and reads on from the
// last page of the newest attempts down to the stretch's own bound, which holds every page that
// listing still owed: a failure in that stretch is read and asked for, not skipped.
func TestAListingThatCannotBeTakenUpIsReadAgainBackToTheCursor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		link func(h *harness) string
		// failWith is the status GitHub answers the stored page with, the head's one page read.
		failWith int
	}{
		{"a page GitHub refuses", func(h *harness) string { return h.webhook.URL() + "/app/hook/deliveries?per_page=100&cursor=v1_gone" }, 0},
		{"a page at another API origin", func(*harness) string {
			return "https://api.github.invalid/app/hook/deliveries?per_page=100&cursor=v1_1"
		}, 0},
		{"a page GitHub fails", func(h *harness) string { return h.webhook.URL() + "/app/hook/deliveries?per_page=100&cursor=v1_1" }, http.StatusBadGateway},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.sweep()
			h.clock.Advance(redeliver.Interval)
			now := h.clock.Now()
			// The progress says the newest attempts were last listed a minute ago, so the
			// listing of the newest attempts reaches back three minutes; the stretch before that,
			// back to the cursor less the overlap, is the one it names a page of.
			progress, err := json.Marshal(map[string]any{"at": now.Add(-time.Minute), "owed": []map[string]any{{"next": row.link(h), "bound": now.Add(-4 * time.Minute)}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.state.Put("listing", progress); err != nil {
				t.Fatalf("write the listing's progress: %v", err)
			}
			owed := h.deliverAt("guid-owed", "check_run", http.StatusServiceUnavailable, now.Add(-210*time.Second))
			if row.failWith != 0 {
				h.webhook.FailListingAfter(1, row.failWith)
			}

			report := h.sweep()
			if got, want := h.requests(), []int64{owed.ID}; !slices.Equal(got, want) {
				t.Fatalf("the sweep requested %v, want %v: the failure the unreadable listing still owed", got, want)
			}
			if !report.Complete {
				t.Fatalf("the sweep is not complete: %+v", report)
			}
			if got := h.logs.count("webhook redelivery cannot take up the listing an earlier sweep left unfinished; it reads on from the newest attempts instead"); got != 1 {
				t.Fatalf("the sweep said %d times that it gave up the listing, want once:\n%s", got, h.logs)
			}
			if slices.Contains(h.keys(), "listing") {
				t.Fatal("the sweep that ended its listing left the progress in the bucket")
			}
		})
	}
}

// A running sweep keeps each delivery it decided, so that one listed on two pages is decided
// once, and stops at the end of the page where those reach its cap, leaving the rest of its
// listing to the next sweep. Here the cap is 100 and 250 deliveries failed: every sweep keeps at
// most a page past the cap, each delivery is asked for once, and a sweep finishes the listing.
func TestASweepStopsAtItsDecisionCapAtTheEndOfAPage(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	var failed []int64
	for i := range 250 {
		failed = append(failed, h.deliverAt(fmt.Sprintf("guid-failed-%03d", i), "check_run", http.StatusServiceUnavailable, now.Add(-time.Hour+time.Duration(i)*time.Second)).ID)
	}
	slices.Reverse(failed)

	complete := false
	for sweep := 0; sweep < 10 && !complete; sweep++ {
		sweeper := h.sweeper()
		sweeper.MaxDecisions = 100
		before := len(h.requests())
		report, err := sweeper.Sweep(t.Context())
		if err != nil {
			t.Fatalf("sweep %d: %v", sweep+1, err)
		}
		if len(report.Decisions) > 200 {
			t.Fatalf("sweep %d decided %d deliveries, want at most the cap and the page that reached it", sweep+1, len(report.Decisions))
		}
		if sweep == 0 && (report.Complete || len(h.requests())-before != 100) {
			t.Fatalf("the first sweep: complete %t after %d requests, want it to stop after the first page's 100", report.Complete, len(h.requests())-before)
		}
		complete = report.Complete
		h.clock.Advance(redeliver.Interval)
	}
	if !complete {
		t.Fatal("no sweep in ten finished the listing")
	}
	if got := h.requests(); !slices.Equal(got, failed) {
		t.Fatalf("redelivery requests %d, want each of the %d failed deliveries once, newest first", len(got), len(failed))
	}
}

// generatedListing is GitHub's listing of n OK attempts, newest first at newest and a gap apart,
// each page made when it is asked for and kept by nothing: what a sweep holds is its own doing. It
// lists them whatever status filter the sweep asks for, which GitHub's listing of failed attempts
// would not: its tests measure the heap and the page cap, which hold for any listing that long.
// Every sampleEvery pages it collects garbage and keeps the most heap that was still in use.
type generatedListing struct {
	newest      time.Time
	gap         time.Duration
	n           int
	pages       int
	sampleEvery int
	peak        uint64
}

func (g *generatedListing) DeliveryPage(_ context.Context, _ githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	start := 0
	if link != "" {
		start, _ = strconv.Atoi(link)
	}
	if g.pages++; g.pages%g.sampleEvery == 0 {
		g.sample()
	}
	end := min(start+100, g.n)
	page := githubapp.DeliveryPage{Attempts: make([]githubapp.Delivery, 0, end-start)}
	for i := start; i < end; i++ {
		page.Attempts = append(page.Attempts, githubapp.Delivery{
			ID: int64(g.n - i), GUID: fmt.Sprintf("guid-%07d", i), DeliveredAt: g.newest.Add(-time.Duration(i) * g.gap),
			Status: "OK", StatusCode: http.StatusOK, Event: "workflow_job", Action: "completed", RepositoryID: 7,
		})
	}
	if end < g.n {
		page.Next = strconv.Itoa(end)
	}
	return page, nil
}

func (g *generatedListing) sample() {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	g.peak = max(g.peak, stats.HeapAlloc)
}

func (*generatedListing) Redeliver(context.Context, int64) error { return nil }

// A sweep holds a page of attempts at a time, however many it lists: here a first sweep lists a
// million, ten hours of workflow_job at 28 a second, and the heap still in use as it goes grows by
// less than 16 MiB, where a million attempts held at once take well over 100 MiB. The sweep is
// given a listing-page cap of 10,000 so that it reads every page: what is measured here is the
// heap of a listing that long, not the cap that keeps a deployed sweep from sending one.
//
//nolint:paralleltest // it reads the process's heap, which another test's allocations would raise.
func TestASweepHoldsOnePageOfAttemptsHoweverManyItLists(t *testing.T) {
	state := openState(t)
	now := time.Now().UTC().Truncate(time.Second)
	listing := &generatedListing{newest: now, gap: time.Second / 28, n: 1_000_000, sampleEvery: 500}
	sweeper := &redeliver.Sweeper{
		GitHub: listing, Logger: slog.New(slog.DiscardHandler), Clock: clocktest.New(now),
		Open:            func(context.Context) (bus.KeyValue, error) { return state, nil },
		MaxListingPages: 10_000,
	}
	listing.sample()
	start := listing.peak
	listing.peak = 0
	report, err := sweeper.Sweep(t.Context())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	listing.sample()
	growth := int64(listing.peak) - int64(start)
	t.Logf("listed %d attempts in %d requests; heap in use grew by at most %.1f MiB", report.DeliveriesInWindow, report.ListingRequests, float64(growth)/(1<<20))
	if report.ListingRequests != 10_000 || report.DeliveriesInWindow != 1_000_000 || !report.Complete {
		t.Fatalf("the sweep listed %d attempts in %d requests, complete %t; want all 1,000,000 in 10,000", report.DeliveriesInWindow, report.ListingRequests, report.Complete)
	}
	if growth > 16<<20 {
		t.Fatalf("the heap in use grew by %d bytes while the sweep listed a million attempts, want under 16 MiB", growth)
	}
}

// A sweep's listing is bounded by its cursor, but the first listing after a gap is as long as the
// gap: a sweep that has not run for hours, a new deployment, a bucket whose cursor is gone. One
// sweep reads at most Sweeper.MaxListingPages pages of it, so the burst GitHub sees is bounded
// however long the gap was, and the rest is left to the next sweep: the progress is kept, and the
// head's newest attempts are still read first. Here a 1,000-attempt listing is read by a sweep
// capped at three pages, and the sweep after it, under the production cap, finishes. Without the
// cap the first sweep would send all ten requests, and after a six-hour gap in production it would
// send about 16,200.
func TestASweepStopsAtItsListingPageCapAndTheNextFinishes(t *testing.T) {
	t.Parallel()
	state := openState(t)
	now := time.Now().UTC().Truncate(time.Second)
	listing := &generatedListing{newest: now, gap: time.Second, n: 1_000, sampleEvery: 1_000_000}
	capped := &redeliver.Sweeper{
		GitHub: listing, Logger: slog.New(slog.DiscardHandler), Clock: clocktest.New(now),
		Open:            func(context.Context) (bus.KeyValue, error) { return state, nil },
		MaxListingPages: 3,
	}
	report, err := capped.Sweep(t.Context())
	if err != nil {
		t.Fatalf("the capped sweep: %v", err)
	}
	if report.ListingRequests != 3 || report.Complete {
		t.Fatalf("the capped sweep sent %d listing requests, complete %t; want 3 and an unfinished listing",
			report.ListingRequests, report.Complete)
	}
	if _, err := state.Get("listing"); err != nil {
		t.Fatalf("the capped sweep left no listing progress for the next: %v", err)
	}

	next := &redeliver.Sweeper{
		GitHub: listing, Logger: slog.New(slog.DiscardHandler), Clock: clocktest.New(now),
		Open: func(context.Context) (bus.KeyValue, error) { return state, nil },
	}
	rest, err := next.Sweep(t.Context())
	if err != nil {
		t.Fatalf("the sweep after it: %v", err)
	}
	if !rest.Complete {
		t.Fatalf("the sweep after the capped one left its listing unfinished: %+v", rest)
	}
}
