package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// rebuild-refs indexes every comment again, the comments of moved posts among them. It leaves the references of the
// message itself, which the build before this one reads after a rollback.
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

	report, err := RebuildAll(ctx, database.Pool, testOrigins)
	if err != nil {
		t.Fatalf("rebuild-refs: %v", err)
	}
	if report.Comments != 1 || report.Orphans != 0 {
		t.Errorf("rebuild = %#v, want the moved post's comment re-indexed and nothing swept", report)
	}
	for _, kind := range []string{"comment", "message"} {
		if edges := edgesFrom(t, database.Pool, kind, post.id); !slices.Equal(edges, []string{"issue CORE-2"}) {
			t.Errorf("the moved post's %s side holds the references %v after rebuild-refs, want its mention of CORE-2", kind, edges)
		}
	}
}
