package graphcensus

import (
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var projections = []projection{{
	name:     "block",
	nodeKind: refs.BlockNodeKind,
	table:    "document_blocks",
	note: "one node per row, blocks past the address bound and the blocks of a lens's finding aside; the digest is" +
		" the row's document and the block its parent_block_id names, or the document where it names none, against" +
		" the in_document and part_of tuples the node states now, a block that states neither its first in_document nor its" +
		" first live state beside a first part_of with an event read as one in its address's document, a block with no" +
		" part_of telling itself from one the document holds directly" +
		" and a part_of to an ask's node read as the ask's block in the node's own document",
	rows: `
		select 'block ' || d.node_id, d.node_kind, d.node_address,
		       md5(d.node_id || '|' || ` + statedLinks(
		`'`+graphstore.TupleInDocument+`>artifact:' || a.ref_key`,
		`'`+graphstore.TuplePartOf+`>' || case when d.parent_block_id is null then 'artifact:' || a.ref_key
		      else '`+refs.BlockNodeKind+`:' || a.ref_key || '#' || d.parent_block_id end`,
	) + `)
		from document_blocks d
		join artifacts a on a.id = d.artifact_id
		where octet_length(d.node_id) <= ` + addressBound,
	nodes: `
		select n.id, md5(n.id || '|' || ` + placedLinks(kindIn("t.kind", blockPlacementKinds)) + `)
		from graph_nodes n where n.kind = '` + refs.BlockNodeKind + `' and not ` + graphstore.FindingIDSQL("n.id"),
	pastBound: `
		select count(*) from document_blocks d where octet_length(d.node_id) > ` + addressBound,
	owed:    typedNodeOwed,
	rowOwed: typedRowOwed,
}, {
	name:     "block_ref",
	nodeKind: refs.BlockNodeKind,
	table:    "block_refs",
	note: "a row is one link out of a block and its node is that block's, so several rows share one node:" +
		" the node side is every block node not gone, a lens's finding aside, that states a link now of a kind" +
		" refs.PlanBlocks writes into block_refs (a mention, or a pointer of a block[] attribute the store's" +
		" type nodes declare, at any state), whether a row names it or not, and the digest is every link the" +
		" rows of that block name against every such link its node states now; a row an ask's node holds, and" +
		" a decision's shaped, from_ask and decided_by, are no part of this kind",
	rows: `
		select 'block_ref ' || r.from_node || ' ' || r.kind || ' -> ' || r.to_kind || ' ' || r.to_id,
		       r.node_kind, r.node_address, md5(r.from_node || '|' || named.links)
		from block_refs r
		join (
			select b.from_node,
			       string_agg(b.kind || '>' || b.to_kind || ':' || b.to_id, ','
			                  order by b.kind || '>' || b.to_kind || ':' || b.to_id) as links
			from block_refs b
			where octet_length(b.from_node) <= ` + addressBound + ` and octet_length(b.to_id) <= ` + addressBound + `
			  and b.kind in (` + blockRefKinds + `) and b.node_kind is distinct from '` + graphstore.KindAsk + `'
			group by b.from_node
		) named on named.from_node = r.from_node
		where octet_length(r.from_node) <= ` + addressBound + ` and octet_length(r.to_id) <= ` + addressBound + `
		  and r.kind in (` + blockRefKinds + `) and r.node_kind is distinct from '` + graphstore.KindAsk + `'`,
	nodes: `
		select held.id, md5(held.id || '|' || held.links)
		from (
			select n.id, ` + currentLinks(refs.BlockNodeKind, `t.kind in (`+blockRefKinds+`)`) + ` as links
			from graph_nodes n where n.kind = '` + refs.BlockNodeKind + `' and not ` + graphstore.FindingIDSQL("n.id") + `
		) held
		where held.links <> ''`,
	pastBound: `
		select count(*) from block_refs r
		where (octet_length(r.from_node) > ` + addressBound + ` or octet_length(r.to_id) > ` + addressBound + `)
		  and r.kind in (` + blockRefKinds + `) and r.node_kind is distinct from '` + graphstore.KindAsk + `'`,
	rowOwed: typedRowOwed,
}, {
	name:     graphstore.KindPerson,
	nodeKind: graphstore.KindPerson,
	table:    "block_refs.decided_by, agreements.login, events.actor, graph_tuples",
	note: "no table projects a person, so the row side is the people the facts of the other nodes name: the author" +
		" of each comment, ask, run, reading, lens, finding, risk and constraint, who wrote each decision, each" +
		" person an answer ever named, each person who ever agreed with a decision, and the owner the server" +
		" proved of each of those that is a session",
	names:    `select p.login from (` + recordedPeople(censusAuthors) + `) p`,
	authored: true,
	rows: `
		select 'person ' || p.login, '` + graphstore.KindPerson + `', p.login, ''
		from unnest($1::text[]) p (login)`,
	nodes: nodesOfKind(graphstore.KindPerson),
}, {
	name:     graphstore.KindSession,
	nodeKind: graphstore.KindSession,
	table: "comment_deliveries, comment_fallback_copies, block_refs.decided_by, events.payload," +
		" graph_tuples",
	note: "no table projects a session, so the row side is the sessions a delivery reached, the sessions the facts" +
		" of the other nodes name - the author of each comment, ask, run, reading, lens, finding, risk and" +
		" constraint, who wrote each decision and each session that ever followed an ask - and every session an" +
		" ask.opened event named as the asker, an ask.follower_added, a thread.follower_added or a" +
		" thread.follower_removed event named, or a comment.delivery receipt says the listener took an attempt to",
	names:    `select s.id from (` + recordedSessions(censusAuthors) + `) s`,
	authored: true,
	rows: `
		select 'session ' || s.id, '` + graphstore.KindSession + `', s.id, ''
		from unnest($1::text[]) s (id) where octet_length(s.id) <= ` + addressBound,
	nodes: nodesOfKind(graphstore.KindSession),
	pastBound: `
		select count(*) from unnest($1::text[]) s (id) where octet_length(s.id) > ` + addressBound,
}, {
	name:     graphstore.KindRole,
	nodeKind: graphstore.KindRole,
	table:    "comment_deliveries.target, issues.route, events.payload",
	note: "no table projects a role, so the row side is the roles those tables address now and every role" +
		" an issue event's route, a message event's target, a new comment's mention or an answer's text ever named",
	rows: `
		select 'role ' || r.name, '` + graphstore.KindRole + `', r.name, ''
		from unnest($1::text[]) r (name) where octet_length(r.name) <= ` + addressBound,
	names: roleNames,
	nodes: nodesOfKind(graphstore.KindRole),
	pastBound: `
		select count(*) from unnest($1::text[]) r (name) where octet_length(r.name) > ` + addressBound,
}, {
	name:     graphstore.KindPage,
	nodeKind: graphstore.KindPage,
	table:    "comment_deliveries.target, issues.route, events.payload",
	note: "a role's page, whose id is its role's: the row side is the pages of the roles those tables address" +
		" now and the event log ever named, and a session's own page is no part of this census",
	rows: `
		select 'page ' || '` + graphstore.KindRole + `/' || r.name, '` + graphstore.KindPage + `',
		       '` + graphstore.KindRole + `/' || r.name, ''
		from unnest($1::text[]) r (name)
		where octet_length('` + graphstore.KindRole + `/' || r.name) <= ` + addressBound,
	names: roleNames,
	nodes: nodesOfKind(graphstore.KindPage) + ` and n.id like '` + graphstore.KindRole + `/%'`,
	pastBound: `
		select count(*) from unnest($1::text[]) r (name)
		where octet_length('` + graphstore.KindRole + `/' || r.name) > ` + addressBound,
},
	tieProjection(graphstore.TupleShaped,
		"a decision's shaped, and an ask's, which hangs on the ask's node: the row side is every shaped row of"+
			" block_refs as the triple of the node it names, shaped and its block, against every shaped tuple a"+
			" block or ask node not gone states now", refs.BlockNodeKind, graphstore.KindAsk),
	tieProjection(graphstore.TupleFromAsk,
		"a decision's from_ask: the row side is every from_ask row of block_refs as the triple of the"+
			" decision's node, from_ask and its ask, against every from_ask a block node not gone states now", refs.BlockNodeKind),
	tieProjection(graphstore.TupleDecidedBy,
		"a decision's decided_by: the row side is every decided_by row of block_refs as the triple of the"+
			" decision's node, decided_by and its person or session, against every decided_by a block node not"+
			" gone states now", refs.BlockNodeKind),
	{
		name:     "reading_parent",
		nodeKind: refs.BlockNodeKind,
		table:    "document_blocks.parent_block_id",
		note: "the parent of each reading: the row side is the document_blocks row of every reading's node as the" +
			" triple of that node, part_of and the block its parent_block_id names, against the part_of every" +
			" reading's node not gone states now, a part_of to an ask's node read as the ask's block in the node's own document",
		rows: `
		select 'reading ' || d.node_id, d.node_kind, d.node_address, '` + graphstore.TuplePartOf + `',
		       case when d.parent_block_id is null then 'artifact' else '` + refs.BlockNodeKind + `' end,
		       case when d.parent_block_id is null then a.ref_key else a.ref_key || '#' || d.parent_block_id end
		from document_blocks d
		join artifacts a on a.id = d.artifact_id
		join graph_nodes reading on reading.kind = '` + refs.BlockNodeKind + `' and reading.id = d.node_id
		  and reading.supertag = '` + refs.ReadingSupertag + `'`,
		tuples:      readingParents,
		owed:        typedNodeOwed,
		rowOwed:     typedRowOwed,
		emptyAgrees: true,
	},
	edgeProjection(graphstore.TupleShaped+edgeSuffix, graphstore.TupleShaped,
		"graph_edges' shaped: the row side is every shaped edge graph_edges answers out of a block or ask node not"+
			" gone, read node by node, as the triple of that node, shaped and its far end, against every shaped tuple"+
			" a block or ask node not gone states now, an edge the old arm answers from a row past the bound aside",
		tieEdgePastBound, tiePastBound(graphstore.TupleShaped), refs.BlockNodeKind, graphstore.KindAsk),
	edgeProjection(graphstore.TupleFromAsk+edgeSuffix, graphstore.TupleFromAsk,
		"graph_edges' from_ask: the row side is every from_ask edge graph_edges answers out of a block node not"+
			" gone, read node by node, as the triple of that node, from_ask and its ask, against every from_ask a"+
			" block node not gone states now, an edge the old arm answers from a row past the bound aside",
		tieEdgePastBound, tiePastBound(graphstore.TupleFromAsk), refs.BlockNodeKind),
	edgeProjection(graphstore.TupleDecidedBy+edgeSuffix, graphstore.TupleDecidedBy,
		"graph_edges' decided_by: the row side is every decided_by edge graph_edges answers out of a block node"+
			" not gone, read node by node, as the triple of that node, decided_by and its person or session, against"+
			" every decided_by a block node not gone states now, an edge the old arm answers from a row past the bound aside",
		tieEdgePastBound, tiePastBound(graphstore.TupleDecidedBy), refs.BlockNodeKind),
	edgeProjection(graphstore.TupleFollowedBy+edgeSuffix, graphstore.TupleFollowedBy,
		"graph_edges' followed_by: the row side is every followed_by edge graph_edges answers out of an ask node"+
			" not gone, read node by node, as the triple of that node, followed_by and its session, against every"+
			" followed_by an ask node not gone states now",
		"", "", graphstore.KindAsk),
	edgeProjection("ask_parent"+edgeSuffix, graphstore.TupleOwnedBy,
		"graph_edges' owned_by of an ask: the row side is every owned_by edge graph_edges"+
			" answers out of an ask node not gone, read node by node, as the triple of that node, owned_by and the"+
			" document owning it, against every owned_by an ask node not gone states now", "", "", graphstore.KindAsk),
	edgeProjection("ask_anchor"+edgeSuffix, graphstore.TupleAnchoredTo,
		"graph_edges' anchor of an ask: the row side is every anchored_to edge graph_edges answers out of an ask"+
			" node not gone, read node by node, as the triple of that node, anchored_to and its document, against"+
			" every anchored_to an ask node not gone states now",
		"", "", graphstore.KindAsk),
	baseAttributeCensus(graphstore.KindInteraction, graphstore.KindInteraction, nil, graphstore.VisibilityAuthor),
	baseAttributeCensus(graphstore.KindLens, graphstore.KindLens, nil, ""),
	baseAttributeCensus("finding", refs.BlockNodeKind, graphstore.FindingIDSQL, ""),
	baseAttributeCensus(graphstore.KindRisk, graphstore.KindRisk, nil, ""),
	baseAttributeCensus(graphstore.KindConstraint, graphstore.KindConstraint, nil, ""),
	baseAttributeCensus(graphstore.KindLensKind, graphstore.KindLensKind, nil, graphstore.VisibilityProject),
	documentBlockCensus(),
}

var addressBound = strconv.Itoa(graphstore.MaxAddressBytes)

var (
	blockPlacementKinds = []string{graphstore.TupleInDocument, graphstore.TuplePartOf}
	tieKinds            = []string{graphstore.TupleShaped, graphstore.TupleFromAsk, graphstore.TupleDecidedBy}
)

var blockRefKinds = `select linked.kind from (` + refs.BlockRefKindsSQL + `) linked (kind)
			where not ` + kindIn("linked.kind", tieKinds)

func nodesOfKind(kind string) string {
	return `select n.id, '' from graph_nodes n where n.kind = '` + kind + `'`
}

func kindIn(column string, kinds []string) string {
	return column + ` in (` + store.QuoteLiterals(kinds) + `)`
}

func baseAttributeCensus(name, nodeKind string, narrow func(id string) string, fixed string) projection {
	narrowed := func(id string) string {
		if narrow == nil {
			return "true"
		}
		return narrow(id)
	}
	newest := func(attribute string) string {
		return newestValue(`case when v.asserted then v.to_id end`, `'`+nodeKind+`'`, `keyed.id`, `'`+attribute+`'`)
	}
	digest := func(visibility, state string) string {
		return `'` + graphstore.AttributeVisibility + `:' || coalesce(md5(` + visibility + `), 'none')
		       || ' ` + graphstore.AttributeState + `:' || coalesce(md5(` + state + `), 'none')`
	}
	rowFixed, nodeFixed, note := "", "", ""
	if fixed != "" {
		rowFixed = ` || ' visibility_fixed:kept'`
		nodeFixed = ` || ' visibility_fixed:' || case when n.visibility = '` + fixed + `' then 'kept' else 'broken' end`
		note = ", and a node at any visibility but " + fixed + ", which R1 fixes for the kind, is a difference"
	}
	return projection{
		name:     name + "_visibility_state",
		nodeKind: nodeKind,
		table:    "graph_tuples",
		note: "no table projects a " + name + ", so the row side is the store's own record of each node's visibility and" +
			" state, the newest tuple of each, against the graph_nodes columns; a column with no tuple, a tuple with no" +
			" node row and a column that differs from its newest tuple are each a difference" + note,
		rows: `
		select '` + name + ` ' || held.id, '` + nodeKind + `', held.id, ` + digest("held.visibility", "held.state") + rowFixed + `
		from (
			select keyed.id, ` + newest(graphstore.AttributeVisibility) + ` as visibility,
			       ` + newest(graphstore.AttributeState) + ` as state
			from (
				select distinct t.from_id as id from graph_tuples t
				where t.from_kind = '` + nodeKind + `' and t.to_kind = '` + graphstore.KindValue + `'
				  and ` + kindIn("t.kind", []string{graphstore.AttributeVisibility, graphstore.AttributeState}) + ` and ` + narrowed("t.from_id") + `
			) keyed
		) held
		where held.state is distinct from '` + graphstore.StateGone + `'`,
		nodes: `
		select n.id, ` + digest("n.visibility", "n.state") + nodeFixed + `
		from graph_nodes n where n.kind = '` + nodeKind + `' and ` + narrowed("n.id"),
		mayBeEmpty: true,
	}
}

func newestValue(value, kind, id, attribute string) string {
	return `(select ` + value + ` from graph_tuples v
			where v.from_kind = ` + kind + ` and v.from_id = ` + id + ` and v.kind = ` + attribute + `
			  and v.to_kind = '` + graphstore.KindValue + `'
			order by v.seq desc limit 1)`
}

func documentBlockCensus() projection {
	newest := func(kind, id, attribute string) string {
		return newestValue(`case when v.asserted then md5(v.to_id) else 'none' end`, `'`+kind+`'`, id, `'`+attribute+`'`)
	}
	digest := func(visibility, project string) string {
		return `'` + graphstore.AttributeVisibility + `:' || coalesce(` + visibility + `, 'none')
		       || ' ` + graphstore.AttributeProject + `:' || coalesce(` + project + `, 'none')`
	}
	const (
		blocks   = `n.kind = '` + refs.BlockNodeKind + `' and strpos(n.id, '#') > 0`
		document = `split_part(n.id, '#', 1)`
	)
	return projection{
		name:     "block_visibility_project",
		nodeKind: refs.BlockNodeKind,
		table:    "graph_tuples",
		note: "a new block of a document states its visibility and its project only where its document's node does not hold" +
			" the same value already, and an older block can state both, so the row side is, for each block node not gone" +
			" whose id names a document's node before its #, the newest tuple of each that the block states, else the newest" +
			" its document states, against the graph_nodes columns",
		rows: `
		with document as materialized (
			select d.id, ` + newest(graphstore.KindArtifact, "d.id", graphstore.AttributeVisibility) + ` as visibility,
			       ` + newest(graphstore.KindArtifact, "d.id", graphstore.AttributeProject) + ` as project
			from graph_nodes d where d.kind = '` + graphstore.KindArtifact + `'
		)
		select 'block ' || n.id, n.kind, n.id, ` + digest(
			newest(refs.BlockNodeKind, "n.id", graphstore.AttributeVisibility)+`, document.visibility`,
			newest(refs.BlockNodeKind, "n.id", graphstore.AttributeProject)+`, document.project`) + `
		from graph_nodes n
		join document on document.id = ` + document + `
		where ` + blocks + ` and n.state <> '` + graphstore.StateGone + `'`,
		nodes: `
		select n.id, ` + digest("md5(n.visibility)", "md5(n.project_key)") + `
		from graph_nodes n
		join graph_nodes document on document.kind = '` + graphstore.KindArtifact + `' and document.id = ` + document + `
		where ` + blocks,
		mayBeEmpty: true,
		leftOut:    `select from graph_nodes n where ` + blocks + ` and n.state <> '` + graphstore.StateGone + `'`,
	}
}

func statedLinks(links ...string) string {
	return `(select coalesce(string_agg(stated.link, ',' order by stated.link), '')
		from (values (` + strings.Join(links, `), (`) + `)) stated (link))`
}

func currentLinks(fromKind, kinds string) string {
	return `(select coalesce(string_agg(held.link, ',' order by held.link), '')
	 from (
		` + graphstore.CurrentTupleRead(`t.kind, t.to_kind, t.to_id`,
		`t.kind || '>' || t.to_kind || ':' || t.to_id as link, t.asserted`,
		`t.from_kind = '`+fromKind+`' and t.from_id = n.id
		  and t.to_kind <> '`+graphstore.KindValue+`' and `+kinds) + `
	 ) held where held.asserted)`
}
