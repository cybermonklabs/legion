package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAHeadWriteBeginsAnewWhenItsMergeFreesAnotherIssueWhileItWaits(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDefaultBranch(t, ctx, pool)
	issue, dependent := seedHeadIssue(t, ctx, pool, 2821), seedHeadIssue(t, ctx, pool, 2822)
	head := attributedHeadRow(2821, &issue, sourceBranch)
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatal(err)
	}
	head.State, head.MergeCommitSHA = "merged", finalizedMerge
	before := issueWindowEvents(t, pool)
	requireWriteBeginsAnew(t, pool, issue, func() { blockIssue(t, pool, dependent, issue) }, func(writer *store.Pool) error {
		return UpsertPullRequestHead(withDeliveryID(ctx, "finalization-new-owner"), writer, events.NewBroker(), head)
	})
	requireIssueWindowEvents(t, pool, before,
		model.Event{IssueKey: &issue, Type: FinalizedEventType, Actor: FinalizedEventActor, Payload: PullRequestFinalizedEventPayload{Repository: head.Repo, Number: head.Number, Head: head.HeadSHA, Merge: finalizedMerge, State: "merged", Base: "main", Protected: true}},
		model.Event{IssueKey: &dependent, Type: model.IssueEligibilityChangedEventType, Actor: FinalizedEventActor, Payload: model.IssueEligibilityChangedEventPayload{Key: dependent, IssueEligibility: model.NewIssueEligibility([]string{issue})}})
	var claims int
	if err := pool.QueryRow(ctx, `select count(*) from applied_deliveries where delivery_id = 'finalization-new-owner' and effect = $1`, effectPullRequestHead).Scan(&claims); err != nil || claims != 1 {
		t.Fatalf("the restarted head write left %d head claims, %v; want one", claims, err)
	}
}
