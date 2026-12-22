package store

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestIssueManagersMigrationLeavesExistingIssuesUnmanaged(t *testing.T) {
	t.Parallel()
	const version = 20261222010844
	ctx := t.Context()
	st := openMigratedTestStore(t, version-1)
	if _, err := st.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('MGR', 'Management', 'alice@example.test');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('MGR-1', 'MGR', 1, 'Original issue', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatal(err)
	}
	migrateThrough(t, st, version)
	var title string
	var managed bool
	if err := st.Pool.QueryRow(ctx, `select i.title, exists (select from issue_managers m where m.issue_key = i.key)
		from issues i where i.key = 'MGR-1'`).Scan(&title, &managed); err != nil || title != "Original issue" || managed {
		t.Fatalf("existing issue after migration: title=%q, managed=%t: %v", title, managed, err)
	}
	const operation = "b0b9c33b-5a5b-462e-b785-6a4225da2ee0"
	const insert = `insert into issue_managers (issue_key, tree, authority_parent, revision, operation)
		values ($1, 'MGR-2', 'MGR-2', 1, $2)`
	_, err := st.Pool.Exec(ctx, insert, "MGR-404", operation)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Fatalf("a manager for a missing issue returned %v, want a foreign-key violation", err)
	}
	if _, err := st.Pool.Exec(ctx, insert, "MGR-1", operation); err != nil {
		t.Fatalf("record a manager for an existing issue: %v", err)
	}
}
