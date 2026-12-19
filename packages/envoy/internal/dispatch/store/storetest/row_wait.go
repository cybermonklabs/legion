package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// RowWait keeps a row holder for HeldWaitSpan after the real call queues behind it, sampling every
// 20 ms the age of every backend of this database whose statement is like the pattern. It requires
// no transaction of the call over 5 s, then releases the holder and requires the call to succeed.
// Each test has its own database, so another test's wait cannot satisfy the queue check or change
// the measured age.
func RowWait(t testing.TB, database *store.Store, like string, take func(context.Context, pgx.Tx) error, call func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if err := take(ctx, holder); err != nil {
		t.Fatal(err)
	}
	pid := holder.Conn().PgConn().PID()
	answered := make(chan error, 1)
	go func() { answered <- call(ctx) }()
	testwait.Until(t, "the row write to queue behind its holder", func() (int, bool) {
		select {
		case err := <-answered:
			t.Fatalf("the write answered before waiting for the held row: %v", err)
		default:
		}
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and pid <> $1
			and query like $2 and cardinality(pg_blocking_pids(pid)) > 0`, pid, like).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count, count > 0
	})
	timer := time.NewTimer(HeldWaitSpan)
	defer timer.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	var oldest time.Duration
hold:
	for {
		select {
		case err := <-answered:
			t.Fatalf("the write answered before release: %v", err)
		case <-timer.C:
			break hold
		case <-tick.C:
			var age float64
			if err := database.Pool.QueryRow(ctx, `select coalesce(max(extract(epoch from clock_timestamp() - xact_start)), 0)
				from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()
				and pid <> $1 and query like $2`, pid, like).Scan(&age); err != nil {
				t.Fatal(err)
			}
			oldest = max(oldest, time.Duration(age*float64(time.Second)))
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the row write after release", answered); err != nil {
		t.Fatal(err)
	}
	t.Logf("row held for %v; oldest sampled transaction %v", HeldWaitSpan, oldest)
	if oldest > 5*time.Second {
		t.Errorf("row writer transaction stayed open for %v, over 5s", oldest)
	}
}
