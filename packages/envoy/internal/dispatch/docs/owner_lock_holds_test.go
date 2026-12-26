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
	testcleanup.Add(t, OwnerLockHoldsForTest(func(_ OwnerLockRunForTest, start, end time.Time) {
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
	restore := OwnerLockHoldsForTest(func(_ OwnerLockRunForTest, start, _ time.Time) {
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

//nolint:paralleltest // it installs the process-wide owner-lock observer.
func TestOwnerLockHoldsKeepTheirRunIdentityAcrossTries(t *testing.T) {
	type requestKey struct{}
	type recordedHold struct {
		run        OwnerLockRunForTest
		start, end time.Time
	}
	var got []recordedHold
	testcleanup.Add(t, OwnerLockHoldsForTest(func(run OwnerLockRunForTest, start, end time.Time) {
		got = append(got, recordedHold{run, start, end})
	}))
	service := &Service{}
	request := &spellRun{service: service}
	comment := &spellRun{service: service}
	settlement := &spellRun{service: service, settlement: true, document: "room"}
	ctx := context.WithValue(t.Context(), requestKey{}, "upload")
	withSpellRun(ctx, request)
	withSpellRun(context.WithValue(t.Context(), requestKey{}, "comment"), comment)
	withSpellRun(ctx, settlement)
	defer request.end()
	defer comment.end()
	defer settlement.end()
	at := time.Unix(0, 0)
	span := func(start, end int) ownerLockHold {
		return ownerLockHold{at.Add(time.Duration(start) * time.Millisecond), at.Add(time.Duration(end) * time.Millisecond)}
	}
	request.startTry()
	request.holds = []ownerLockHold{span(2600, 2700), span(2650, 2750)}
	request.endTry()
	comment.startTry()
	comment.holds = []ownerLockHold{span(2950, 2970)}
	comment.endTry()
	request.startTry()
	request.holds = []ownerLockHold{span(2750, 2950)}
	request.endTry()
	settlement.startTry()
	settlement.document = "another-document-spelled-in-the-run"
	settlement.holds = []ownerLockHold{span(5800, 5815)}
	settlement.endTry()
	if len(got) != 4 {
		t.Fatalf("recorded %d spans, want the request's two tries, the comment and the settlement", len(got))
	}
	if got[0].run.ID == 0 || got[0].run.ID != got[2].run.ID ||
		got[0].run.ID == got[1].run.ID || got[0].run.ID == got[3].run.ID || got[1].run.ID == got[3].run.ID {
		t.Fatalf("run identities = %d, %d, %d, %d, want one request across tries and distinct comment and settlement runs",
			got[0].run.ID, got[1].run.ID, got[2].run.ID, got[3].run.ID)
	}
	for _, index := range []int{0, 2} {
		if got[index].run.Context.Value(requestKey{}) != "upload" || got[index].run.SettlementArtifactID != "" {
			t.Fatalf("request try %d lost its request context or became a settlement: %+v", index, got[index].run)
		}
	}
	if got[1].run.Context.Value(requestKey{}) != "comment" || got[1].run.SettlementArtifactID != "" {
		t.Fatalf("the noncandidate comment lost its own request identity: %+v", got[1].run)
	}
	if got[3].run.SettlementArtifactID != "room" {
		t.Fatalf("the settlement belongs to %q, want its original room", got[3].run.SettlementArtifactID)
	}
	want := []ownerLockHold{span(2600, 2750), span(2950, 2970), span(2750, 2950), span(5800, 5815)}
	for index, hold := range got {
		if hold.start != want[index].start || hold.end != want[index].end {
			t.Errorf("span %d = %v to %v, want %v to %v", index, hold.start, hold.end, want[index].start, want[index].end)
		}
	}
	var total time.Duration
	for _, hold := range got {
		if hold.run.ID == got[0].run.ID {
			total += hold.end.Sub(hold.start)
		}
	}
	if total != 350*time.Millisecond {
		t.Fatalf("the request's holds across tries sum to %s, want the union of each try, 350 ms", total)
	}
}
