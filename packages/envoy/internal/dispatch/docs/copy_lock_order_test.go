package docs

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func TestProjectsInLockOrderFollowsTheLockID(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"default", "shadowed"} {
		t.Run(path, func(t *testing.T) {
			database := lockHashStore(t, storetest.Open(t), path == "shadowed")
			ctx := context.Background()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			for _, c := range []struct{ in, want []string }{
				{[]string{"CCKH", "KLVN", "CCKH"}, []string{"KLVN", "CCKH"}},
				{[]string{"MBHM", "HNDC"}, []string{"HNDC", "MBHM"}},
			} {
				got, err := ProjectsInLockOrder(ctx, tx, c.in)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, c.want) {
					t.Fatalf("ProjectsInLockOrder(%v) = %v, want %v", c.in, got, c.want)
				}
				for _, project := range got {
					if err := lockProjectCopies(ctx, tx, artifactOwner{Project: project}); err != nil {
						t.Fatal(err)
					}
					var held bool
					if err := tx.QueryRow(ctx, `select exists (
				select from pg_catalog.pg_locks where pid = pg_catalog.pg_backend_pid()
					and locktype = 'advisory' and granted and objsubid = 2
					and classid::pg_catalog.int8 = $1::pg_catalog.int8 and objid = pg_catalog.hashtext($2::pg_catalog.text)::pg_catalog.oid
			)`, copiedAsksLockNamespace, project).Scan(&held); err != nil || !held {
						t.Fatalf("the project %s has its catalog key held: %t, %v", project, held, err)
					}
				}
			}
			if got, err := ProjectsInLockOrder(ctx, tx, nil); err != nil || got != nil {
				t.Fatalf("ProjectsInLockOrder(nil) = %v, %v, want nil, nil", got, err)
			}
		})
	}
}
