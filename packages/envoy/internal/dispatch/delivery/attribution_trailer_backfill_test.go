package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// TestTheBackfillReadsTheTrailersOfAStoredRowThatHasNone: a delivery row stored before
// 20261128154633 added the trailer keys, or by the release before this one while both run, holds
// null in both trailer columns, which the batch reads as no trailer, while its four other inputs
// are stored. A backfill that took only a row whose inputs are all unread passed it over for good,
// so the row stayed credited to the issue its body only mentions, while its head row, read again
// under rule 10, was credited to the issue its trailer names: two rows of one pull request
// disagreeing for good. The backfill reads such a row from GitHub once more and stores its trailer
// keys, and the batch then credits it as the head row is credited.
func TestTheBackfillReadsTheTrailersOfAStoredRowThatHasNone(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number = 501
	pull := firstSourcePull{
		title: "feat: the work", body: "Keeps the " + issues.bystander + " rows.\n\nDispatch: " + issues.own,
		branch: "topic", commits: []string{"Do the work"}, merged: true,
	}
	inputs := unrenamed().attributionInputsFrom(attributionFacts{
		Repo: "acme/gadgets", URL: firstSourceURL(number), Title: pull.title, Body: pull.body, HeadRef: pull.branch,
		CommitMessages: pull.commits,
	})
	merged := time.Date(2026, 11, 28, 12, 57, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/gadgets", Number: number, Title: pull.title, URL: firstSourceURL(number),
		Author: "octocat", CreatedAt: &merged, MergedAt: &merged, Attribution: &inputs,
	}); err != nil {
		t.Fatalf("store #%d: %v", number, err)
	}
	if _, err := pool.Exec(ctx, `
		update delivery_pull_requests set attribution_body_trailer_keys = null, attribution_commit_trailer_keys = null
		where repo = 'acme/gadgets' and number = $1`, number); err != nil {
		t.Fatalf("store #%d as a row with no trailer keys: %v", number, err)
	}
	if _, err := unrenamed().AttributePullRequests(ctx, pool, AttributionResolveBatch); err != nil {
		t.Fatalf("attribute the stored rows: %v", err)
	}
	if got := storedIssueKey(t, ctx, pool, "acme/gadgets", number); got != issues.bystander {
		t.Fatalf("#%d with no trailer keys is credited to %q, want %s, the issue its body mentions first", number, got, issues.bystander)
	}

	fake := newFakeGitHub(t)
	serveFirstSourcePull(t, fake, number, &pull)
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), unrenamed())
	if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
		t.Fatalf("read the unread attribution inputs: %v", err)
	}
	if _, err := unrenamed().AttributePullRequests(ctx, pool, AttributionResolveBatch); err != nil {
		t.Fatalf("attribute the stored rows again: %v", err)
	}
	var trailers []string
	if err := pool.QueryRow(ctx, `select attribution_body_trailer_keys from delivery_pull_requests where repo = 'acme/gadgets' and number = $1`,
		number).Scan(&trailers); err != nil {
		t.Fatalf("read #%d's trailer keys: %v", number, err)
	}
	if got := storedIssueKey(t, ctx, pool, "acme/gadgets", number); got != issues.own || len(trailers) != 1 || trailers[0] != issues.own {
		t.Fatalf("after the backfill #%d is credited to %q with body trailer keys %v, want %s from %v: the backfill reads a row that has no trailer keys",
			number, got, trailers, issues.own, []string{issues.own})
	}
}
