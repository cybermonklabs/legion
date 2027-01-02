package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// rebuild-refs re-indexes every comment, the comments of moved posts among them, and its orphan
// sweep deletes each reference that starts at a message, whether or not a comment has its id: the
// comment has its own.
func TestARebuildSweepsTheReferencesThatStartAtAMessage(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	commitFixture(t, database, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		createReferenceIssue(t, tx, "CORE-1", "CORE")
		if _, err := tx.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank) values ('CORE-2', 'CORE', 2, 'Cited', '{"kind":"user","id":"alice"}', 'V')`); err != nil {
			t.Fatalf("create CORE-2: %v", err)
		}
	})
	post := newMovedPost(t, database, "CORE-1", "Hello.\n\nSee dispatch://CORE-2.")
	post.cite(ItemMessage, "issue", "CORE-2")
	var gone string
	if err := database.Pool.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&gone); err != nil {
		t.Fatalf("draw a uuid: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('message', $1, 'issue', 'CORE-2')`, gone); err != nil {
		t.Fatalf("write the reference of a message nothing holds: %v", err)
	}

	report, err := RebuildAll(ctx, database.Pool, testOrigins)
	if err != nil {
		t.Fatalf("rebuild-refs: %v", err)
	}
	if report.Comments != 1 || report.Orphans != 2 {
		t.Errorf("rebuild = %#v, want the moved post's comment re-indexed and the references of the two messages swept", report)
	}
	if edges := edgesFrom(t, database.Pool, "comment", post.id); !slices.Equal(edges, []string{"issue CORE-2"}) {
		t.Errorf("the moved post's comment holds the references %v after rebuild-refs, want its mention of CORE-2", edges)
	}
	for _, message := range []string{post.id, gone} {
		if edges := edgesFrom(t, database.Pool, "message", message); len(edges) != 0 {
			t.Errorf("the message %s keeps the references %v after rebuild-refs, want none", message, edges)
		}
	}
}
