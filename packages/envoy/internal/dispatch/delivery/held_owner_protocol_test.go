package delivery

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

// heldDeliveryRun is a delivery write ready to run whose transaction takes an owner lock first: its
// database, that owner, the one table it writes under the owner once it holds it where it writes
// another before (storetest.HeldWaitLock.Writing; empty for any), the write run once (an error where
// it wrote other than what it must), and whether what it writes is in the database.
type heldDeliveryRun struct {
	database *store.Store
	owner    store.Owner
	writes   string
	run      func(context.Context) error
	wrote    func(*testing.T) bool
}

// requireHeldDeliveryRunOutside readies a write (ready) and holds its owner's lock in another
// session for storetest.HeldWaitSpan once the write's backend queues behind it. It requires the
// wait to be on the hold's statement with no transaction older than
// storetest.HeldWaitTransactionBound, the wait and the write after the release in different
// virtualtransactions, and the write, let in by the release, to land. The write runs under a
// tracked context, as its entry point's does.
func requireHeldDeliveryRunOutside(t *testing.T, ready func(*testing.T) heldDeliveryRun) {
	t.Helper()
	write := ready(t)
	lock := storetest.HeldOwner(write.owner, store.OwnerHoldStatement)
	if write.writes != "" {
		lock = lock.Writing(write.writes)
	}
	got, samples := storetest.HoldPastTries(t, write.database, 0, lock, func() error {
		return write.run(poolguard.WithTransactionTracking(context.Background()))
	})
	samples.RequireOutside(t, lock.Statement)
	if got != nil {
		t.Fatalf("the write after the hold: %v", got)
	}
	if !write.wrote(t) {
		t.Fatal("the write answered nil but what it writes is not in the database")
	}
}
