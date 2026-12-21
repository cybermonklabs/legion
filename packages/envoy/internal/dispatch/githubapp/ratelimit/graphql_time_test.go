package ratelimit

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// One reader sends queries of one second one after another, waiting where the budget asks, for 48
// seconds; then two readers, through two pools as two processes hold them, each take room for one
// query at the same moment, and each of those queries takes GitHub nine seconds. The queries sent
// in the minute up to that moment, each at its own time, take at most GraphQLBudget together.
// Fails where a query in flight is counted at less than it can take:
// at the minute's longest, one second, both slow queries are admitted, and the minute's queries
// take 66 s together.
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

// Five queries taken at one moment fill the budget, each held at GraphQLQueryMost while in flight. A
// sixth reader refused at that moment is told to take again no later than when the first of them can
// have settled, not when it leaves the window; once the five settle at two seconds each, the room
// they leave admits a take two seconds on.
// Fails where a refused reader waits for the queries in flight to leave the window: the sixth take
// answers a wait of 60 s while 40 s of the budget come free two seconds in.
func TestARefusedReaderTakesAgainOnceTheQueriesInFlightCanHaveSettled(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	const app = "graphql"
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	var ids []int64
	for i := range 5 {
		id, wait, err := store.TakeGraphQLTime(t.Context(), app, start)
		if err != nil {
			t.Fatalf("take %d: %v", i, err)
		}
		if id == 0 || wait != 0 {
			t.Fatalf("take %d at the start answered query %d and a wait of %s; want a query and no wait", i, id, wait)
		}
		ids = append(ids, id)
	}
	id, wait, err := store.TakeGraphQLTime(t.Context(), app, start)
	if err != nil {
		t.Fatalf("the sixth take: %v", err)
	}
	if id != 0 || wait <= 0 || wait > GraphQLQueryMost {
		t.Fatalf("the sixth take at the start answered query %d and a wait of %s; want no query and a wait of at most %s, when the first query in flight can have settled", id, wait, GraphQLQueryMost)
	}
	for _, id := range ids {
		if err := store.SettleGraphQLTime(t.Context(), id, 2*time.Second); err != nil {
			t.Fatalf("settle query %d: %v", id, err)
		}
	}
	id, wait, err = store.TakeGraphQLTime(t.Context(), app, start.Add(2*time.Second))
	if err != nil {
		t.Fatalf("the take after the five settled: %v", err)
	}
	if id == 0 || wait != 0 {
		t.Fatalf("the take at 2s, after the five queries settled at 2s each, answered query %d and a wait of %s; want a query and no wait", id, wait)
	}
}

// Five queries taken at one moment fill the budget and none of their times is ever recorded, as when
// the process that sent them stops. A reader refused twelve seconds on, past the most any of them can
// take, still finds no room, and is told to take again after a short wait, a second at most.
// Fails where that wait has no floor: the take answers neither a query nor a wait, and the client
// sends its query with no room taken.
func TestAReaderRefusedBehindAQueryPastItsMostWaitsALittle(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	const app = "graphql"
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	for i := range 5 {
		if id, wait, err := store.TakeGraphQLTime(t.Context(), app, start); err != nil || id == 0 || wait != 0 {
			t.Fatalf("take %d at the start answered query %d, a wait of %s and %v; want a query and no wait", i, id, wait, err)
		}
	}
	at := start.Add(GraphQLQueryMost + 2*time.Second)
	id, wait, err := store.TakeGraphQLTime(t.Context(), app, at)
	if err != nil {
		t.Fatalf("the take at %s: %v", at.Sub(start), err)
	}
	if id != 0 || wait <= 0 || wait > time.Second {
		t.Fatalf("the take at %s answered query %d and a wait of %s; want no query and a wait of more than nothing and at most 1s", at.Sub(start), id, wait)
	}
}

// Four queries sent at the start took GraphQLQueryMost each; a fifth, taken 55 seconds on, is in
// flight and fills the budget. A reader refused at that moment gets room back when the first of the
// four leaves the window, five seconds on, before the query in flight can have settled, and is told
// to wait those five seconds.
// Fails where a window holding a query in flight always waits for that query: the take answers 10 s.
func TestARefusedReaderWaitsOnlyUntilSettledQueriesLeaveTheWindowWhereThatIsSooner(t *testing.T) {
	store := New(storetest.Open(t).Pool)
	const app = "graphql"
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	for i := range 4 {
		id, wait, err := store.TakeGraphQLTime(t.Context(), app, start)
		if err != nil || id == 0 || wait != 0 {
			t.Fatalf("take %d at the start answered query %d, a wait of %s and %v; want a query and no wait", i, id, wait, err)
		}
		if err := store.SettleGraphQLTime(t.Context(), id, GraphQLQueryMost); err != nil {
			t.Fatalf("settle query %d: %v", id, err)
		}
	}
	at := start.Add(55 * time.Second)
	if id, wait, err := store.TakeGraphQLTime(t.Context(), app, at); err != nil || id == 0 || wait != 0 {
		t.Fatalf("the take at %s answered query %d, a wait of %s and %v; want a query and no wait", at.Sub(start), id, wait, err)
	}
	id, wait, err := store.TakeGraphQLTime(t.Context(), app, at)
	if err != nil {
		t.Fatalf("the refused take at %s: %v", at.Sub(start), err)
	}
	if want := 5 * time.Second; id != 0 || wait != want {
		t.Fatalf("the take at %s answered query %d and a wait of %s; want no query and a wait of %s, when the first query leaves the window", at.Sub(start), id, wait, want)
	}
}
