package delivery

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	holder := holdIssueOwnerLock(t, ctx, pool, issue)
	recorder := &storetest.StatementRecorder{}
	writer := storetest.Traced(t, pool, recorder, nil)
	writer, pid := oneConnectionPool(t, writer)
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- UpsertPullRequestHead(withDeliveryID(ctx, "finalization-new-owner"), writer, events.NewBroker(), head)
	}()
	defer func() {
		_ = holder.Rollback(ctx)
		testwait.Receive(t, "the restarted head writer to stop before its pool closes", finished)
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
		t.Fatalf("the head write answered before waiting on its issue: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, dependent, issue); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the restarted head write", done); err != nil {
		t.Fatal(err)
	}
	begins := 0
	for _, statement := range recorder.Statements() {
		if strings.HasPrefix(statement, "begin") {
			begins++
		}
	}
	if begins != 2 {
		t.Fatalf("head write began %d transactions, want a rollback followed by one new transaction", begins)
	}
	requireIssueWindowEvents(t, pool, before,
		model.Event{IssueKey: &issue, Type: FinalizedEventType, Actor: FinalizedEventActor, Payload: PullRequestFinalizedEventPayload{Repository: head.Repo, Number: head.Number, Head: head.HeadSHA, Merge: finalizedMerge, State: "merged", Base: "main", Protected: true}},
		model.Event{IssueKey: &dependent, Type: model.IssueEligibilityChangedEventType, Actor: FinalizedEventActor, Payload: model.IssueEligibilityChangedEventPayload{Key: dependent, IssueEligibility: model.NewIssueEligibility([]string{issue})}})
	var claims int
	if err := pool.QueryRow(ctx, `select count(*) from applied_deliveries where delivery_id = 'finalization-new-owner' and effect = $1`, effectPullRequestHead).Scan(&claims); err != nil || claims != 1 {
		t.Fatalf("the restarted head write left %d head claims, %v; want one", claims, err)
	}
}
