package ratelimit

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Review control for cybermonklabs/legion#11195 (INFRA-7964). One reader sends 48 queries of one
// second one after another; then two readers, through two pools as two processes hold them, each
// take room for one query at the same moment, and each query takes GitHub nine seconds. Every
// query admitted is counted at its own time from the moment it was sent. Fails where a query in
// flight is counted at less than it can take: here each is counted at the minute's longest, one
// second, so both are admitted, and the queries of that minute take 66 s together.
func TestTwoQueriesInFlightNeverTakeTheBudgetPastItsEnd(t *testing.T) {
	database := storetest.Open(t)
	a, b := New(database.Pool), New(storetest.SecondProcess(t, database).Pool)
	const app = "graphql"
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	now := start
	var spent time.Duration
	for range 48 {
		id, wait, err := a.TakeGraphQLTime(t.Context(), app, now)
		if err != nil || wait != 0 {
			t.Fatalf("the reader's query at %s: wait %s, error %v; want room", now.Sub(start), wait, err)
		}
		if err := a.SettleGraphQLTime(t.Context(), id, time.Second); err != nil {
			t.Fatalf("settle: %v", err)
		}
		spent += time.Second
		now = now.Add(time.Second)
	}
	const slow = 9 * time.Second
	admitted := 0
	for i, reader := range []*Store{a, b} {
		_, wait, err := reader.TakeGraphQLTime(t.Context(), app, now)
		if err != nil {
			t.Fatalf("reader %d's take: %v", i, err)
		}
		if wait == 0 {
			admitted++
			spent += slow
		}
	}
	t.Logf("%d of the two slow queries admitted at %s; the minute's queries take %s together", admitted, now.Sub(start), spent)
	if spent > GraphQLBudget {
		t.Fatalf("the queries sent in the minute up to %s take %s together, past the budget of %s: %d queries of %s were admitted in flight",
			now.Sub(start), spent, GraphQLBudget, admitted, slow)
	}
}
