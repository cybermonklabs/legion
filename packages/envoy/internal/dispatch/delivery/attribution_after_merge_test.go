package delivery

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// TestAnEditAfterTheMergeMovesTheDeliveryRowWithTheHeadRow: GitHub lets a merged pull request's
// title and body be edited, and sends an `edited` envelope for it. The envelope re-attributes the
// head row (recordPullRequestHead), but a delivery row's inputs were read from GitHub once, at the
// merge, and nothing read them again, so the batch went on crediting the delivery row from the body
// as it was: two rows of one pull request disagreeing for good. The envelope now sets the delivery
// row's inputs unread, and the backfill reads them again from GitHub.
func TestAnEditAfterTheMergeMovesTheDeliveryRowWithTheHeadRow(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number = 502
	pull := firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + issues.bystander, branch: "topic",
		commits: []string{"Do the work"}, merged: true,
	}
	fake := newFakeGitHub(t)
	serveFirstSourcePull(t, fake, number, &pull)
	client := fake.newTestClient()

	// The merge as Dispatch stores it: the head row read from GitHub, and the delivery row completed
	// from the same answer, both credited to the issue the body's trailer names.
	if err := unrenamed().RefreshPullRequestHead(ctx, pool, client, nil, "acme/gadgets", number, time.Now()); err != nil {
		t.Fatalf("read #%d: %v", number, err)
	}
	inputs := unrenamed().attributionInputsFrom(attributionFacts{
		Repo: "acme/gadgets", URL: firstSourceURL(number), Title: pull.title, Body: pull.body, HeadRef: pull.branch,
		CommitMessages: pull.commits,
	})
	merged := time.Date(2026, 11, 28, 12, 57, 0, 0, time.UTC)
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/gadgets", Number: number, Title: pull.title, URL: firstSourceURL(number), Author: "octocat",
		CreatedAt: &merged, MergedAt: &merged, IssueKey: &issues.bystander, Attribution: &inputs,
	}); err != nil {
		t.Fatalf("store #%d: %v", number, err)
	}

	// The edit after the merge, as the listener's normalizer delivers it.
	pull.body, pull.updated = "Dispatch: "+issues.own, "2026-11-28T13:30:00Z"
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, unrenamed())
	if _, err := intake.handlePullRequestEnvelope(ctx, nil, firstSourceEnvelope(t, number, "edited", pull)); err != nil {
		t.Fatalf("handle the edited envelope of #%d: %v", number, err)
	}

	reconcile := NewReconcile(pool, client, events.NewBroker(), unrenamed())
	if err := reconcile.reconcileAttributionInputs(ctx); err != nil {
		t.Fatalf("read the unread attribution inputs: %v", err)
	}
	if _, err := unrenamed().AttributePullRequests(ctx, pool, AttributionResolveBatch); err != nil {
		t.Fatalf("attribute the stored rows: %v", err)
	}
	head := creditedTo(readHead(t, ctx, pool, "acme/gadgets", number).IssueKey)
	if delivery := storedIssueKey(t, ctx, pool, "acme/gadgets", number); head != issues.own || delivery != issues.own {
		t.Fatalf("after the edit and a pass #%d's head row is credited to %q and its delivery row to %q, want both %s, the issue the edited trailer names",
			number, head, delivery, issues.own)
	}
}
