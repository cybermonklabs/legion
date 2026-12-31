//go:build testhooks

package storetest

import (
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
