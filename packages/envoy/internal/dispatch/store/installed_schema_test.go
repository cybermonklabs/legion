package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openInstalledTestStore(t *testing.T, database *Store) *Store {
	t.Helper()
	guarded, err := Open(testwait.Context(t), database.Pool.Config().ConnString(), WithInstalledSchemaGuard())
	if err != nil {
		t.Fatalf("open an installed store: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "the installed store's connections to return", guarded.Pool.Close)
	})
	return withTestDeadline(t, guarded)
}

func TestInstalledSchemaGuardRejectsUnknownVersionsBeforeWrites(t *testing.T) {
	t.Parallel()
	for _, nonTransactional := range []bool{false, true} {
		for _, installed := range []bool{false, true} {
			t.Run(fmt.Sprintf("concurrent=%t/installed=%t", nonTransactional, installed), func(t *testing.T) {
				ctx := testwait.Context(t)
				database := openEmptyTestStore(t)
				if _, err := database.Pool.Exec(ctx, `
					create table schema_migrations (version integer primary key, applied_at timestamptz not null default now());
					insert into schema_migrations (version) values (1), (99);
					create table installed_effects (id integer);
				`); err != nil {
					t.Fatal(err)
				}
				statement, relation := "create table installed_pending (id integer);", "installed_pending"
				if nonTransactional {
					statement = "-- pgmigrate:non-transactional\ncreate index concurrently if not exists installed_pending on installed_effects (id);"
				}
				set := fstest.MapFS{
					"migrations/0001_first.up.sql":             {Data: []byte("create table installed_first (id integer);")},
					"migrations/20261226000000_pending.up.sql": {Data: []byte(statement)},
				}
				migrating := database
				if installed {
					migrating = openInstalledTestStore(t, database)
				}
				err := migrating.migrate(ctx, set)
				if installed {
					if err == nil || !strings.Contains(err.Error(), "NO FILE version 99") {
						t.Fatalf("installed migrate = %v, want refusal of version 99", err)
					}
				} else if err != nil {
					t.Fatalf("ordinary migrate = %v, want no-file version preserved", err)
				}
				var effect, recorded, unknown bool
				if err := database.Pool.QueryRow(ctx, "select to_regclass($1) is not null", relation).Scan(&effect); err != nil {
					t.Fatal(err)
				}
				if err := database.Pool.QueryRow(ctx, "select exists(select from schema_migrations where version = 20261226000000), exists(select from schema_migrations where version = 99)").Scan(&recorded, &unknown); err != nil {
					t.Fatal(err)
				}
				if effect != !installed || recorded != !installed || !unknown {
					t.Errorf("effect=%t recorded=%t unknown preserved=%t, want %t %t true", effect, recorded, unknown, !installed, !installed)
				}
				columns, err := pgmigrate.VersionTableColumns(ctx, database.Pool, versionTable)
				if err != nil {
					t.Fatal(err)
				}
				if installed {
					if len(columns) != 2 || columns["version"] != "integer" {
						t.Errorf("refused installed startup changed legacy version columns: %v", columns)
					}
				} else {
					var name *string
					if err := database.Pool.QueryRow(ctx, "select name from schema_migrations where version = 1").Scan(&name); err != nil {
						t.Fatal(err)
					}
					if name == nil || *name != "0001_first.up.sql" || columns["version"] != "bigint" {
						t.Errorf("ordinary startup lost legacy reconciliation: name=%v columns=%v", name, columns)
					}
				}
			})
		}
	}
}

func TestInstalledSchemaGuardRechecksEveryMigrationAcquisition(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"transactional", "non-transactional", "deferred index", "already recorded", "already recorded non-transactional", "baseline", "baseline vacuum"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			database := openEmptyTestStore(t)
			guarded := openInstalledTestStore(t, database)
			set := fstest.MapFS{"migrations/0001_effect.up.sql": {Data: []byte("create table installed_recheck (id integer);")}}
			key := migrationLockKey
			if mode == "non-transactional" || mode == "already recorded non-transactional" || mode == "deferred index" {
				if _, err := database.Pool.Exec(ctx, "create table installed_indexed (id integer)"); err != nil {
					t.Fatal(err)
				}
				file := set["migrations/0001_effect.up.sql"]
				file.Data = []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists installed_recheck on installed_indexed (id);")
				if mode == "deferred index" {
					delete(set, "migrations/0001_effect.up.sql")
					set["migrations/20261221100612_effect.up.sql"] = file
					key = deferredIndexKey
				}
			}
			if mode == "baseline" {
				set, _ = baselineRunnerSet(t)
			}
			if mode == "baseline vacuum" {
				if _, err := database.Pool.Exec(ctx, "create table installed_vacuumed (id integer)"); err != nil {
					t.Fatal(err)
				}
			}
			migrations, err := pgmigrate.LoadBuilt(set, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			recorded, err := guarded.prepareVersionTable(ctx, migrations)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "already recorded" || mode == "already recorded non-transactional" {
				if err := pgmigrate.Record(ctx, database.Pool, versionTable, migrations[0]); err != nil {
					t.Fatal(err)
				}
			}
			writer, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(writer.Release)
			if _, err := writer.Exec(ctx, "select pg_advisory_lock($1)", key); err != nil {
				t.Fatal(err)
			}
			fake := FakeClockForTest(guarded)
			done := make(chan error, 1)
			go func() {
				if mode == "baseline" {
					plan := pgmigrate.PlanRun(migrations, recorded, func(int) bool { return true })
					_, _, err := guarded.executeBaselineWith(ctx, guarded.locking.ForRun(), migrations, *plan.Baseline)
					done <- err
					return
				}
				if mode == "baseline vacuum" {
					done <- guarded.vacuumRewritten(ctx, guarded.locking.ForRun(), migrations, migrations[0], []pgx.Identifier{{"public", "installed_vacuumed"}})
					return
				}
				done <- guarded.applyMigration(ctx, migrations, migrations[0])
			}()
			pause := NextKeyPollPause(0)
			fake.AwaitArmedAt(t, "the migration recheck waiting for the writer's key", fake.Now().Add(pause))
			if _, err := writer.Exec(ctx, "insert into schema_migrations (version) values (99)"); err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Exec(ctx, "select pg_advisory_unlock($1)", key); err != nil {
				t.Fatal(err)
			}
			fake.Advance(pause)
			err = testwait.Receive(t, "the installed migration refusing the writer's unknown version", done)
			if err == nil || !strings.Contains(err.Error(), "NO FILE version 99") {
				t.Fatalf("recheck = %v, want refusal of version 99", err)
			}
			var effect bool
			relation := "installed_recheck"
			if mode == "baseline" {
				relation = baselineRunnerTable(10)
			}
			if err := database.Pool.QueryRow(ctx, "select to_regclass($1) is not null", relation).Scan(&effect); err != nil {
				t.Fatal(err)
			}
			if effect {
				t.Error("installed migration applied SQL after a competing writer recorded an unknown version")
			}
		})
	}
}

func TestInstalledSchemaGuardPreservesCanonicalIdentityAndBaselines(t *testing.T) {
	t.Parallel()
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openEmptyTestStore(t)
			guarded := openInstalledTestStore(t, database)
			set, pinned := baselineRunnerSet(t)
			if legacy {
				if err := database.migrate(ctx, pgmigrate.WithoutBaselines(set, "migrations")); err != nil {
					t.Fatal(err)
				}
				if _, err := database.Pool.Exec(ctx, "update schema_migrations set name = null, checksum = null, applied_checksum = null where version = 10"); err != nil {
					t.Fatal(err)
				}
			}
			if err := guarded.migrate(ctx, set); err != nil {
				t.Fatalf("installed migration of a canonical baseline/identity history: %v", err)
			}
			if got := versionsOfRows(readVersionRows(t, database)); !slices.Equal(got, []int64{10, 20, 25, 30, 40, 50, 60, 70, 80}) {
				t.Errorf("versions=%v, want every crafted version", got)
			}
			if !checkCraftedVersions(t, database, set).OK() {
				t.Error("the canonical versions checker refused the installed migration's rows")
			}
			if !legacy {
				var name, checksum, applied string
				if err := database.Pool.QueryRow(ctx, "select name, checksum, applied_checksum from schema_migrations where version = 20").Scan(&name, &checksum, &applied); err != nil {
					t.Fatal(err)
				}
				if name != pinned[20].Identity.Name || checksum != pinned[20].Identity.Checksum || applied != pinned[20].Applied {
					t.Errorf("installed baseline changed its covered identity/applied text: %s %s %s", name, checksum, applied)
				}
			}
			requireEveryFileOnce(t, database, baselineRunnerOrdinary...)
		})
	}
}

func TestInstalledSchemaGuardAcceptsABaselineThatRewritesRows(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openEmptyTestStore(t)
	guarded := openInstalledTestStore(t, database)
	const text = "create table installed_rewritten (id integer);\ninsert into installed_rewritten values (1);\n"
	file := &fstest.MapFile{Data: []byte(text)}
	ordinary, err := pgmigrate.LoadBuilt(fstest.MapFS{"migrations/0010_rewritten.up.sql": file}, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	baseline := baselineText([]pgmigrate.Covered{pgmigrate.CoveredRecord(ordinary[0])}, text+"update installed_rewritten set id = 2;\n")
	set := fstest.MapFS{
		"migrations/0010_rewritten.up.sql": file,
		"migrations/0020_baseline.up.sql":  {Data: []byte(baseline)},
	}
	if err := guarded.migrate(ctx, set); err != nil {
		t.Fatalf("installed migration of a baseline that rewrites rows: %v", err)
	}
	if got := versionsOfRows(readVersionRows(t, database)); !slices.Equal(got, []int64{10, 20}) {
		t.Errorf("versions=%v, want [10 20]", got)
	}
}

func seedInstalledReadySchema(t *testing.T, database *Store) {
	t.Helper()
	ctx := testwait.Context(t)
	migrations, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.prepareVersionTable(ctx, migrations); err != nil {
		t.Fatal(err)
	}
	if err := pgmigrate.Record(ctx, database.Pool, versionTable, migrations[0]); err != nil {
		t.Fatal(err)
	}
}

func TestInstalledSchemaReadyRejectsUnknownAndMismatchedSchemas(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"absent", "empty", "no file", "identity", "applied text", "legacy"} {
		t.Run(state, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openEmptyTestStore(t)
			guarded := openInstalledTestStore(t, database)
			FakeClockForTest(guarded)
			if state != "absent" {
				seedInstalledReadySchema(t, database)
				statement := map[string]string{
					"empty":        "delete from schema_migrations",
					"no file":      "insert into schema_migrations (version) values (9223372036854775807)",
					"identity":     "update schema_migrations set name = '0001_other.up.sql', checksum = repeat('0', 64)",
					"applied text": "update schema_migrations set applied_checksum = repeat('0', 64)",
					"legacy":       "update schema_migrations set name = null, checksum = null, applied_checksum = null",
				}[state]
				if _, err := database.Pool.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			var before []versionRow
			if state != "absent" {
				before = readVersionRows(t, database)
			}
			called := false
			err := guarded.WithInstalledSchemaReady(ctx, func() error { called = true; return nil })
			if state == "legacy" {
				if err != nil || !called {
					t.Fatalf("known legacy schema: called=%t error=%v", called, err)
				}
			} else if err == nil || called {
				t.Fatalf("%s schema: called=%t error=%v, want refusal without callback", state, called, err)
			}
			if state != "absent" && !reflect.DeepEqual(before, readVersionRows(t, database)) {
				t.Error("readiness check changed recorded versions or identities")
			}
		})
	}
}

func TestInstalledSchemaReadyRechecksAfterCompetingWriter(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := openEmptyTestStore(t)
	seedInstalledReadySchema(t, database)
	guarded := openInstalledTestStore(t, database)
	writer, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release()
	if _, err := writer.Exec(ctx, "select pg_advisory_lock($1)", migrationLockKey); err != nil {
		t.Fatal(err)
	}
	fake := FakeClockForTest(guarded)
	called := false
	done := make(chan error, 1)
	go func() {
		done <- guarded.WithInstalledSchemaReady(ctx, func() error { called = true; return nil })
	}()
	pause := NextKeyPollPause(0)
	fake.AwaitArmedAt(t, "final readiness waiting for the competing migration writer", fake.Now().Add(pause))
	var snapshots int
	if err := writer.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and backend_type = 'client backend' and pid <> pg_backend_pid() and (backend_xmin is not null or xact_start is not null)`).Scan(&snapshots); err != nil {
		t.Fatal(err)
	}
	if snapshots != 0 {
		t.Errorf("readiness holds %d transaction snapshots while waiting for the key, want none", snapshots)
	}
	if _, err := writer.Exec(ctx, "insert into schema_migrations (version) values (9223372036854775807)"); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(ctx, "select pg_advisory_unlock($1)", migrationLockKey); err != nil {
		t.Fatal(err)
	}
	fake.Advance(pause)
	err = testwait.Receive(t, "final readiness refusing the competing writer's version", done)
	if err == nil || called || !strings.Contains(err.Error(), "NO FILE version 9223372036854775807") {
		t.Fatalf("readiness: called=%t error=%v, want refusal after the competing write", called, err)
	}
}

func TestInstalledSchemaReadyHoldsAndReleasesMigrationKey(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"success", "callback error", "callback cancellation"} {
		t.Run(outcome, func(t *testing.T) {
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			database := openEmptyTestStore(t)
			seedInstalledReadySchema(t, database)
			guarded := openInstalledTestStore(t, database)
			FakeClockForTest(guarded)
			observer, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer observer.Release()
			callbackErr := errors.New("application listener refused")
			called := false
			err = guarded.WithInstalledSchemaReady(ctx, func() error {
				called = true
				var granted bool
				if err := observer.QueryRow(ctx, "select pg_try_advisory_lock($1)", migrationLockKey).Scan(&granted); err != nil {
					return err
				}
				if granted {
					_, _ = observer.Exec(ctx, "select pg_advisory_unlock($1)", migrationLockKey)
					return errors.New("readiness callback ran without the migration key")
				}
				switch outcome {
				case "callback error":
					return callbackErr
				case "callback cancellation":
					cancel()
					return ctx.Err()
				default:
					return nil
				}
			})
			wantErr := map[string]error{"callback error": callbackErr, "callback cancellation": context.Canceled}[outcome]
			if !called || !errors.Is(err, wantErr) {
				t.Fatalf("called=%t error=%v, want true and %v", called, err, wantErr)
			}
			var granted bool
			if err := observer.QueryRow(testwait.Context(t), "select pg_try_advisory_lock($1)", migrationLockKey).Scan(&granted); err != nil {
				t.Fatal(err)
			}
			if !granted {
				t.Fatal("readiness left the migration key held after returning")
			}
			if _, err := observer.Exec(testwait.Context(t), "select pg_advisory_unlock($1)", migrationLockKey); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "readiness to return its connection", func() (int32, bool) {
				acquired := guarded.Pool.Stat().AcquiredConns()
				return acquired, acquired == 0
			})
		})
	}
}

func TestInstalledSchemaReadyCancellationReleasesWaitingConnection(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := openEmptyTestStore(t)
	seedInstalledReadySchema(t, database)
	guarded := openInstalledTestStore(t, database)
	writer, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release()
	if _, err := writer.Exec(ctx, "select pg_advisory_lock($1)", migrationLockKey); err != nil {
		t.Fatal(err)
	}
	fake := FakeClockForTest(guarded)
	called := false
	done := make(chan error, 1)
	go func() {
		done <- guarded.WithInstalledSchemaReady(ctx, func() error { called = true; return nil })
	}()
	fake.AwaitArmedAt(t, "installed readiness waiting before cancellation", fake.Now().Add(NextKeyPollPause(0)))
	cancel()
	if err := testwait.Receive(t, "cancelled readiness returning", done); !errors.Is(err, context.Canceled) || called {
		t.Fatalf("called=%t error=%v, want false and cancellation", called, err)
	}
	testwait.Until(t, "cancelled readiness to release its connection", func() (int32, bool) {
		acquired := guarded.Pool.Stat().AcquiredConns()
		return acquired, acquired == 0
	})
	if _, err := writer.Exec(testwait.Context(t), "select pg_advisory_unlock($1)", migrationLockKey); err != nil {
		t.Fatal(err)
	}
	if err := guarded.WithInstalledSchemaReady(testwait.Context(t), func() error { return nil }); err != nil {
		t.Fatalf("ready after cancellation and release: %v", err)
	}
}

func TestInstalledSchemaReadyDeadlineReleasesWaitingConnection(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	database := openEmptyTestStore(t)
	seedInstalledReadySchema(t, database)
	guarded := openInstalledTestStore(t, database)
	writer, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release()
	if _, err := writer.Exec(ctx, "select pg_advisory_lock($1)", migrationLockKey); err != nil {
		t.Fatal(err)
	}
	fake := FakeClockForTest(guarded)
	started := fake.Now()
	called := false
	done := make(chan error, 1)
	go func() {
		done <- guarded.WithInstalledSchemaReady(ctx, func() error { called = true; return nil })
	}()
	fake.AwaitArmedAt(t, "the installed readiness deadline", started.Add(pgmigrate.LockTimeout))
	fake.AwaitArmedAt(t, "installed readiness waiting for the held migration key", started.Add(NextKeyPollPause(0)))
	fake.Advance(pgmigrate.LockTimeout)
	if err := testwait.Receive(t, "installed readiness refusing after its own deadline", done); !errors.Is(err, context.DeadlineExceeded) || called {
		t.Fatalf("called=%t error=%v, want false and deadline exceeded", called, err)
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("readiness cancelled its caller: %v", err)
	}
	testwait.Until(t, "timed-out readiness to release its connection", func() (int32, bool) {
		acquired := guarded.Pool.Stat().AcquiredConns()
		return acquired, acquired == 0
	})
	if _, err := writer.Exec(ctx, "select pg_advisory_unlock($1)", migrationLockKey); err != nil {
		t.Fatal(err)
	}
	if err := guarded.WithInstalledSchemaReady(ctx, func() error { return nil }); err != nil {
		t.Fatalf("ready after its own deadline and key release: %v", err)
	}
}

func TestOrdinarySchemaReadyCallsThroughWithoutSchemaOrKey(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openEmptyTestStore(t)
	writer, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release()
	if _, err := writer.Exec(ctx, "select pg_advisory_lock($1)", migrationLockKey); err != nil {
		t.Fatal(err)
	}
	callbackErr := errors.New("ordinary callback")
	called := false
	err = database.WithInstalledSchemaReady(ctx, func() error { called = true; return callbackErr })
	if !called || !errors.Is(err, callbackErr) {
		t.Fatalf("ordinary readiness: called=%t error=%v, want callback error with no schema read or key wait", called, err)
	}
	if _, err := writer.Exec(ctx, "select pg_advisory_unlock($1)", migrationLockKey); err != nil {
		t.Fatal(err)
	}
}
