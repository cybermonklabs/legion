package ratelimit

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Review reproduction for #11195: a take that waits on the scope's advisory lock while another
// process's take holds it, and that other take fills the budget. On the server's default level
// (READ COMMITTED) the waiting take sees the rows and is refused; on a pool whose transactions
// default to REPEATABLE READ its snapshot predates the lock, and it is admitted past the budget.
func TestReviewATakeWaitingOnTheLockReadsTheRowsItsPredecessorCommitted(t *testing.T) {
	for _, repeatable := range []bool{false, true} {
		t.Run(fmt.Sprintf("repeatable read %t", repeatable), func(t *testing.T) {
			database := storetest.Open(t)
			pool := database.Pool
			if repeatable {
				pool = storetest.Reopened(t, database, func(c *pgxpool.Config) {
					c.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
				}).Pool
			}
			const scope = "graphql"
			now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(t.Context())
			if _, err := holder.Exec(t.Context(), `select pg_advisory_xact_lock(hashtextextended('github_graphql_time:' || $1, 0))`, scope); err != nil {
				t.Fatal(err)
			}
			type result struct {
				id   int64
				wait time.Duration
				err  error
			}
			done := make(chan result, 1)
			go func() {
				id, wait, err := New(pool).TakeGraphQLTime(t.Context(), scope, now)
				done <- result{id, wait, err}
			}()
			for deadline := time.Now().Add(30 * time.Second); ; {
				var waiting int
				if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_locks where locktype = 'advisory' and not granted`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting > 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the take never waited on the scope's lock")
				}
				time.Sleep(20 * time.Millisecond)
			}
			for range 5 {
				if _, err := holder.Exec(t.Context(), `insert into github_graphql_time (scope, sent_at) values ($1, $2)`, scope, now); err != nil {
					t.Fatal(err)
				}
			}
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			got := <-done
			t.Logf("repeatable read %t: the waiting take answered query %d, a wait of %s and %v", repeatable, got.id, got.wait, got.err)
			if got.err != nil || got.id != 0 || got.wait <= 0 {
				t.Errorf("repeatable read %t: the take behind five queries in flight answered query %d, a wait of %s and %v; want no query and a wait", repeatable, got.id, got.wait, got.err)
			}
		})
	}
}

// reviewDelay runs, on moments it hands the store, one reader that sends queries of took one
// after another with gap between one's answer and the next take (the merge window's pass), and a
// second reader that asks for one query of a second, arriving arrive after the first began. It
// answers how long the second reader waited for room, and whether it got any.
func reviewDelay(t *testing.T, s *Store, scope string, queries int, took, gap, arrive time.Duration) (time.Duration, bool) {
	t.Helper()
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	wNext, wLeft := start, queries
	var wID int64
	var wAnswer time.Time
	rNext := start.Add(arrive)
	var rID int64
	var rAnswer time.Time
	admitted := false
	var delay time.Duration
	take := func(at time.Time) (int64, time.Duration) {
		id, wait, err := s.TakeGraphQLTime(t.Context(), scope, at)
		if err != nil {
			t.Fatalf("take at %s: %v", at.Sub(start), err)
		}
		return id, wait
	}
	settle := func(id int64, d time.Duration) {
		if err := s.SettleGraphQLTime(t.Context(), id, d); err != nil {
			t.Fatalf("settle: %v", err)
		}
	}
	for {
		at, kind := time.Time{}, -1
		consider := func(when time.Time, k int) {
			if kind < 0 || when.Before(at) {
				at, kind = when, k
			}
		}
		if wID != 0 {
			consider(wAnswer, 0)
		} else if wLeft > 0 {
			consider(wNext, 1)
		}
		if rID != 0 {
			consider(rAnswer, 2)
		} else if !admitted {
			consider(rNext, 3)
		}
		switch kind {
		case -1:
			return delay, admitted
		case 0:
			settle(wID, took)
			wID, wLeft, wNext = 0, wLeft-1, at.Add(gap)
		case 1:
			if id, wait := take(at); wait > 0 {
				wNext = at.Add(wait)
			} else {
				wID, wAnswer = id, at.Add(took)
			}
		case 2:
			settle(rID, time.Second)
			rID = 0
		case 3:
			if id, wait := take(at); wait > 0 {
				rNext = at.Add(wait)
			} else {
				rID, rAnswer, admitted, delay = id, at.Add(time.Second), true, at.Sub(start.Add(arrive))
			}
		}
	}
}

// Review reproduction for #11195: while one reader sends queries back to back, as the merge
// window's pass now does, a second process's reader that asks for one query waits. The rows are
// the pass sizes the pull request measured (both repositories: 48 s to 62 s of GitHub's time,
// queries of about 2.8 s), and a control where the back-to-back reader waits twice each query's
// time after it, as the window did before. Fails where any arrival waits past 30 s, the snippet
// read's timeout (store.GitHubSnippetReadTimeout).
func TestReviewAReaderAskingDuringABackToBackReadersRunWaits(t *testing.T) {
	s := New(storetest.Open(t).Pool)
	const took = 2800 * time.Millisecond
	for _, row := range []struct {
		name    string
		queries int
		gap     time.Duration
	}{
		{"17 queries back to back", 17, 200 * time.Millisecond},
		{"22 queries back to back", 22, 200 * time.Millisecond},
		{"control: 22 queries each followed by twice its time", 22, 2 * took},
	} {
		t.Run(row.name, func(t *testing.T) {
			var worst, worstAt time.Duration
			late, arrivals := 0, 0
			for arrive := time.Duration(0); arrive < time.Duration(row.queries)*took*3/2; arrive += time.Second {
				scope := fmt.Sprintf("review:%d:%d:%d", row.queries, row.gap, arrive)
				delay, ok := reviewDelay(t, s, scope, row.queries, took, row.gap, arrive)
				if !ok {
					t.Fatalf("the reader arriving at %s never got room", arrive)
				}
				arrivals++
				if delay > 30*time.Second {
					late++
				}
				if delay > worst {
					worst, worstAt = delay, arrive
				}
			}
			t.Logf("%s: worst wait %s (arriving at %s); %d of %d arrivals wait past 30s", row.name, worst, worstAt, late, arrivals)
			if worst > 30*time.Second {
				t.Errorf("%s: a reader arriving at %s waited %s for room, past the snippet read's 30s; %d of %d arrivals did", row.name, worstAt, worst, late, arrivals)
			}
		})
	}
}
