package storetest

import (
	_ "embed"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//go:embed outside_turn.txt
var outsideTurnList string

// OutsideTurn answers each function that opens a transaction in which a write waits for an owner's
// lock, and not through store.Pool.BeginInTurn. A test fails whose database sees another such
// function, or sees one of these open a transaction with BeginInTurn.
func OutsideTurn() []string { return strings.Fields(outsideTurnList) }

var turnFaults = struct {
	sync.Mutex
	byDatabase map[string]map[string]string
}{byDatabase: map[string]map[string]string{}}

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

func requireTurns(t testing.TB, database string) {
	watchTurns()
	t.Cleanup(func() {
		turnFaults.Lock()
		faults := turnFaults.byDatabase[database]
		delete(turnFaults.byDatabase, database)
		turnFaults.Unlock()
		for _, opener := range slices.Sorted(maps.Keys(faults)) {
			t.Errorf("%s %s", opener, faults[opener])
		}
	})
}
