package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func TestTheOwnerLockReadsNoFleetAndTakesNoGate(t *testing.T) {
	t.Parallel()
	database, owners := openOwnerLockStore(t)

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
	t.Run("retained protocol-zero refusals", func(t *testing.T) {
		for _, row := range []struct{ table, trigger, function string }{
			{"public.dashboard_builds", "dashboard_builds_owner_lock_legacy_arrival", "public.owner_lock_legacy_arrival()"},
			{"public.server_processes", "server_processes_owner_lock_legacy_arrival", "public.owner_lock_legacy_registration()"},
		} {
			var definition, trigger string
			var settings []string
			if err := database.Pool.QueryRow(t.Context(), `
				select pg_get_functiondef(p.oid), coalesce(p.proconfig, '{}'::text[]),
					pg_get_triggerdef(t.oid)
				from pg_proc p join pg_trigger t on t.tgfoid = p.oid
				where p.oid = $1::regprocedure and t.tgrelid = $2::regclass and t.tgname = $3
					and not t.tgisinternal and t.tgenabled = 'O'
			`, row.function, row.table, row.trigger).Scan(&definition, &settings, &trigger); err != nil {
				t.Fatalf("read retained refusal %s: %v", row.trigger, err)
			}
			definition = strings.ToLower(definition)
			for _, forbidden := range []string{"pg_advisory", "pg_try_advisory", "owner_lock_legacy_mark", "owner_lock_fleet"} {
				if strings.Contains(definition, forbidden) {
					t.Errorf("%s still names %s", row.function, forbidden)
				}
			}
			for _, required := range []string{"check_violation", "use a build that carries 91be99d7ce57 or later"} {
				if !strings.Contains(definition, required) {
					t.Errorf("%s does not name %s", row.function, required)
				}
			}
			if len(settings) != 0 {
				t.Errorf("%s still has function settings %v, want none", row.function, settings)
			}
			for _, required := range []string{"before insert", "for each row", "when ((new.owner_lock_protocol = 0))"} {
				if !strings.Contains(strings.ToLower(trigger), required) {
					t.Errorf("%s definition %q lacks %q", row.trigger, trigger, required)
				}
			}
		}
	})
	t.Run("held gate", func(t *testing.T) {
		ctx := t.Context()
		gate, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the old gate holder: %v", err)
		}
		t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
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
		if err := LockOwner(lockCtx, writer, owners.issueA); err != nil {
			t.Fatalf("LockOwner did not return with the old gate held: %v", err)
		}
		if ownerRowHeld(t, database, owners.issueA) {
			t.Fatalf("a third session could not lock %s's row while LockOwner and the old gate were held", owners.issueA.Key)
		}
	})
}

func TestRetiredProtocolZeroWritesAreRefusedWithoutBlockingCurrentWrites(t *testing.T) {
	t.Parallel()
	for _, disabled := range []string{"", "dashboard_builds", "server_processes"} {
		name := disabled + " refusal disabled"
		if disabled == "" {
			name = "both refusals active"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := openMigratedTestStore(t, latestVersion)
			if _, err := database.Pool.Exec(ctx, `
				insert into dashboard_builds (build, entry, owner_lock_protocol)
				values ('current-publish', '/assets/index.js', $1)
			`, OwnerLockProtocol); err != nil {
				t.Fatalf("seed the valid published counterpart: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into server_processes (instance, commit, dashboard_build, owner_lock_protocol)
				values ('287b2be7-f5fe-44eb-b445-1fd6e7eb0b90', 'counterpart', 'current-publish', $1)
			`, OwnerLockProtocol); err != nil {
				t.Fatalf("seed valid current counterparts of both entry points: %v", err)
			}
			if disabled != "" {
				if _, err := database.Pool.Exec(ctx, `alter table `+disabled+` disable trigger `+disabled+`_owner_lock_legacy_arrival`); err != nil {
					t.Fatalf("disable only %s's refusal in the isolated control: %v", disabled, err)
				}
			}
			for _, entry := range []struct {
				table, column, key, sql string
			}{
				{"dashboard_builds", "build", "refused-publish", `
					insert into dashboard_builds (build, entry, commit, owner_lock_protocol)
					values ($1, '/assets/index.js', 'refusal-test', $2)
				`},
				{"server_processes", "instance", "b8d3be98-e180-4196-a07b-be0c1a1a4c79", `
					insert into server_processes (instance, commit, dashboard_build, signing_keys,
						schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol)
					values ($1::uuid, 'refusal-test', 'current-publish', '{}', 1, 1, '', false, $2)
				`},
			} {
				_, err := database.Pool.Exec(ctx, entry.sql, entry.key, 0)
				want := 0
				if disabled == entry.table {
					want = 1
					if err != nil {
						t.Fatalf("%s control still refused the protocol-zero write: %v", entry.table, err)
					}
				} else if !ReadSQLState(err).Is(pgerrcode.CheckViolation) ||
					!strings.Contains(err.Error(), entry.table+" refuses owner-lock protocol 0") {
					t.Fatalf("%s admitted protocol zero or refused it for another cause: %v", entry.table, err)
				}
				var count int
				if err := database.Pool.QueryRow(ctx, `select count(*) from `+entry.table+` where `+entry.column+`::text = $1`, entry.key).Scan(&count); err != nil || count != want {
					t.Fatalf("%s contains %d protocol-zero rows after its write, want %d: %v", entry.table, count, want, err)
				}
				current := entry.key + "-current"
				if entry.table == "server_processes" {
					current = "4fbda3d8-14b9-4f4a-a3df-cce66bfb5886"
				}
				if _, err := database.Pool.Exec(ctx, entry.sql, current, OwnerLockProtocol); err != nil {
					t.Fatalf("the current %s write failed: %v", entry.table, err)
				}
				if err := database.Pool.QueryRow(ctx, `select count(*) from `+entry.table+` where `+entry.column+`::text = $1 and owner_lock_protocol = $2`, current, OwnerLockProtocol).Scan(&count); err != nil || count != 1 {
					t.Fatalf("the current %s write left %d rows: %v", entry.table, count, err)
				}
			}
			var before time.Time
			if err := database.Pool.QueryRow(ctx, `
				select heartbeat_at from server_processes
				where instance = '4fbda3d8-14b9-4f4a-a3df-cce66bfb5886'
			`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, processRegistryLock); err != nil {
				t.Fatal(err)
			}
			tag, err := tx.Exec(ctx, `
				update server_processes set heartbeat_at = now()
				where instance = '4fbda3d8-14b9-4f4a-a3df-cce66bfb5886'
			`)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("the current heartbeat updated %d rows: %v", tag.RowsAffected(), err)
			}
			var heartbeat time.Time
			if err := tx.QueryRow(ctx, `
				select heartbeat_at from server_processes
				where instance = '4fbda3d8-14b9-4f4a-a3df-cce66bfb5886'
			`).Scan(&heartbeat); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the current heartbeat: %v", err)
			}
			var stored time.Time
			if err := database.Pool.QueryRow(ctx, `
				select heartbeat_at from server_processes
				where instance = '4fbda3d8-14b9-4f4a-a3df-cce66bfb5886'
			`).Scan(&stored); err != nil || !stored.Equal(heartbeat) || !stored.After(before) {
				t.Fatalf("read the committed current heartbeat %s, want %s after %s: %v", stored, heartbeat, before, err)
			}
			t.Logf("%s: both real entry points judged independently; current publish, registration and heartbeat committed", name)
		})
	}
}

func TestTheGateRetirementKeepsTheLastReleasesFleetObjects(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, ownerLockGateRetiredVersion-1)
	if _, err := database.Pool.Exec(ctx, `
		insert into public.owner_lock_legacy_mark (singleton, seen_at) values (true, now())`); err != nil {
		t.Fatalf("seed the last release's mark: %v", err)
	}
	type fleetObjects struct {
		fleet, read string
		markOID     uint32
		seenAt      time.Time
		triggers    [2]uint32
	}
	snapshot := func() fleetObjects {
		t.Helper()
		var objects fleetObjects
		if err := database.Pool.QueryRow(ctx, `
			select pg_get_functiondef('public.owner_lock_fleet(double precision,double precision)'::regprocedure),
				pg_get_functiondef('public.owner_lock_fleet_read(double precision,double precision)'::regprocedure),
				'public.owner_lock_legacy_mark'::regclass::oid, seen_at,
				(select oid from pg_trigger where tgrelid = 'public.dashboard_builds'::regclass
					and tgname = 'dashboard_builds_owner_lock_legacy_arrival'),
				(select oid from pg_trigger where tgrelid = 'public.server_processes'::regclass
					and tgname = 'server_processes_owner_lock_legacy_arrival')
			from public.owner_lock_legacy_mark where singleton
		`).Scan(&objects.fleet, &objects.read, &objects.markOID, &objects.seenAt, &objects.triggers[0], &objects.triggers[1]); err != nil {
			t.Fatalf("read the last release's fleet objects: %v", err)
		}
		return objects
	}
	before := snapshot()
	if err := database.migrate(ctx, migrationsThrough(t, ownerLockGateRetiredVersion)); err != nil {
		t.Fatalf("retire the gate: %v", err)
	}
	after := snapshot()
	if after.fleet != before.fleet || after.read != before.read {
		t.Error("the gate retirement changed a retained fleet function")
	}
	if after.markOID != before.markOID || !after.seenAt.Equal(before.seenAt) {
		t.Errorf("the gate retirement changed the mark: oid %d at %v became oid %d at %v",
			before.markOID, before.seenAt, after.markOID, after.seenAt)
	}
	if after.triggers != before.triggers {
		t.Errorf("the gate retirement replaced the protocol-zero trigger objects: %v became %v", before.triggers, after.triggers)
	}
	var fleetRead, fleet, legacy bool
	if err := database.Pool.QueryRow(ctx, `
		select public.owner_lock_fleet_read(600.0, 3600.0), public.owner_lock_fleet(600.0, 3600.0),
			legacy_fleet
		from public.owner_lock('exclusive', $1, array['issue:TEST-1'], 600.0, 3600.0)
	`, OwnerLockNamespace).Scan(&fleetRead, &fleet, &legacy); err != nil {
		t.Fatalf("call the retained fleet functions and the gate-free owner_lock: %v", err)
	}
	if !fleetRead || !fleet {
		t.Errorf("the retained functions ignored the live mark: fleet_read=%t, fleet=%t", fleetRead, fleet)
	}
	if legacy {
		t.Error("the gate-free owner_lock read the retained fleet")
	}
}

func TestTheLastReleasesOwnerLockStatementsRunOnTheNewSchema(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, latestVersion)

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
				defer func() { _ = blocker.Rollback(ctx) }()
				if _, err := blocker.Exec(ctx, `select pg_catalog.pg_advisory_xact_lock($1::pg_catalog.int4, pg_catalog.hashtext($2::pg_catalog.text))`, OwnerLockNamespace, keys[1]); err != nil {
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
			defer func() { _ = tx.Rollback(ctx) }()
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
					  and objsubid = 2 and classid::bigint = $1 and objid::bigint = (pg_catalog.hashtext($2::pg_catalog.text)::bigint & 4294967295)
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
