package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

// heldDocumentRun is a pass of the document service ready to run, whose transactions take an owner
// lock first: its database, that owner, the pass run once (an error where it wrote other than what
// it must), and whether what it writes is in the database (nil where no read tells).
type heldDocumentRun struct {
	database *store.Store
	owner    store.Owner
	run      func(context.Context) error
	wrote    func(*testing.T) bool
}

// requireHeldDocumentRunOutside readies a pass (ready) and holds its owner's lock in another
// session for span once the pass's backend queues behind it. It requires the wait to be on the
// hold's statement with no transaction older than storetest.HeldWaitTransactionBound, the wait and
// the pass's write after the release in different virtualtransactions, and the pass, let in by the
// release, to write. The pass runs under a tracked context, as its entry point's does.
func requireHeldDocumentRunOutside(t *testing.T, span time.Duration, ready func(*testing.T) heldDocumentRun) {
	t.Helper()
	pass := ready(t)
	lock := storetest.HeldOwner(pass.owner, store.OwnerHoldStatement)
	got, samples := storetest.HoldPastTriesFor(t, pass.database, 0, span, lock, func() error {
		return pass.run(poolguard.WithTransactionTracking(context.Background()))
	})
	samples.RequireOutside(t, lock.Statement)
	if got != nil {
		t.Fatalf("the pass after the hold: %v", got)
	}
	if pass.wrote != nil && !pass.wrote(t) {
		t.Fatal("the pass answered nil but what it writes is not in the database")
	}
}
