package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestTheBackfillReadsTheTrailersOfAStoredRowThatHasNone(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number = 501
	pull := firstSourcePull{
		title: "feat: the work", body: "Keeps the " + issues.bystander + " rows.\n\nDispatch: " + issues.own,
		branch: "topic", commits: []string{"Do the work"}, merged: true,
	}
	storeFirstSourceDelivery(t, ctx, pool, number, pull, nil)
	checked := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, withTestHeadIDs(PullRequestHead{
		Repo: "acme/gadgets", Number: number, HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main",
		State: "merged", AttributionSource: string(sourceNone), AttributionComplete: true,
		URL: firstSourceURL(number), CheckedAt: &checked, MergeCommitSHA: firstSourceMerge(number),
	})); err != nil {
		t.Fatalf("seed #%d's merged head: %v", number, err)
	}
	eraseFirstSourceTrailerKeys(t, ctx, pool, number)
	if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil {
		t.Fatalf("attribute the stored rows: %v", err)
	}
	if got := storedIssueKey(t, ctx, pool, "acme/gadgets", number); got != "none" {
		t.Fatalf("#%d with no trailer keys is credited to %q, want none, as it was stored, until its read", number, got)
	}

	fake := newFakeGitHub(t)
	serveFirstSourcePull(t, fake, number, &pull)
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
	if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
		t.Fatalf("read the unread attribution inputs: %v", err)
	}
	if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil {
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
