package docs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// recordOwnerLockHolds records every owner-lock hold the package's runs record until the test
// ends (OwnerLockHoldsForTest), and answers those recorded so far.
func recordOwnerLockHolds(t *testing.T) func() []ownerLockHold {
	t.Helper()
	var mu sync.Mutex
	var holds []ownerLockHold
	testcleanup.Add(t, OwnerLockHoldsForTest(func(start, end time.Time) {
		mu.Lock()
		holds = append(holds, ownerLockHold{start: start, end: end})
		mu.Unlock()
	}))
	return func() []ownerLockHold {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(holds)
	}
}

// ownerLockHeld reports whether a transaction holds owner's lock: a try of it on the pool, outside
// a transaction and outside any run, which lets go of what it takes at its statement's end.
func ownerLockHeld(t *testing.T, service *Service, owner store.Owner) bool {
	t.Helper()
	taken, err := store.TryLockOwners(context.Background(), service.store.Pool, owner)
	if err != nil {
		t.Fatalf("try %s's owner lock: %v", owner.LockKey(), err)
	}
	return len(taken) == 0
}

// holdsText is holds as their spans, for a failure message.
func holdsText(holds []ownerLockHold) string {
	spans := make([]string, len(holds))
	for i, hold := range holds {
		spans[i] = hold.start.Format(time.StampMicro) + " to " + hold.end.Format(time.StampMicro)
	}
	return strings.Join(spans, ", ")
}

// A try's take of two owners' locks, whose later key another transaction holds, holds the earlier
// key while it waits for the later one, so the hold its run records starts before that wait ends.
//
//nolint:paralleltest // it records every owner-lock hold the package makes (OwnerLockHoldsForTest).
func TestATakeWaitingForALaterKeyIsHeldFromBeforeItsWait(t *testing.T) {
	service, artifactID, _ := roundTripService(t)
	ctx := context.Background()
	earlier, later := store.ArtifactOwner(artifactID), store.ProjectOwner("WAIT")
	var ordered bool
	if err := service.store.Pool.QueryRow(ctx, `select hashtext($1) < hashtext($2)`, earlier.LockKey(), later.LockKey()).Scan(&ordered); err != nil {
		t.Fatal(err)
	}
	if !ordered {
		earlier, later = later, earlier
	}
	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, later); err != nil {
		t.Fatal(err)
	}
	holds := recordOwnerLockHolds(t)
	returned := make(chan error, 1)
	go func() {
		var tryErr error
		err := service.SpellingTries(ctx, nil, func(ctx context.Context) {
			tryErr = func() error {
				tx, err := service.store.Pool.Begin(ctx)
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback(ctx) }()
				return store.LockOwners(ctx, tx, earlier, later)
			}()
		})
		returned <- errors.Join(err, tryErr)
	}()
	waitForHeldOwnerLock(t, service, later, returned)
	if !ownerLockHeld(t, service, earlier) {
		t.Fatal("the take waiting for the later key does not hold the earlier one: this test proves nothing")
	}
	released := time.Now()
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the request to take both locks", returned); err != nil {
		t.Fatalf("the request ended with %v", err)
	}
	if got := holds(); len(got) != 1 || !got[0].start.Before(released) || !got[0].end.After(released) {
		t.Fatalf("the request recorded holds [%s], want one from before the other transaction let go of the later key, at %s, to after it",
			holdsText(got), released.Format(time.StampMicro))
	}
}

// A rollback to a savepoint begun through store lets go of the owner locks taken under it, so the
// hold its run records ends there, and a take after it is a hold of its own.
//
//nolint:paralleltest // it records every owner-lock hold the package makes (OwnerLockHoldsForTest).
func TestARollbackToASavepointEndsTheHoldOfTheLocksTakenUnderIt(t *testing.T) {
	service, artifactID, _ := roundTripService(t)
	owner := store.ArtifactOwner(artifactID)
	holds := recordOwnerLockHolds(t)
	var rolledBack, retaking time.Time
	var tryErr error
	err := service.SpellingTries(context.Background(), nil, func(ctx context.Context) {
		tryErr = func() error {
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			savepoint, err := store.BeginSavepoint(ctx, tx)
			if err != nil {
				return err
			}
			if err := store.LockOwner(ctx, savepoint, owner); err != nil {
				return err
			}
			if err := savepoint.Rollback(ctx); err != nil {
				return err
			}
			rolledBack = time.Now()
			if ownerLockHeld(t, service, owner) {
				t.Fatal("the rollback to the savepoint left its lock held: this test proves nothing")
			}
			retaking = time.Now()
			return store.LockOwner(ctx, tx, owner)
		}()
	})
	if err != nil || tryErr != nil {
		t.Fatalf("the request ended with %v, its try with %v", err, tryErr)
	}
	if got := holds(); len(got) != 2 || got[0].end.After(rolledBack) || got[1].start.Before(retaking) {
		t.Fatalf("the request recorded holds [%s], want one ending by the rollback at %s and one from the take at %s on",
			holdsText(got), rolledBack.Format(time.StampMicro), retaking.Format(time.StampMicro))
	}
}

// An owner lock that a try takes through store itself, as api's create of an issue takes its
// project's, is held for the try's request: its run records one hold, from that take on.
//
//nolint:paralleltest // it records every owner-lock hold the package makes (OwnerLockHoldsForTest).
func TestAnOwnerLockATryTakesThroughStoreIsOneHoldOfItsRequest(t *testing.T) {
	service, artifactID, _ := roundTripService(t)
	var mu sync.Mutex
	var starts []time.Time
	restore := OwnerLockHoldsForTest(func(start, _ time.Time) {
		mu.Lock()
		starts = append(starts, start)
		mu.Unlock()
	})
	testcleanup.Add(t, restore)
	var beforeTake time.Time
	var tryErr error
	err := service.SpellingTries(context.Background(), nil, func(ctx context.Context) {
		tryErr = func() error {
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			beforeTake = time.Now()
			return store.LockOwner(ctx, tx, store.ArtifactOwner(artifactID))
		}()
	})
	restore()
	if err != nil || tryErr != nil {
		t.Fatalf("the request ended with %v, its try with %v", err, tryErr)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(starts) != 1 || starts[0].Before(beforeTake) {
		t.Fatalf("the request recorded holds starting at %v, want one starting at its take, after %v", starts, beforeTake)
	}
}
