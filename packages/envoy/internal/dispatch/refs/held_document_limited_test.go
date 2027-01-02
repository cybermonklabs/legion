//go:build testhooks

package refs

import (
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestALimitedMembersSaveReadsEveryLinkThatTheStoreStatesOfABlock reads what the store states of a document as the request of a
// limited member. The kinds of the links stand in rows of the block schema, which belong to no project, and a save that missed one
// kind would leave such a link of an older version in place.
func TestALimitedMembersSaveReadsEveryLinkThatTheStoreStatesOfABlock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const refKey = "HELD-1/plan"
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('HELD', 'Held', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values ('HELD-1', 'HELD', 1, 'Held', '{"kind":"user","id":"alice"}', 'U');
		insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ('0e1d0000-0000-4000-8000-000000000001', 'HELD-1', 'HELD', 'plan', 'plan.md', 'doc', '{"kind":"user","id":"alice"}');
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', '`+refKey+`#' || id, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0 from unnest(array['t1', 't2']) id;
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', '`+refKey+`#t2', kind, 'block', '`+refKey+`#t1', now(), '{"kind":"user","id":"alice"}', 0, true from unnest(array['needs', 'mentions']) kind`); err != nil {
		t.Fatalf("seed a document: %v", err)
	}
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "erin", Sees: []string{"HELD"}})
	var held map[string][]heldLink
	if err := pgx.BeginFunc(ctx, storetest.Request(t, database).Pool, func(tx pgx.Tx) (err error) {
		held, err = heldDocumentBlocks(ctx, tx, refKey)
		return err
	}); err != nil {
		t.Fatalf("read what the store states of %s: %v", refKey, err)
	}
	to := func(kind string) heldLink { return heldLink{kind: kind, toKind: BlockNodeKind, toID: refKey + "#t1"} }
	want := map[string][]heldLink{"t1": nil, "t2": {to(graphstore.LinkMentions.String()), to("needs")}}
	if !maps.EqualFunc(held, want, slices.Equal[[]heldLink]) {
		t.Errorf("a limited member's save reads %v, want %v", held, want)
	}
}
