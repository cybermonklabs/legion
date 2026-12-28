package docs

import (
	"cmp"
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func lockHashStore(t *testing.T, database *store.Store, shadowed bool) *store.Store {
	t.Helper()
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

func projectOrderStore(t *testing.T, path string) *store.Store {
	t.Helper()
	database := lockHashStore(t, storetest.Open(t), path == "shadowed")
	if path != "text cast" {
		return database
	}
	if _, err := database.Pool.Exec(t.Context(), `create domain public.text as pg_catalog.text;
		create function public.unnest(public.text[]) returns setof pg_catalog.text
		language sql immutable as $$
			select pg_catalog.textcat('~', p::pg_catalog.text) from pg_catalog.unnest($1) as p
		$$`); err != nil {
		t.Fatal(err)
	}
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "public,pg_catalog"
		config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	})
	var contrasts bool
	if err := database.Pool.QueryRow(t.Context(), `select (select p from unnest(array['AA']::text[]) as p) <> 'AA'::pg_catalog.text`).Scan(&contrasts); err != nil || !contrasts {
		t.Fatalf("the text-array cast selects the contrasting overload: %t, %v", contrasts, err)
	}
	return database
}

func TestProjectsInLockOrderFollowsTheLockID(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"default", "shadowed", "text cast"} {
		t.Run(path, func(t *testing.T) {
			database := projectOrderStore(t, path)
			ctx := context.Background()
			for _, c := range []struct{ in, want []string }{
				{[]string{"CCKH", "KLVN", "CCKH"}, []string{"KLVN", "CCKH"}},
				{[]string{"MBHM", "HNDC"}, []string{"HNDC", "MBHM"}},
				{[]string{"MBHM", "KLVN", "CCKH", "HNDC"}, []string{"HNDC", "KLVN", "CCKH", "MBHM"}},
			} {
				want := previousProjectLockOrder(t, database, c.in)
				if path == "default" && !slices.Equal(want, c.want) {
					t.Fatalf("the previous release's lock order of %v = %v, want %v", c.in, want, c.want)
				}
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
				got, err := ProjectsInLockOrder(ctx, tx, c.in)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("ProjectsInLockOrder(%v) = %v, want %v", c.in, got, want)
				}
				for _, project := range got {
					if err := lockProjectCopies(ctx, tx, artifactOwner{Project: project}); err != nil {
						t.Fatal(err)
					}
					var held bool
					if err := tx.QueryRow(ctx, `select exists (
				select from pg_catalog.pg_locks where pid = pg_catalog.pg_backend_pid()
					and locktype = 'advisory' and granted and objsubid = 2
					and classid::pg_catalog.int8 = $1::pg_catalog.int8 and objid = (hashtext($2)::bigint & 4294967295)::oid
			)`, copiedAsksLockNamespace, project).Scan(&held); err != nil || !held {
						t.Fatalf("the project %s has its previous-release key held: %t, %v", project, held, err)
					}
				}
				if err := tx.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if got, err := ProjectsInLockOrder(ctx, tx, nil); err != nil || got != nil {
				t.Fatalf("ProjectsInLockOrder(nil) = %v, %v, want nil, nil", got, err)
			}
		})
	}
}

func previousProjectLockOrder(t *testing.T, database *store.Store, projects []string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select p from unnest($1::text[]) as p`, projects)
	if err != nil {
		t.Fatal(err)
	}
	ordered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(ordered)
	ordered = slices.Compact(ordered)
	keys := make(map[string]int32, len(ordered))
	for _, project := range ordered {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(t.Context(), `select pg_advisory_xact_lock($1, hashtext($2))`, copiedAsksLockNamespace, project); err != nil {
			t.Fatal(err)
		}
		var key int64
		if err := tx.QueryRow(t.Context(), `select objid::bigint from pg_locks
			where pid = pg_backend_pid() and locktype = 'advisory' and granted and objsubid = 2
				and classid::bigint = $1`, copiedAsksLockNamespace).Scan(&key); err != nil {
			t.Fatal(err)
		}
		keys[project] = int32(key)
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	slices.SortFunc(ordered, func(a, b string) int {
		if order := cmp.Compare(keys[a], keys[b]); order != 0 {
			return order
		}
		return cmp.Compare(a, b)
	})
	return ordered
}

func TestProjectCopyLockExcludesThePreviousRelease(t *testing.T) {
	t.Parallel()
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name:       "project copied asks",
			Provenance: "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/docs/copied_asks.go:projectCopiesLock",
			Previous:   `select pg_advisory_xact_lock($1, hashtext($2))`,
			Args:       []any{copiedAsksLockNamespace, "MIXED"},
			Current: func(ctx context.Context, tx pgx.Tx) error {
				return lockProjectCopies(ctx, tx, artifactOwner{Project: "MIXED"})
			},
			Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory,
		},
	})
}
