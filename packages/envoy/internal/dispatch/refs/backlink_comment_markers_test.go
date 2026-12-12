package refs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Counting a marked link in the legacy arm would count it twice while its tuple
// stands, and would revive it after retraction. A marker for another relation kind
// or target on the same block must not suppress an unmarked link, and excluding a
// relation kind drops its links from the tuple arm and the legacy arm alike.
func TestIssueCommentBlockCountsUseExactLinkMarkers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedInOneTransaction(t, ctx, database.Pool, "comment link markers", []struct{ what, statement string }{
		{"project", `insert into projects (key, name, default_assignee) values ('MARK', 'MARK', 'alice')`},
		{"issues", `insert into issues (key, project_key, number, title, created_by, rank)
			values ('MARK-1', 'MARK', 1, 'First target', '{"kind":"user","id":"alice"}', 'U'),
			       ('MARK-2', 'MARK', 2, 'Second target', '{"kind":"user","id":"alice"}', 'U'),
			       ('MARK-3', 'MARK', 3, 'Source', '{"kind":"user","id":"alice"}', 'U')`},
		{"comment", `insert into comments (issue_key, author, body)
			values ('MARK-3', '{"kind":"user","id":"alice"}', 'Source')`},
		{"blocks", `insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			select c.id, 'b' || n, 'comment/' || c.id::text || '#b' || n, n, 'paragraph', 'sha', 'excerpt', 1, now()
			from comments c cross join generate_series(1, 2) n where c.issue_key = 'MARK-3'`},
		{"links", `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
			select c.id, link.block_id, 'comment/' || c.id::text || '#' || link.block_id, 'issue', link.to_id, link.kind
			from comments c cross join (values
				('b1', 'MARK-1', 'mentions'),
				('b1', 'MARK-1', 'blocked_by'),
				('b2', 'MARK-1', 'mentions'),
				('b2', 'MARK-2', 'mentions')
			) link(block_id, to_id, kind) where c.issue_key = 'MARK-3'`},
		{"stored block nodes", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', node_id, 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
			from comment_blocks`},
		{"exact link markers", `insert into comment_block_ref_nodes (comment_id, block_id, to_kind, to_id, kind, node_kind, node_address)
			select comment_id, block_id, to_kind, to_id, kind, 'block', from_node from comment_block_refs
			where kind = 'mentions' and (block_id, to_id) in (('b1', 'MARK-1'), ('b2', 'MARK-2'))`},
		{"stored links", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', node_address, kind, to_kind, to_id, now(), '{"kind":"user","id":"alice"}', 0, true
			from comment_block_ref_nodes`},
	})

	requireCounts := func(what string, exclude []string, want map[string]int) {
		t.Helper()
		for _, ids := range [][]string{{"MARK-1"}, {"MARK-2"}, {"MARK-1", "MARK-2"}} {
			counts, err := BacklinkCounts(ctx, database.Pool, model.Actor{Kind: "user", ID: "alice"}, "issue", ids, exclude)
			if err != nil {
				t.Fatalf("%s excluding %v: count issue backlinks for %v: %v", what, exclude, ids, err)
			}
			for _, id := range ids {
				if counts[id] != want[id] {
					t.Errorf("%s excluding %v: backlinks of %s in %v = %d, want %d", what, exclude, id, ids, counts[id], want[id])
				}
			}
		}
	}
	requireCounts("stored links stand", nil, map[string]int{"MARK-1": 3, "MARK-2": 1})
	requireCounts("stored links stand", []string{"mentions"}, map[string]int{"MARK-1": 1, "MARK-2": 0})
	requireCounts("stored links stand", []string{"blocked_by"}, map[string]int{"MARK-1": 2, "MARK-2": 1})

	// Retractions leave the markers present, so only the two unmarked links count.
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select from_kind, from_id, kind, to_kind, to_id, now(), who, source_event, false
		from graph_tuples where from_kind = 'block' and from_id in (select node_id from comment_blocks)
	`); err != nil {
		t.Fatalf("retract the stored links: %v", err)
	}
	requireCounts("stored links retracted", nil, map[string]int{"MARK-1": 2, "MARK-2": 0})
	requireCounts("stored links retracted", []string{"mentions"}, map[string]int{"MARK-1": 1, "MARK-2": 0})
	requireCounts("stored links retracted", []string{"blocked_by"}, map[string]int{"MARK-1": 1, "MARK-2": 0})
}
