package decisionread

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// Scratch-only: nodesRead, a variable now, is held byte for byte to the text main's function of
// that name (b8d5819464c5) answered, copied below.

func oldNodesRead() string {
	return `
	select w.n, g.kind, g.id, g.supertag, g.state,
	       doc.id is not null, coalesce(doc.id::text, ''), coalesce(doc.ref_key, ''), coalesce(doc.slug, ''),
	       coalesce(doc.kind, ''), doc.issue_key, doc.project_key, doc.session_id, coalesce(doc.is_primary, false),
	       q.question, q.issue_key, coalesce(place.block_id, ''),
	       row.changed_version,
	       (select json_agg(json_build_object('version', x.version, 'text', x.text, 'at', v.created_at) order by x.version desc)
	        from document_block_texts x
	        left join artifact_versions v on v.artifact_id = x.artifact_id and v.number = x.version
	        where x.artifact_id = doc.id and x.block_id = place.block_id),
	       (select array_agg(i.version order by i.version desc) from document_indexed_versions i where i.artifact_id = doc.id),
	       coalesce((select max(v.number) from artifact_versions v where v.artifact_id = doc.id), 0),
	       doc.id is not null and not exists (
	         select 1 from document_block_versions b where b.artifact_id = doc.id and b.version is not null),
	       (select k.changed_version from decision_keeps k
	        where g.kind = '` + refs.BlockNodeKind + `' and k.artifact_id = doc.id and k.block_id = place.block_id)
	from unnest($1::text[], $2::text[]) with ordinality as w (kind, id, n)
	join graph_nodes g on g.kind = w.kind and g.id = w.id and ` + refs.VisibleRow("g", "$3") + `
	left join asks q on g.kind = '` + graphstore.KindAsk + `'
		and q.id = case when g.id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then g.id::uuid end
	left join lateral (
		select a.* from artifacts a where g.kind = '` + graphstore.KindAsk + `' and a.id = q.block_artifact_id
		union all
		select a.* from artifacts a where g.kind = '` + refs.BlockNodeKind + `' and a.ref_key = split_part(g.id, '#', 1)
	) doc on true
	left join lateral (
		select b.artifact_id, b.block_id, b.changed_version from document_blocks b
		where g.kind = '` + refs.BlockNodeKind + `' and b.node_kind = '` + refs.BlockNodeKind + `' and b.node_address = g.id
		union all
		select b.artifact_id, b.block_id, b.changed_version from document_blocks b
		where g.kind = '` + graphstore.KindAsk + `' and b.artifact_id = q.block_artifact_id and b.block_id = q.block_id and b.type = any($4::text[])
	) row on true
	left join lateral (
		select coalesce(row.block_id, case when g.kind = '` + graphstore.KindAsk + `' then q.block_id
		                                   else substr(g.id, length(doc.ref_key) + 2) end) as block_id
	) place on doc.id is not null
	order by w.n`
}

func TestPinStatementsNodesRead(t *testing.T) {
	t.Parallel()
	old := oldNodesRead()
	if nodesRead != old {
		t.Errorf("nodesRead is\n%q\nwant main's\n%q", nodesRead, old)
	}
	if nodesRead == old+" " {
		t.Error("control: the comparison passes a text one byte off main's")
	}
}
