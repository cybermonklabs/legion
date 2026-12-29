package boardrank

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

func collidingProjects(t *testing.T, database *store.Store) (string, string) {
	t.Helper()
	var pair []string
	if err := database.Pool.QueryRow(context.Background(), `select array_agg(p order by p collate "C") from (
		select p from (select 'K' || n as p from generate_series(1, 400000) as n) names
		where hashtext('issue-rank:' || p) = (
			select hashtext('issue-rank:' || ('K' || n)) from generate_series(1, 400000) as n
			group by 1 having count(*) > 1 limit 1)
		limit 2) found`).Scan(&pair); err != nil || len(pair) != 2 {
		t.Fatalf("find two project names of one rank key: %v %v", pair, err)
	}
	return pair[0], pair[1]
}

func heldKeys(t *testing.T, database *store.Store, tx pgx.Tx, projects ...string) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select distinct k from (
		select hashtext('issue-rank:' || p)::bigint as k from unnest($1::text[]) as p) keys
		where exists (select from pg_locks where pid = $2 and granted and locktype = 'advisory' and objsubid = 1
			and classid = ((k >> 32) & 4294967295)::oid and objid = (k & 4294967295)::oid)
		order by k`, projects, tx.Conn().PgConn().PID())
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func distinctKeys(t *testing.T, database *store.Store, projects ...string) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select distinct hashtext('issue-rank:' || p)::bigint as k from unnest($1::text[]) as p order by k`, projects)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

func begin(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func TestRankKeysAreTakenOnceEachInKeyOrder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	p, q := collidingProjects(t, database)
	projects := []string{"TT", p, "AA", q, "TT"}
	want := distinctKeys(t, database, projects...)
	if len(want) != 3 {
		t.Fatalf("keys of %v: %v, want three distinct", projects, want)
	}
	locked := begin(t, database)
	if err := Lock(context.Background(), locked, "AA"); err != nil {
		t.Fatal(err)
	}
	if got, one := heldKeys(t, database, locked, projects...), distinctKeys(t, database, "AA"); !slices.Equal(got, one) {
		t.Fatalf("Lock of AA holds %v, want %v", got, one)
	}
	if err := locked.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	holder := begin(t, database)
	if _, err := holder.Exec(context.Background(), `select pg_advisory_xact_lock($1::bigint)`, want[1]); err != nil {
		t.Fatal(err)
	}
	waiting := begin(t, database)
	waited := make(chan error, 1)
	go func() { waited <- Lock(context.Background(), waiting, projects...) }()
	testwait.Eventually(t, "Lock to queue behind the held key", func() bool {
		select {
		case err := <-waited:
			t.Fatalf("Lock returned %v before it queued behind the held key", err)
		default:
		}
		count, err := storetest.LockWaiters(context.Background(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return count == 1
	})
	if got := heldKeys(t, database, waiting, projects...); !slices.Equal(got, want[:1]) {
		t.Fatalf("Lock that waits at key %d holds %v, want only the key below it %v", want[1], got, want[:1])
	}
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "Lock once the key is free", waited); err != nil {
		t.Fatalf("Lock once the key is free: %v", err)
	}
	if got := heldKeys(t, database, waiting, projects...); !slices.Equal(got, want) {
		t.Fatalf("Lock of %v holds %v, want %v", projects, got, want)
	}
}
