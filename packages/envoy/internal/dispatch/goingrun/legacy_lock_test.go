package goingrun

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoingRunLocksExcludeIntegratedMain(t *testing.T) {
	t.Parallel()
	const provenance = "69fb9505be6f08b24993bef3f2ac4f61ff609cd4:packages/envoy/internal/dispatch/goingrun/"
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name: "instance runs", Provenance: provenance + "lease.go:instanceLock",
			Previous: `select pg_advisory_xact_lock(hashtextextended('going_agent:' || $1, 0))`, Args: []any{"binding-instance"},
			Current:  func(ctx context.Context, tx pgx.Tx) error { return lockInstanceRuns(ctx, tx, "binding-instance") },
			Bindings: storetest.LegacyExtended | storetest.LegacyConcat | storetest.LegacyAdvisory | storetest.LegacySeedOverload,
		},
		{
			Name: "person runs", Provenance: provenance + "run.go:personLock",
			Previous: `select pg_advisory_xact_lock(hashtextextended('going_runs:' || $1, 0))`, Args: []any{"binding-person"},
			Current:  func(ctx context.Context, tx pgx.Tx) error { return lockPersonRuns(ctx, tx, "binding-person") },
			Bindings: storetest.LegacyExtended | storetest.LegacyConcat | storetest.LegacyAdvisory | storetest.LegacySeedOverload,
		},
	})
}

func TestGoingRunTryLockExcludesEarlierHolders(t *testing.T) {
	t.Parallel()
	for _, binding := range []struct {
		name, setup, contrast string
	}{
		{name: "ordinary"},
		{
			name: "public hashtextextended",
			setup: `create function public.hashtextextended(pg_catalog.text, pg_catalog.int8) returns pg_catalog.int8
				language sql immutable as $$ select pg_catalog.hashtextextended($1, $2) # (-1)::pg_catalog.int8 $$`,
			contrast: `select hashtextextended('lock-key', 0) <> pg_catalog.hashtextextended('lock-key', 0)`,
		},
		{
			name: "public concatenation",
			setup: `create function public.try_lock_concat(pg_catalog.text, pg_catalog.text) returns pg_catalog.text
				language sql immutable as $$ select pg_catalog.textcat(pg_catalog.textcat($1, '~'), $2) $$;
				create operator public.|| (leftarg = pg_catalog.text, rightarg = pg_catalog.text, function = public.try_lock_concat)`,
			contrast: `select ('left'::pg_catalog.text || 'right'::pg_catalog.text) <> pg_catalog.textcat('left', 'right')`,
		},
		{
			name: "public advisory",
			setup: `create function public.pg_advisory_xact_lock(pg_catalog.int8) returns void
				language sql as $$ select pg_catalog.pg_advisory_xact_lock($1 + 1) $$;
				create function public.pg_try_advisory_xact_lock(pg_catalog.int8) returns boolean
				language sql as $$ select pg_catalog.pg_try_advisory_xact_lock($1 + 1) $$`,
		},
		{
			name: "public seed overload",
			setup: `create function public.hashtextextended(pg_catalog.text, pg_catalog.int4) returns pg_catalog.int8
				language sql immutable as $$ select pg_catalog.hashtextextended($1, $2::pg_catalog.int8) # (-1)::pg_catalog.int8 $$`,
			contrast: `select hashtextextended('lock-key', 0) <> pg_catalog.hashtextextended('lock-key', 0)`,
		},
	} {
		t.Run(binding.name, func(t *testing.T) {
			database := storetest.Open(t)
			ctx := t.Context()
			if binding.setup != "" {
				if _, err := database.Pool.Exec(ctx, binding.setup); err != nil {
					t.Fatal(err)
				}
				database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
					config.ConnConfig.RuntimeParams["search_path"] = "public,pg_catalog"
				})
				if binding.name == "public advisory" {
					probe, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer probe.Rollback(context.Background())
					if _, err := probe.Exec(ctx, `select pg_advisory_xact_lock(710001::pg_catalog.int8)`); err != nil {
						t.Fatal(err)
					}
					var shifted bool
					if err := probe.QueryRow(ctx, `select exists (select from pg_catalog.pg_locks
						where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory' and granted
							and classid = 0 and objid = 710002 and objsubid = 1)`).Scan(&shifted); err != nil || !shifted {
						t.Fatalf("the public advisory shifts the held identity: %t, %v", shifted, err)
					}
					if err := probe.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
				} else {
					var contrasts bool
					if err := database.Pool.QueryRow(ctx, binding.contrast).Scan(&contrasts); err != nil || !contrasts {
						t.Fatalf("the public binding contrasts with the catalog: %t, %v", contrasts, err)
					}
				}
			}
			for _, currentHolder := range []bool{false, true} {
				t.Run(fmt.Sprintf("current-holder=%t", currentHolder), func(t *testing.T) {
					holder, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer holder.Rollback(context.Background())
					waiter, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer waiter.Rollback(context.Background())
					if currentHolder {
						err = lockPersonRuns(ctx, holder, "binding-person")
					} else {
						_, err = holder.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('going_runs:' || $1, 0))`, "binding-person")
					}
					if err != nil {
						t.Fatal(err)
					}
					var identity string
					if err := holder.QueryRow(ctx, `select classid::text || ':' || objid::text || ':' || objsubid::text
						from pg_catalog.pg_locks where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory' and granted`).Scan(&identity); err != nil {
						t.Fatal(err)
					}
					query := tryPersonLock
					if currentHolder {
						query = `select pg_try_advisory_xact_lock(hashtextextended('going_runs:' || $1, 0))`
					}
					var locked bool
					if err := waiter.QueryRow(ctx, query, "binding-person").Scan(&locked); err != nil || locked {
						t.Fatalf("the try call beside the earlier holder acquired %t: %v", locked, err)
					}
					if err := holder.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					if err := waiter.QueryRow(ctx, query, "binding-person").Scan(&locked); err != nil || !locked {
						t.Fatalf("the try call after release acquired %t: %v", locked, err)
					}
					var held bool
					if err := waiter.QueryRow(ctx, `select exists (select from pg_catalog.pg_locks
						where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory' and granted
							and classid::text || ':' || objid::text || ':' || objsubid::text = $1)`, identity).Scan(&held); err != nil || !held {
						t.Fatalf("the try call holds the earlier identity %s: %t, %v", identity, held, err)
					}
				})
			}
		})
	}
}
