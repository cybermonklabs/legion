package boardrank

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

func rankLockStore(t *testing.T, shadowed bool) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if !shadowed {
		return database
	}
	if _, err := database.Pool.Exec(t.Context(), `create function public.hashtext(pg_catalog.text) returns pg_catalog.int4 language sql immutable as $$ select pg_catalog.hashtext($1) # (-1) $$`); err != nil {
		t.Fatal(err)
	}
	shadow := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "public,pg_catalog"
	})
	var contrasts bool
	if err := shadow.Pool.QueryRow(t.Context(), `select hashtext('lock-key'::pg_catalog.text) <> pg_catalog.hashtext('lock-key'::pg_catalog.text)`).Scan(&contrasts); err != nil || !contrasts {
		t.Fatalf("the public hash contrasts with the catalog hash: %t, %v", contrasts, err)
	}
	return shadow
}

func collidingProjects(t *testing.T, database *store.Store) (string, string) {
	t.Helper()
	var pair []string
	if err := database.Pool.QueryRow(context.Background(), `select array_agg(p order by p collate "C") from (
		select p from (select 'K' || n as p from generate_series(1, 400000) as n) names
		where pg_catalog.hashtext('issue-rank:' OPERATOR(pg_catalog.||) p) = (
			select pg_catalog.hashtext('issue-rank:' OPERATOR(pg_catalog.||) ('K' || n)) from generate_series(1, 400000) as n
			group by 1 having count(*) > 1 limit 1)
		limit 2) found`).Scan(&pair); err != nil || len(pair) != 2 {
		t.Fatalf("find two project names of one rank key: %v %v", pair, err)
	}
	return pair[0], pair[1]
}

func heldKeys(t *testing.T, tx pgx.Tx, projects ...string) []int64 {
	t.Helper()
	rows, err := tx.Query(context.Background(), `select distinct k from (
		select pg_catalog.hashtext('issue-rank:' OPERATOR(pg_catalog.||) p)::bigint as k from unnest($1::text[]) as p) keys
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
	rows, err := database.Pool.Query(context.Background(), `select distinct pg_catalog.hashtext('issue-rank:' OPERATOR(pg_catalog.||) p)::bigint as k from unnest($1::text[]) as p order by k`, projects)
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
	for _, path := range []string{"default", "shadowed"} {
		t.Run(path, func(t *testing.T) {
			database := rankLockStore(t, path == "shadowed")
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
			for _, project := range projects {
				if distinctKeys(t, database, project)[0] == want[1] {
					if err := Lock(context.Background(), holder, project); err != nil {
						t.Fatal(err)
					}
					break
				}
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
		})
	}
}

func TestWaitKeyWaitsForTheKeyAloneAndReleasesIt(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"default", "shadowed"} {
		t.Run(path, func(t *testing.T) {
			database := rankLockStore(t, path == "shadowed")
			key := distinctKeys(t, database, "AA")[0]
			holder := begin(t, database)
			if _, err := holder.Exec(context.Background(), `select pg_catalog.pg_advisory_xact_lock($1::pg_catalog.int8)`, key); err != nil {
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
			if err := after.QueryRow(context.Background(), `select pg_catalog.pg_try_advisory_xact_lock($1::pg_catalog.int8)`, key).Scan(&granted); err != nil || !granted {
				t.Fatalf("the key after WaitKey returned: granted %t, %v; want it free", granted, err)
			}
		})
	}
}

func awaitWaiter(t *testing.T, holder pgx.Tx, waited chan error) {
	t.Helper()
	testwait.Eventually(t, "WaitKey to queue behind the held key", func() bool {
		select {
		case err := <-waited:
			t.Fatalf("WaitKey returned %v before it queued behind the held key", err)
		default:
		}
		count, err := storetest.LockWaiters(context.Background(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return count == 1
	})
}
