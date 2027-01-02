//go:build testhooks

package delivery

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAHeadWriteThatWaitedMovesTheHeadFromTheIssueThatItHasThen: another write changes the issue of a stored
// head while a head write waits for the issue that it moves the head to. The head write begins again, so it
// records the move from the issue that it finds then, and none from the one that it found first.
func TestAHeadWriteThatWaitedMovesTheHeadFromTheIssueThatItHasThen(t *testing.T) {
	t.Parallel()
	const number = 164
	pool, ctx := deliveryTestPool(t)
	from, to, other := seedHeadIssue(t, ctx, pool, 66), seedGadgetsIssue(t, ctx, pool, 67), seedHeadIssue(t, ctx, pool, 68)
	if err := UpsertPullRequestHead(ctx, pool, nil, crossingHead(deliveryRepo, number, from, formerH0, formerHeadsAt(0))); err != nil {
		t.Fatalf("seed the head: %v", err)
	}
	holder := holdIssueOwnerLock(t, ctx, pool, to)
	moved := make(chan error, 1)
	go func() {
		moved <- UpsertPullRequestHead(ctx, pool, events.NewBroker(), crossingHead(deliveryRepo, number, to, formerH1, formerHeadsAt(20)))
	}()
	if err, ended := storetest.AwaitWriterInMemory(t, &store.Store{Pool: pool}, "the head write", moved); ended {
		t.Fatalf("the head moved (%v) while %s's owner lock was held", err, to)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`, deliveryRepo, number, other); err != nil {
		t.Fatalf("change the head's issue behind the write: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release %s's owner lock: %v", to, err)
	}
	if err := testwait.Receive(t, "the head write to end", moved); err != nil {
		t.Fatalf("the head write: %v", err)
	}
	if got := readHead(t, ctx, pool, deliveryRepo, number); got.HeadSHA != formerH1 || creditedTo(got.IssueKey) != to {
		t.Errorf("the head is at %.4s credited to %q, want %.4s and %s", got.HeadSHA, creditedTo(got.IssueKey), formerH1, to)
	}
	for issue, want := range map[string]int{from: 0, other: 1, to: 1} {
		var moves int
		if err := pool.QueryRow(ctx, `select count(*) from events where type = $1 and issue_key = $2`,
			model.IssuePullRequestAttributionChanged.Type(), issue).Scan(&moves); err != nil || moves != want {
			t.Errorf("%s has %d attribution events (%v), want %d", issue, moves, err, want)
		}
	}
}

// TestAPassThatCreditsAHeadWaitsForItsRowHoldingNothing: the pass over the stored pull requests gives a head the
// issue of its pull request while another transaction holds the head's row. It waits in memory with no transaction
// open, because a wait in the database would count against the time that it may hold its locks.
func TestAPassThatCreditsAHeadWaitsForItsRowHoldingNothing(t *testing.T) {
	t.Parallel()
	const repo, number = "acme/widgets", 723
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 72)
	merged := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	title, url := issue+": the work", fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: repo, Number: number, PullRepositoryID: testRepositoryID(repo), PullRequestID: testPullRequestID(repo, number),
		HeadSHA: fmt.Sprintf("%040x", number), HeadRef: "legion/work", BaseRef: "main", State: "merged",
		AttributionSource: string(sourceNone), AttributionComplete: true, Title: title, URL: url,
		EventAt: &merged, CheckedAt: &merged, MergeCommitSHA: fmt.Sprintf("%040x", 1000+number), MergedAt: &merged,
	}); err != nil {
		t.Fatalf("seed the head: %v", err)
	}
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: repo, Number: number, Title: title, URL: url, Author: "octocat", CreatedAt: &merged, MergedAt: &merged, IssueKey: &issue,
		Attribution: ownHead(repo, AttributionInputs{TitleKeys: []string{issue}, TitleOnlyKeys: []string{issue}}),
	}); err != nil {
		t.Fatalf("seed the pull request: %v", err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `select from pull_request_heads where repo = $1 and number = $2 for no key update`, repo, number); err != nil {
		t.Fatalf("hold the head's row: %v", err)
	}
	passed := make(chan error, 1)
	go func() {
		_, err := NewAttributor().AttributePullRequests(ctx, pool, events.NewBroker(), AttributionResolveBatch)
		passed <- err
	}()
	if err, ended := storetest.AwaitWriterInMemory(t, &store.Store{Pool: pool}, "the pass", passed); ended {
		t.Fatalf("the pass ended (%v) while another transaction held the head's row", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the head's row: %v", err)
	}
	if err := testwait.Receive(t, "the pass to end", passed); err != nil {
		t.Fatalf("the pass: %v", err)
	}
	if got := creditedTo(readHead(t, ctx, pool, repo, number).IssueKey); got != issue {
		t.Errorf("the head is credited to %q after the pass, want %s", got, issue)
	}
}
