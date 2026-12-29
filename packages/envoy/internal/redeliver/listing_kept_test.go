package redeliver_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// refusingWrites refuses each write and delete of the keys it names while refusing is set, with
// the error NATS gives a request while it reconnects.
type refusingWrites struct {
	natsgo.KeyValue
	keys     []string
	refusing *atomic.Bool
}

var errNoResponders = errors.New("nats: no responders available for request")

func (r refusingWrites) refuses(key string) bool {
	return r.refusing.Load() && slices.Contains(r.keys, key)
}

func (r refusingWrites) Put(key string, value []byte) (uint64, error) {
	if r.refuses(key) {
		return 0, errNoResponders
	}
	return r.KeyValue.Put(key, value)
}

func (r refusingWrites) Create(key string, value []byte) (uint64, error) {
	if r.refuses(key) {
		return 0, errNoResponders
	}
	return r.KeyValue.Create(key, value)
}

func (r refusingWrites) Update(key string, value []byte, last uint64) (uint64, error) {
	if r.refuses(key) {
		return 0, errNoResponders
	}
	return r.KeyValue.Update(key, value, last)
}

func (r refusingWrites) Delete(key string, opts ...natsgo.DeleteOpt) error {
	if r.refuses(key) {
		return errNoResponders
	}
	return r.KeyValue.Delete(key, opts...)
}

// failurePages records the cursor of each page of failed attempts the sweep asks GitHub for, empty
// for the newest page.
type failurePages struct {
	redeliver.GitHub
	mu      sync.Mutex
	cursors []string
}

func (g *failurePages) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	if status == githubapp.Failures {
		cursor := ""
		if parsed, err := url.Parse(link); err == nil {
			cursor = parsed.Query().Get("cursor")
		}
		g.mu.Lock()
		g.cursors = append(g.cursors, cursor)
		g.mu.Unlock()
	}
	return g.GitHub.DeliveryPage(ctx, status, link)
}

func (g *failurePages) take() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	taken := g.cursors
	g.cursors = nil
	return taken
}

func cursorID(t *testing.T, cursor string) int64 {
	t.Helper()
	id, err := strconv.ParseInt(strings.TrimPrefix(cursor, "v1_"), 10, 64)
	if err != nil {
		t.Fatalf("the page cursor %q names no attempt id: %v", cursor, err)
	}
	return id
}

func (h *harness) keptSweeper(refusing *atomic.Bool, keys ...string) (*redeliver.Sweeper, *failurePages) {
	h.t.Helper()
	sweeper, _ := h.sweeperOver(refusingWrites{KeyValue: h.state.Legacy(), keys: keys, refusing: refusing})
	pages := &failurePages{GitHub: h.client}
	sweeper.GitHub = pages
	return sweeper, pages
}

func sweepOnce(t *testing.T, what string, sweeper *redeliver.Sweeper) redeliver.Report {
	t.Helper()
	report, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return report
}

// A cursor the bucket refuses to write, as while NATS reconnects, is kept by the Sweeper: its next
// sweep lists from it, the newest page alone here, not the 72 hours a sweep with no cursor lists,
// and writes it again before it lists, so the bucket holds it even when that sweep's first page
// fails.
func TestACursorTheBucketRefusedIsListedFromAndWrittenAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	h.failClosedEvenly(250, "guid-closed", start.Add(-3*time.Hour), start.Add(-time.Hour))
	var refusing atomic.Bool
	refusing.Store(true)
	sweeper, pages := h.keptSweeper(&refusing, "cursor")

	if report := sweepOnce(t, "the first sweep", sweeper); !report.Complete {
		t.Fatalf("the first sweep is not complete: %+v", report)
	}
	if got := len(pages.take()); got != 3 {
		t.Fatalf("the first sweep listed %d pages of failed attempts, want 3: 250 attempts", got)
	}
	if at := h.cursor(); !at.IsZero() {
		t.Fatalf("the bucket holds a cursor at %s, want none: it refused the write", at)
	}

	h.clock.Advance(redeliver.Interval)
	kept := h.clock.Now()
	sweepOnce(t, "the second sweep", sweeper)
	if got := pages.take(); !slices.Equal(got, []string{""}) {
		t.Fatalf("the second sweep listed the pages %q, want the newest alone: it lists from the cursor the bucket refused", got)
	}

	refusing.Store(false)
	h.clock.Advance(redeliver.Interval)
	h.webhook.FailListingAfter(0, http.StatusBadGateway)
	if _, err := sweeper.Sweep(context.Background()); err == nil {
		t.Fatal("the third sweep, whose first listing request GitHub answered 502, returned no error")
	}
	if at := h.cursor(); !at.Equal(kept) {
		t.Fatalf("the bucket holds the cursor at %s, want %s, the one the second sweep kept: a sweep writes a kept cursor before it lists", at, kept)
	}
	if got := h.logs.count("webhook redelivery cursor not written; this process lists from it and writes it again at its next sweep"); got != 3 {
		t.Fatalf("the refused cursor writes were logged %d times, want 3: the first sweep's, and the second sweep's two:\n%s", got, h.logs)
	}
}

// failedSinceACursor writes a cursor whose judged attempt is 10 minutes before the harness's start,
// then 450 failed attempts, 5 pages, from 5 to 50 minutes after the start, and moves the clock to an
// hour after the start.
func (h *harness) failedSinceACursor(sweeper *redeliver.Sweeper) {
	h.t.Helper()
	start := h.clock.Now()
	h.failClosed("guid-judged", start.Add(-10*time.Minute))
	if report := sweepOnce(h.t, "the sweep that writes the cursor", sweeper); !report.Complete {
		h.t.Fatalf("the sweep that writes the cursor is not complete: %+v", report)
	}
	h.clock.Advance(time.Hour)
	h.failClosedEvenly(450, "guid-closed", start.Add(5*time.Minute), start.Add(50*time.Minute))
}

// Listing progress the bucket refuses to write is kept by the Sweeper: its next sweep lists on from
// the page that progress owes, not again from the newest page down to the cursor. Here a sweep of 2
// pages at most reads the first 2 of 5 pages of failed attempts, and the bucket refuses its
// progress; the sweep after reads the newest page, which ends at once, and then the third page, not
// the second.
func TestListingProgressTheBucketRefusedIsListedOnFrom(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var refusing atomic.Bool
	sweeper, pages := h.keptSweeper(&refusing, "listing")
	h.failedSinceACursor(sweeper)
	pages.take()
	refusing.Store(true)
	sweeper.MaxListingPages = 2

	if report := sweepOnce(t, "the capped sweep", sweeper); report.Complete {
		t.Fatalf("the sweep capped at 2 of 5 pages is complete: %+v", report)
	}
	first := pages.take()
	if len(first) != 2 || first[0] != "" {
		t.Fatalf("the capped sweep listed the pages %q, want the newest and the next", first)
	}
	if _, err := h.state.Get("listing"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the bucket holds listing progress (%v), want none: it refused the writes", err)
	}

	h.clock.Advance(redeliver.Interval)
	sweepOnce(t, "the sweep after", sweeper)
	second := pages.take()
	if len(second) != 2 || second[0] != "" || cursorID(t, second[1]) >= cursorID(t, first[1]) {
		t.Fatalf("the sweep after listed the pages %q, want the newest and then the page below the two the capped sweep read (%q)", second, first)
	}
	if h.logs.count("webhook redelivery listing progress not written; this process lists on from it at its next sweep") == 0 {
		t.Fatalf("no line logged the refused progress:\n%s", h.logs)
	}
}

// Progress a Sweeper kept is dropped once a later sweep has listed past it. Here the bucket refuses
// one sweeper's progress, a second sweeper over the same bucket lists the whole listing and writes
// its cursor, and the first sweeper's next sweep lists from that cursor, the newest page alone, not
// on from the page its kept progress owes.
func TestKeptListingProgressIsDroppedOnceALaterSweepWroteTheCursor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	var refusing atomic.Bool
	sweeper, pages := h.keptSweeper(&refusing, "listing")
	h.failedSinceACursor(sweeper)
	refusing.Store(true)
	sweeper.MaxListingPages = 2
	sweepOnce(t, "the capped sweep", sweeper)
	pages.take()
	if !strings.Contains(h.logs.String(), "webhook redelivery listing progress not written") {
		t.Fatalf("the capped sweep saved no progress the bucket refused:\n%s", h.logs)
	}

	refusing.Store(false)
	h.clock.Advance(redeliver.Interval)
	if report := sweepOnce(t, "the other sweeper's sweep", h.sweeper()); !report.Complete {
		t.Fatalf("the other sweeper's sweep is not complete: %+v", report)
	}
	h.clock.Advance(redeliver.Interval)
	sweepOnce(t, "the first sweeper's next sweep", sweeper)
	if got := pages.take(); !slices.Equal(got, []string{""}) {
		t.Fatalf("the first sweeper's next sweep listed the pages %q, want the newest alone: the other sweeper's cursor is later than its kept progress", got)
	}
}

// A sweep whose progress writes the bucket refused, and which then listed the rest of its listing
// whole and wrote its cursor, drops the progress it kept: its next sweep lists from that cursor.
func TestASweepThatEndsItsListingWholeDropsTheProgressItKept(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	h.failClosedEvenly(250, "guid-closed", start.Add(-3*time.Hour), start.Add(-time.Hour))
	var refusing atomic.Bool
	refusing.Store(true)
	sweeper, pages := h.keptSweeper(&refusing, "listing")

	if report := sweepOnce(t, "the first sweep", sweeper); !report.Complete {
		t.Fatalf("the first sweep is not complete: %+v", report)
	}
	if got := len(pages.take()); got != 3 {
		t.Fatalf("the first sweep listed %d pages, want 3", got)
	}
	if !strings.Contains(h.logs.String(), "webhook redelivery listing progress not written") {
		t.Fatalf("the first sweep saved no progress the bucket refused:\n%s", h.logs)
	}

	h.clock.Advance(redeliver.Interval)
	sweepOnce(t, "the second sweep", sweeper)
	if got := pages.take(); !slices.Equal(got, []string{""}) {
		t.Fatalf("the second sweep listed the pages %q, want the newest alone: the first sweep ended its listing whole", got)
	}
}

// repeatingNext answers every page after the first with the first page's next link, as a listing
// whose cursor does not move would.
type repeatingNext struct {
	redeliver.GitHub
	mu    sync.Mutex
	first string
}

func (g *repeatingNext) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	page, err := g.GitHub.DeliveryPage(ctx, status, link)
	if err != nil || page.Next == "" {
		return page, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.first == "" {
		g.first = page.Next
	}
	page.Next = g.first
	return page, nil
}

// A page whose next link the same stretch of the listing has followed already fails the listing,
// which would otherwise read the same pages again up to the page cap.
func TestANextLinkTheListingFollowedAlreadyFailsTheListing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	h.failClosedEvenly(250, "guid-closed", start.Add(-3*time.Hour), start.Add(-time.Hour))
	sweeper := h.sweeper()
	sweeper.GitHub = &repeatingNext{GitHub: h.client}
	sweeper.MaxListingPages = 20

	report, err := sweeper.Sweep(context.Background())
	if err == nil || !strings.Contains(err.Error(), "next page link repeats") {
		t.Fatalf("the sweep whose second page repeats the first page's next link answered %v, want the listing failed on the repeated link", err)
	}
	if report.ListingRequests != 2 {
		t.Fatalf("the sweep sent %d listing requests, want 2", report.ListingRequests)
	}
}

// A cursor a sweeper kept when the bucket refused it is written again over the cursor the bucket
// holds member by member, the later of each, so a widening another sweeper wrote meanwhile stands.
// Here replica A's complete sweep keeps its cursor, the bucket refusing it; replica B then finds a
// failure GitHub logged 16 seconds below the judged attempt, and its sweep, cut short by a limit on
// the request for it, widens the bucket's cursor for a day; A's next sweep writes its kept cursor
// again, and the bucket's cursor still says widened. A kept cursor written as it was would erase
// the widening, and the look-back would stay 30 seconds below the judged attempt.
func TestAKeptCursorWrittenAgainKeepsAWideningAnotherSweeperWrote(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	newest := h.judgedFirst()
	first := h.cursor()
	var refusing atomic.Bool
	refusing.Store(true)
	replicaA, _ := h.keptSweeper(&refusing, "cursor")
	h.clock.Advance(redeliver.Interval)
	if report := sweepOnce(t, "replica A's sweep whose cursor the bucket refused", replicaA); !report.Complete {
		t.Fatalf("replica A's sweep is not complete: %+v", report)
	}
	if at := h.cursor(); !at.Equal(first) {
		t.Fatalf("the bucket holds a cursor at %s, want the first sweep's at %s: it refused replica A's", at.Format(time.RFC3339), first.Format(time.RFC3339))
	}

	h.lateBelow(newest, "guid-late-limited", 16*time.Second)
	h.clock.Advance(redeliver.Interval)
	measuring := h.clock.Now()
	h.webhook.Limit(http.MethodPost, http.StatusForbidden, nil)
	if report := h.sweep(); report.Complete || report.MaxLateness != 16*time.Second {
		t.Fatalf("replica B's sweep is complete=%t with a most lateness of %s, want false and 16s", report.Complete, report.MaxLateness)
	}
	widening := measuring.Add(24 * time.Hour)
	if until := h.readCursor().WidenedUntil; !until.Equal(widening) {
		t.Fatalf("replica B left the cursor widened until %s, want %s", until.Format(time.RFC3339), widening.Format(time.RFC3339))
	}

	h.webhook.Limit(http.MethodPost, 0, nil)
	refusing.Store(false)
	h.clock.Advance(redeliver.Interval)
	sweepOnce(t, "replica A's sweep after the widening", replicaA)
	if at := h.cursor(); !at.After(first) {
		t.Fatalf("the bucket holds a cursor at %s, the first sweep's: replica A wrote no cursor, so the widening was never at risk", at.Format(time.RFC3339))
	}
	if until := h.readCursor().WidenedUntil; !until.Equal(widening) {
		t.Fatalf("replica A wrote its kept cursor again widened until %s, want replica B's widening until %s",
			until.Format(time.RFC3339), widening.Format(time.RFC3339))
	}
}
