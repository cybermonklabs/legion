package redeliver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testwait"
)

// storedListing is the running sweeps' listing progress as the bucket records it: the start of the
// sweep that last read the newest attempts, and each stretch it still owes, newest first.
type storedListing struct {
	At   time.Time `json:"at"`
	Owed []struct {
		Next   string    `json:"next"`
		Bound  time.Time `json:"bound"`
		Judged int64     `json:"judged"`
	} `json:"owed"`
}

// readListing reads the listing progress the bucket holds, and whether it holds one.
func (h *harness) readListing() (storedListing, bool) {
	h.t.Helper()
	entry, err := h.state.Get("listing")
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return storedListing{}, false
	}
	if err != nil {
		h.t.Fatalf("read the listing's progress: %v", err)
	}
	var stored storedListing
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		h.t.Fatalf("decode the listing's progress %q: %v", entry.Value(), err)
	}
	return stored, true
}

// linkDepth is how far up GitHub's listing the page link starts: the place in the fake's log of the
// attempt its cursor names, so a link further down the listing has a smaller depth. The newest
// page, an empty link, starts above every attempt.
func (h *harness) linkDepth(link string) int {
	h.t.Helper()
	log := h.webhook.Log()
	if link == "" {
		return len(log)
	}
	parsed, err := url.Parse(link)
	if err != nil {
		h.t.Fatalf("parse the page link %q: %v", link, err)
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(parsed.Query().Get("cursor"), "v1_"), 10, 64)
	if err != nil {
		h.t.Fatalf("the page link %q names no attempt: %v", link, err)
	}
	for i, attempt := range log {
		if attempt.ID == id {
			return i
		}
	}
	h.t.Fatalf("the page link %q names attempt %d, which the log does not hold", link, id)
	return 0
}

// sweepChecked runs one sweep of sweeper, logs what it cost, and fails the test at a named
// checkpoint unless the sweep made progress on both ends of the listing: it sent no more listing
// requests than its cap (cap); cut short, it left the listing's start at its own start
// (head-start-moves) and, when oldestMoves, the oldest stretch owed before it ended or further down
// GitHub's listing (oldest-stretch-moves); complete, it wrote its cursor at its start and left no
// progress (complete-writes-cursor). A merge of the two oldest stretches past maxOwed starts the
// merged one at the newer one's page, so a test that makes one passes oldestMoves false.
func (h *harness) sweepChecked(sweeper *redeliver.Sweeper, label string, oldestMoves bool) redeliver.Report {
	h.t.Helper()
	before, held := h.readListing()
	report := runSweep(h.t, sweeper)
	h.t.Logf("%s: listing_requests=%d answer_requests=%d complete=%t redelivered=%d",
		label, report.ListingRequests, report.AnswerRequests, report.Complete, report.Count(redeliver.Redelivered))
	if pages := sweeper.MaxListingPages; pages > 0 && report.ListingRequests > pages {
		h.t.Errorf("checkpoint cap: %s sent %d listing requests, more than its cap of %d", label, report.ListingRequests, pages)
	}
	after, holds := h.readListing()
	if report.Complete {
		if holds || !h.cursor().Equal(h.clock.Now()) {
			h.t.Errorf("checkpoint complete-writes-cursor: %s, complete, left the listing progress %+v and the cursor %s, want none and its start",
				label, after, h.cursor().Format(time.RFC3339))
		}
		return report
	}
	if !holds || !after.At.Equal(h.clock.Now()) {
		h.t.Errorf("checkpoint head-start-moves: %s, cut short, left the listing's start at %s, want its own start %s: its head read the newest attempts",
			label, after.At.Format(time.RFC3339Nano), h.clock.Now().Format(time.RFC3339Nano))
	}
	if !oldestMoves || !held || len(before.Owed) == 0 {
		return report
	}
	oldest := before.Owed[len(before.Owed)-1]
	for _, owed := range after.Owed {
		if owed.Bound.Equal(oldest.Bound) && owed.Judged == oldest.Judged && h.linkDepth(owed.Next) >= h.linkDepth(oldest.Next) {
			h.t.Errorf("checkpoint oldest-stretch-moves: %s left the oldest stretch owed, ending at %s and judged %d, at the page %q, no further down than %q",
				label, oldest.Bound.Format(time.RFC3339), oldest.Judged, owed.Next, oldest.Next)
		}
	}
	return report
}

// burstOfFour records the burst the webhook listener met: 400 failed attempts of four deliveries, a
// hundred each and the oldest delivery's first, 2 ms apart, from 5.8 s to 5 s before now; GitHub
// lists each delivery on a page of its own. It returns the newest attempt of each delivery, newest
// delivery first.
func (h *harness) burstOfFour() []githubtest.Delivery {
	h.t.Helper()
	newest := make([]githubtest.Delivery, 4)
	for i, guid := range []string{"guid-burst-oldest", "guid-burst-older", "guid-burst-newer", "guid-burst-newest"} {
		for j := range 100 {
			newest[3-i] = h.fail(guid, http.StatusBadGateway, 5800*time.Millisecond-time.Duration(i*100+j)*2*time.Millisecond)
		}
	}
	return newest
}

// A burst of failures larger than the page cap is read under it, and with no new traffic the sweeps
// reach a complete sweep. Every sweep makes progress on both ends of the listing: the head moves the
// listing's start to the sweep's own start, keeping the pages it did not reach as a stretch of their
// own, and the oldest stretch owed ends or moves further down GitHub's listing. No sweep can be
// complete while the burst lies inside its head's window, back to the previous sweep's start less
// cursorOverlap: that head alone needs four pages, and GitHub may log a late failure into any page
// read inside the window, so each must be read again once the window has passed it. In this
// fixture the first sweep whose head the burst has left reads the last pages owed, and the sweep
// after it reads the OK answers that waited behind the backlog's share of the cap and is complete;
// that bound is this fixture's, not one for every traffic. Here a sweep capped at three pages asks
// for three deliveries, and the sweeps after it, one Interval apart and then 20 seconds apart, ask
// for the fourth by the second sweep, and GitHub is asked for each delivery once. Each failure names
// the checkpoint it fails.
func TestABurstLargerThanTheCapEndsInACompleteSweep(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		step time.Duration
	}{
		{"sweeps an interval apart", redeliver.Interval},
		{"sweeps 20 seconds apart", 20 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.sweep()
			newest := h.burstOfFour()
			// The head of sweep n reads back to sweep n-1's start less cursorOverlap, and sweep 1
			// starts 5 s after the burst's newest attempt: clear is the first sweep whose head the
			// burst has left.
			const age = 5 * time.Second
			clear := 2 + int((redeliver.CursorOverlap-age+row.step-1)/row.step)
			within := clear + 1
			sweeper := h.sweeper()
			sweeper.MaxListingPages = 3
			complete := 0
			for n := 1; n <= within+4 && complete == 0; n++ {
				if n > 1 {
					h.clock.Advance(row.step)
				}
				if h.sweepChecked(sweeper, fmt.Sprintf("sweep %d at +%s", n, time.Duration(n-1)*row.step), true).Complete {
					complete = n
				}
				if n == 2 {
					if got, want := h.requests(), len(newest); len(got) != want {
						t.Errorf("checkpoint asked-by-sweep-2: the first two sweeps asked GitHub for %v, want each of the %d deliveries once", got, want)
					}
				}
			}
			if complete == 0 || complete > within {
				t.Errorf("checkpoint complete-by-bound: the first complete sweep is sweep %d, want one by sweep %d (0: none by sweep %d)", complete, within, within+4)
			}
			h.requireAskedFor("checkpoint asked-once", newest...)
		})
	}
}

// cutHeadFixture is a sweep capped at four pages that leaves the last page of its listing owed, a
// failure (old) at the bottom of it, and then, an interval on, a failure (unread) dated a second
// before that sweep that GitHub logs under two pages of failures of a delivery an earlier sweep
// closed: the next sweep's head reads those two pages, its share of the cap, and is cut short above
// unread. It returns the capped sweeper and the two failures.
func (h *harness) cutHeadFixture() (*redeliver.Sweeper, githubtest.Delivery, githubtest.Delivery) {
	h.t.Helper()
	h.sweep()
	start := h.clock.Now()
	old := h.fail("guid-old-stretch", http.StatusBadGateway, 90*time.Second)
	h.failClosedEvenly(400, "guid-closed-filler", start.Add(-80*time.Second), start.Add(-10*time.Second))
	sweeper := h.sweeper()
	sweeper.MaxListingPages = 4
	if report := runSweep(h.t, sweeper); report.Complete || report.ListingRequests != 4 || len(h.requests()) != 0 {
		h.t.Fatalf("checkpoint setup: the first capped sweep sent %d listing requests, is complete=%t and asked for %v, want 4, cut short and nothing",
			report.ListingRequests, report.Complete, h.requests())
	}
	h.clock.Advance(redeliver.Interval)
	unread := h.fail("guid-under-the-head", http.StatusBadGateway, redeliver.Interval+time.Second)
	h.failClosedEvenly(200, "guid-closed-newer", start.Add(30*time.Second), start.Add(110*time.Second))
	return sweeper, old, unread
}

// A head the backlog's share of the cap cuts short keeps the pages it did not reach as a stretch of
// its own, which the same sweep reads once the older stretch ends: a failure no sweep has asked for
// that lies on those pages is asked for by that sweep (cutHeadFixture). The sweep asks for the
// failure at the bottom of the old stretch and then for the one under the head's two pages, the
// sweeps after it each make progress on both ends of the listing, and GitHub is asked for each
// failure once.
func TestAFailureOnThePagesACutHeadLeftIsAskedForByThatSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sweeper, old, unread := h.cutHeadFixture()
	h.sweepChecked(sweeper, "the sweep whose head the share cut", true)
	h.requireAskedFor("checkpoint cut-head-pages-asked-that-sweep", old, unread)

	for n := 1; ; n++ {
		h.clock.Advance(redeliver.Interval)
		if h.sweepChecked(sweeper, fmt.Sprintf("sweep %d after the cut one", n), true).Complete {
			break
		}
		if n == 4 {
			t.Fatal("checkpoint complete-after-cut: no sweep of the four after the cut one is complete")
		}
	}
	h.requireAskedFor("checkpoint asked-once", old, unread)
}

// A sweep writes its progress at each page, so one that dies after its head is cut short has
// written the start the head moved together with the head's unread pages as a stretch of their own:
// the next sweep reads them and asks for a failure on them, once. Here the sweep after the capped
// one (cutHeadFixture) reads its head's two pages and dies asking for the older stretch's page.
func TestASweepThatDiesAfterItsHeadIsCutLeavesTheHeadsPagesOwed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sweeper, old, unread := h.cutHeadFixture()
	dying := h.sweeper()
	dying.MaxListingPages = sweeper.MaxListingPages
	calls, link := 0, ""
	dying.GitHub = diesListing{GitHub: h.client, at: 3, calls: &calls, link: &link}
	returned := make(chan bool, 1)
	go func() {
		finished := false
		defer func() { returned <- finished }()
		_, _ = dying.Sweep(context.Background())
		finished = true
	}()
	if testwait.Receive(t, "the dying sweep's goroutine to end", returned) {
		t.Fatal("checkpoint setup: the dying sweep returned: it never asked for its third page")
	}
	if listing, held := h.readListing(); !held || !listing.At.Equal(h.clock.Now()) || len(listing.Owed) != 2 {
		t.Errorf("checkpoint dies-with-head-pages-owed: the dying sweep left the listing progress %+v (held %t), want its own start and two stretches, the head's pages and the old one",
			listing, held)
	}

	for n := 1; ; n++ {
		h.clock.Advance(redeliver.Interval)
		if h.sweepChecked(sweeper, fmt.Sprintf("sweep %d after the dead one", n), true).Complete {
			break
		}
		if n == 5 {
			t.Fatal("checkpoint complete-after-cut: no sweep of the five after the dead one is complete")
		}
	}
	h.requireAskedFor("checkpoint asked-once", old, unread)
}

// The look-back still reads a failure GitHub logs late into pages a sweep has read. Here, after the
// capped sweep reads the first three pages of the burst, GitHub logs a failure dated inside the
// burst, listed right below the newest attempt of the second page; the sweeps after it read back to
// the cut sweep's start less cursorOverlap, find it and ask for it, once. A listing that read no
// overlap back of that start would end at the newest attempt it judged and never list it.
func TestAFailureLoggedLateIntoPagesASweepReadIsAskedForOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	newest := h.burstOfFour()
	sweeper := h.sweeper()
	sweeper.MaxListingPages = 3
	runSweep(t, sweeper)
	h.requireAskedFor("checkpoint setup", newest[:3]...)
	late := h.webhook.RecordListedBelow(newest[1], githubtest.Attempt{GUID: "guid-logged-late", Event: "pull_request_review", Payload: []byte(`{}`)},
		"submitted", 7, http.StatusBadGateway, newest[1].DeliveredAt.Add(-100*time.Millisecond))

	for range 6 {
		h.clock.Advance(redeliver.Interval)
		if runSweep(t, sweeper).Complete {
			break
		}
	}
	counts := map[int64]int{}
	for _, id := range h.requests() {
		counts[id]++
	}
	if counts[late.ID] != 1 {
		t.Fatalf("checkpoint late-failure-asked-once: GitHub was asked for %v, want the failure logged late, %d, once", h.requests(), late.ID)
	}
	h.requireAskedFor("checkpoint asked-once", append(newest[:4:4], late)...)
}

// The listing's progress keeps at most four stretches however long the failures outrun the cap:
// each sweep whose head the backlog's share cuts short adds the head's unread pages, and past four
// the two oldest are kept as one. Here sweeps are capped at two pages, and before each of ten
// sweeps GitHub logs 250 failures over the interval, the oldest of an open delivery and the rest of
// one an earlier sweep closed; then the traffic stops, uncapped sweeps reach a complete sweep, and
// GitHub is asked for each open delivery once.
func TestTheListingKeepsAtMostFourStretches(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	h.closeRecord("guid-closed-filler")
	capped := h.sweeper()
	capped.MaxListingPages = 2
	var open []githubtest.Delivery
	most := 0
	for n := 1; n <= 10; n++ {
		h.clock.Advance(redeliver.Interval)
		from := h.clock.Now().Add(-redeliver.Interval + time.Second)
		open = append(open, h.deliverAt(fmt.Sprintf("guid-open-%d", n), "check_run", http.StatusBadGateway, from))
		gap := (redeliver.Interval - 2*time.Second) / 249
		for i := range 249 {
			h.deliverAt("guid-closed-filler", "check_run", http.StatusServiceUnavailable, from.Add(time.Second+time.Duration(i)*gap))
		}
		h.sweepChecked(capped, fmt.Sprintf("capped sweep %d", n), false)
		listing, _ := h.readListing()
		t.Logf("capped sweep %d leaves %d stretches owed", n, len(listing.Owed))
		most = max(most, len(listing.Owed))
		if len(listing.Owed) > 4 {
			t.Errorf("checkpoint owed-bounded: capped sweep %d left %d stretches owed, more than four", n, len(listing.Owed))
		}
	}
	if most < 4 {
		t.Errorf("checkpoint owed-bounded: the capped sweeps left at most %d stretches owed; the test needs the four the bound keeps", most)
	}
	uncapped := h.sweeper()
	for n := 1; ; n++ {
		h.clock.Advance(redeliver.Interval)
		if h.sweepChecked(uncapped, fmt.Sprintf("uncapped sweep %d", n), false).Complete {
			break
		}
		if n == 5 {
			t.Fatal("checkpoint complete-after-traffic: no uncapped sweep of five is complete")
		}
	}
	counts := map[int64]int{}
	for _, id := range h.requests() {
		counts[id]++
	}
	for _, delivery := range open {
		if counts[delivery.ID] != 1 {
			t.Errorf("checkpoint asked-once: GitHub was asked for %s %d times, want once", delivery.GUID, counts[delivery.ID])
		}
	}
	if len(counts) != len(open) {
		t.Errorf("checkpoint asked-once: GitHub was asked for %d deliveries, want the %d open ones", len(counts), len(open))
	}
}
