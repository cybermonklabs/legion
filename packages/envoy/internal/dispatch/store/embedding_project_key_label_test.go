package store

import (
	"context"
	"testing"
)

func openLabelTestStore(t *testing.T) *Store {
	t.Helper()
	return seedLabelProject(t, openMigratedTestStore(t, latestVersion))
}

// seedLabelProject gives database, a migrated one, openLabelTestStore's project and issue, with the
// fill recorded finished, and answers it.
func seedLabelProject(t *testing.T, database *Store) *Store {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []struct {
		why string
		sql string
	}{
		{"seed the project", `insert into projects (key, name, default_assignee) values ('LABL', 'Label', 'alice@d.example')`},
		{"seed the issue", `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('LABL-1', 'LABL', 1, 'An issue to label', '{"kind":"user","id":"alice"}', '00000001')`},
		{"record the fill finished", `update embeddings_project_key_backfill set done = true`},
		{"take away the row the issue's trigger wrote", `delete from embeddings where kind = 'issue' and id = 'LABL-1'`},
	} {
		if _, err := database.Pool.Exec(ctx, statement.sql); err != nil {
			t.Fatalf("%s: %v", statement.why, err)
		}
	}
	return database
}

func openProjectMoveTestStore(t *testing.T) *Store {
	t.Helper()
	database := openLabelTestStore(t)
	if _, err := database.Pool.Exec(context.Background(), `alter table issues disable trigger issues_key_has_project_prefix`); err != nil {
		t.Fatalf("turn off the key-prefix guard, which refuses the move of an issue's project under its old key: %v", err)
	}
	return database
}

func projectKeyOf(t *testing.T, database *Store, kind, id string) (string, bool) {
	t.Helper()
	var key *string
	if err := database.Pool.QueryRow(context.Background(),
		"select project_key from embeddings where kind = $1 and id = $2", kind, id).Scan(&key); err != nil {
		t.Fatalf("read the project of %s/%s: %v", kind, id, err)
	}
	if key == nil {
		return "", false
	}
	return *key, true
}

func TestARowInsertedAsTheReleaseBeforeThisOneInsertsItCarriesItsProject(t *testing.T) {
	t.Parallel()
	database := openLabelTestStore(t)
	ctx := context.Background()

	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings (kind, id, text_snapshot, content_hash)
		select $1::text, i.key, i.title, encode(sha256(convert_to(i.title, 'UTF8')), 'hex')
		from issues i
		where i.key = 'LABL-1'
		  and not exists (select 1 from embeddings e where e.kind = $1::text and e.id = i.key)
		on conflict (kind, id) do nothing
	`, "issue"); err != nil {
		t.Fatalf("insert the coverage row as the release before this one inserts it: %v", err)
	}

	key, labelled := projectKeyOf(t, database, "issue", "LABL-1")
	if !labelled {
		t.Fatal("the row the earlier release's coverage insert wrote carries no project, so no project-scoped meaning search can return it and no later pass will label it")
	}
	if key != "LABL" {
		t.Errorf("the row carries the project %q, want %q: a window labelled with another project's key is as invisible to its own project as a null one", key, "LABL")
	}
}

func TestARowWhoseOwnerIsGoneIsInsertedWithNoProject(t *testing.T) {
	t.Parallel()
	database := openLabelTestStore(t)
	ctx := context.Background()

	for _, row := range []struct {
		what string
		kind string
		id   string
	}{
		{"a window of a comment that was never stored", "comment_block", "comment/9c8d4b9e-0f3a-4a2f-8f1d-5a7c2e0b6d31#b1"},
		{"a window whose owner id is no uuid", "comment_block", "comment/not-a-uuid#b1"},
		{"a retired whole-text row", "comment", "9c8d4b9e-0f3a-4a2f-8f1d-5a7c2e0b6d31"},
	} {
		if _, err := database.Pool.Exec(ctx, `
			insert into embeddings (kind, id, text_snapshot, content_hash) values ($1, $2, 'some text', $2)
		`, row.kind, row.id); err != nil {
			t.Fatalf("insert %s: %v", row.what, err)
		}
		if key, labelled := projectKeyOf(t, database, row.kind, row.id); labelled {
			t.Errorf("%s carries the project %q, want none: its owner resolves to no project", row.what, key)
		}
	}
}
