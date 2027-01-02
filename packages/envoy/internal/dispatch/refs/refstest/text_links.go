package refstest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TextLinksFromTheOldTables states in text_links every link that refs and the block tables hold of a document, a
// question or a comment.
var TextLinksFromTheOldTables = `
	with block_link as materialized (
		select 'artifact' as from_kind, artifact_id as from_id, block_id, kind, to_kind, to_id, created_at, created_version, source_seq, node_kind, node_address
		from block_refs where kind <> 'decided_by'
		union all
		select 'comment', comment_id, block_id, kind, to_kind, to_id, created_at, null, source_seq, null, null from comment_block_refs
		union all
		select 'ask', ask_id, block_id, kind, to_kind, to_id, created_at, null, source_seq, null, null from ask_block_refs
	)
	insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, created_version, source_seq, source_event)
	select l.from_kind, l.from_id, l.block_id, l.kind, ` + graphstore.StoredLinkKindSQL("l.to_kind") + `, l.to_id, coalesce(fact.at, l.created_at), l.created_version,
		case when fact.at is null then l.source_seq else fact.legacy_source_seq end, nullif(fact.source_event, 0)
	from block_link l
	left join lateral (
		select g.at, g.legacy_source_seq, g.source_event from graph_tuples g
		where g.from_kind = l.node_kind and g.from_id = l.node_address and g.kind = l.kind and g.to_kind = l.to_kind and g.to_id = l.to_id
		order by g.seq desc limit 1
	) fact on true
	union all
	select f.from_kind, f.from_id::uuid, '', 'mentions', ` + graphstore.StoredLinkKindSQL("f.to_kind") + `, f.to_id, f.created_at, null, f.source_seq, null
	from refs f
	left join block_link b on b.from_kind = f.from_kind and b.from_id = f.from_id::uuid and b.to_kind = f.to_kind and b.to_id = f.to_id
	where b.from_id is null and f.from_kind in ('artifact', 'ask', 'comment')`

// CopyTextLinks makes text_links hold exactly the links a fixture wrote to refs and the block
// tables, those of a large text or a slow commit included, which the follow leaves to its job. The old tables keep
// their rows: under dispatch.copy_mirrors no trigger writes text_links back to them.
func CopyTextLinks(t testing.TB, ctx context.Context, pool *store.Pool) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the copy of the links: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{`set local dispatch.copy_mirrors = 'on'`, `delete from text_links`, TextLinksFromTheOldTables} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("state the fixture's links in text_links: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the copy of the links: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, "analyze text_links"); err != nil {
		t.Fatalf("analyze text_links: %v", err)
	}
}
