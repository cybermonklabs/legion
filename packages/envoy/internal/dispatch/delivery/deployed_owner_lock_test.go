package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The deploy recorder waits for its issue's owner lock before its transaction begins
// (recordDeployedEvent), so when another writer of the issue holds that lock the pass queues
// behind it in session-level tries of store.SessionLockTry, each an implicit transaction of its
// own, and holds no transaction open for the wait.
//
// Neither the pass's transaction id nor TestXidWindowDeployedEventRecorded tells that apart from a
// pass that begins first and then waits inside its transaction: a transaction-level advisory lock
// assigns no transaction id, so such a waiter holds none, and with nobody holding the lock both
// run the same statements inside their window. Only holding the lock past several tries and
// sampling how old the waiter's transaction is does (storetest.HoldPastTries): a wait inside the
// transaction grows for the holder's whole hold. The recorder runs on a connection of its own,
// and the test watches that backend alone, so another backend queued on the lock answers for
// nothing.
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
