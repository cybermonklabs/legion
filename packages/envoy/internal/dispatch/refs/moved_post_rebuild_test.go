package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// rebuild-refs re-indexes every comment, the comments of moved posts among them, and its orphan
// sweep reads a message's own references as standing while the comment with its id stands on an
// issue: every stored message is a comment with the same id, the mirror keeps the message side's
// references for a build that reads them there, and a delete of one would reach the comment's
// own through the mirror. The references of a message no comment stands for are swept.
func TestARebuildKeepsAMovedPostsMessageSideReferences(t *testing.T) {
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
	post := newBasePost(t, database, "CORE-1", "Hello.\n\nSee dispatch://CORE-2.")
	post.cite("b2", "issue", "CORE-2")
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
	if report.Comments != 1 || report.Orphans != 1 {
		t.Errorf("rebuild = %#v, want the moved post's comment re-indexed and the gone message's reference swept", report)
	}
	for _, kind := range []string{"comment", "message"} {
		if edges := edgesFrom(t, database.Pool, kind, post.id); !slices.Equal(edges, []string{"issue CORE-2"}) {
			t.Errorf("the moved post's %s side holds the references %v after rebuild-refs, want its mention of CORE-2", kind, edges)
		}
	}
	if edges := edgesFrom(t, database.Pool, "message", gone); len(edges) != 0 {
		t.Errorf("the gone message keeps the references %v after rebuild-refs, want none", edges)
	}
}
