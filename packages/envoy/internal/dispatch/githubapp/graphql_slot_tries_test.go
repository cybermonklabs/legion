package githubapp

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The slot key of installation $1's lane ($2 is whether it is the bulk one) as the build before this
// one takes it. The text is copied rather than built from this build's key, so a key that takes
// another lock than the deployed build's, or waits on another statement, fails here.
const (
	graphQLSlotXactLock = `select pg_advisory_xact_lock(hashtextextended('dispatch/github/graphql:' || $1::bigint::text || ':' || $2::boolean::text, 0))`
	graphQLSlotHold     = `select pg_advisory_lock(hashtextextended('dispatch/github/graphql:' || $1::bigint::text || ':' || $2::boolean::text, 0))`
)

// slotTake is what TakeGraphQLSlot answered.
type slotTake struct {
	release func()
	err     error
}

// TestAGraphQLSlotWaitsForItsHolderInTries: another session holds an installation's slot, as a
// process holds it across its GitHub request, for storetest.HeldWaitSpan once the slot's waiter
// queues behind it. Every sample of the waiter's backend shows it waiting on the slot's hold
// statement with no transaction older than storetest.HeldWaitTransactionBound: the wait is made in
// tries, each its own implicit transaction, and not in one statement that stays open for as long as
// the holder keeps the slot. Once the holder lets go the waiter takes the slot.
//
//nolint:paralleltest // it holds HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a hold of 5.5 s.
func TestAGraphQLSlotWaitsForItsHolderInTries(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	const installation = int64(7)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the slot's holder: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, graphQLSlotXactLock, installation, false); err != nil {
		t.Fatalf("hold the slot: %v", err)
	}
	answered := make(chan slotTake, 1)
	go func() {
		release, err := database.Pool.TakeGraphQLSlot(ctx, installation, false)
		answered <- slotTake{release, err}
	}()
	pid := storetest.WaitForSessionBehind(t, database, holder, "dispatch-github-graphql-targeted", graphQLSlotHold)
	stop := storetest.SampleHeldWait(t, database, pid)
	testwait.Quiet(t, "the slot's waiter while the slot is held", answered, storetest.HeldWaitSpan,
		"the waiter answers only once the holder lets go, after this span: no state marks the tries it ends at their bound")
	samples := stop()
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the slot go: %v", err)
	}
	took := testwait.Receive(t, "the waiter once the slot was let go", answered)
	if took.err != nil {
		t.Fatalf("the waiter once the slot was let go: %v", took.err)
	}
	took.release()
	samples.RequireOutside(t, graphQLSlotHold)
}
