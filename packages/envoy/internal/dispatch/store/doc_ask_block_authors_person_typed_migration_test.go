package store

import (
	"context"
	"testing"
)

const docAskBlockAuthorsPersonTypedVersion = 20261211155922

// The new mark defaults to false for existing rows and for the previous release's inserts.
// New writers can set it without changing the three columns the previous release writes.
func TestMigrationGivesTheAskBlockAuthorsAPersonTypedMarkThatOldWritesLeaveFalse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, docAskBlockAuthorsPersonTypedVersion-1)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice@example.com')
	`); err != nil {
		t.Fatalf("seed the document's project: %v", err)
	}
	document := insertReturningID(t, database, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('CORE', 'notes', 'notes.md', 'doc', '{"kind":"session","id":"session-writer"}')
		returning id::text
	`)
	const oldInsert = `
		insert into doc_ask_block_authors (artifact_id, block_id, actor)
		values ($1, $2, '{"kind":"session","id":"session-writer"}')
	`
	if _, err := database.Pool.Exec(ctx, oldInsert, document, "before"); err != nil {
		t.Fatalf("insert the previous release's three-column row before the migration: %v", err)
	}
	var columns int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from information_schema.columns
		where table_schema = 'public' and table_name = 'doc_ask_block_authors' and column_name = 'person_typed'
	`).Scan(&columns); err != nil {
		t.Fatalf("read the schema before the migration: %v", err)
	}
	if columns != 0 {
		t.Fatalf("the schema before the migration already has %d person_typed columns, want none", columns)
	}

	migrateAbove(t, database, docAskBlockAuthorsPersonTypedVersion-1, docAskBlockAuthorsPersonTypedVersion)
	if got := schemaVersion(t, database); got != docAskBlockAuthorsPersonTypedVersion {
		t.Fatalf("schema version = %d, want %d", got, docAskBlockAuthorsPersonTypedVersion)
	}
	if _, err := database.Pool.Exec(ctx, oldInsert, document, "old-after"); err != nil {
		t.Fatalf("insert the previous release's three-column row after the migration: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into doc_ask_block_authors (artifact_id, block_id, actor, person_typed)
		values ($1, 'typed-after', '{"kind":"session","id":"session-writer"}', true)
	`, document); err != nil {
		t.Fatalf("insert the new release's person-typed row: %v", err)
	}
	for _, row := range []struct {
		block string
		typed bool
	}{
		{"before", false},
		{"old-after", false},
		{"typed-after", true},
	} {
		var typed bool
		if err := database.Pool.QueryRow(ctx, `
			select person_typed from doc_ask_block_authors where artifact_id = $1 and block_id = $2
		`, document, row.block).Scan(&typed); err != nil {
			t.Fatalf("read block %s: %v", row.block, err)
		}
		if typed != row.typed {
			t.Errorf("block %s person_typed = %t, want %t", row.block, typed, row.typed)
		}
	}
}
