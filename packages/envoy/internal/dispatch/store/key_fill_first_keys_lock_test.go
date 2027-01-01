package store

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func writeInOneTransaction(ctx context.Context, database *Store, statements []firstKeysStatement) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, statement := range statements {
			if statement.sql == "" {
				continue
			}
			if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
				return err
			}
		}
		return nil
	})
}

// From the start of a fill on, a row's first keys can meet another writer's locks in the
// opposite order. PostgreSQL aborts one transaction, and the aborted writer can start again.
func TestOnceItsFillHasBegunARowsFirstKeysCanCostOneWriterATry(t *testing.T) {
	t.Parallel()
	pairs := map[string]firstKeysPair{}
	for _, pair := range firstKeysPairs() {
		pairs[pair.name] = pair
	}
	for _, state := range []struct {
		pair  string
		begun []string
	}{
		{replyFramePair, []string{"going_request_sources", "going_requests"}},
	} {
		pair, found := pairs[state.pair]
		if !found {
			t.Fatalf("no pair is named %q", state.pair)
		}
		for _, filled := range []bool{false, true} {
			t.Run(pair.name+", "+strings.Join(state.begun, " and ")+map[bool]string{false: " begun", true: " and every other fill ended"}[filled], func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database := openTestStore(t)
				seedContentProjects(t, database)
				pair.plant(t, database)
				beginFillsOf(t, database, state.begun...)
				if filled {
					if err := database.fillKeys(ctx, discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
						t.Fatal(err)
					}
					if requestErr, otherErr := pair.meet(t, ctx, database); requestErr != nil || otherErr != nil {
						t.Fatalf("after the fill the request ended with %v and the other writer with %v, want both to commit", requestErr, otherErr)
					}
					return
				}
				requireFilled(t, database, pair.table, pair.filled)

				requestErr, otherErr := pair.meet(t, ctx, database)
				requestLost, otherLost := ReadSQLState(requestErr).Is(pgerrcode.DeadlockDetected), ReadSQLState(otherErr).Is(pgerrcode.DeadlockDetected)
				if requestLost == otherLost || !requestLost && requestErr != nil || !otherLost && otherErr != nil {
					t.Fatalf("the request ended with %v and the other writer with %v, want SQLSTATE %s for exactly one of them and the other one to commit",
						requestErr, otherErr, pgerrcode.DeadlockDetected)
				}
				lost, again := "the other writer", []firstKeysStatement{pair.otherHolds, pair.otherWrites}
				if requestLost {
					lost, again = "the request", []firstKeysStatement{pair.change, pair.changeNext}
				}
				t.Logf("deadlock ended %s (requestErr=%v, otherErr=%v)", lost, requestErr, otherErr)
				if err := writeInOneTransaction(ctx, database, again); err != nil {
					t.Fatalf("the next try of %s ended with %v, want it to commit", lost, err)
				}
				requireFilled(t, database, pair.table, pair.rows)
			})
		}
	}
}

var tableReadByStamp = regexp.MustCompile(`(?:from|join) public\.(\w+)`)

// TestAStepPutAsideHoldsEachTableWhoseStampReadsIt: such a stamp gives a row no keys while the table that it reads has none.
func TestAStepPutAsideHoldsEachTableWhoseStampReadsIt(t *testing.T) {
	t.Parallel()
	read := 0
	for _, fill := range rowSecurityKeyFills() {
		if !fill.walksItsTable() || len(RowSecurityClasses[fill.table].CustomKeyColumns) != 0 {
			continue
		}
		stamp, err := RowSecurityClasses.stampSQL(fill.table)
		if err != nil {
			t.Fatalf("the stamp of %s: %v", fill.table, err)
		}
		sources := map[string]bool{}
		for _, found := range tableReadByStamp.FindAllStringSubmatch(stamp, -1) {
			if source := found[1]; source != fill.table && RowSecurityClasses[source].installed() {
				sources[source] = true
			}
		}
		for _, source := range slices.Sorted(maps.Keys(sources)) {
			read++
			held := map[string]bool{source: true}
			if RowSecurityClasses.holdDependents(held); !held[fill.table] {
				t.Errorf("%s is filled although the step of %s, which its stamp reads, was put aside", fill.table, source)
			}
		}
	}
	if read == 0 {
		t.Error("no stamp reads another table, so nothing was asked")
	}
}

// A later table's fill could otherwise pass rows whose message still has no keys.
func TestNoFillBelowMessagesBeginsWhileOneOfThemWaits(t *testing.T) {
	t.Parallel()
	fills := rowSecurityKeyFills()
	place := func(table string) int {
		return slices.IndexFunc(fills, func(fill keyFill) bool { return fill.table == table })
	}
	held := map[string]bool{"messages": true}
	RowSecurityClasses.holdDependents(held)
	for _, table := range []string{"message_blocks", "going_request_sources", "going_requests"} {
		if place(table) < place("messages") {
			t.Errorf("%s is filled before messages", table)
		}
		if !held[table] {
			t.Errorf("%s is filled although messages could not be finished", table)
		}
	}
}
