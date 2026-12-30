package refstest

import (
	"context"
	"embed"
	"testing"

	"github.com/jackc/pgx/v5"
)

//go:embed graph-seed/*.sql
var graphSeed embed.FS

func graphSeedSQL(t testing.TB, name string) string {
	t.Helper()
	statement, err := graphSeed.ReadFile("graph-seed/" + name + ".sql")
	if err != nil {
		t.Fatalf("read graph seed statement %s: %v", name, err)
	}
	return string(statement)
}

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
	execFixture(t, tx, "create project "+key, graphSeedSQL(t, "project"), key, key+" project")
}

func createReferenceArtifact(t testing.TB, tx pgx.Tx, issueKey, project, slug string) (string, string) {
	t.Helper()
	var id, refKey string
	var err error
	if issueKey == "" {
		err = tx.QueryRow(context.Background(), graphSeedSQL(t, "project-artifact"), project, slug, slug).Scan(&id, &refKey)
	} else {
		err = tx.QueryRow(context.Background(), graphSeedSQL(t, "issue-artifact"), issueKey, project, slug, slug).Scan(&id, &refKey)
	}
	if err != nil {
		t.Fatalf("create artifact %q: %v", slug, err)
	}
	return id, refKey
}

func insertReference(t testing.TB, tx pgx.Tx, fromKind, fromID, toKind, toID string) {
	t.Helper()
	execFixture(t, tx, "insert reference "+fromKind+"/"+fromID+" -> "+toKind+"/"+toID, graphSeedSQL(t, "reference"), fromKind, fromID, toKind, toID)
}
