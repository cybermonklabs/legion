//go:build testhooks

package storetest

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
