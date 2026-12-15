package store

import (
	"context"
	"testing"
)

func TestMeaningVectorOwnerMetadataChangesAfterRepair(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "normal", true: "trigger disabled"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			exec := func(sql string) {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			exec(`insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@example.test')`)
			attachMeaningVectorPartitions(t, db)
			exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				values ('issue', 'LABL-1', 'test', 'v1', 'v1', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`)
			if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, DefaultMeaningVectorOwnerRepairCopies); err != nil {
				t.Fatal(err)
			}
			if control {
				exec(`alter table issues disable trigger meaning_vectors_issue_changed`)
			}
			exec(`update issues set project_key='MVTO', created_by='{"kind":"session","id":"s"}' where key='LABL-1'`)
			if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, DefaultMeaningVectorOwnerRepairCopies); err != nil {
				t.Fatal(err)
			}
			var project, author string
			if err := db.Pool.QueryRow(ctx, `select project_key, author_kind from meaning_vectors where kind='issue' and id='LABL-1'`).Scan(&project, &author); err != nil {
				t.Fatal(err)
			}
			wantProject, wantAuthor := "MVTO", "session"
			if control {
				wantProject, wantAuthor = "LABL", "user"
			}
			if project != wantProject || author != wantAuthor {
				t.Fatalf("control=%t: project=%q author=%q, want %q/%q", control, project, author, wantProject, wantAuthor)
			}
		})
	}
}
