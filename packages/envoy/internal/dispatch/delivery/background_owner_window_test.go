//go:build testhooks

package delivery

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAMoveOfAPullRequestHeadWaitsForEachBusyIssueBeforeItChangesARow(t *testing.T) {
	t.Parallel()
	for index, name := range []string{"the issue that it leaves", "the issue that it reaches"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			left, reached := seedHeadIssue(t, ctx, pool, 101), seedHeadIssue(t, ctx, pool, 102)
			broker := events.NewBroker()
			if err := UpsertPullRequestHead(ctx, pool, broker, attributedHeadRow(201, &left, sourceTitleBody)); err != nil {
				t.Fatalf("store the head attributed to %s: %v", left, err)
			}
			busy := []string{left, reached}[index]

			requireNoChangedRowInTheWait(t, pool, holdIssueOwnerLock(t, ctx, pool, busy), "the move of the head", func(writer *store.Pool) error {
				return UpsertPullRequestHead(ctx, writer, broker, attributedHeadRow(201, &reached, sourceBranch))
			})

			if from, to := len(attributionEvents(t, ctx, pool, left)), len(attributionEvents(t, ctx, pool, reached)); from != 2 || to != 1 {
				t.Errorf("%s holds %d attribution events and %s holds %d, want 2 (the first credit and the move) and 1", left, from, reached, to)
			}
		})
	}
}

func TestADeployFanOutWaitsForABusyIssueBeforeItLocksOrChangesARow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	busy, free := seedLiveCheck(t, ctx, pool, 1101, ""), seedLiveCheck(t, ctx, pool, 1102, "")
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}

	requireNoChangedRowInTheWait(t, pool, holdIssueOwnerLock(t, ctx, pool, busy), "the fan-out", func(writer *store.Pool) error {
		_, err := FanOutDeploys(ctx, writer, events.NewBroker())
		return err
	})

	if got := deployEventsOf(t, ctx, pool); got[busy] != 1 || got[free] != 1 {
		t.Errorf("the deploy's events are %v, want one on %s and one on %s", got, busy, free)
	}
}
