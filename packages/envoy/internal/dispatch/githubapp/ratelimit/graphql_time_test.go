package ratelimit

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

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
	var ticket int64
	for now.Before(start.Add(48 * time.Second)) {
		id, wait, err := a.TakeGraphQLTime(t.Context(), app, now, ticket)
		if err != nil {
			t.Fatalf("the reader's take at %s: %v", now.Sub(start), err)
		}
		if wait > 0 {
			ticket = id
			now = now.Add(wait)
			continue
		}
		ticket = 0
		if err := a.SettleGraphQLTime(t.Context(), id, time.Second); err != nil {
			t.Fatalf("settle: %v", err)
		}
		sent = append(sent, query{now, time.Second})
		now = now.Add(time.Second)
	}
	const slow = 9 * time.Second
	admitted := 0
	tickets := [2]int64{ticket, 0}
	for i, reader := range []*Store{a, b} {
		_, wait, err := reader.TakeGraphQLTime(t.Context(), app, now, tickets[i])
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
		id, wait, err := store.TakeGraphQLTime(t.Context(), app, start, 0)
		if err != nil {
			t.Fatalf("take %d: %v", i, err)
		}
		if id == 0 || wait != 0 {
			t.Fatalf("take %d at the start answered query %d and a wait of %s; want a query and no wait", i, id, wait)
		}
		ids = append(ids, id)
	}
	ticket, wait, err := store.TakeGraphQLTime(t.Context(), app, start, 0)
	if err != nil {
		t.Fatalf("the sixth take: %v", err)
	}
	if ticket == 0 || wait <= 0 || wait > GraphQLQueryMost {
		t.Fatalf("the sixth take answered waiting place %d and wait %s; want a wait of at most %s", ticket, wait, GraphQLQueryMost)
	}
	for _, id := range ids {
		if err := store.SettleGraphQLTime(t.Context(), id, 2*time.Second); err != nil {
			t.Fatalf("settle query %d: %v", id, err)
		}
	}
	id, wait, err := store.TakeGraphQLTime(t.Context(), app, start.Add(2*time.Second), ticket)
	if err != nil {
		t.Fatalf("the take after the five settled: %v", err)
	}
	if id != ticket || wait != 0 {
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
		if id, wait, err := store.TakeGraphQLTime(t.Context(), app, start, 0); err != nil || id == 0 || wait != 0 {
			t.Fatalf("take %d at the start answered query %d, a wait of %s and %v; want a query and no wait", i, id, wait, err)
		}
	}
	at := start.Add(GraphQLQueryMost + 2*time.Second)
	id, wait, err := store.TakeGraphQLTime(t.Context(), app, at, 0)
	if err != nil {
		t.Fatalf("the take at %s: %v", at.Sub(start), err)
	}
	if id == 0 || wait <= 0 || wait > time.Second {
		t.Fatalf("the take at %s answered waiting place %d and wait %s; want a positive wait of at most 1s", at.Sub(start), id, wait)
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
		id, wait, err := store.TakeGraphQLTime(t.Context(), app, start, 0)
		if err != nil || id == 0 || wait != 0 {
			t.Fatalf("take %d at the start answered query %d, a wait of %s and %v; want a query and no wait", i, id, wait, err)
		}
		if err := store.SettleGraphQLTime(t.Context(), id, GraphQLQueryMost); err != nil {
			t.Fatalf("settle query %d: %v", id, err)
		}
	}
	at := start.Add(55 * time.Second)
	if id, wait, err := store.TakeGraphQLTime(t.Context(), app, at, 0); err != nil || id == 0 || wait != 0 {
		t.Fatalf("the take at %s answered query %d, a wait of %s and %v; want a query and no wait", at.Sub(start), id, wait, err)
	}
	id, wait, err := store.TakeGraphQLTime(t.Context(), app, at, 0)
	if err != nil {
		t.Fatalf("the refused take at %s: %v", at.Sub(start), err)
	}
	if want := 5 * time.Second; id == 0 || wait != want {
		t.Fatalf("the take at %s answered waiting place %d and wait %s; want a wait of %s, when the first query leaves the window", at.Sub(start), id, wait, want)
	}
}

func TestARefusedReaderKeepsItsTurnAcrossProcesses(t *testing.T) {
	database := storetest.Open(t)
	window := New(database.Pool)
	other := New(storetest.SecondProcess(t, database).Pool)
	var firstWorst time.Duration
	for _, count := range []int{17, 22, 55} {
		t.Run(fmt.Sprintf("%d window queries", count), func(t *testing.T) {
			var worst time.Duration
			for arrival := time.Duration(0); arrival < time.Duration(count)*4200*time.Millisecond; arrival += time.Second {
				scope := fmt.Sprintf("fairness:%d:%s", count, arrival)
				worst = max(worst, waitBehindWindow(t, scope, window, other, count, arrival))
			}
			t.Logf("worst wait behind %d window queries: %s", count, worst)
			if worst > 30*time.Second {
				t.Errorf("worst wait %s exceeds the snippet read's 30s", worst)
			}
			if count == 17 {
				firstWorst = worst
			} else if worst != firstWorst {
				t.Errorf("worst wait %s differs from %s behind 17 window queries", worst, firstWorst)
			}
		})
	}
}

// waitBehindWindow runs one window reader and one other reader through separate connection pools.
// The window sends requests that take 2.8 seconds, with 0.2 seconds between them. The other reader
// starts one request at arrival. Its first refusal can find a window query already waiting.
func waitBehindWindow(t *testing.T, scope string, window, other *Store, count int, arrival time.Duration) time.Duration {
	t.Helper()
	start := time.Unix(0, 0)
	arrived := start.Add(arrival)
	windowAt, otherAt := start, arrived
	const windowTook = 2800 * time.Millisecond
	var windowTicket, otherTicket, windowSent, earlierWindowTicket int64
	for {
		if count > 0 && !windowAt.After(otherAt) {
			if windowSent != 0 {
				if err := window.SettleGraphQLTime(t.Context(), windowSent, windowTook); err != nil {
					t.Fatal(err)
				}
				windowSent = 0
				count--
				windowAt = windowAt.Add(200 * time.Millisecond)
				continue
			}
			id, wait, err := window.TakeGraphQLTime(t.Context(), scope, windowAt, windowTicket)
			if err != nil || id == 0 {
				t.Fatalf("window take at %s: id=%d wait=%s err=%v", windowAt.Sub(start), id, wait, err)
			}
			if wait > 0 {
				windowTicket, windowAt = id, windowAt.Add(wait)
				continue
			}
			if otherTicket != 0 && (earlierWindowTicket == 0 || id != earlierWindowTicket) {
				t.Fatalf("a later window query took room at %s while the reader from %s was still waiting", windowAt.Sub(start), arrival)
			}
			windowTicket, windowSent, windowAt = 0, id, windowAt.Add(windowTook)
			continue
		}
		id, wait, err := other.TakeGraphQLTime(t.Context(), scope, otherAt, otherTicket)
		if err != nil || id == 0 {
			t.Fatalf("other take at %s: id=%d wait=%s err=%v", otherAt.Sub(start), id, wait, err)
		}
		if wait == 0 {
			return otherAt.Sub(arrived)
		}
		if otherTicket == 0 {
			earlierWindowTicket = windowTicket
		}
		otherTicket, otherAt = id, otherAt.Add(wait)
		if otherAt.Sub(arrived) > 2*GraphQLWindow {
			t.Fatalf("the reader arriving at %s did not take room in two budget windows", arrival)
		}
	}
}

func TestAWaitingGraphQLReaderCanLeaveWithoutTakingRoom(t *testing.T) {
	for _, cancel := range []bool{true, false} {
		name := "expires"
		if cancel {
			name = "cancels"
		}
		t.Run(name, func(t *testing.T) {
			store := New(storetest.Open(t).Pool)
			ctx := t.Context()
			const scope = "graphql"
			now := time.Unix(0, 0)
			var sent [5]int64
			for i := range sent {
				id, wait, err := store.TakeGraphQLTime(ctx, scope, now, 0)
				if err != nil || id == 0 || wait != 0 {
					t.Fatalf("fill budget: id=%d wait=%s err=%v", id, wait, err)
				}
				sent[i] = id
			}
			older, wait, err := store.TakeGraphQLTime(ctx, scope, now, 0)
			if err != nil || older == 0 || wait != GraphQLQueryMost {
				t.Fatalf("take at capacity: id=%d wait=%s err=%v", older, wait, err)
			}
			olderRetry := now.Add(wait)
			for _, id := range sent {
				if err := store.SettleGraphQLTime(ctx, id, 2*time.Second); err != nil {
					t.Fatal(err)
				}
			}
			// Stagger the retries so they do not naturally fall exactly on the older wait's expiry.
			next := now.Add(2300 * time.Millisecond)
			younger, wait, err := store.TakeGraphQLTime(ctx, scope, next, 0)
			if err != nil || younger == 0 || wait <= 0 {
				t.Fatalf("take behind older waiter: id=%d wait=%s err=%v", younger, wait, err)
			}
			if cancel {
				if err := store.CancelGraphQLWait(ctx, older); err != nil {
					t.Fatal(err)
				}
			} else {
				// Renew the younger wait while the older reader stops retrying.
				for next = next.Add(wait); next.Before(olderRetry.Add(time.Second)); next = next.Add(wait) {
					id, retry, err := store.TakeGraphQLTime(ctx, scope, next, younger)
					if err != nil || id != younger || retry <= 0 {
						t.Fatalf("retry before the older wait expires: id=%d wait=%s err=%v", id, retry, err)
					}
					wait = retry
				}
				if next.After(olderRetry.Add(time.Second)) {
					t.Fatalf("the younger reader was told to retry %s after the missed retry; want at most 1s", next.Sub(olderRetry))
				}
			}
			if id, wait, err := store.TakeGraphQLTime(ctx, scope, next, younger); err != nil || id != younger || wait != 0 {
				t.Fatalf("take after the older waiter %s: id=%d wait=%s err=%v", name, id, wait, err)
			}
		})
	}
}

func TestATakeWaitingOnTheLockReadsItsPredecessorsRows(t *testing.T) {
	database := storetest.Open(t)
	second := storetest.Reopened(t, database, func(c *pgxpool.Config) {
		c.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
	})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const scope = "graphql"
	now := time.Unix(0, 0)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(t.Context())
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('github_graphql_time:' || $1, 0))`, scope); err != nil {
		t.Fatal(err)
	}
	type result struct {
		id   int64
		wait time.Duration
		err  error
	}
	done := make(chan result, 1)
	go func() {
		id, wait, err := New(second.Pool).TakeGraphQLTime(ctx, scope, now, 0)
		done <- result{id, wait, err}
	}()
	ticks := time.NewTicker(20 * time.Millisecond)
	defer ticks.Stop()
	for {
		var blocked bool
		err := second.Pool.QueryRow(ctx, `select exists (
			select from pg_stat_activity where datname = current_database() and $1 = any(pg_blocking_pids(pid)))`,
			int32(holder.Conn().PgConn().PID())).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case <-ticks.C:
		case <-ctx.Done():
			t.Fatal("the take never waited on this transaction's lock")
		}
	}
	if _, err := holder.Exec(ctx, `insert into github_graphql_time (scope, sent_at)
		select $1, $2 from generate_series(1, 5)`, scope, now); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err != nil || got.id == 0 || got.wait != GraphQLQueryMost {
			t.Fatalf("take behind five newly committed queries: id=%d wait=%s err=%v; want a waiting place and %s",
				got.id, got.wait, got.err, GraphQLQueryMost)
		}
	case <-ctx.Done():
		t.Fatal("the take did not return after its predecessor committed")
	}
}
