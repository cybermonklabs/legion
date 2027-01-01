package graphcensus

import (
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func heldTuples(kinds string, holders ...string) string {
	return `
		select n.kind, n.id, held.kind, held.to_kind, held.to_id
		from graph_nodes n
		cross join lateral (
			` + graphstore.CurrentTupleRead(`t.kind, t.to_kind, t.to_id`, `t.kind, t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = n.kind and t.from_id = n.id
		  and t.to_kind <> '`+graphstore.KindValue+`' and `+kinds) + `
		) held
		where ` + kindIn("n.kind", holders) + ` and n.state <> '` + graphstore.StateGone + `'
		  and held.asserted`
}

func askBlockID(node, address string) string {
	parent := `split_part(` + node + `, '#', 1) || '#' || d.parent_block_id`
	return `(select case when own.ref_key = split_part(` + node + `, '#', 1) then k.block_id
		             else (select d.parent_block_id from document_blocks d
		                   where d.node_id = ` + node + ` and (
		                       exists (select 1 from (` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.asserted`,
		`t.from_kind = '`+refs.BlockNodeKind+`' and t.from_id = `+parent+`
		                           and t.kind = '`+graphstore.TupleCopiedFrom+`' and t.to_kind = '`+graphstore.KindAsk+`'
		                           and t.to_id = `+address) + `
		                       ) copied where copied.asserted)
		                       or exists (select 1 from doc_settlements_pending owed where owed.artifact_id = d.artifact_id)
		                       or octet_length(` + parent + `) > ` + addressBound + `)) end
		from asks k join artifacts own on own.id = k.block_artifact_id
		where k.node_kind = '` + graphstore.KindAsk + `' and k.node_address = ` + address + ` and k.block_id is not null)`
}

func placedLinks(kinds string) string {
	return `(select coalesce(string_agg(placed.link, ',' order by placed.link), '')
	 from (
		select held.*, bool_or(held.kind = '` + refs.TupleInDocument + `') over () as states_document
		from (
			` + graphstore.CurrentTupleRead(`t.kind, t.to_kind, t.to_id`, `t.kind, t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = '`+refs.BlockNodeKind+`' and t.from_id = n.id
		  and t.to_kind <> '`+graphstore.KindValue+`' and `+kinds) + `
		) held
	 ) held
	 cross join lateral (values
		(true, case when held.kind = '` + graphstore.TuplePartOf + `' and held.to_kind = '` + graphstore.KindAsk + `'
		            then coalesce(held.kind || '>` + refs.BlockNodeKind + `:' || split_part(n.id, '#', 1) || '#' || ` +
		askBlockID(`n.id`, `held.to_id`) + `, held.kind || '>' || held.to_kind || ':' || held.to_id)
		            else held.kind || '>' || held.to_kind || ':' || held.to_id end),
		(held.kind = '` + graphstore.TuplePartOf + `' and not held.states_document and (
			select first.source_event <> ` + strconv.FormatInt(graphstore.NoEvent, 10) + ` and coalesce((
				select stated.seq > first.seq and (stated.to_id = '` + graphstore.StateGone + `'
				       or stated.to_id <> '` + graphstore.StateLive + `' and stated.source_event <> first.source_event)
				from graph_tuples stated
				where stated.from_kind = '` + refs.BlockNodeKind + `' and stated.from_id = n.id
				  and stated.to_kind = '` + graphstore.KindValue + `' and stated.kind = '` + graphstore.AttributeState + `'
				order by stated.seq limit 1), true)
			from graph_tuples first
			where first.from_kind = '` + refs.BlockNodeKind + `' and first.from_id = n.id
			  and first.to_kind <> '` + graphstore.KindValue + `' and first.kind = '` + graphstore.TuplePartOf + `'
			order by first.seq limit 1),
		 '` + refs.TupleInDocument + `>artifact:' || split_part(n.id, '#', 1))
	 ) as placed (stands, link)
	 where held.asserted and placed.stands)`
}

var readingParents = `
		select n.kind, n.id, held.kind,
		       case when placed.block_id is null then held.to_kind else '` + refs.BlockNodeKind + `' end,
		       coalesce(split_part(n.id, '#', 1) || '#' || placed.block_id, held.to_id)
		from graph_nodes n
		cross join lateral (
			` + graphstore.CurrentTupleRead(`t.kind, t.to_kind, t.to_id`, `t.kind, t.to_kind, t.to_id, t.asserted`,
	`t.from_kind = '`+refs.BlockNodeKind+`' and t.from_id = n.id
		  and t.to_kind <> '`+graphstore.KindValue+`' and t.kind = '`+graphstore.TuplePartOf+`'`) + `
		) held
		cross join lateral (
			select case when held.to_kind = '` + graphstore.KindAsk + `' then ` + askBlockID(`n.id`, `held.to_id`) + ` end as block_id
		) placed
		where n.kind = '` + refs.BlockNodeKind + `' and n.supertag = '` + refs.ReadingSupertag + `'
		  and n.state <> '` + graphstore.StateGone + `' and held.asserted`

var typedNodeOwed = `exists (
		select 1 from graph_nodes typed
		join artifacts a on a.ref_key = split_part(typed.id, '#', 1)
		join document_block_versions owed on owed.artifact_id = a.id
		where typed.kind = '` + refs.BlockNodeKind + `' and typed.id = node.id
		  and typed.supertag in ('` + refs.DecisionSupertag + `', '` + refs.ReadingSupertag + `')
		  and owed.version is null and not ` + refs.DocumentRetired(`owed.artifact_id`) + `)`

var typedRowOwed = `node.kind = '` + refs.BlockNodeKind + `' and node.state = '` + graphstore.StateGone + `'
		  and node.supertag in ('` + refs.DecisionSupertag + `', '` + refs.ReadingSupertag + `')
		  and exists (select 1 from artifacts a where a.ref_key = split_part(node.id, '#', 1)
		    and ` + owesBlockIndex("a.id") + ` and not ` + refs.DocumentRetired("a.id") + `)`

var tieInBound = `octet_length(case when r.node_kind = '` + graphstore.KindAsk + `' then r.node_address else r.from_node end) <= ` +
	addressBound + ` and octet_length(r.to_id) <= ` + addressBound

func tiePastBound(kind string) string {
	return `
		select count(*) from block_refs r
		where r.kind = '` + kind + `' and not (` + tieInBound + `)`
}

var tieEdgePastBound = `(octet_length(edge.to_id) > ` + addressBound + `)`

func tieProjection(kind, note string, holders ...string) projection {
	return projection{
		name: kind, nodeKind: strings.Join(holders, ", "), table: "block_refs", note: note, emptyAgrees: true,
		rows: `
		select 'block_ref ' || r.from_node, r.node_kind, r.node_address, r.kind, r.to_kind, r.to_id
		from block_refs r
		where r.kind = '` + kind + `' and ` + tieInBound,
		tuples:    heldTuples(`t.kind = '`+kind+`'`, holders...),
		pastBound: tiePastBound(kind),
		rowOwed:   typedRowOwed,
	}
}

const edgeSuffix = "_edge"

func edgeProjection(name, kind, note, unmarked, pastBound string, holders ...string) projection {
	return projection{
		name: name, nodeKind: strings.Join(holders, ", "), table: "graph_edges", note: note, emptyAgrees: true,
		rows:      graphEdgesOut(kind, unmarked, holders...),
		tuples:    heldTuples(`t.kind = '`+kind+`'`, holders...),
		pastBound: pastBound,
	}
}

const (
	askRowUnmarked      = `exists (select 1 from asks k where k.id::text = n.id and k.node_kind is null)`
	followerRowUnmarked = `exists (select 1 from ask_followers f
		where f.ask_id::text = n.id and f.session_id = edge.to_id and f.node_kind is null)`
)

func graphEdgesOut(kind, unmarked string, holders ...string) string {
	read := `
		select 'graph_edges ' || n.kind || ':' || n.id, n.kind, n.id, edge.kind, edge.to_kind, edge.to_id
		from graph_nodes n
		cross join lateral (
			select e.kind, e.to_kind, e.to_id from graph_edges e
			where e.from_kind = n.kind and ` + kindIn("e.from_kind", holders) + `
			  and e.from_id = n.id and e.kind = '` + kind + `'
			offset 0
		) edge
		where ` + kindIn("n.kind", holders) + ` and n.state <> '` + graphstore.StateGone + `'`
	if unmarked != "" {
		read += `
		  and not ` + unmarked
	}
	return read
}

const askDocuments = `
		left join artifacts anchor on anchor.id = coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid)
		left join artifacts owner on owner.id = k.artifact_id
		left join artifacts document on document.id = k.block_artifact_id`

var askFits = `octet_length(coalesce(anchor.ref_key, '')) <= ` + addressBound + `
		  and octet_length(coalesce(owner.ref_key, '')) <= ` + addressBound + `
		  and octet_length(coalesce(document.ref_key, '')) <= ` + addressBound

var askPastBound = `
		select count(*) from asks k` + askDocuments + `
		where not (` + askFits + `)`

func askUnmarked(member string) string {
	return `
		select count(*) from asks k` + askDocuments + `
		where k.node_kind is null and ` + askFits + ` and ` + member
}

func askProjection(name, table, note, member string, links []string, kinds string) projection {
	return projection{
		name: name, nodeKind: graphstore.KindAsk, table: table, note: note, emptyAgrees: true,
		rows: `
		select 'ask ' || k.id::text, k.node_kind, k.node_address, stated.kind, stated.to_kind, stated.to_id
		from asks k` + askDocuments + `
		cross join lateral (values (` + strings.Join(links, `), (`) + `)) stated (kind, to_kind, to_id)
		where k.node_kind is not null and stated.to_id is not null`,
		tuples:    heldTuples(kinds, graphstore.KindAsk),
		pastBound: askPastBound,
		unmarked:  askUnmarked(member),
	}
}

func owesBlockIndex(artifact string) string {
	return `exists (select 1 from document_block_versions owed where owed.artifact_id = ` + artifact + ` and owed.version is null)`
}
