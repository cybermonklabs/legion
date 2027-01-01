//go:build testhooks

package delivery

import (
	"testing"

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
