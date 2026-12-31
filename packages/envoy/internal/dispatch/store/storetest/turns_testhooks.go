//go:build testhooks

package storetest

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

var watchTurns = sync.OnceFunc(func() {
	outside := map[string]bool{}
	for _, opener := range OutsideTurn() {
		outside[opener] = true
	}
	store.WatchOwnerLocksForTest(func(seen store.TurnSighting) {
		if outside[seen.Opener] != seen.InTurn {
			return
		}
		fault := seen.What + ": a write opens its transaction with store.Pool.BeginInTurn and locks its owners in the opening"
		if seen.InTurn {
			fault = "opens its transaction with store.Pool.BeginInTurn: take it off outside_turn.txt"
		}
		turnFaults.Lock()
		defer turnFaults.Unlock()
		faults := turnFaults.byDatabase[seen.Database]
		if faults == nil {
			faults = map[string]string{}
			turnFaults.byDatabase[seen.Database] = faults
		}
		faults[seen.Opener] = fault
	})
})

// RequireWaitWithoutConnection holds the turn of owner in a write of database's own process while run
// starts, which locks owner too. It fails t unless run waits in memory with no connection, and ends
// without an error once that write has ended.
func RequireWaitWithoutConnection(t testing.TB, database *store.Store, owner store.Owner, what string, run func(ctx context.Context) error) {
	t.Helper()
	ctx := context.Background()
	release := HoldInTurn(t, database, owner)
	ended := make(chan error, 1)
	go func() { ended <- run(ctx) }()
	testwait.Until(t, what+" to wait for "+owner.LockKey()+" in memory with no connection", func() (string, bool) {
		select {
		case err := <-ended:
			t.Fatalf("%s ended while a write held %s: %v", what, owner.LockKey(), err)
		default:
		}
		waiting, connections := database.Pool.WritersInMemoryForTest(), database.Pool.Stat().AcquiredConns()
		return fmt.Sprintf("%d writers wait in memory, and the holder and others use %d connections", waiting, connections),
			waiting == 1 && connections == 1
	})
	release()
	if err := testwait.Receive(t, what+" to end once "+owner.LockKey()+" is free", ended); err != nil {
		t.Errorf("%s: %v", what, err)
	}
}

// RequireOneTimeToGiveWay runs pass while two writes of database's own process hold first and second,
// for which pass runs one step after another. It fails t when the step for first takes no place in the
// order after a while, when the step for second does not take its place at once, or when pass fails.
func RequireOneTimeToGiveWay(t testing.TB, database *store.Store, first, second store.Owner, pass func(ctx context.Context) error) {
	t.Helper()
	limits := database.Pool.TurnLimits()
	limits.GiveWay = 500 * time.Millisecond
	database.Pool.SetTurnLimitsForTest(limits)
	releaseFirst, releaseSecond := HoldInTurn(t, database, first), HoldInTurn(t, database, second)
	ended := make(chan error, 1)
	go func() { ended <- pass(context.Background()) }()
	awaitStep := func(owner store.Owner, what string, is func(givingWay, placed int) bool) (givingWay int) {
		testwait.Until(t, what, func() (string, bool) {
			select {
			case err := <-ended:
				t.Fatalf("the pass ended while a write held %s: %v", owner.LockKey(), err)
			default:
			}
			var placed int
			givingWay, placed = database.Pool.StepsWaitingForOwnerForTest(owner)
			return fmt.Sprintf("%d steps let the writes go first, %d have their place", givingWay, placed), is(givingWay, placed)
		})
		return givingWay
	}
	awaitStep(first, "the step for "+first.LockKey()+" to take its place", func(_, placed int) bool { return placed == 1 })
	releaseFirst()
	if awaitStep(second, "the step for "+second.LockKey()+" to wait", func(givingWay, placed int) bool { return givingWay+placed == 1 }) != 0 {
		t.Errorf("the pass lets the writes of %s go first after it did so for those of %s, want one time for the whole pass", second.LockKey(), first.LockKey())
	}
	releaseSecond()
	if err := testwait.Receive(t, "the pass to end once both are free", ended); err != nil {
		t.Errorf("the pass: %v", err)
	}
}
