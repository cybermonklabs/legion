package store

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

// A superseded migration runs none of its text in Dispatch's runner, in either mode, and its
// skip records its identity and the superseding version. The shared harness holds a row lock
// that the transactional text would wait behind and checks that the skip ends within the
// runner's lock_timeout. Its control applies L before N exists, proving that L's text makes the
// marker table or index, and then checks that the full set leaves L's applied row unchanged.
func TestASupersededMigrationIsSkipped(t *testing.T) {
	// Not parallel: pgmigratetest.RunSupersedeChecks swaps the default logger with logtest.SetDefault and bounds migrate's elapsed time by its lock_timeout.
	pgmigratetest.RunSupersedeChecks(t, versionTable, true, func(t *testing.T, timeout time.Duration) (pgmigratetest.SupersedeDatabase, pgmigratetest.Migrate) {
		store := openEmptyTestStore(t)
		store.locking = pgmigrate.Locking{Timeout: timeout}
		return store.Pool, store.migrate
	})
}

// MigrateThrough builds the selected release's schema even when the complete set supersedes one
// of that release's migrations. The control migrates the same complete set from empty, where
// the superseding version is selected and L is skipped.
func TestASupersededMigrationIsSkippedOnlyWhenItsSupersederIsSelected(t *testing.T) {
	t.Parallel()
	const landed = "create table selected_landed (id integer)"
	set := craftedSet(map[string]string{
		"0001_first.up.sql":  "create table selected_first (id integer)",
		"0002_landed.up.sql": landed,
		"0003_superseding.up.sql": "-- pgmigrate:supersedes 0002_landed.up.sql sha256:" + pgmigrate.Checksum([]byte(landed)) +
			"\ncreate table selected_superseding (id integer)",
	})
	for _, row := range []struct {
		name    string
		through int
		applied bool
	}{
		{name: "the release before N applies L", through: 2, applied: true},
		{name: "the release with N skips L", through: 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			store := openEmptyTestStore(t)
			ctx := context.Background()
			if err := store.migrateThrough(ctx, set, row.through); err != nil {
				t.Fatalf("migrate through %d: %v", row.through, err)
			}
			var made, nMade bool
			var applied *string
			var supersededBy *int
			if err := store.Pool.QueryRow(ctx, `select to_regclass('selected_landed') is not null,
				to_regclass('selected_superseding') is not null, applied_checksum, superseded_by
				from schema_migrations where version = 2`).Scan(&made, &nMade, &applied, &supersededBy); err != nil {
				t.Fatal(err)
			}
			if made != row.applied || nMade != (row.through == 3) {
				t.Errorf("through %d: L's table exists = %v, N's = %v; want %v and %v", row.through, made, nMade, row.applied, row.through == 3)
			}
			if row.applied {
				if applied == nil || *applied != pgmigrate.Checksum([]byte(landed)) || supersededBy != nil {
					t.Errorf("through %d: L's row is not applied with its own checksum and null superseded_by", row.through)
				}
			} else if applied != nil || supersededBy == nil || *supersededBy != 3 {
				t.Errorf("through %d: L's row is not skipped with null applied_checksum and superseded_by 3", row.through)
			}
		})
	}
}
