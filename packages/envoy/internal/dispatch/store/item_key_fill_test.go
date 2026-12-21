package store

import "testing"

func TestItemsWrittenOnAProjectDocumentTakeItsKey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, latestVersion)
	keyExec(t, ctx, database.Pool, "seed the project document", citingWorld...)

	for _, item := range []struct{ table, insert string }{
		{"asks", `insert into asks (artifact_id, author, question)
			select id, '{"kind":"user","id":"alice"}', 'Which?' from artifacts where ref_key = 'PUB/linking'
			returning id::text`},
		{"comments", `insert into comments (artifact_id, author, body)
			select id, '{"kind":"user","id":"alice"}', 'Looks right.' from artifacts where ref_key = 'PUB/linking'
			returning id::text`},
	} {
		t.Run(item.table, func(t *testing.T) {
			id := insertReturningID(t, database, item.insert)
			var project string
			var owner *string
			// Read the whole row so the old schema reports a missing key at the assertion.
			if err := database.Pool.QueryRow(ctx, `
				select coalesce(to_jsonb(item)->>'project_key', '<null>'), to_jsonb(item)->>'owner'
				from `+item.table+` item where id = $1::uuid`, id).Scan(&project, &owner); err != nil {
				t.Fatalf("read the inserted row on PUB/linking: %v", err)
			}
			if project != "PUB" {
				t.Errorf("row on PUB/linking stored project_key %q, want \"PUB\"", project)
			}
			if owner != nil {
				t.Errorf("row on PUB/linking stored owner %q, want null", *owner)
			}
		})
	}
}
