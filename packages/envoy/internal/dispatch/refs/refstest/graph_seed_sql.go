package refstest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func execFixture(t testing.TB, tx pgx.Tx, what, statement string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func scanFixture(t testing.TB, tx pgx.Tx, what, statement string, args ...any) string {
	t.Helper()
	var id string
	if err := tx.QueryRow(context.Background(), statement, args...).Scan(&id); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return id
}

func createReferenceProject(t testing.TB, tx pgx.Tx, key string) {
	t.Helper()
	execFixture(t, tx, "create project "+key,
		`insert into projects (key, name, default_assignee) values ($1, $2, 'alice')`, key, key+" project")
}

func createReferenceArtifact(t testing.TB, tx pgx.Tx, issueKey, project, slug string) (string, string) {
	t.Helper()
	var id, refKey string
	var err error
	if issueKey == "" {
		err = tx.QueryRow(context.Background(), `
			insert into artifacts (project_key, slug, name, kind, created_by)
			values ($1, $2, $3, 'doc', '{"kind":"user","id":"alice"}')
			returning id::text, ref_key
		`, project, slug, slug).Scan(&id, &refKey)
	} else {
		err = tx.QueryRow(context.Background(), `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, $2, $3, $4, 'doc', true, '{"kind":"user","id":"alice"}')
			returning id::text, ref_key
		`, issueKey, project, slug, slug).Scan(&id, &refKey)
	}
	if err != nil {
		t.Fatalf("create artifact %q: %v", slug, err)
	}
	return id, refKey
}

func insertReference(t testing.TB, tx pgx.Tx, fromKind, fromID, toKind, toID string) {
	t.Helper()
	execFixture(t, tx, "insert reference "+fromKind+"/"+fromID+" -> "+toKind+"/"+toID, `
		insert into refs (from_kind, from_id, to_kind, to_id) values ($1, $2, $3, $4)
	`, fromKind, fromID, toKind, toID)
}
