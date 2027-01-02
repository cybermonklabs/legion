//go:build testhooks

package storetest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

var watchTurns = sync.OnceFunc(func() {
	outside, unfenced := OutsideTurn(), OutsideFence()
	store.WatchOwnerLocksForTest(func(seen store.TurnSighting) {
		if see, asked := turnReaders.Load(seen.Database); asked {
			see.(func(store.TurnSighting))(seen)
		}
		if seen.Unchecked && slices.Contains(unfenced, seen.Opener) || !seen.Unchecked && slices.Contains(outside, seen.Opener) != seen.InTurn {
			return
		}
		fault := seen.What + ": a write opens its transaction with store.Pool.BeginInTurn and locks its owners in the opening"
		switch {
		case seen.Unchecked:
			fault = "commits in a step of docs.UnderTransactionSchema without its fence: open the transaction through docs.FenceTransactionSchema, or name it in outside_fence.txt when it stands whatever the step does"
		case seen.InTurn:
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

// WritersInMemory is how many writers of pool wait for their turn in the memory of this process.
func WritersInMemory(_ testing.TB, pool *store.Pool) int { return pool.WritersInMemoryForTest() }

// RequireWaitWithoutConnection holds the turn of owner in a write of database's own process while run
// starts, which locks owner too. It fails t unless run waits in memory with no connection, and ends
// without an error once that write has ended.
func RequireWaitWithoutConnection(t testing.TB, database *store.Store, owner store.Owner, what string, run func(ctx context.Context) error) {
	t.Helper()
	RequireWaitBehindWrite(t, database, owner, what, func(context.Context, pgx.Tx) error { return nil }, run)
}

// RequireWaitBehindWrite is RequireWaitWithoutConnection where the write that holds owner makes its
// change while run waits, and commits it before run gets its turn.
func RequireWaitBehindWrite(t testing.TB, database *store.Store, owner store.Owner, what string, change func(ctx context.Context, tx pgx.Tx) error, run func(ctx context.Context) error) {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, owner)
	})
	if err != nil {
		t.Fatalf("hold the turn of %s: %v", owner.LockKey(), err)
	}
	defer holder.Rollback(ctx)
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
	if err := change(ctx, holder); err != nil {
		t.Fatalf("make the change of the write that holds %s: %v", owner.LockKey(), err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("end the write that holds %s: %v", owner.LockKey(), err)
	}
	if err := testwait.Receive(t, what+" to end once "+owner.LockKey()+" is free", ended); err != nil {
		t.Errorf("%s: %v", what, err)
	}
}

// StandInLineAtOnce takes from the server's own steps on database the time in which they let writes
// go first (store.TurnLimits.GiveWay) and the limit of a hold, for a test that waits until such a step
// queues behind a lock.
func StandInLineAtOnce(database *store.Store) {
	limits := database.Pool.TurnLimits()
	limits.GiveWay, limits.Hold = 0, time.Hour
	database.Pool.SetTurnLimitsForTest(limits)
}

// LengthenHolds lets the server's own steps on database hold their locks for a minute, for tests that
// run one step over a large document: on a loaded machine it can need longer than the usual limit.
func LengthenHolds(database *store.Store) {
	limits := database.Pool.TurnLimits()
	limits.Hold = time.Minute
	database.Pool.SetTurnLimitsForTest(limits)
}

// RequireOneTimeToGiveWay runs pass while two writes of database's own process hold first and second,
// for which pass runs one step after another, in either order. It fails t when the step for the one that
// pass takes first gets no place in the order after a while, when the step for the other does not take
// its place at once, or when pass fails.
func RequireOneTimeToGiveWay(t testing.TB, database *store.Store, first, second store.Owner, pass func(ctx context.Context) error) {
	t.Helper()
	limits := database.Pool.TurnLimits()
	limits.GiveWay = 500 * time.Millisecond
	database.Pool.SetTurnLimitsForTest(limits)
	owners := [2]store.Owner{first, second}
	releases := [2]func(){HoldInTurn(t, database, first), HoldInTurn(t, database, second)}
	ended := make(chan error, 1)
	go func() { ended <- pass(context.Background()) }()
	awaitStep := func(what string, is func(index, givingWay, placed int) bool) (step, givingWay int) {
		testwait.Until(t, what, func() (string, bool) {
			select {
			case err := <-ended:
				t.Fatalf("the pass ended with %v before %s", err, what)
			default:
			}
			seen := make([]string, 0, len(owners))
			for index, owner := range owners {
				waiting, placed := database.Pool.StepsWaitingForOwnerForTest(owner)
				if is(index, waiting, placed) {
					step, givingWay = index, waiting
					return "", true
				}
				seen = append(seen, fmt.Sprintf("%s: %d steps let the writes go first, %d have their place", owner.LockKey(), waiting, placed))
			}
			return strings.Join(seen, "; "), false
		})
		return step, givingWay
	}
	taken, _ := awaitStep("a step took its place at "+first.LockKey()+" or "+second.LockKey(),
		func(_, _, placed int) bool { return placed == 1 })
	other := 1 - taken
	releases[taken]()
	if _, givingWay := awaitStep("the step for "+owners[other].LockKey()+" waited",
		func(index, givingWay, placed int) bool { return index == other && givingWay+placed == 1 }); givingWay != 0 {
		t.Errorf("the pass lets the writes of %s go first after it did so for those of %s, want one time for the whole pass",
			owners[other].LockKey(), owners[taken].LockKey())
	}
	releases[other]()
	if err := testwait.Receive(t, "the pass to end once both are free", ended); err != nil {
		t.Errorf("the pass: %v", err)
	}
}

var turnReaders sync.Map

// SeeTurns gives see each sighting of database until t ends, also those of the functions that
// outside_turn.txt lists. A sighting can come on any goroutine.
func SeeTurns(t testing.TB, database *store.Store, see func(store.TurnSighting)) {
	name := database.Pool.Config().ConnConfig.Database
	turnReaders.Store(name, see)
	t.Cleanup(func() { turnReaders.Delete(name) })
}
