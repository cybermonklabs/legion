package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestTheOwnerLockReadsNoFleetAndTakesNoGate(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx := t.Context()
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	t.Run("function definition", func(t *testing.T) {
		var definition string
		if err := database.Pool.QueryRow(t.Context(), `
			select pg_get_functiondef('public.owner_lock(text,integer,text[],double precision,double precision)'::regprocedure)
		`).Scan(&definition); err != nil {
			t.Fatalf("read owner_lock's definition: %v", err)
		}
		for _, forbidden := range []string{"owner_lock_fleet", "server_processes", "owner_lock_legacy_mark", "pg_try_advisory_xact_lock_shared"} {
			if strings.Contains(strings.ToLower(definition), forbidden) {
				t.Errorf("owner_lock's definition still names %s", forbidden)
			}
		}
	})
	t.Run("retired objects", func(t *testing.T) {
		rows, err := database.Pool.Query(t.Context(), `
			select proname from pg_proc join pg_namespace on pg_namespace.oid = pronamespace
			where nspname = 'public' and proname in ('owner_lock_fleet', 'owner_lock_fleet_read',
				'owner_lock_legacy_arrival', 'owner_lock_legacy_registration')
			order by proname`)
		if err != nil {
			t.Fatalf("look up retired fleet functions: %v", err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read retired fleet functions: %v", err)
		}
		for _, name := range names {
			t.Errorf("public.%s still exists", name)
		}
		var exists bool
		if err := database.Pool.QueryRow(t.Context(), `select to_regclass('public.owner_lock_legacy_mark') is not null`).Scan(&exists); err != nil {
			t.Fatalf("look up the legacy mark table: %v", err)
		}
		if exists {
			t.Error("public.owner_lock_legacy_mark still exists")
		}
	})
	t.Run("held gate", func(t *testing.T) {
		ctx := t.Context()
		if _, err := database.Pool.Exec(ctx, `
			insert into projects (key, name, default_assignee) values ('TEST', 'Test project', 'alice@example.com');
			insert into issues (key, number, project_key, rank, title, created_by)
			values ('TEST-1', 1, 'TEST', 'a', 'Issue', '{}')`); err != nil {
			t.Fatalf("seed the issue to lock: %v", err)
		}
		gate, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the old gate holder: %v", err)
		}
		t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
		// The legacy SQL uses 1331121735 (0x4F574E47). Its shared try fails while this
		// transaction holds the gate, so at the base LockOwner takes the issue row.
		if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(1331121735, 0)`); err != nil {
			t.Fatalf("hold the old gate exclusively: %v", err)
		}

		writer, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the owner lock holder: %v", err)
		}
		t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
		lockCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		const issue = "TEST-1"
		if err := LockOwner(lockCtx, writer, IssueOwner(issue)); err != nil {
			t.Fatalf("LockOwner did not return with the old gate held: %v", err)
		}
		var key string
		if err := database.Pool.QueryRow(ctx, `select key from issues where key = $1 for no key update nowait`, issue).Scan(&key); err != nil {
			t.Fatalf("a third session could not lock %s's row while LockOwner and the old gate were held: %v", issue, err)
		}
	})
}

func TestTheLastReleasesOwnerLockStatementsRunOnTheNewSchema(t *testing.T) {
	t.Parallel()
	database := openEmptyTestStore(t)
	ctx := t.Context()
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// The three statements as shipped by legion-envoy-v35.89.0 in store/ownerlock.go.
	const (
		exclusive = `select locked_key, legacy_fleet from public.owner_lock('exclusive', $1, $2::text[], $3, $4) as owner_lock`
		shared    = `select locked_key, legacy_fleet from public.owner_lock('shared', $1, $2::text[], $3, $4) as owner_lock`
		try       = `select locked_key, legacy_fleet from public.owner_lock('try', $1, $2::text[], $3, $4) as owner_lock`
	)
	for _, mode := range []struct {
		name, statement, lockMode string
	}{
		{"exclusive", exclusive, "ExclusiveLock"},
		{"shared", shared, "ShareLock"},
		{"try", try, "ExclusiveLock"},
	} {
		t.Run(mode.name, func(t *testing.T) {
			ctx := t.Context()
			keys := []string{"issue:TEST-2", "issue:TEST-3", "issue:TEST-1"}
			wantKeys := keys
			if mode.name == "try" {
				blocker, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer blocker.Rollback(ctx)
				if _, err := blocker.Exec(ctx, `select pg_advisory_xact_lock($1, hashtext($2))`, OwnerLockNamespace, keys[1]); err != nil {
					t.Fatalf("hold the middle key: %v", err)
				}
				wantKeys = []string{keys[0], keys[2]}
			} else {
				keys = append(keys, keys[0])
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			rows, err := tx.Query(ctx, mode.statement, OwnerLockNamespace, keys, 600.0, 3600.0)
			if err != nil {
				t.Fatal(err)
			}
			type answer struct {
				key    *string
				legacy bool
			}
			got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (answer, error) {
				var a answer
				err := row.Scan(&a.key, &a.legacy)
				return a, err
			})
			if err != nil {
				t.Fatal(err)
			}
			wantRows := 1
			if mode.name == "try" {
				wantRows = len(wantKeys)
			}
			if len(got) != wantRows {
				t.Fatalf("owner_lock returned %d rows, want %d", len(got), wantRows)
			}
			for i, row := range got {
				if row.legacy {
					t.Errorf("row %d returned legacy_fleet = true, want false", i)
				}
				if mode.name == "try" {
					if row.key == nil || *row.key != wantKeys[i] {
						t.Errorf("try row %d: want key %q in caller order, got %+v", i, wantKeys[i], row.key)
					}
				} else if row.key != nil {
					t.Errorf("%s returned a locked_key, want null", mode.name)
				}
			}
			for _, key := range wantKeys {
				var held bool
				if err := tx.QueryRow(ctx, `
					select exists (select from pg_locks where pid = pg_backend_pid() and locktype = 'advisory'
					  and objsubid = 2 and classid::bigint = $1 and objid::bigint = (hashtext($2)::bigint & 4294967295)
					  and mode = $3 and granted)`, int64(OwnerLockNamespace), key, mode.lockMode).Scan(&held); err != nil {
					t.Fatal(err)
				}
				if !held {
					t.Errorf("the transaction does not hold %s on %q", mode.lockMode, key)
				}
			}
		})
	}
}
