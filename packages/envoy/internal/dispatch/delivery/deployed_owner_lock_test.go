package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Only a hold past several tries tells a wait before BEGIN from one inside the transaction (storetest.HoldPastTries).
func TestTheDeployRecorderWaitsForTheIssuesOwnerLockOutsideItsTransaction(t *testing.T) {
	// Not parallel: checks storetest.HeldWaitTransactionBound over the 5.5 s HeldWaitSpan.
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 601, merged, deployedIssue)
	seedDeployRun(t, ctx, pool, 910, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
	attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())

	type outcome struct {
		written int
		err     error
	}
	recorderPool, recorderPID := oneConnectionPool(t, pool)
	held := storetest.HeldOwner(store.IssueOwner(deployedIssue), store.OwnerHoldStatement)
	pass, samples := storetest.HoldPastTries(t, &store.Store{Pool: pool}, recorderPID, held, func() outcome {
		written, err := RecordDeployedEvents(context.Background(), recorderPool, settings, events.NewBroker())
		return outcome{written, err}
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if pass.err != nil || pass.written != 1 {
		t.Fatalf("the pass once the lock was released wrote %d issue.deployed events (err %v), want 1", pass.written, pass.err)
	}
	requireDeployedEvent(t, ctx, pool, deployedIssue, "acme/widgets", 601, 910, "2024-01-01T02:10:00Z")
	if deployedEventAt(t, ctx, pool, "acme/widgets", 601) == nil {
		t.Fatal("the pull request's deployed_event_at is null after the pass wrote its event")
	}
}
