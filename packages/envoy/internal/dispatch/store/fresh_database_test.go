package store

import (
	"context"
	"testing"
)

// RecordsNoMigration, which a boot reads before Migrate to tell a database it creates from empty,
// reads the versions schema_migrations records and nothing else: it answers true over an empty
// database, true over one that holds a table of no migration beside no recorded version, since
// Migrate then applies every migration and every row of Dispatch's the database will hold is this
// build's, and false once Migrate has recorded its versions. The pre-deploy census answers the
// second database as no fresh one (pgmigrate.Report.Fresh), and takes the whole census of every
// pending migration to say so.
func TestABootReadsAnEmptyDatabaseFromTheRecordedVersionsAlone(t *testing.T) {
	ctx := context.Background()
	database := openEmptyTestStore(t)
	fresh := func(stage string) bool {
		t.Helper()
		answer, err := database.RecordsNoMigration(ctx)
		if err != nil {
			t.Fatalf("%s: read whether the database records a migration: %v", stage, err)
		}
		return answer
	}
	if !fresh("an empty database") {
		t.Fatal("an empty database reads as one a runner migrated")
	}
	if _, err := database.Pool.Exec(ctx, `create table operator_notes (note text)`); err != nil {
		t.Fatalf("create a table of no migration: %v", err)
	}
	if !fresh("a table of no migration beside no recorded version") {
		t.Error("a database that records no migration reads as one a runner migrated, because it holds a table of no migration")
	}
	if _, err := database.Pool.Exec(ctx, `drop table operator_notes`); err != nil {
		t.Fatalf("drop the table of no migration: %v", err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if fresh("a migrated database") {
		t.Error("a database Migrate migrated reads as one that records no migration")
	}
}
