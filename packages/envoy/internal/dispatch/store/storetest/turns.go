package storetest

import (
	_ "embed"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
)

//go:embed outside_turn.txt
var outsideTurnList string

// OutsideTurn answers each function that opens a transaction in which a write waits for an owner's
// lock, and not through store.Pool.BeginInTurn. A test fails whose database sees another such
// function, or sees one of these open a transaction with BeginInTurn.
func OutsideTurn() []string { return strings.Fields(outsideTurnList) }

//go:embed outside_fence.txt
var outsideFenceList string

// OutsideFence answers each function that commits a transaction of its own, whatever the step does
// later, in a step that a block schema install repeats. A test fails whose database sees another
// function commit in such a step without docs.FenceTransactionSchema.
func OutsideFence() []string { return strings.Fields(outsideFenceList) }

var turnFaults = struct {
	sync.Mutex
	byDatabase map[string]map[string]string
}{byDatabase: map[string]map[string]string{}}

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
