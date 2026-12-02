package delivery

//ci:reads packages/envoy/internal/dispatch/delivery/sqlc.yaml TestTheSqlcSchemaIsEveryUpMigrationButTheTwoBackfills reads the sqlc configuration next to this file.
//ci:reads packages/envoy/internal/dispatch/store/migrations/*.up.sql TestTheSqlcSchemaIsEveryUpMigrationButTheTwoBackfills compares the schema globs with the up migrations.

import (
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

// Each up migration must reach sqlc without an edit to its configuration, except for the two
// backfills that change no table definition and recreate a temporary table sqlc keeps after commit.
func TestTheSqlcSchemaIsEveryUpMigrationButTheTwoBackfills(t *testing.T) {
	t.Parallel()
	const configPath = "sqlc.yaml"
	config, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		SQL []struct {
			Schema []string `yaml:"schema"`
		} `yaml:"sql"`
	}
	if err := yaml.Unmarshal(config, &parsed); err != nil {
		t.Fatalf("parse %s: %v", configPath, err)
	}

	selected := make(map[string]bool)
	for _, entry := range parsed.SQL {
		for _, glob := range entry.Schema {
			matches, err := filepath.Glob(filepath.Join(filepath.Dir(configPath), glob))
			if err != nil {
				t.Fatalf("expand schema glob %q: %v", glob, err)
			}
			for _, path := range matches {
				selected[path] = true
			}
		}
	}

	migrations, err := filepath.Glob(filepath.Join("..", "store", "migrations", "*.up.sql"))
	if err != nil {
		t.Fatalf("list up migrations: %v", err)
	}
	for _, path := range migrations {
		switch filepath.Base(path) {
		case "0043_comment_reply_ask_id.up.sql", "0044_comment_reply_ask_id_redo.up.sql":
			continue
		}
		if !selected[path] {
			t.Errorf("%s is missing from the sqlc schema", path)
		}
		delete(selected, path)
	}
	for path := range selected {
		t.Errorf("%s is in the sqlc schema but is not an included up migration", path)
	}
}
