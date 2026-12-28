package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// LegacyLock pairs an earlier production statement with its current operation.
type LegacyLock struct {
	Name       string
	Provenance string
	Previous   string
	Args       []any
	Current    func(context.Context, pgx.Tx) error
	Bindings   LegacyLockBinding
}

// RequireLegacyLocks checks both holder directions, the blocked advisory identity,
// and completion with that identity still held after the first transaction ends.
func RequireLegacyLocks(t *testing.T, database *store.Store, locks []LegacyLock) {
	t.Helper()
	for _, lock := range locks {
		t.Run(lock.Name, func(t *testing.T) {
			t.Logf("previous production statement: %s", lock.Provenance)
			for _, direction := range []string{"previous holder", "current holder"} {
				t.Run(direction, func(t *testing.T) {
					ctx, cancel := context.WithCancel(testwait.Context(t))
					defer cancel()
					holder, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = holder.Rollback(context.Background()) }()
					waiter, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = waiter.Rollback(context.Background()) }()
					previous := func(ctx context.Context, tx pgx.Tx) error {
						_, err := tx.Exec(ctx, lock.Previous, lock.Args...)
						return err
					}
					hold, wait := previous, lock.Current
					if direction == "current holder" {
						hold, wait = lock.Current, previous
					}
					if err := hold(ctx, holder); err != nil {
						t.Fatal(err)
					}
					pid := waiter.Conn().PgConn().PID()
					done := make(chan error, 1)
					exited := make(chan struct{})
					go func() {
						defer close(exited)
						done <- wait(ctx, waiter)
					}()
					defer func() {
						cancel()
						_ = holder.Rollback(context.Background())
						<-exited
					}()
					if err, early := WaitForQueuedBehind(t, holder, pid, done); early {
						t.Fatalf("the waiter answered while the earlier holder remained: %v", err)
					}
					var identity string
					if err := holder.QueryRow(ctx, `
						select h.classid::text || ':' || h.objid::text || ':' || h.objsubid::text
						from pg_catalog.pg_locks h join pg_catalog.pg_locks w
							on h.database = w.database and h.classid = w.classid
							and h.objid = w.objid and h.objsubid = w.objsubid
						where h.locktype = 'advisory' and w.locktype = 'advisory'
							and h.pid = pg_catalog.pg_backend_pid() and h.granted
							and w.pid = $1 and not w.granted
					`, pid).Scan(&identity); err != nil {
						t.Fatalf("the waiter must block on the holder's advisory identity: %v", err)
					}
					if err := holder.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					if err := testwait.Receive(t, "the legacy lock waiter after release", done); err != nil {
						t.Fatal(err)
					}
					var held bool
					if err := waiter.QueryRow(ctx, `
						select exists (select from pg_catalog.pg_locks
							where locktype = 'advisory' and pid = pg_catalog.pg_backend_pid() and granted
								and classid::text || ':' || objid::text || ':' || objsubid::text = $1)
					`, identity).Scan(&held); err != nil || !held {
						t.Fatalf("the completed waiter holds advisory identity %s: %t, %v", identity, held, err)
					}
				})
			}
		})
	}
}

// LegacyLockBinding identifies the SQL resolution categories a lock uses.
type LegacyLockBinding uint8

// The binding categories a restored lock statement resolves through.
const (
	LegacyHashtext LegacyLockBinding = 1 << iota
	LegacyExtended
	LegacyConcat
	LegacyAdvisory
	LegacySeedOverload
	LegacyTextCast
	LegacyTextArrayUnnest
)

// WithLegacyTextArrayUnnest installs the contrasting single-array binding for compatibility tests.
func WithLegacyTextArrayUnnest(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create function public.unnest(pg_catalog.text[]) returns setof pg_catalog.text
		language sql immutable as $$
			select pg_catalog.textcat('legacy:', tied.login)
			from pg_catalog.unnest($1) as tied(login)
		$$`); err != nil {
		t.Fatal(err)
	}
	database = Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "public,pg_catalog"
	})
	var contrasts bool
	if err := database.Pool.QueryRow(t.Context(), `
		select array(select tied.login from unnest(array['bob', 'alice', 'bob']::pg_catalog.text[]) as tied(login))
				= array['legacy:bob', 'legacy:alice', 'legacy:bob']::pg_catalog.text[]
			and array(select tied.login from pg_catalog.unnest(array['bob', 'alice', 'bob']::pg_catalog.text[]) as tied(login))
				= array['bob', 'alice', 'bob']::pg_catalog.text[]
	`).Scan(&contrasts); err != nil || !contrasts {
		t.Fatalf("the public text-array unnest preserves order and duplicates with prefixed logins: %t, %v", contrasts, err)
	}
	return database
}

// RequireLegacyLockBindings checks ordinary resolution separately from each
// applicable public-first binding, including a contrasting result for the fixture.
func RequireLegacyLockBindings(t *testing.T, locks []LegacyLock) {
	t.Helper()
	for _, binding := range []struct {
		name     string
		category LegacyLockBinding
		setup    string
		contrast string
	}{
		{name: "ordinary"},
		{
			name: "public hashtext", category: LegacyHashtext,
			setup: `create function public.hashtext(pg_catalog.text) returns pg_catalog.int4
				language sql immutable as $$ select pg_catalog.hashtext($1) # (-1) $$`,
			contrast: `select hashtext('lock-key') <> pg_catalog.hashtext('lock-key')`,
		},
		{
			name: "public hashtextextended", category: LegacyExtended,
			setup: `create function public.hashtextextended(pg_catalog.text, pg_catalog.int8) returns pg_catalog.int8
				language sql immutable as $$ select pg_catalog.hashtextextended($1, $2) # (-1)::pg_catalog.int8 $$`,
			contrast: `select hashtextextended('lock-key', 0) <> pg_catalog.hashtextextended('lock-key', 0)`,
		},
		{
			name: "public concatenation", category: LegacyConcat,
			setup: `create function public.legacy_lock_concat(pg_catalog.text, pg_catalog.text) returns pg_catalog.text
				language sql immutable as $$ select pg_catalog.textcat(pg_catalog.textcat($1, '~'), $2) $$;
				create operator public.|| (leftarg = pg_catalog.text, rightarg = pg_catalog.text,
					function = public.legacy_lock_concat)`,
			contrast: `select ('left'::pg_catalog.text || 'right'::pg_catalog.text) <> pg_catalog.textcat('left', 'right')`,
		},
		{
			name: "public advisory", category: LegacyAdvisory,
			setup: `create function public.pg_advisory_xact_lock(pg_catalog.int8) returns void
				language sql as $$ select pg_catalog.pg_advisory_xact_lock($1 + 1) $$;
				create function public.pg_advisory_xact_lock_shared(pg_catalog.int8) returns void
				language sql as $$ select pg_catalog.pg_advisory_xact_lock_shared($1 + 1) $$;
				create function public.pg_advisory_xact_lock(pg_catalog.int4, pg_catalog.int4) returns void
				language sql as $$ select pg_catalog.pg_advisory_xact_lock($1, $2 + 1) $$;
				create function public.pg_advisory_xact_lock_shared(pg_catalog.int4, pg_catalog.int4) returns void
				language sql as $$ select pg_catalog.pg_advisory_xact_lock_shared($1, $2 + 1) $$;
				create function public.pg_try_advisory_xact_lock(pg_catalog.int8) returns boolean
				language sql as $$ select pg_catalog.pg_try_advisory_xact_lock($1 + 1) $$`,
		},
		{
			name: "public seed overload", category: LegacySeedOverload,
			setup: `create function public.hashtextextended(pg_catalog.text, pg_catalog.int4) returns pg_catalog.int8
				language sql immutable as $$ select pg_catalog.hashtextextended($1, $2::pg_catalog.int8) # (-1)::pg_catalog.int8 $$`,
			contrast: `select hashtextextended('lock-key', 0) <> pg_catalog.hashtextextended('lock-key', 0)`,
		},
		{
			name: "public text cast", category: LegacyTextCast,
			setup: `create domain public.text as pg_catalog.text;
				create function public.hashtext(public.text) returns pg_catalog.int4
				language sql immutable as $$ select pg_catalog.hashtext($1::pg_catalog.text) # (-1) $$`,
			contrast: `select hashtext('lock-key'::text) <> pg_catalog.hashtext('lock-key'::pg_catalog.text)`,
		},
		{name: "public text-array unnest", category: LegacyTextArrayUnnest},
	} {
		var applicable []LegacyLock
		for _, lock := range locks {
			if binding.category == 0 || lock.Bindings&binding.category != 0 {
				applicable = append(applicable, lock)
			}
		}
		if len(applicable) == 0 {
			continue
		}
		t.Run(binding.name, func(t *testing.T) {
			database := Open(t)
			if binding.category == LegacyTextArrayUnnest {
				database = WithLegacyTextArrayUnnest(t, database)
			} else if binding.category != 0 {
				if _, err := database.Pool.Exec(t.Context(), binding.setup); err != nil {
					t.Fatal(err)
				}
				database = Reopened(t, database, func(config *pgxpool.Config) {
					config.ConnConfig.RuntimeParams["search_path"] = "public,pg_catalog"
					if binding.category == LegacyTextCast {
						config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
					}
				})
				if binding.category == LegacyAdvisory {
					probe, err := database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = probe.Rollback(context.Background()) }()
					if _, err := probe.Exec(t.Context(), `
						select pg_advisory_xact_lock(710001::pg_catalog.int8), pg_advisory_xact_lock(710001, 1),
							pg_advisory_xact_lock_shared(720001::pg_catalog.int8), pg_advisory_xact_lock_shared(720001, 1),
							pg_try_advisory_xact_lock(730001::pg_catalog.int8)`); err != nil {
						t.Fatal(err)
					}
					var contrasts bool
					if err := probe.QueryRow(t.Context(), `
						select count(*) = 5 from pg_catalog.pg_locks
						where pid = pg_catalog.pg_backend_pid() and locktype = 'advisory' and granted
							and ((objsubid = 1 and classid = 0 and objid in (710002, 720002, 730002))
								or (objsubid = 2 and classid in (710001, 720001) and objid = 2))
					`).Scan(&contrasts); err != nil || !contrasts {
						t.Fatalf("the public advisory functions shift all five identities: %t, %v", contrasts, err)
					}
					if err := probe.Rollback(t.Context()); err != nil {
						t.Fatal(err)
					}
				} else {
					var contrasts bool
					if err := database.Pool.QueryRow(t.Context(), binding.contrast).Scan(&contrasts); err != nil || !contrasts {
						t.Fatalf("the fixture must contrast with catalog resolution: %t, %v", contrasts, err)
					}
				}
			}
			RequireLegacyLocks(t, database, applicable)
		})
	}
}
