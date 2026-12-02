package store

import (
	"context"
	"testing"
)

// issuesDueDateVersion is the migration that adds the nullable due_date date column to issues.
const issuesDueDateVersion = 20261130120828

// TestTheDueDateMigrationKeepsEveryIssueAndAddsANullableDay: on a store migrated to the version
// before, an issue is written; after the migration it reads back whole with due_date null, the
// column is nullable with no default in information_schema.columns, and a day can be stored.
func TestTheDueDateMigrationKeepsEveryIssueAndAddsANullableDay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, issuesDueDateVersion-1)

	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice@example.com');
		insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('ACME-1', 'ACME', 1, 'Keep this issue', 'todo', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue before migration: %v", err)
	}

	if got := censusCount(t, store, issuesDueDateVersion); got != 0 {
		t.Fatalf("census = %d, want 0: the migration refuses no row", got)
	}
	if err := store.migrate(ctx, migrationsThrough(t, issuesDueDateVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", issuesDueDateVersion, err)
	}

	var key, projectKey, title, status, rank string
	var number int
	var dueDate *string
	if err := store.Pool.QueryRow(ctx, `
		select key, project_key, number, title, status, rank, to_char(due_date, 'YYYY-MM-DD')
		from issues where key = 'ACME-1'
	`).Scan(&key, &projectKey, &number, &title, &status, &rank, &dueDate); err != nil {
		t.Fatalf("read ACME-1 after migration: %v", err)
	}
	if key != "ACME-1" || projectKey != "ACME" || number != 1 || title != "Keep this issue" || status != "todo" || rank != "U" {
		t.Fatalf("issue changed across migration: key=%q project=%q number=%d title=%q status=%q rank=%q",
			key, projectKey, number, title, status, rank)
	}
	if dueDate != nil {
		t.Fatalf("due_date after migration = %q, want null", *dueDate)
	}

	var dataType, isNullable string
	var columnDefault *string
	if err := store.Pool.QueryRow(ctx, `
		select data_type, is_nullable, column_default
		from information_schema.columns
		where table_schema = 'public' and table_name = 'issues' and column_name = 'due_date'
	`).Scan(&dataType, &isNullable, &columnDefault); err != nil {
		t.Fatalf("read information_schema.columns for issues.due_date: %v", err)
	}
	if dataType != "date" || isNullable != "YES" || columnDefault != nil {
		t.Fatalf("issues.due_date column = (type=%q nullable=%q default=%v), want (date, YES, nil)", dataType, isNullable, columnDefault)
	}

	if _, err := store.Pool.Exec(ctx, `update issues set due_date = '2026-12-03' where key = 'ACME-1'`); err != nil {
		t.Fatalf("store a day in due_date: %v", err)
	}
	if err := store.Pool.QueryRow(ctx, `select to_char(due_date, 'YYYY-MM-DD') from issues where key = 'ACME-1'`).Scan(&dueDate); err != nil {
		t.Fatalf("read stored day: %v", err)
	}
	if dueDate == nil || *dueDate != "2026-12-03" {
		t.Fatalf("stored due_date = %v, want 2026-12-03", dueDate)
	}
}
