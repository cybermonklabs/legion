package store

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestTheTextTreeSourcesMigrationsCensusIsZero(t *testing.T) {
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
	if got := censusCount(t, database, version); got != 0 {
		t.Errorf("the text tree sources census counted %d rows, want 0", got)
	}
	through := migrationsThrough(t, version)
	report, err := census(ctx, database.Pool.Config().ConnString(), through, pgmigrate.CensusOptions{})
	if err != nil {
		t.Fatalf("take the text tree sources census: %v", err)
	}
	text := reportText(report)
	if !strings.Contains(text, " touches artifact_versions") || !strings.HasSuffix(text, "census: ok\n") {
		t.Errorf("want the text tree sources census to list artifact_versions and end in census: ok:\n%s", text)
	}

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
