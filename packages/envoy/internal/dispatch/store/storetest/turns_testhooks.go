//go:build testhooks

package storetest

import (
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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

var turnReaders sync.Map

// SeeTurns gives see each sighting of database until t ends, also those of the functions that
// outside_turn.txt lists. A sighting can come on any goroutine.
func SeeTurns(t testing.TB, database *store.Store, see func(store.TurnSighting)) {
	name := database.Pool.Config().ConnConfig.Database
	turnReaders.Store(name, see)
	t.Cleanup(func() { turnReaders.Delete(name) })
}
