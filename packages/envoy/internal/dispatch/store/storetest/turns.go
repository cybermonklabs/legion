package storetest

import (
	"context"
	_ "embed"
	"errors"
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
		for _, fault := range takeTurnFaults(database) {
			t.Error(fault)
		}
	})
}

// WithFillTurnChecks applies the same owner-lock and commit checks to a template fill as to a test's clone.
func WithFillTurnChecks(t testing.TB, fill func(context.Context, *store.Store) error) func(context.Context, *store.Store) error {
	return func(ctx context.Context, database *store.Store) error {
		name := database.Pool.Config().ConnConfig.Database
		requireTurns(t, name)
		err := fill(ctx, database)
		if faults := takeTurnFaults(name); len(faults) != 0 {
			return errors.Join(err, errors.New(strings.Join(faults, "\n")))
		}
		return err
	}
}

func takeTurnFaults(database string) []string {
	turnFaults.Lock()
	faults := turnFaults.byDatabase[database]
	delete(turnFaults.byDatabase, database)
	turnFaults.Unlock()
	var messages []string
	for _, opener := range slices.Sorted(maps.Keys(faults)) {
		messages = append(messages, opener+" "+faults[opener])
	}
	return messages
}
