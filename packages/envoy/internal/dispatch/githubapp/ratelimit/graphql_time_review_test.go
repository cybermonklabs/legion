package ratelimit

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Review control for cybermonklabs/legion#11195 (INFRA-7964). One reader sends queries of one
// second one after another, waiting where the budget asks, for 48 seconds; then two readers,
// through two pools as two processes hold them, each take room for one query at the same moment,
// and each of those queries takes GitHub nine seconds. The queries sent in the minute up to that
// moment, each at its own time, take at most GraphQLBudget together. Fails where a query in flight
// is counted at less than it can take: at the minute's longest, one second, both slow queries are
// admitted, and the minute's queries take 66 s together.
func TestTwoQueriesInFlightNeverTakeTheBudgetPastItsEnd(t *testing.T) {
	database := storetest.Open(t)
	a, b := New(database.Pool), New(storetest.SecondProcess(t, database).Pool)
	const app = "graphql"
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	type query struct {
		at   time.Time
		took time.Duration
	}
	var sent []query
	now := start
	for now.Before(start.Add(48 * time.Second)) {
		id, wait, err := a.TakeGraphQLTime(t.Context(), app, now)
		if err != nil {
			t.Fatalf("the reader's take at %s: %v", now.Sub(start), err)
		}
		if wait > 0 {
			now = now.Add(wait)
			continue
		}
		if err := a.SettleGraphQLTime(t.Context(), id, time.Second); err != nil {
			t.Fatalf("settle: %v", err)
		}
		sent = append(sent, query{now, time.Second})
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
			sent = append(sent, query{now, slow})
		}
	}
	var spent time.Duration
	for _, q := range sent {
		if q.at.After(now.Add(-GraphQLWindow)) {
			spent += q.took
		}
	}
	t.Logf("%d of the two slow queries admitted at %s; the minute's queries take %s together", admitted, now.Sub(start), spent)
	if spent > GraphQLBudget {
		t.Fatalf("the queries sent in the minute up to %s take %s together, past the budget of %s: %d queries of %s were admitted in flight",
			now.Sub(start), spent, GraphQLBudget, admitted, slow)
	}
}
