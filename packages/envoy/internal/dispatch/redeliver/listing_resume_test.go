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
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// failSpread records 1,000 attempts over the three minutes before now, oldest first, the slots of
// failed failing and the rest OK, and returns the failed ones newest first, the order the listing
// reaches them. GitHub lists the newest 100 on page 1, so slot s falls on page (999-s)/100+1.
func (h *harness) failSpread(failed ...int) []githubtest.Delivery {
	now := h.clock.Now()
	gap := 3 * time.Minute / 1000
	var deliveries []githubtest.Delivery
	for slot := range 1000 {
		at := now.Add(-3*time.Minute + time.Duration(slot)*gap)
		if slices.Contains(failed, slot) {
			deliveries = append(deliveries, h.deliverAt(fmt.Sprintf("guid-failed-%d", slot), "check_run", http.StatusServiceUnavailable, at))
			continue
		}
		h.deliverAt(fmt.Sprintf("guid-ok-%d", slot), "check_run", http.StatusOK, at)
	}
	slices.Reverse(deliveries)
	return deliveries
}

// dueFromTheIndexAlone leaves a failed pull_request delivery that only the sweep's index still
// finds: GitHub refuses its redelivery until its attempt is older than the listing, and its next
// request is due now.
func (h *harness) dueFromTheIndexAlone() githubtest.Delivery {
	h.t.Helper()
	retry := h.deliverAt("guid-retry", "pull_request", http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	h.webhook.Refuse(retry.ID, http.StatusUnprocessableEntity)
	h.toTheLongestBackoff()
	h.webhook.Refuse(retry.ID, 0)
	h.clock.Advance(time.Hour)
	return retry
}

func requestsOf(requests []int64, id int64) int {
	n := 0
	for _, requested := range requests {
		if requested == id {
			n++
		}
	}
	return n
}

// A listing of successful attempts must not spend the App's budget down to its floor while a
// retry the index found is due: the retry keeps its share.
func TestADueRetryKeepsItsShareOfTheAppsBudget(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	retry := h.dueFromTheIndexAlone()
	now := h.clock.Now()
	h.deliverEvenly(28*235, "workflow_job", now.Add(-4*time.Minute), now.Add(-time.Second))
	h.webhook.SetRateBudget(50)
	before := requestsOf(h.requests(), retry.ID)
	runningSweep(h.sweeper())
	if got := requestsOf(h.requests(), retry.ID) - before; got != 1 {
		t.Fatalf("the sweep that listed down to the budget's floor sent %d requests for the due retry, want 1:\n%s", got, h.logs)
	}
}

// A listing page GitHub fails leaves the listing owed, and the sweep still asks for the retry the
// index found due.
func TestADueRetryIsRequestedWhenALaterListingPageFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	retry := h.dueFromTheIndexAlone()
	now := h.clock.Now()
	h.deliverEvenly(300, "workflow_job", now.Add(-4*time.Minute), now.Add(-time.Second))
	h.webhook.FailListingAfter(1, http.StatusServiceUnavailable)
	before := requestsOf(h.requests(), retry.ID)
	report, err := h.sweeper().Sweep(context.Background(), redeliver.Options{})
	if err == nil || report.Complete {
		t.Fatalf("the sweep whose second listing page failed returned %v and complete %t, want an error and an incomplete sweep", err, report.Complete)
	}
	if got := requestsOf(h.requests(), retry.ID) - before; got != 1 {
		t.Fatalf("the sweep whose second listing page failed sent %d requests for the due retry, want 1", got)
	}
}

// A delivery past GitHub's 72 hours needs no request, so the sweep decides it after the deliveries
// still worth one, even when it failed first, and still decides it once its requests are spent.
func TestAnExpiredDeliveryIsDecidedAfterTheLiveOnes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	old := h.deliverAt("guid-old", "pull_request", http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	h.webhook.Refuse(old.ID, http.StatusUnprocessableEntity)
	h.sweep(redeliver.Options{})
	h.clock.Advance(72 * time.Hour)
	h.deliverAt("guid-live", "pull_request", http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	sweeper := h.sweeper()
	sweeper.MaxRequests = 1
	report := runSweep(t, sweeper)
	position := map[string]int{}
	for i, decision := range report.Decisions {
		position[decision.GUID] = i
	}
	live, liveOK := position["guid-live"]
	expired, expiredOK := position["guid-old"]
	if !liveOK || !expiredOK || live > expired || outcome(report, "guid-old") != redeliver.Expired {
		t.Fatalf("decisions %+v: want guid-live decided before guid-old, which expired", report.Decisions)
	}
}

func ids(deliveries []githubtest.Delivery) []int64 {
	var ids []int64
	for _, delivery := range deliveries {
		ids = append(ids, delivery.ID)
	}
	return ids
}

func TestASweepRedeliversExpiringPullRequestsAndWorkflowRunsBeforeTheBulkBacklog(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	h.deliverAt("guid-expired", "pull_request", 0, now.Add(-72*time.Hour-time.Second))
	workflow := h.deliverAt("guid-workflow", "workflow_run", 0, now.Add(-72*time.Hour+time.Minute))
	pullRequest := h.deliverAt("guid-pr", "pull_request", 0, now.Add(-71*time.Hour))
	newerPR := h.deliverAt("guid-newer-pr", "pull_request", 0, now.Add(-2*time.Hour))
	for i := range 900 {
		h.deliverAt(fmt.Sprintf("guid-bulk-%03d", i), "workflow_job", 0, now.Add(-time.Hour+time.Duration(i)*time.Second))
	}
	newest := h.deliverAt("guid-newest-bulk", "check_run", 0, now.Add(-time.Minute))
	h.clock.Set(now.Add(-30 * time.Second))
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	if err := h.client.Redeliver(t.Context(), workflow.ID); err != nil {
		t.Fatalf("record a newer failed attempt of the same workflow delivery: %v", err)
	}
	log := h.webhook.Log()
	workflowRetry := log[len(log)-1]
	h.webhook.SetRedeliver(nil)
	h.clock.Set(now)

	report := h.sweep(redeliver.Options{})
	got := h.requests()[1:]
	want := []int64{workflowRetry.ID, pullRequest.ID, newerPR.ID, newest.ID}
	if len(got) != 300 || report.Count(redeliver.Redelivered) != 300 || !slices.Equal(got[:min(len(got), len(want))], want) {
		t.Fatalf("first sweep listed %d pages and sent %d requests (%d accepted) starting %v; want 300 accepted requests starting %v (oldest priority deliveries first, then other events)",
			report.ListingRequests, len(got), report.Count(redeliver.Redelivered), got[:min(len(got), len(want))], want)
	}
	if report.ListingRequests < 10 {
		t.Fatalf("first sweep listed %d pages, want at least 10 to reach the older failures", report.ListingRequests)
	}
}

func TestAPriorityDeliveryBeyondTheDiscoveryCapIsRedeliveredOnTheThirdSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	workflow := h.deliverAt("guid-old-workflow", "workflow_run", 0, now.Add(-72*time.Hour+5*time.Minute))
	pullRequest := h.deliverAt("guid-old-pr", "pull_request", 0, now.Add(-72*time.Hour+7*time.Minute))
	for i := range 200 {
		h.deliverAt(fmt.Sprintf("guid-bulk-%03d", i), "check_suite", 0, now.Add(-time.Hour+time.Duration(i)*time.Second))
	}

	for sweep := range 3 {
		s := h.sweeper()
		s.MaxDecisions = 100
		s.MaxRequests = 1
		before := len(h.requests())
		report := runSweep(t, s)
		got := h.requests()[before:]
		if sweep < 2 && (report.Complete || len(got) != 1 || got[0] == workflow.ID) {
			t.Fatalf("sweep %d: complete %t, requests %v; want one bulk request and an unfinished listing", sweep+1, report.Complete, got)
		}
		if sweep == 2 && !slices.Equal(got, []int64{workflow.ID}) {
			t.Fatalf("third sweep requested %v, want workflow %d before expiry", got, workflow.ID)
		}
		h.clock.Advance(redeliver.Interval)
	}
	h.deliverAt("guid-fresh-bulk", "check_suite", 0, h.clock.Now().Add(-time.Second))
	s := h.sweeper()
	s.MaxRequests = 1
	before := len(h.requests())
	if report := runSweep(t, s); outcome(report, pullRequest.GUID) != redeliver.Redelivered {
		t.Fatalf("fourth sweep requested %v, want queued pull request %d before expiry", h.requests()[before:], pullRequest.ID)
	}
}

func TestAFullListingHeadDoesNotStarveAnOlderWorkflowRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	old := h.deliverAt("guid-old-workflow", "workflow_run", http.StatusServiceUnavailable, now.Add(-70*time.Hour))
	for i := range 300 {
		h.deliverAt(fmt.Sprintf("guid-backlog-%04d", i), "check_suite", http.StatusServiceUnavailable, now.Add(-69*time.Hour+time.Duration(i)*time.Second))
	}
	for sweep := range 60 {
		at := h.clock.Now()
		for i := range 150 {
			h.deliverAt(fmt.Sprintf("guid-fresh-%03d-%03d", sweep, i), "check_suite", http.StatusServiceUnavailable, at.Add(-time.Minute+time.Duration(i)*100*time.Millisecond))
		}
		s := h.sweeper()
		s.MaxDecisions = 100
		s.MaxRequests = 5
		runSweep(t, s)
		if slices.Contains(h.requests(), old.ID) {
			t.Logf("sweep %d asked for the workflow_run at age %s, before GitHub's 72 hours", sweep+1, h.clock.Now().Sub(now)+70*time.Hour)
			return
		}
		h.clock.Advance(redeliver.Interval)
	}
	t.Fatalf("after 60 sweeps (%s) the 70-hour-old workflow_run was never asked for", h.clock.Now().Sub(now))
}

func TestTheOlderListingStretchKeepsItsPlaceBetweenTurns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	for i := range 400 {
		h.deliverAt(fmt.Sprintf("guid-backlog-%03d", i), "check_suite", http.StatusServiceUnavailable, start.Add(-time.Hour+time.Duration(i)*time.Second))
	}
	type stretch struct {
		Next  string    `json:"next"`
		Bound time.Time `json:"bound"`
	}
	readOwed := func() []stretch {
		t.Helper()
		entry, err := h.state.Get("listing")
		if err != nil {
			t.Fatal(err)
		}
		var progress struct {
			Owed []stretch `json:"owed"`
		}
		if err := json.Unmarshal(entry.Value(), &progress); err != nil {
			t.Fatal(err)
		}
		return progress.Owed
	}
	sweep := func() []string {
		t.Helper()
		s := h.sweeper()
		s.MaxDecisions = 100
		s.MaxRequests = 5
		before := h.webhook.Listings()
		runSweep(t, s)
		return h.webhook.ListingCursors()[before:]
	}
	addHead := func(batch int) {
		t.Helper()
		h.clock.Advance(redeliver.Interval)
		for i := range 150 {
			h.deliverAt(fmt.Sprintf("guid-head-%d-%03d", batch, i), "check_suite", http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute+time.Duration(i)*100*time.Millisecond))
		}
	}
	sweep()
	owed := readOwed()
	if len(owed) != 1 || owed[0].Next == "" {
		t.Fatalf("the first sweep left %+v, want one unfinished stretch with a page link", owed)
	}
	older := owed[0]
	addHead(1)
	if got := sweep(); !slices.Equal(got, []string{""}) {
		t.Fatalf("the first sweep with saved work read cursors %q, want only the head", got)
	}
	owed = readOwed()
	if len(owed) != 2 || owed[1] != older {
		t.Errorf("the head left %+v, want the older stretch kept at %+v", owed, older)
	}

	link, err := url.Parse(older.Next)
	if err != nil || link.Query().Get("cursor") == "" {
		t.Fatalf("parse the older stretch's page link %q: %v", older.Next, err)
	}
	addHead(2)
	if got, want := sweep(), []string{link.Query().Get("cursor")}; !slices.Equal(got, want) {
		t.Fatalf("the next sweep read cursors %q, want only the older stretch at %q", got, want)
	}
	owed = readOwed()
	if len(owed) != 2 || owed[1].Next == older.Next || !owed[1].Bound.Equal(older.Bound) {
		t.Fatalf("reading the older stretch left %+v, want its next page at the same bound %s", owed, older.Bound)
	}
	older = owed[1]

	addHead(3)
	if got := sweep(); !slices.Equal(got, []string{""}) {
		t.Fatalf("the next sweep read cursors %q, want only the head", got)
	}
	owed = readOwed()
	if len(owed) != 2 || owed[1] != older {
		t.Fatalf("the head left %+v, want the older stretch kept at %+v", owed, older)
	}
}

func TestPriorityRetryBackoffLeavesTimeBeforeGitHubExpiresTheDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		event   string
		retryAt time.Duration
		dueAt   time.Duration
	}{
		{"workflow_run", 71*time.Hour + 40*time.Minute, 71*time.Hour + 58*time.Minute},
		{"pull_request", 71*time.Hour + 59*time.Minute, 71*time.Hour + 59*time.Minute},
		{"check_suite", 71*time.Hour + 40*time.Minute, 72*time.Hour + 34*time.Minute},
	} {
		t.Run(tc.event, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			first := h.clock.Now().Add(-time.Minute)
			delivery := h.deliverAt("guid-retry", tc.event, http.StatusServiceUnavailable, first)
			h.webhook.Refuse(delivery.ID, http.StatusUnprocessableEntity)
			h.toTheLongestBackoff()
			h.clock.Set(first.Add(tc.retryAt))
			if got := outcome(h.sweep(redeliver.Options{}), delivery.GUID); got != redeliver.RequestRefused {
				t.Fatalf("retry at age %s: %q, want a refused request", tc.retryAt, got)
			}
			want := first.Add(tc.dueAt)
			if got := h.record("", delivery.GUID)["next_attempt_at"]; got != want.Format(time.RFC3339) {
				t.Fatalf("retry at age %s wrote next_attempt_at %v, want %s (age %s)", tc.retryAt, got, want.Format(time.RFC3339), tc.dueAt)
			}
			if tc.dueAt < 72*time.Hour {
				h.webhook.Refuse(delivery.ID, 0)
				h.clock.Set(want)
				report := h.sweep(redeliver.Options{})
				if got := outcome(report, delivery.GUID); got != redeliver.Redelivered || report.Listed != 0 {
					t.Fatalf("sweep at age %s listed %d failures and decided %q, want the due index to bring back the successful retry", tc.dueAt, report.Listed, got)
				}
			}
		})
	}
}

func TestAnOlderFirstSweepRequestsTheNewestAttemptOfADelivery(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	old := h.deliverAt("guid-repeat", "workflow_run", http.StatusServiceUnavailable, now.Add(-time.Hour))
	h.deliverEvenly(100, "check_suite", now.Add(-50*time.Minute), now.Add(-40*time.Minute))
	page, err := h.client.DeliveryPage(t.Context(), "")
	if err != nil || page.Next == "" {
		t.Fatalf("read a link to the older attempts: %q (%v)", page.Next, err)
	}
	progress, err := json.Marshal(map[string]any{
		"at": now.Add(-time.Minute), "older_first": true,
		"owed": []map[string]any{{"next": page.Next, "bound": now.Add(-2 * time.Hour)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.state.Put("listing", progress); err != nil {
		t.Fatal(err)
	}
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	if err := h.client.Redeliver(t.Context(), old.ID); err != nil {
		t.Fatalf("record a newer failed attempt: %v", err)
	}
	log := h.webhook.Log()
	newest := log[len(log)-1]
	h.webhook.SetRedeliver(nil)
	before := h.webhook.Listings()
	h.sweep(redeliver.Options{})
	if got := h.webhook.ListingCursors()[before:]; len(got) < 2 || got[0] == "" || got[1] != "" {
		t.Errorf("the sweep read cursors %q, want the older stretch before the head", got)
	}
	if got, want := h.requests(), []int64{old.ID, newest.ID}; !slices.Equal(got, want) {
		t.Fatalf("requests %v, want %v: the sweep should only request the newest failed attempt", got, want)
	}
}

func TestNewBulkFailuresAndDueRetriesUseTheBudgetBeforeQueuedBulkFailures(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sweep := func() redeliver.Report {
		t.Helper()
		sweeper := h.sweeper()
		sweeper.MaxRequests = 50
		report, err := sweeper.Sweep(t.Context(), redeliver.Options{})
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
	for i := range 600 {
		at := start.Add(30*time.Second + time.Duration(i)*100*time.Millisecond)
		if i%3 == 0 {
			burst = append(burst, h.deliverAt(fmt.Sprintf("guid-burst-%03d", i), "check_run", http.StatusServiceUnavailable, at).ID)
			continue
		}
		h.deliverAt(fmt.Sprintf("guid-fine-%03d", i), "check_run", http.StatusOK, at)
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

func (d diesListing) DeliveryPage(ctx context.Context, link string) (githubapp.DeliveryPage, error) {
	*d.calls++
	if *d.calls == d.at {
		*d.link = link
		runtime.Goexit()
	}
	return d.GitHub.DeliveryPage(ctx, link)
}

func TestASweepThatDiesPartWayKeepsTheFailuresItDiscovered(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep(redeliver.Options{})
	h.clock.Advance(redeliver.Interval)
	failed := h.failSpread(950, 350)

	dying := h.sweeper()
	calls, link := 0, ""
	dying.GitHub = diesListing{GitHub: h.client, at: 4, calls: &calls, link: &link}
	returned := make(chan bool, 1)
	go func() {
		finished := false
		defer func() { returned <- finished }()
		_, _ = dying.Sweep(context.Background(), redeliver.Options{})
		finished = true
	}()
	if testwait.Receive(t, "the dying sweep's goroutine to end", returned) {
		t.Fatal("the dying sweep returned: it never asked for its fourth page")
	}
	parsed, err := url.Parse(link)
	if err != nil || parsed.Query().Get("cursor") == "" {
		t.Fatalf("the dying sweep's fourth request named the page %q, want a page link with a cursor (%v)", link, err)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("the dying sweep sent %v before discovery finished, want no requests", got)
	}
	if pending := h.pendingOf(failed[0].GUID); pending == "" {
		t.Fatal("the failed delivery from the first page has no pending entry after the sweep died")
	}

	h.clock.Advance(30 * time.Second)
	before := len(h.webhook.ListingCursors())
	if report := h.sweep(redeliver.Options{}); !report.Complete || !report.Resumed {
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
			h.sweep(redeliver.Options{})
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

			report := h.sweep(redeliver.Options{})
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
		report, err := sweeper.Sweep(t.Context(), redeliver.Options{})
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
// each page made when it is asked for and kept by nothing: what a sweep holds is its own doing.
// Every sampleEvery pages it collects garbage and keeps the most heap that was still in use.
type generatedListing struct {
	newest      time.Time
	gap         time.Duration
	n           int
	pages       int
	sampleEvery int
	peak        uint64
}

func (g *generatedListing) DeliveryPage(_ context.Context, link string) (githubapp.DeliveryPage, error) {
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
// less than 16 MiB, where a million attempts held at once take well over 100 MiB.
//
//nolint:paralleltest // it reads the process's heap, which another test's allocations would raise.
func TestASweepHoldsOnePageOfAttemptsHoweverManyItLists(t *testing.T) {
	state := openState(t)
	now := time.Now().UTC().Truncate(time.Second)
	listing := &generatedListing{newest: now, gap: time.Second / 28, n: 1_000_000, sampleEvery: 500}
	sweeper := &redeliver.Sweeper{
		GitHub: listing, Logger: slog.New(slog.DiscardHandler), Clock: clocktest.New(now),
		Open: func(context.Context) (bus.KeyValue, error) { return state, nil },
	}
	listing.sample()
	start := listing.peak
	listing.peak = 0
	report, err := sweeper.Sweep(t.Context(), redeliver.Options{})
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
