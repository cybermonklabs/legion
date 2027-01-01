package redeliver_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// A resumed sweep whose saved progress holds three stretches reads the first down to its own
// bound, as main's resume did (main's listing.go resume: the newer stretch is Owed[0] at its own
// bound, the older the last of Owed, and the one between is dropped), and asks GitHub for no page
// past it. Here GitHub's listing holds three hours of OK attempts, pages of 100, 150 attempts an
// hour: C from five to four hours ago, B from four to three, A from three to two. The progress
// owes a stretch from A's newest attempt down to 2h20m ago, one from B's newest down to 3h30m ago
// and one from C's newest down to 4h30m ago. The sweep reads its head, whose first attempt is
// already past the head's bound, the first stretch's page, which crosses 2h20m and stops there, and
// the last stretch's page, which crosses 4h30m: three listings. A first stretch widened to the
// middle stretch's bound follows two more of its pages, at A's oldest 50 and at B's oldest 100,
// down to 3h30m: five listings.
func TestAResumedSweepReadsItsFirstStretchDownToItsOwnBoundWithThreeSaved(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	record := func(name string, oldest time.Time) []githubtest.Delivery {
		t.Helper()
		deliveries := make([]githubtest.Delivery, 0, 150)
		for i := range 150 {
			deliveries = append(deliveries, h.deliverAt(fmt.Sprintf("guid-%s-%03d", name, i), "push", http.StatusOK, oldest.Add(time.Duration(i)*24*time.Second)))
		}
		return deliveries
	}
	c := record("c", now.Add(-5*time.Hour))
	b := record("b", now.Add(-4*time.Hour))
	a := record("a", now.Add(-3*time.Hour))
	link := func(d githubtest.Delivery) string {
		return h.webhook.URL() + "/app/hook/deliveries?" + url.Values{"cursor": {cursor(d)}, "per_page": {"100"}}.Encode()
	}
	h.putProgress(map[string]any{"at": now.Add(-time.Minute), "owed": []map[string]any{
		{"next": link(a[149]), "bound": now.Add(-2*time.Hour - 20*time.Minute)},
		{"next": link(b[149]), "bound": now.Add(-3*time.Hour - 30*time.Minute)},
		{"next": link(c[149]), "bound": now.Add(-4*time.Hour - 30*time.Minute)},
	}})

	before := h.webhook.Listings()
	report := runSweep(t, h.sweeper())
	got := h.webhook.ListingCursors()[before:]
	want := []string{"", cursor(a[149]), cursor(c[149])}
	t.Logf("THREE-STRETCHES listings %d at cursors %q; A49=%s B99=%s", len(got), got, cursor(a[49]), cursor(b[99]))
	if !slices.Equal(got, want) || report.ListingRequests != len(want) {
		t.Fatalf("the resumed sweep sent %d listings (report %d) at cursors %q, want exactly %d at %q: the head, the first stretch's page down to its own bound 2h20m ago, and the last stretch's page",
			len(got), report.ListingRequests, got, len(want), want)
	}
}

// cursor is GitHub's cursor of the listing page that starts at d.
func cursor(d githubtest.Delivery) string { return "v1_" + strconv.FormatInt(d.ID, 10) }
