package mergewindow

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldInstallation is the installation whose check-write budget the rows below hold.
const heldInstallation = "installation-held"

// reservation is what reservePost or ReserveCheckWrite answered.
type reservation struct {
	id  int64
	due time.Time
	err error
}

// reserveHeld reserves a check write of heldInstallation through e's pool, within ten a minute and
// a hundred an hour, which nothing else here spends.
func reserveHeld(ctx context.Context, e *Evaluator) reservation {
	now := time.Now()
	id, due, err := windowJournal.reserveCheckWrite(ctx, e.Pool, heldInstallation, &now, 10, 100)
	return reservation{id, due, err}
}

// requireReserved fails t unless got is a reservation that database holds.
func requireReserved(t *testing.T, database *store.Store, got reservation) {
	t.Helper()
	if got.err != nil || got.id == 0 || !got.due.IsZero() {
		t.Fatalf("the reservation = %+v, want one reserved now", got)
	}
	var installation string
	if err := database.Pool.QueryRow(context.Background(), `select installation from merge_window_post_attempts where id = $1`, got.id).Scan(&installation); err != nil || installation != heldInstallation {
		t.Fatalf("the reserved attempt %d is %q (%v), want %s's", got.id, installation, err, heldInstallation)
	}
}

// TestAPostReservationWaitsForItsBudgetLockOutsideItsTransaction: a check write's reservation
// (reservePost) waits for its installation's budget lock (postBudgetKey) before its transaction
// begins. Another session holds the lock for storetest.HeldWaitSpan once the reservation's backend
// queues behind it; every sample of that backend shows no transaction older than
// storetest.HeldWaitTransactionBound and a wait on the hold's statement, and once the lock is given
// back the reservation is made and committed.
func TestAPostReservationWaitsForItsBudgetLockOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a hold
	// of 5.5 s.
	database := storetest.Open(t)
	e := &Evaluator{Pool: database.Pool}
	key := postBudgetKey(heldInstallation)
	got, samples := storetest.HoldPastTries(t, database, 0, storetest.HeldKey(key).Writing("merge_window_post_attempts"), func() reservation {
		return reserveHeld(context.Background(), e)
	})
	samples.RequireOutside(t, key.Session)
	requireReserved(t, database, got)
}

// TestAPostReservationUnderContentionWaitsOutsideItsWritingTransaction drives one reservation under
// contention (storetest.ContendedWrite): the budget lock is held until a sample of pg_locks sees the
// reservation's backend wait for it, and a SHARE lock on merge_window_post_attempts holds its first
// write back until a sample sees it. The wait and the write run in different virtualtransactions,
// and the reservation is made.
func TestAPostReservationUnderContentionWaitsOutsideItsWritingTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	e := &Evaluator{Pool: database.Pool}
	got, seen := storetest.ContendedWrite(t, database, storetest.HeldKey(postBudgetKey(heldInstallation)).Writing("merge_window_post_attempts"), func() reservation {
		return reserveHeld(context.Background(), e)
	})
	seen.RequireSeparate(t)
	requireReserved(t, database, got)
}

// TestAPostReservationCancelledWhileItWaitsHoldsNothing cancels a reservation while its backend,
// the one connection of its pool, waits for the held budget lock, for each caller of
// reserveCheckWrite: the window's post (reservePost) and the merge bot's (ReserveCheckWrite). It
// answers the cancellation, reserves nothing, holds no advisory lock, gives its connection back,
// and once the holder lets go no session holds the lock.
func TestAPostReservationCancelledWhileItWaitsHoldsNothing(t *testing.T) {
	t.Parallel()
	for _, caller := range []struct {
		name    string
		reserve func(context.Context, *store.Pool) reservation
	}{
		{"reservePost", func(ctx context.Context, pool *store.Pool) reservation {
			return reserveHeld(ctx, &Evaluator{Pool: pool})
		}},
		{"ReserveCheckWrite", func(ctx context.Context, pool *store.Pool) reservation {
			id, due, err := ReserveCheckWrite(ctx, pool, heldInstallation)
			return reservation{id, due, err}
		}},
	} {
		t.Run(caller.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			config := database.Pool.Config()
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			opened, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, opened.Close)
			pool := store.NewPool(opened)
			conn, err := pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			pid := conn.Conn().PgConn().PID()
			conn.Release()
			key := postBudgetKey(heldInstallation)
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if _, err := holder.Exec(ctx, key.Xact, key.Args...); err != nil {
				t.Fatalf("hold the budget lock: %v", err)
			}
			waiting, cancel := context.WithCancel(ctx)
			defer cancel()
			answered := make(chan reservation, 1)
			go func() { answered <- caller.reserve(waiting, pool) }()
			if got, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("the reservation answered %+v before it queued behind the held lock", got)
			}
			cancel()
			if got := testwait.Receive(t, "the cancelled reservation to answer", answered); !errors.Is(got.err, context.Canceled) || got.id != 0 {
				t.Fatalf("the cancelled reservation = %+v, want context.Canceled and no attempt", got)
			}
			testwait.Until(t, fmt.Sprintf("backend %d to hold no advisory lock and its pool's connection to be back", pid), func() (string, bool) {
				var locks int
				if err := database.Pool.QueryRow(ctx, `
					select count(*) from pg_locks
					where locktype = 'advisory' and pid = $1
						and database = (select oid from pg_database where datname = current_database())
				`, pid).Scan(&locks); err != nil {
					t.Fatal(err)
				}
				acquired := pool.Stat().AcquiredConns()
				return fmt.Sprintf("%d advisory locks, %d connections out", locks, acquired), locks == 0 && acquired == 0
			})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			var free bool
			if err := database.Pool.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2)) and pg_advisory_unlock($1, hashtext($2))`, key.Args...).Scan(&free); err != nil || !free {
				t.Fatalf("the budget lock is held once the holder let go (taken %t, %v): the cancelled reservation kept it", free, err)
			}
			var attempts int
			if err := database.Pool.QueryRow(ctx, `select count(*) from merge_window_post_attempts`).Scan(&attempts); err != nil || attempts != 0 {
				t.Fatalf("the cancelled reservation left %d attempts (%v), want none", attempts, err)
			}
		})
	}
}
