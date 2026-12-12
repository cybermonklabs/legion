//go:build unix

package reconcile_test

//ci:reads packages/envoy/internal/intake/github/testdata/head-two-pages-* TestTheReconcileRepairsOpenHeadsAcrossPullListingPages proctest.GitHubCapture reads the captured answers for each head in the paginated pull listing
//ci:reads packages/envoy/internal/intake/github/testdata/head-merged-* TestTheReconcileRepairsClosedHeadsAcrossPullListingPagesAndStopsPastItsReach proctest.GitHubCapture reads the captured answers for each eligible closed head

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/reconcile"
)

func TestTheReconcileRepairsOpenHeadsAcrossPullListingPages(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.github.SetPageSize(1)
	var heads []head
	for _, number := range []string{"7702", "7700", "7701"} {
		h := head{CIHead: contracts.CIHead{Owner: "cybermonklabs", Repo: "legion", Number: number, SHA: "8aef1e2f9b9ff40615df2ab3e08c6da8276f681f"},
			runs: "head-two-pages-check-runs-page-1.txt", suites: "head-two-pages-check-suites.txt", statuses: "head-two-pages-statuses.txt"}
		w.serve(h, true)
		heads = append(heads, h)
	}
	w.github.Capture("/repositories/1146927990/commits/"+heads[0].SHA+"/check-runs", 2, "head-two-pages-check-runs-page-2.txt")
	w.reconcile = withCovered(t, w, "cybermonklabs/legion")
	w.reconcile.Pass(w.ctx)
	requirePullListingPages(t, w, []string{"open:1", "open:2", "open:3", "closed:1"})
	wantRuns := runNames(t, "head-two-pages-check-runs-page-1.txt", "head-two-pages-check-runs-page-2.txt")
	for _, h := range heads {
		w.requireRuns(h.CIHead, wantRuns)
		if pull, ok, _ := w.pulls.Pull(h.Owner, h.Repo, h.Number); !ok || !pull.Open || pull.SHA != h.SHA {
			t.Fatalf("open pull %s after the paged listing: %+v (%v)", h.Number, pull, ok)
		}
	}
	if !w.reconcile.Covers("cybermonklabs", "legion") {
		t.Fatal("the completed multi-page repair does not cover the repository")
	}
}

func TestTheReconcileRepairsClosedHeadsAcrossPullListingPagesAndStopsPastItsReach(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.github.SetPageSize(2)
	var heads []head
	for i, number := range []string{"5876", "5874", "5875", "5873", "5872"} {
		h := head{CIHead: contracts.CIHead{Owner: "cybermonklabs", Repo: "legion", Number: number, SHA: "1fd857bf3fa19f73c0aa61a2ac7b0a46a3c0294b"},
			runs: "head-merged-check-runs.txt", suites: "head-merged-check-suites.txt", statuses: "head-merged-statuses.txt"}
		w.serve(h, false)
		updated := w.clock.Now().Add(-time.Duration(i+1) * time.Hour)
		if i >= 3 {
			updated = w.clock.Now().Add(-reconcile.ClosedReach - time.Duration(i-2)*time.Hour)
		}
		n, err := strconv.ParseInt(number, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		w.github.SetListed(h.Owner, h.Repo, proctest.ListedPull{Number: n, State: "closed", SHA: h.SHA, UpdatedAt: updated, ClosedAt: updated})
		heads = append(heads, h)
	}
	w.reconcile = withCovered(t, w, "cybermonklabs/legion")
	w.reconcile.Pass(w.ctx)
	// Page two contains an eligible head followed by the first old head. It has a
	// Link to page three, but the reconcile must stop without requesting that page.
	requirePullListingPages(t, w, []string{"open:1", "closed:1", "closed:2"})
	wantRuns := runNames(t, "head-merged-check-runs.txt")
	for _, h := range heads[:3] {
		w.requireRuns(h.CIHead, wantRuns)
		if pull, ok, _ := w.pulls.Pull(h.Owner, h.Repo, h.Number); !ok || pull.Open || pull.SHA != h.SHA {
			t.Fatalf("closed pull %s after the paged listing: %+v (%v)", h.Number, pull, ok)
		}
	}
	for _, h := range heads[3:] {
		if state := w.record(h.CIHead); state != nil {
			t.Fatalf("the repair recorded the out-of-reach head %s: %+v", h.Number, state)
		}
		if pull, ok, _ := w.pulls.Pull(h.Owner, h.Repo, h.Number); ok {
			t.Fatalf("the listing retained the out-of-reach pull %s: %+v", h.Number, pull)
		}
	}
	if !w.reconcile.Covers("cybermonklabs", "legion") {
		t.Fatal("stopping at the closed reach left the repository uncovered")
	}
}

func requirePullListingPages(t *testing.T, w *world, want []string) {
	t.Helper()
	var got []string
	for _, request := range w.github.Received() {
		if request.Path != "/repos/cybermonklabs/legion/pulls" {
			continue
		}
		query, err := url.ParseQuery(request.Query)
		if err != nil {
			t.Fatal(err)
		}
		state, page := query.Get("state"), query.Get("page")
		if page == "" {
			page = "1"
		}
		if request.Method != http.MethodGet || query.Get("per_page") != "100" || (state != "open" && state != "closed") {
			t.Fatalf("unexpected pull-list request: %+v", request)
		}
		if state == "closed" && (query.Get("sort") != "updated" || query.Get("direction") != "desc") {
			t.Fatalf("the closed listing lost its updated-descending query: %+v", request)
		}
		got = append(got, state+":"+page)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("pull-list state:page queries=%v, want %v", got, want)
	}
}
