//go:build testhooks

package storetest

import (
	"context"
	"fmt"
	"sync"
	"testing"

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

// WritersInMemory is how many writers of pool wait for their turn in the memory of this process.
func WritersInMemory(_ testing.TB, pool *store.Pool) int { return pool.WritersInMemoryForTest() }

// RequireWaitWithoutConnection holds the turn of owner in a write of database's own process while run
// starts, which locks owner too. It fails t unless run waits in memory with no connection, and ends
// without an error once that write has ended.
func RequireWaitWithoutConnection(t testing.TB, database *store.Store, owner store.Owner, what string, run func(ctx context.Context) error) {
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
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("end the write that holds %s: %v", owner.LockKey(), err)
	}
	if err := testwait.Receive(t, what+" to end once "+owner.LockKey()+" is free", ended); err != nil {
		t.Errorf("%s: %v", what, err)
	}
}
