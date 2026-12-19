package store

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestTheTextTreeSourcesMigrationCreatesBothTables(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	var version int
	for _, migration := range migrations {
		if strings.HasSuffix(migration.Name, "_text_tree_sources.up.sql") {
			version = migration.Version
			break
		}
	}
	if version == 0 {
		t.Fatal("the embedded migrations contain no text_tree_sources migration")
	}
	database := openMigratedTestStore(t, migrationBefore(t, version))
	through := migrationsThrough(t, version)

	if err := database.migrate(ctx, through); err != nil {
		t.Fatalf("apply the text tree sources migration: %v", err)
	}
	for _, table := range []string{"text_tree_sources", "artifact_version_sources"} {
		var exists bool
		if err := database.Pool.QueryRow(ctx, `select to_regclass($1) is not null`, table).Scan(&exists); err != nil {
			t.Fatalf("find %s after the migration: %v", table, err)
		}
		if !exists {
			t.Errorf("the text tree sources migration did not create %s", table)
		}
	}
}
