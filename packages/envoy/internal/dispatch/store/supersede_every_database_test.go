package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

// N must preserve each named row and key whether L applied, is still pending, or
// is skipped on an empty database. Compare every pair's schema and application
// rows, and compare recorded identities apart from each database's own history.
func TestASupersedingMigrationAgreesOnEveryDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	head := craftedSet(pgmigratetest.SupersedeRowsFiles("0001_rows.up.sql", "0002_old_keys.up.sql", "0003_new_keys.up.sql"))
	base := migrationSubset(t, head, func(version int) bool { return version < 3 })
	headSet, err := pgmigrate.LoadBuilt(head, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	baseSet, err := pgmigrate.LoadBuilt(base, "migrations")
	if err != nil {
		t.Fatal(err)
	}

	// Each history migrates through its earlier release with this runner alone, seeds the form
	// that release left, then applies the head; the empty one applies the head first and seeds
	// N's form afterwards (pgmigratetest.PrepareSuperseded, which the two-build rollback test
	// prepares its databases with too).
	appliedL, pendingL, empty := pgmigratetest.SupersedeRowsCase().Histories(1, 2)
	prepare := func(which string, history pgmigratetest.SupersedeHistory) *Store {
		t.Helper()
		store := openEmptyTestStore(t)
		if err := pgmigratetest.PrepareSuperseded(ctx, history, pgmigratetest.SupersedeSteps{
			Through: func(ctx context.Context, version int) error { return store.migrateThrough(ctx, head, version) },
			Head:    func(ctx context.Context) error { return store.migrate(ctx, head) },
			Exec: func(ctx context.Context, statement string) error {
				_, err := store.Pool.Exec(ctx, statement)
				return err
			},
		}); err != nil {
			t.Fatalf("%s: %v", which, err)
		}
		return store
	}
	assertRows := func(which string, store *Store) {
		t.Helper()
		read, err := store.Pool.Query(ctx, pgmigratetest.SupersedeRowsCheck)
		if err != nil {
			t.Fatalf("%s: read the named rows in N's form: %v", which, err)
		}
		var id, wantContents, wantKey string
		var contents, key *string
		if _, err := pgx.ForEachRow(read, []any{&id, &wantContents, &wantKey, &contents, &key}, func() error {
			if contents == nil {
				t.Errorf("%s: named row %q is missing; want contents %q", which, id, wantContents)
			} else if *contents != wantContents {
				t.Errorf("%s: named row %q has contents %q, want %q", which, id, *contents, wantContents)
			}
			if key == nil {
				t.Errorf("%s: named row %q is missing its key %q", which, id, wantKey)
			} else if *key != wantKey {
				t.Errorf("%s: named row %q has key %q, want %q", which, id, *key, wantKey)
			}
			if contents != nil && key != nil {
				t.Logf("%s: named row %q: contents=%q key=%q", which, id, *contents, *key)
			}
			return nil
		}); err != nil {
			t.Fatalf("%s: read every named row: %v", which, err)
		}
	}

	type database struct {
		name  string
		store *Store
		// application is every table the comparison reads but versionTable, in name order.
		application []string
	}
	var databases []database
	for _, history := range []struct {
		name    string
		history pgmigratetest.SupersedeHistory
		skipped bool
	}{
		{"database (a), L applied", appliedL, false},
		{"database (b), L pending", pendingL, true},
		{"database (c), empty", empty, true},
	} {
		store := prepare(history.name, history.history)
		assertRows(history.name, store)
		recorded, err := pgmigrate.ReadRecorded(ctx, store.Pool, versionTable)
		if err != nil {
			t.Fatalf("%s: read the recorded versions: %v", history.name, err)
		}
		if len(recorded) != len(headSet) {
			t.Errorf("%s: records %d versions, want %d", history.name, len(recorded), len(headSet))
		}
		for _, migration := range headSet {
			at := slices.IndexFunc(recorded, func(row pgmigrate.Recorded) bool { return row.Version == migration.Version })
			if at < 0 {
				t.Errorf("%s: version %d (%s) has no recorded row", history.name, migration.Version, migration.Name)
			} else if got, want := recorded[at].Identity, migration.RecordedIdentity(); got != want {
				t.Errorf("%s: version %d records %s, want %s", history.name, migration.Version, got, want)
			}
		}
		applied := map[int]appliedFile{}
		for _, migration := range headSet {
			reachedUnder := headSet
			if !history.skipped && migration.Version < 3 {
				reachedUnder = baseSet
			}
			applied[migration.Version] = appliedFileOf(t, head, reachedUnder, migration)
		}
		for _, mismatch := range appliedChecksumMismatches(t, ctx, store, history.name, applied) {
			t.Error(mismatch)
		}
		tables, err := comparedTableNames(ctx, store.Pool)
		if err != nil {
			t.Fatalf("%s: list compared tables: %v", history.name, err)
		}
		requireEveryTable(t, ctx, store.Pool, tables)
		application := slices.DeleteFunc(tables, func(table string) bool { return table == versionTable })
		databases = append(databases, database{history.name, store, application})
	}

	// Judge run-varying columns from two runs of the SAME history, never from
	// different histories: a lost key in one history must not become run-varying.
	// This fixture has only fixed values, so none of its columns may be masked.
	repeated := prepare("database (a), repeated for run-varying columns", appliedL)
	assertRows("database (a), repeated for run-varying columns", repeated)
	varying := runVaryingOf(t, ctx, databases[0].store, repeated)
	if len(varying) != 0 {
		t.Fatalf("fixed fixture has unexpected run-varying columns %v; refusing to mask them", varying)
	}
	t.Log("run-varying columns: none, judged from two runs of database (a)")

	for _, pair := range [][2]int{{0, 2}, {1, 2}, {0, 1}} {
		first, second := databases[pair[0]], databases[pair[1]]
		for _, side := range []database{first, second} {
			t.Logf("%s vs %s: %s application tables compared: %s; %s compared on version, name, checksum",
				first.name, second.name, side.name, strings.Join(side.application, ", "), versionTable)
		}
		if difference := applyOrderDifference(t, ctx, first.store, second.store, varying); difference != "" {
			t.Errorf("%s (deployed side) vs %s (fresh side): %s", first.name, second.name, difference)
		} else {
			t.Logf("%s vs %s: schemas and every table's rows agree", first.name, second.name)
		}
	}
}
