package duty_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A transaction lease is its name's lease for the rest of one transaction. The transaction that
// takes it holds it: a try from another session in the meantime answers false rather than
// queueing, LeaseHeld reads the lease as held, and so does Exclusive, whose pass does not run.
// The commit gives it back, so the next try takes it.
//
// Negative control: a try that took a lease of the session (pg_try_advisory_lock,
// advisorystore.LockDutyLease) would keep it past the commit, and the read of LeaseHeld after the
// commit fails.
func TestATransactionLeaseIsHeldUntilItsTransactionEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const name = "search-items-worker"

	first, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(ctx)
	if took, err := duty.TryTransactionLease(ctx, first, name); err != nil || !took {
		t.Fatalf("the first transaction's try took %v, %v; want the lease", took, err)
	}
	if held, err := dutytest.LeaseHeld(ctx, database.Pool, name); err != nil || !held {
		t.Fatalf("LeaseHeld answered %v, %v while a transaction held the lease; want true", held, err)
	}

	second, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Rollback(ctx)
	if took, err := duty.TryTransactionLease(ctx, second, name); err != nil || took {
		t.Fatalf("a second transaction's try took %v, %v while the first held the lease; want false", took, err)
	}
	if err := second.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if duty.Exclusive(ctx, nil, leasesOf(t, database), name, time.Time{}, 0, func(context.Context) {
		t.Error("Exclusive ran a pass under the lease a transaction held")
	}) {
		t.Error("Exclusive reported a pass under the lease a transaction held")
	}

	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if held, err := dutytest.LeaseHeld(ctx, database.Pool, name); err != nil || held {
		t.Fatalf("LeaseHeld answered %v, %v after the holding transaction committed; want false", held, err)
	}
	third, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer third.Rollback(ctx)
	if took, err := duty.TryTransactionLease(ctx, third, name); err != nil || !took {
		t.Fatalf("a try after the holding transaction committed took %v, %v; want the lease", took, err)
	}
}
