package store

import (
	"context"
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

// TestOnceItsFillHasBegunARowsFirstKeysCanCostOneWriterATry: from the start of a fill on, a write that completes a row's
// keys passes them on at once, because the fill may have walked past the rows below. So it can meet another writer in the
// opposite order of locks, and PostgreSQL ends one of the two. This holds what that costs: one writer is ended, its next
// try goes through, and once the fill has reached the row both commit.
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
		{replyDeletionPair, []string{"messages"}},
		{replyDeletionPair, []string{"message_blocks"}},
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
					if err := database.FillKeys(ctx, discardLog); err != nil {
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

// TestNoFillBelowMessagesBeginsWhileOneOfThemWaits: a deletion or an edit can only complete the keys of a message that the
// fill of messages has not reached. The tables whose start lets such a write pass keys on are filled after messages, and
// not at all while messages are not finished. So of the states above, the fill itself brings about only the first.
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
