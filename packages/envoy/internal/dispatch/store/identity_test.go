package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate/pgmigratetest"
)

//nolint:paralleltest // pgmigratetest.RunIdentityChecks swaps the default logger (logtest.SetDefault) to count the records pgmigrate logs through it.
func TestMigrateJudgesTheRecordedIdentityOfEveryVersion(t *testing.T) {
	pgmigratetest.RunIdentityChecks(t, versionTable, func(t *testing.T) (pgmigratetest.Database, pgmigratetest.Migrate) {
		store := openEmptyTestStore(t)
		return store.Pool, store.migrate
	})
}

func TestTheShippedSetMatchesADatabaseAnEarlierRunnerMigrated(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	files := len(shippedMigrations(t))
	databaseURL := store.Pool.Config().ConnString()
	pgmigratetest.CheckVersionsOfAnEarlierRunner(t, versionTable, store.Pool, store.Migrate,
		func(ctx context.Context) (*pgmigrate.VersionCheck, error) { return CheckVersions(ctx, databaseURL) }, files)
}

func TestMigrateAppliesNothingWhileAnotherBootRecordsAConflictingVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, second := range map[string]struct {
		text, applied string
	}{
		"transactional":     {"create table race_second (id integer)", "select to_regclass('race_second') is not null"},
		"non-transactional": {"-- pgmigrate:non-transactional\ncreate index concurrently if not exists race_first_id on race_first (id);", "select to_regclass('race_first_id') is not null"},
	} {
		for _, conflicting := range []bool{true, false} {
			label := name + ", control: no other boot"
			if conflicting {
				label = name + ", another boot records version 3 under another file"
			}
			t.Run(label, func(t *testing.T) {
				store := openEmptyTestStore(t)
				first := fstest.MapFS{"migrations/0001_first.up.sql": {Data: []byte("create table race_first (id integer)")}}
				if err := store.migrate(ctx, first); err != nil {
					t.Fatalf("migrate 0001: %v", err)
				}
				set := fstest.MapFS{
					"migrations/0001_first.up.sql":  first["migrations/0001_first.up.sql"],
					"migrations/0002_second.up.sql": {Data: []byte(second.text)},
					"migrations/0003_third.up.sql":  {Data: []byte("create table race_third (id integer)")},
				}
				migrations, err := pgmigrate.Load(set, "migrations")
				if err != nil {
					t.Fatalf("load the set: %v", err)
				}
				if _, err := store.prepareVersionTable(ctx, migrations); err != nil {
					t.Fatalf("prepare: %v", err)
				}
				if conflicting {
					if _, err := store.Pool.Exec(ctx, "insert into schema_migrations (version, name, checksum) values (3, '0003_other.up.sql', $1)", strings.Repeat("0", 64)); err != nil {
						t.Fatalf("record version 3 as the other boot: %v", err)
					}
				}
				err = store.applyMigration(ctx, migrations, migrations[1])
				var applied, recorded bool
				if err := store.Pool.QueryRow(ctx, second.applied).Scan(&applied); err != nil {
					t.Fatalf("look for what 0002 makes: %v", err)
				}
				if err := store.Pool.QueryRow(ctx, "select exists(select 1 from schema_migrations where version = 2)").Scan(&recorded); err != nil {
					t.Fatalf("look for version 2: %v", err)
				}
				if !conflicting {
					if err != nil || !applied || !recorded {
						t.Fatalf("control: applyMigration = %v, applied %v, recorded %v; want 0002 applied and recorded", err, applied, recorded)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "version 3 is recorded as 0003_other.up.sql") {
					t.Errorf("applyMigration = %v; want a refusal naming version 3 and 0003_other.up.sql", err)
				}
				if applied || recorded {
					t.Errorf("0002 applied %v, recorded %v, beside a version 3 the set refuses; want neither", applied, recorded)
				}
			})
		}
	}
}

//nolint:paralleltest // A failed isolation check can temporarily mutate shared migration metadata through a returned refusal.
func TestVersionReaderRefusalsDoNotChangeLaterChecks(t *testing.T) {
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if _, err := store.Pool.Exec(ctx, `create table schema_migrations (
		version bigint primary key, name text, checksum text, applied_checksum text
	)`); err != nil {
		t.Fatalf("create the version table: %v", err)
	}
	databaseURL := store.Pool.Config().ConnString()
	var ordinary, baseline pgmigrate.Migration
	for _, migration := range shippedMigrations(t) {
		if ordinary.Name == "" && migration.Baseline == nil && len(migration.Replaces) > 0 {
			ordinary = migration
		}
		if migration.Baseline != nil {
			baseline = migration
		}
	}
	if ordinary.Name == "" || baseline.Name == "" || !slices.ContainsFunc(baseline.Baseline.Covers, func(c pgmigrate.Covered) bool {
		return deferredIndexVersion(c.Version)
	}) {
		t.Fatal("the shipped set must hold an ordinary replacement and a baseline covering an optional index")
	}
	for _, reader := range []struct {
		name            string
		check           func(context.Context, string) (*pgmigrate.VersionCheck, error)
		baselinePending bool
	}{
		{"CheckVersions", CheckVersions, true},
		{"CheckRequiredVersions", CheckRequiredVersions, false},
	} {
		t.Run(reader.name, func(t *testing.T) {
			for _, textMismatch := range []bool{false, true} {
				reason := "recorded identity"
				if textMismatch {
					reason = "applied text"
				}
				t.Run(reason, func(t *testing.T) {
					for _, file := range []struct {
						name      string
						migration pgmigrate.Migration
					}{
						{"ordinary replacement", ordinary},
						{"baseline", baseline},
					} {
						t.Run(file.name, func(t *testing.T) {
							migration := file.migration
							recorded := pgmigrate.Recorded{Version: migration.Version, Identity: migration.Identity()}
							if textMismatch {
								recorded.Applied = strings.Repeat("0", 64)
							} else {
								recorded.Identity.Checksum = strings.Repeat("0", 64)
							}
							if _, err := store.Pool.Exec(ctx, "delete from schema_migrations"); err != nil {
								t.Fatalf("clear the version table: %v", err)
							}
							if _, err := store.Pool.Exec(ctx, `insert into schema_migrations (version, name, checksum, applied_checksum)
								values ($1::bigint, $2, $3, nullif($4::text, ''))`,
								recorded.Version, recorded.Identity.Name, recorded.Identity.Checksum, recorded.Applied); err != nil {
								t.Fatalf("record the conflicting version: %v", err)
							}
							read := func() *pgmigrate.Refusal {
								t.Helper()
								check, err := reader.check(ctx, databaseURL)
								if err != nil {
									t.Fatalf("read the recorded version: %v", err)
								}
								if check.OK() || check.Recorded != 1 || len(check.Refusals) != 1 {
									t.Fatalf("version check: OK %t, recorded %d, refusals %v; want one refused version",
										check.OK(), check.Recorded, check.Refusals)
								}
								var refusal *pgmigrate.Refusal
								if !errors.As(check.Refusals[0], &refusal) {
									t.Fatalf("refusal type = %T; want *pgmigrate.Refusal", check.Refusals[0])
								}
								if refusal.Recorded != recorded || refusal.Text != textMismatch || refusal.File.Identity() != migration.Identity() {
									t.Fatalf("refusal = %+v; want recorded %+v, text mismatch %t, file %s",
										refusal, recorded, textMismatch, migration.Identity())
								}
								return refusal
							}
							refusal := read()
							want := pgmigrate.Refusal{Recorded: recorded, File: migration, Text: textMismatch}
							message := refusal.Error()
							unchanged := func() {
								t.Helper()
								later := read()
								if !reflect.DeepEqual(*later, want) {
									t.Error("mutating a returned refusal changed a later refusal's recorded identity or file metadata")
								}
								if got := later.Error(); got != message {
									t.Errorf("later diagnostic = %q; want %q", got, message)
								}
							}
							if migration.Baseline == nil {
								replaces := refusal.File.Replaces
								saved := slices.Clone(replaces)
								t.Cleanup(func() { copy(replaces, saved) })
								replacement := recorded.Identity
								if textMismatch {
									replacement.Checksum = recorded.Applied
								}
								replaces[0] = replacement
								unchanged()
								return
							}
							returnedBaseline := refusal.File.Baseline
							original := *returnedBaseline
							savedCovers := slices.Clone(original.Covers)
							t.Cleanup(func() {
								copy(original.Covers, savedCovers)
								*returnedBaseline = original
							})
							returnedBaseline.Covers[0] = pgmigrate.Covered{Version: migration.Version, Identity: recorded.Identity, Applied: recorded.Applied}
							unchanged()
							returnedBaseline.From = strings.Repeat("0", 40)
							returnedBaseline.Release = strings.Repeat("0", 40)
							returnedBaseline.Covers = nil
							unchanged()
							if _, err := store.Pool.Exec(ctx, "delete from schema_migrations"); err != nil {
								t.Fatalf("remove the baseline's recorded row: %v", err)
							}
							check, err := reader.check(ctx, databaseURL)
							if err != nil {
								t.Fatalf("read after removing the baseline's row: %v", err)
							}
							if check.Recorded != 0 || len(check.Refusals) != 0 {
								t.Errorf("after removing the row: recorded %d, refusals %v; want neither", check.Recorded, check.Refusals)
							}
							if pending := slices.Contains(check.Pending, migration.Name); pending != reader.baselinePending {
								t.Errorf("baseline pending = %t; want %t after removing its row, with covered optional indexes still missing",
									pending, reader.baselinePending)
							}
						})
					}
				})
			}
		})
	}
}
