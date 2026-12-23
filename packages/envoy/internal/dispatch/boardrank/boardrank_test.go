package boardrank

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockassert"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

// collidingProjects finds two project names whose board rank keys are one key.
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

// heldKeys is the board rank keys of projects that tx's backend holds, in key order.
func heldKeys(t *testing.T, tx pgx.Tx, projects ...string) []int64 {
	t.Helper()
	rows, err := tx.Query(context.Background(), `select distinct k from (
		select hashtext('issue-rank:' || p)::bigint as k from unnest($1::text[]) as p) keys
		where exists (select from pg_locks where pid = pg_backend_pid() and granted and locktype = 'advisory' and objsubid = 1
			and classid = ((k >> 32) & 4294967295)::oid and objid = (k & 4294967295)::oid)
		order by k`, projects)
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

// Lock holds its one project's key alone; TryRankKeys takes each distinct key once, also for two
// names of one key and a name named twice, and answers the lowest held key and holds no key above
// it.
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
	if got, one := heldKeys(t, locked, projects...), distinctKeys(t, database, "AA"); !slices.Equal(got, one) {
		t.Fatalf("Lock of AA holds %v, want %v", got, one)
	}
	if err := locked.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	tried := begin(t, database)
	if err := TryRankKeys(context.Background(), tried, projects); err != nil {
		t.Fatalf("TryRankKeys with no key held: %v", err)
	}
	if got := heldKeys(t, tried, projects...); !slices.Equal(got, want) {
		t.Fatalf("TryRankKeys holds %v, want %v", got, want)
	}
	if err := tried.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	holder := begin(t, database)
	if _, err := holder.Exec(context.Background(), `select pg_advisory_xact_lock($1::bigint)`, want[1]); err != nil {
		t.Fatal(err)
	}
	refused := begin(t, database)
	err := TryRankKeys(context.Background(), refused, projects)
	var contended *Contended
	if !errors.As(err, &contended) || contended.Key != want[1] {
		t.Fatalf("TryRankKeys with key %d held answered %v, want that key contended", want[1], err)
	}
	if got := heldKeys(t, refused, projects...); !slices.Equal(got, want[:1]) {
		t.Fatalf("TryRankKeys refused at key %d holds %v, want only the key below it %v", want[1], got, want[:1])
	}
}

// WaitKey returns once the key is free, and holds nothing when it returns; a cancelled context
// ends its wait.
func TestWaitKeyWaitsForTheKeyAloneAndReleasesIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	key := distinctKeys(t, database, "AA")[0]
	holder := begin(t, database)
	if _, err := holder.Exec(context.Background(), `select pg_advisory_xact_lock($1::bigint)`, key); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	waited := make(chan error, 1)
	go func() { waited <- WaitKey(ctx, database.Pool, &Contended{Project: "AA", Key: key}) }()
	awaitWaiter(t, holder, waited)
	cancel()
	if err := <-waited; !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled wait answered %v, want context.Canceled", err)
	}
	waited = make(chan error, 1)
	go func() { waited <- WaitKey(context.Background(), database.Pool, &Contended{Project: "AA", Key: key}) }()
	awaitWaiter(t, holder, waited)
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := <-waited; err != nil {
		t.Fatalf("WaitKey once the key is free: %v", err)
	}
	after := begin(t, database)
	var granted bool
	if err := after.QueryRow(context.Background(), `select pg_try_advisory_xact_lock($1::bigint)`, key).Scan(&granted); err != nil || !granted {
		t.Fatalf("the key after WaitKey returned: granted %t, %v; want it free", granted, err)
	}
}

// awaitWaiter waits for one backend to queue behind holder's lock, and fails the test at once
// where the WaitKey call that should queue there returns first: it never waited.
func awaitWaiter(t *testing.T, holder pgx.Tx, waited chan error) {
	t.Helper()
	testwait.Eventually(t, "WaitKey to queue behind the held key", func() bool {
		select {
		case err := <-waited:
			t.Fatalf("WaitKey returned %v before it queued behind the held key", err)
		default:
		}
		count, err := lockassert.LockWaiters(context.Background(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return count == 1
	})
}
