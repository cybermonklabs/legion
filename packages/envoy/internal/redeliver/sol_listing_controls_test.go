package redeliver_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
)

func TestScheduledListingDiscoversTimeoutWithoutHTTPResponse(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-no-http-response", 0, time.Minute)
	h.webhook.SetRateBudget(100)

	report, _, posts := sweepListingControl(t, h, h.sweeper(), 0)
	if len(posts) != 1 {
		t.Fatalf("timeout discovery sent %d redelivery POSTs, want 1", len(posts))
	}
	if posts[0] != failed.ID || outcome(report, failed.GUID) != redeliver.Redelivered {
		t.Fatalf("timeout discovery sent POSTs for %v and decided %q, want one redelivery of %d", posts, outcome(report, failed.GUID), failed.ID)
	}
}

func TestScheduledListingSkipsFailureWithNewerSuccessfulRedelivery(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-already-successful", http.StatusInternalServerError, time.Minute)
	recordListingControlSuccess(t, h, failed, h.clock.Now().Add(-time.Second))
	h.webhook.SetRateBudget(100)

	report, _, posts := sweepListingControl(t, h, h.sweeper(), 0)
	if len(posts) != 0 {
		t.Fatalf("same-page success sent %d redelivery POSTs, want 0", len(posts))
	}
	if got := outcome(report, failed.GUID); got != redeliver.Delivered {
		t.Fatalf("same-page success decided %q, want %q", got, redeliver.Delivered)
	}
}

func TestScheduledListingStopsAtOrdinaryBoundAfterFindingOlderRequestsAnswer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	seedListingControlCursor(t, h, now.Add(-time.Minute))
	failed := h.fail("guid-older-ready", http.StatusInternalServerError, 15*time.Minute)
	for i := range 100 {
		h.fail(fmt.Sprintf("guid-ok-filler-%03d", i), http.StatusOK, 4*time.Minute)
	}
	recordListingControlSuccess(t, h, failed, now.Add(-2*time.Minute))
	requested, due := now.Add(-5*time.Minute), now.Add(-time.Minute)
	seedListingControlRecord(t, h, failed, due, map[string]any{
		"attempts": 2, "awaiting": requested, "last_attempt_at": requested, "next_attempt_at": due,
	})

	sweeper := h.sweeper()
	sweeper.EventWait = 2 * redeliver.Interval
	h.webhook.SetRateBudget(100)
	report, cursors, posts := sweepListingControl(t, h, sweeper, 0)
	if got := outcome(report, failed.GUID); got != redeliver.Delivered || len(posts) != 0 {
		t.Fatalf("first-page answer decided %q after %d redelivery POSTs, want delivered and 0 POSTs", got, len(posts))
	}
	if len(cursors) != 1 {
		t.Fatalf("first-page answer took %d listing GETs, want 1", len(cursors))
	}
}

func TestScheduledListingKeepsCompletedOlderCursorWhileLiveClaimBlocksHead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	headAt := now.Add(-time.Minute)
	seedListingControlCursor(t, h, headAt)
	claimed := h.fail("guid-live-head-claim", http.StatusUnprocessableEntity, 20*time.Minute)
	seedListingControlRecord(t, h, claimed, now.Add(claimDeadline), map[string]any{
		"in_flight": true, "claimed_at": now,
	})
	owed := h.fail("guid-closed-in-owed-page", http.StatusInternalServerError, 10*time.Minute)
	putListingControlState(t, h, redeliver.RecordKey("", owed.GUID), map[string]any{"delivered": true})
	for i := range 99 {
		h.fail(fmt.Sprintf("guid-between-head-and-owed-%03d", i), http.StatusInternalServerError, 5*time.Minute)
	}
	h.fail(claimed.GUID, http.StatusInternalServerError, time.Second)

	page, err := h.client.DeliveryPage(t.Context(), "", "")
	if err != nil {
		t.Fatalf("get first listing page to seed a continuation: %v", err)
	}
	link, err := url.Parse(page.Next)
	if err != nil {
		t.Fatalf("parse continuation link %q: %v", page.Next, err)
	}
	owedCursor := link.Query().Get("cursor")
	if want := fmt.Sprintf("v1_%d", owed.ID); owedCursor != want {
		t.Fatalf("fixture continuation cursor %q, want %q", owedCursor, want)
	}
	putListingControlState(t, h, "listing", map[string]any{
		"at": headAt, "owed": []map[string]any{{"next": page.Next, "bound": now.Add(-15 * time.Minute)}},
	})

	h.webhook.SetRateBudget(100)
	first, cursors, posts := sweepListingControl(t, h, h.sweeper(), 0)
	if first.Complete || outcome(first, claimed.GUID) != redeliver.ClaimedElsewhere {
		t.Fatalf("the first sweep is complete=%t and decided the head %q, want incomplete with a live claim", first.Complete, outcome(first, claimed.GUID))
	}
	if !slices.Equal(cursors, []string{"", owedCursor}) || outcome(first, owed.GUID) != redeliver.Closed || len(posts) != 0 {
		t.Fatalf("the first sweep used cursors %q, decided the older delivery %q and sent %d redelivery POSTs, want one head and one completed continuation GET with 0 POSTs", cursors, outcome(first, owed.GUID), len(posts))
	}

	h.clock.Advance(time.Second)
	h.webhook.SetRateBudget(100)
	second, cursors, posts := sweepListingControl(t, h, h.sweeper(), 0)
	continuationReads := 0
	for _, cursor := range cursors {
		if cursor == owedCursor {
			continuationReads++
		}
	}
	if continuationReads != 0 {
		t.Fatalf("completed older cursor got %d continuation GETs in the next sweep, want 0", continuationReads)
	}
	if !slices.Equal(cursors, []string{""}) || second.Complete || outcome(second, claimed.GUID) != redeliver.ClaimedElsewhere || len(posts) != 0 {
		t.Fatalf("the next sweep used cursors %q, is complete=%t, decided the head %q and sent %d redelivery POSTs, want only the unfinished head GET and 0 POSTs", cursors, second.Complete, outcome(second, claimed.GUID), len(posts))
	}
}

func TestScheduledListingSendsIndexedRetryWithTwentyNinePercentRemaining(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	seedListingControlCursor(t, h, now.Add(-time.Minute))
	retry := h.fail("guid-indexed-retry-near-expiry", http.StatusInternalServerError, 71*time.Hour+40*time.Minute)
	due := now.Add(-10 * time.Second)
	seedListingControlRecord(t, h, retry, due, map[string]any{
		"refusals": 1, "seen": retry.ID, "last_attempt_at": now.Add(-2 * time.Minute), "next_attempt_at": due,
	})
	h.webhook.SetRateBudget(100)
	const alreadyCharged = 70
	var previous githubapp.RateHeaders
	ctx := githubapp.WithRequestObserver(t.Context(), func(answer githubapp.RequestAnswer) { previous = answer.Rate })
	for range alreadyCharged {
		if _, err := h.client.DeliveryPage(ctx, "", ""); err != nil {
			t.Fatalf("spend the other callers' share of the App budget: %v", err)
		}
	}
	expires := retry.DeliveredAt.Add(72 * time.Hour)
	if previous.Limit != 100 || previous.Remaining != 30 || !previous.HasReset || !time.Unix(previous.Reset, 0).After(expires) {
		t.Fatalf("the fake GitHub App budget before the sweep is %+v, want 30/100 and a reset after the delivery expires", previous)
	}

	report, cursors, posts := sweepListingControl(t, h, h.sweeper(), alreadyCharged)
	if report.IndexEntries != 1 || report.Listed != 0 || len(cursors) != 1 {
		t.Fatalf("retry fixture read %d index entries, %d failures in the listing and %d listing GETs, want 1 index entry, 0 listed failures and 1 listing GET", report.IndexEntries, report.Listed, len(cursors))
	}
	if len(posts) != 1 {
		t.Fatalf("indexed retry at 29/100 sent %d redelivery POSTs, want 1", len(posts))
	}
	if posts[0] != retry.ID || outcome(report, retry.GUID) != redeliver.Redelivered || report.BudgetStop {
		t.Fatalf("indexed retry at 29/100 sent POSTs for %v, decided %q and stopped for budget=%t, want one redelivery of %d", posts, outcome(report, retry.GUID), report.BudgetStop, retry.ID)
	}
}

func sweepListingControl(t *testing.T, h *harness, sweeper *redeliver.Sweeper, alreadyCharged int64) (redeliver.Report, []string, []int64) {
	t.Helper()
	listed, written := h.webhook.Listings(), len(h.requests())
	report, err := sweeper.Sweep(t.Context())
	if err != nil {
		t.Fatalf("scheduled sweep: %v", err)
	}
	cursors, posts := h.webhook.ListingCursors()[listed:], h.requests()[written:]
	total := len(cursors) + len(posts)
	charged := report.AppRate.Used - alreadyCharged
	t.Logf("listing control GitHub requests: charged=%d total=%d listings=%d writes=%d", charged, total, len(cursors), len(posts))
	if total == 0 || !report.AppRate.HasUsed || charged != int64(total) || report.AppCalls != total {
		t.Fatalf("GitHub request accounting got %d charged, %d received and %d observed requests from the sweep", charged, total, report.AppCalls)
	}
	return report, cursors, posts
}

func recordListingControlSuccess(t *testing.T, h *harness, failed githubtest.Delivery, at time.Time) {
	t.Helper()
	h.webhook.SetClock(func() time.Time { return at })
	defer h.webhook.SetClock(h.clock.Now)
	if err := h.client.Redeliver(t.Context(), failed.ID); err != nil {
		t.Fatalf("seed the successful redelivery of %d: %v", failed.ID, err)
	}
}

func seedListingControlCursor(t *testing.T, h *harness, at time.Time) {
	t.Helper()
	putListingControlState(t, h, "cursor", map[string]any{"at": at, "indexed": true})
	putListingControlState(t, h, "index", map[string]any{"at": at})
}

func seedListingControlRecord(t *testing.T, h *harness, attempt githubtest.Delivery, indexedAt time.Time, fields map[string]any) {
	t.Helper()
	entry := redeliver.PendingKey(indexedAt, attempt.GUID)
	fields["delivery"], fields["first_delivered_at"], fields["pending"] = attempt, attempt.DeliveredAt, entry
	if _, err := h.state.Put(entry, nil); err != nil {
		t.Fatalf("seed index entry %s: %v", entry, err)
	}
	putListingControlState(t, h, redeliver.RecordKey("", attempt.GUID), fields)
}

func putListingControlState(t *testing.T, h *harness, key string, fields map[string]any) {
	t.Helper()
	value, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode fixture record %s: %v", key, err)
	}
	if _, err := h.state.Put(key, value); err != nil {
		t.Fatalf("seed fixture record %s: %v", key, err)
	}
}
