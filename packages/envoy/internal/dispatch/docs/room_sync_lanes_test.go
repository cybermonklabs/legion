package docs

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnIssueCloseReachesTheRoomsWhileAnotherRoomSyncLaneHoldsAConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	task, server := newTestServiceInstance(t, database)
	seedServiceText(t, task, artifactID, "before")
	waitForLandedAppends(t, task, artifactID)
	runRoomSync(t, newRoomSync(task))
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")

	task.catchUps.mu.Lock()
	lane := task.catchUps.lane
	task.catchUps.mu.Unlock()
	if lane == nil {
		t.Fatal("room sync gave the catch-up no lane")
	}
	holding := make(chan struct{})
	release := make(chan struct{})
	released := false
	releaseOnce := func() {
		if !released {
			released = true
			close(release)
		}
	}
	testcleanup.Add(t, releaseOnce)
	lane.push(func(ctx context.Context) {
		tx, err := task.store.Pool.Begin(ctx)
		if err != nil {
			t.Errorf("the catch-up lane's transaction: %v", err)
			close(holding)
			return
		}
		close(holding)
		<-release
		_ = tx.Rollback(context.Background())
	})
	testwait.Receive(t, "room sync's catch-up lane to run the transaction it holds", holding)

	writeIssueClosed(t, task.store, "DOC-1", true)
	requireEnds(t, alice, "closing the issue while room sync's catch-up lane held a pooled connection left alice's browser connected")
	releaseOnce()
}
