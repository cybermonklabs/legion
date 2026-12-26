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

func rankLockStore(t *testing.T, binding string) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	var setup, contrast string
	switch binding {
	case "default":
		return database
	case "shadowed":
		setup = `create function public.hashtext(pg_catalog.text) returns pg_catalog.int4 language sql immutable as $$ select pg_catalog.hashtext($1) # (-1) $$`
		contrast = `select hashtext('lock-key') <> pg_catalog.hashtext('lock-key')`
	case "concatenation":
		setup = `create function public.rank_concat(pg_catalog.text, pg_catalog.text) returns pg_catalog.text
			language sql immutable as $$ select pg_catalog.textcat(pg_catalog.textcat($1, '~'), $2) $$;
			create operator public.|| (leftarg = pg_catalog.text, rightarg = pg_catalog.text, function = public.rank_concat)`
		contrast = `select ('issue-rank:'::pg_catalog.text || 'AA'::pg_catalog.text) <> pg_catalog.textcat('issue-rank:', 'AA')`
	case "advisory":
		setup = `create function public.pg_advisory_xact_lock(pg_catalog.int8) returns void
			language sql as $$ select pg_catalog.pg_advisory_xact_lock($1 + 1) $$;
			create function public.pg_try_advisory_xact_lock(pg_catalog.int8) returns boolean
			language sql as $$ select pg_catalog.pg_try_advisory_xact_lock($1 + 1) $$`
	case "text cast":
		setup = `create domain public.text as pg_catalog.text;
			create function public.unnest(public.text[]) returns setof pg_catalog.text
			language sql immutable as $$
				select pg_catalog.textcat('~', p::pg_catalog.text) from pg_catalog.unnest($1) as p
			$$`
		contrast = `select (select p from unnest(array['AA']::text[]) as p) <> 'AA'::pg_catalog.text`
	default:
		t.Fatalf("unknown rank binding %q", binding)
	}
	if _, err := database.Pool.Exec(t.Context(), setup); err != nil {
		t.Fatal(err)
	}
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "public,pg_catalog"
		if binding == "text cast" {
			config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
		}
	})
	if contrast != "" {
		var contrasts bool
		if err := database.Pool.QueryRow(t.Context(), contrast).Scan(&contrasts); err != nil || !contrasts {
			t.Fatalf("the fixture contrasts with catalog resolution: %t, %v", contrasts, err)
		}
	} else {
		tx := begin(t, database)
		if _, err := tx.Exec(t.Context(), `select pg_advisory_xact_lock(710001::bigint)`); err != nil {
			t.Fatal(err)
		}
		var shifted bool
		if err := tx.QueryRow(t.Context(), `select exists (select from pg_catalog.pg_locks
			where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory' and granted
				and objsubid = 1 and classid = 0 and objid = 710002)`).Scan(&shifted); err != nil || !shifted {
			t.Fatalf("the public advisory function shifts its identity: %t, %v", shifted, err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return database
}

func collidingProjects(t *testing.T, database *store.Store) (string, string) {
	t.Helper()
	var pair []string
	if err := database.Pool.QueryRow(context.Background(), `with names as materialized (
		select 'K' || n as p from generate_series(1, 400000) as n
	), keyed as materialized (
		select names.p, hashtext('issue-rank:' || resolved.p) as k
		from names cross join lateral unnest(array[names.p]::text[]) as resolved(p)
	)
	select array_agg(p order by p collate "C") from (
		select p from keyed where k = (select k from keyed group by k having count(*) > 1 limit 1)
		limit 2) found`).Scan(&pair); err != nil || len(pair) != 2 {
		t.Fatalf("find two project names of one rank key: %v %v", pair, err)
	}
	return pair[0], pair[1]
}

func heldKeys(t *testing.T, tx pgx.Tx, offset int64, projects ...string) []int64 {
	t.Helper()
	rows, err := tx.Query(context.Background(), `select distinct k from (
		select hashtext('issue-rank:' || p)::bigint as k from unnest($1::text[]) as p) keys
		where exists (select from pg_locks where pid = pg_backend_pid() and granted and locktype = 'advisory' and objsubid = 1
			and classid = (((k + $2::bigint) >> 32) & 4294967295)::oid and objid = ((k + $2::bigint) & 4294967295)::oid)
		order by k`, projects, offset)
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
	for _, path := range []string{"default", "shadowed", "concatenation", "advisory", "text cast"} {
		t.Run(path, func(t *testing.T) {
			database := rankLockStore(t, path)
			var offset int64
			if path == "advisory" {
				offset = 1
			}
			p, q := collidingProjects(t, database)
			projects := []string{"TT", p, "AA", q, "TT"}
			want := distinctKeys(t, database, projects...)
			if len(want) != 3 {
				t.Fatalf("keys of %v: %v, want three distinct", projects, want)
			}
			if path != "text cast" {
				locked := begin(t, database)
				if err := Lock(t.Context(), locked, "AA"); err != nil {
					t.Fatal(err)
				}
				if got, one := heldKeys(t, locked, offset, projects...), distinctKeys(t, database, "AA"); !slices.Equal(got, one) {
					t.Fatalf("Lock of AA holds %v, want %v", got, one)
				}
				if err := locked.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			tried := begin(t, database)
			if err := TryRankKeys(context.Background(), tried, projects); err != nil {
				t.Fatalf("TryRankKeys with no key held: %v", err)
			}
			if got := heldKeys(t, tried, offset, projects...); !slices.Equal(got, want) {
				t.Fatalf("TryRankKeys holds %v, want %v", got, want)
			}
			if err := tried.Rollback(context.Background()); err != nil {
				t.Fatal(err)
			}
			holder := begin(t, database)
			for _, project := range projects {
				if distinctKeys(t, database, project)[0] == want[1] {
					if _, err := holder.Exec(t.Context(), previousRankTry, []string{project}); err != nil {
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
			if got := heldKeys(t, refused, offset, projects...); !slices.Equal(got, want[:1]) {
				t.Fatalf("TryRankKeys refused at key %d holds %v, want only the key below it %v", want[1], got, want[:1])
			}
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := TryRankKeys(t.Context(), refused, projects); err != nil {
				t.Fatalf("TryRankKeys after the previous release's holder ended: %v", err)
			}
			if got := heldKeys(t, refused, offset, projects...); !slices.Equal(got, want) {
				t.Fatalf("TryRankKeys after release holds %v, want %v", got, want)
			}
			t.Run("previous waiter", func(t *testing.T) {
				ctx, cancel := context.WithCancel(testwait.Context(t))
				defer cancel()
				waiter := begin(t, database)
				pid := waiter.Conn().PgConn().PID()
				done := make(chan error, 1)
				exited := make(chan struct{})
				go func() {
					defer close(exited)
					var contendedProject string
					var key int64
					if err := waiter.QueryRow(ctx, previousRankTry, []string{projects[0]}).Scan(&contendedProject, &key); err != nil {
						done <- err
						return
					}
					_, err := waiter.Exec(ctx, `select pg_advisory_xact_lock($1::bigint)`, key)
					done <- err
				}()
				defer func() {
					cancel()
					_ = refused.Rollback(context.Background())
					<-exited
				}()
				if err, early := storetest.WaitForQueuedBehind(t, refused, pid, done); early {
					t.Fatalf("the previous release acquired a current try-holder's key before release: %v", err)
				}
				if err := refused.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the previous rank waiter after release", done); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestWaitKeyWaitsForTheKeyAloneAndReleasesIt(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"default", "shadowed", "concatenation", "advisory"} {
		t.Run(path, func(t *testing.T) {
			database := rankLockStore(t, path)
			key := distinctKeys(t, database, "AA")[0]
			holder := begin(t, database)
			if _, err := holder.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, "AA"); err != nil {
				t.Fatal(err)
			}
			wait := func(cancelled bool) error {
				ctx, cancel := context.WithCancel(testwait.Context(t))
				defer cancel()
				waited := make(chan error, 1)
				exited := make(chan struct{})
				go func() {
					defer close(exited)
					waited <- WaitKey(ctx, database.Pool, &Contended{Project: "AA", Key: key})
				}()
				defer func() {
					cancel()
					_ = holder.Rollback(context.Background())
					<-exited
				}()
				awaitWaiter(t, holder, waited)
				if cancelled {
					cancel()
				} else if err := holder.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				return testwait.Receive(t, "WaitKey after release or cancellation", waited)
			}
			if err := wait(true); !errors.Is(err, context.Canceled) {
				t.Fatalf("a cancelled wait answered %v, want context.Canceled", err)
			}
			holder = begin(t, database)
			if _, err := holder.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, "AA"); err != nil {
				t.Fatal(err)
			}
			if err := wait(false); err != nil {
				t.Fatalf("WaitKey once the key is free: %v", err)
			}
			after := begin(t, database)
			var granted bool
			if err := after.QueryRow(t.Context(), `select pg_try_advisory_xact_lock($1::bigint)`, key).Scan(&granted); err != nil || !granted {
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

func TestRankLockExcludesThePreviousRelease(t *testing.T) {
	t.Parallel()
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name:       "Lock",
			Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/boardrank/lock.go:Lock",
			Previous:   `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`,
			Args:       []any{"MIXED"},
			Current: func(ctx context.Context, tx pgx.Tx) error {
				return Lock(ctx, tx, "MIXED")
			},
			Bindings: storetest.LegacyHashtext | storetest.LegacyConcat | storetest.LegacyAdvisory,
		},
		{
			Name:       "WaitKey",
			Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/boardrank/lock.go:WaitKey",
			Previous:   `select pg_advisory_xact_lock($1::bigint)`,
			Args:       []any{int64(710001)},
			Current: func(ctx context.Context, tx pgx.Tx) error {
				return lockKey(ctx, tx, 710001)
			},
			Bindings: storetest.LegacyAdvisory,
		},
	})
}

const previousRankTry = `with recursive keys as (
		select min(p) as p, hashtext('issue-rank:' || p)::bigint as k,
			row_number() over (order by hashtext('issue-rank:' || p)::bigint) as n
		from unnest($1::text[]) as p group by k
	), tries as (
		select keys.*, pg_try_advisory_xact_lock(k) as granted from keys where n = 1
		union all
		select keys.*, pg_try_advisory_xact_lock(keys.k)
		from tries join keys on keys.n = tries.n + 1 where tries.granted
	)
	select p, k from tries where not granted`
