package refs

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// mentionBacklinkArms is the arms of graph_edges whose edge kind and target kind are columns
// rather than literals: refs, the four tables of block references, and the store's own tuples,
// which hold the links of a document block whose row names its node. Every node kind gets those
// six, since a mention can name any node; a document's block gets a seventh, an answered ask's
// shaped, which points at a block alone. The target kind is written as a literal (see
// BacklinkCounts), and excludeKinds the caller's excluded edge kinds, bound as $4 - on these arms
// the edge kind is a column, so an exclusion is a predicate and never drops an arm, and an empty
// list adds nothing.
//
// Each arm carries the visibility predicate of the node its mention comes from, whole
// (backlinkCountStatement): the refs arm's source kind is a column of the kinds a refs row's source
// can be (refsSources), so it binds the registry over every one of them at once (VisibleEnd, over
// the from side's spelling of an id), and each block arm's source is a block of the kind its table
// holds (VisibleKind). The arms over the store's tuples test the source's state and its predicate
// out of one read of its row (liveVisibleNode).
func mentionBacklinkArms(target backlinkTarget, excludeKinds []string) []string {
	exclude := ""
	if len(excludeKinds) > 0 {
		exclude = ` and not (r.kind = any($4))`
	}
	counted, join, keyed, _ := target.read(`r.to_id`)
	// rest is the arm's own tests of its row, and source its test of the node its mention comes
	// from.
	arm := func(relation, rest, source string) string {
		return `select ` + counted + ` from ` + relation + join + `
			where r.to_kind = '` + target.kind + `' and ` + keyed + ` and ` + rest + exclude + ` and ` + source
	}
	arms := []string{
		heldMentionsArm(target, exclude),
		// block_refs_to_source (to_kind, to_id, (artifact_id::text)), by its first two columns,
		// over the rows that name no node. The view's own arm lists a block[] pointer's row only
		// while block_ref_listed holds, the types test a typed block's pointer carries, and a row
		// with no limit is listed without the call; this arm repeats both, so the count is the
		// rows the list shows. A pointer whose target is retyped out of its allowed types leaves
		// the count the moment it leaves the list, with no rewrite of either.
		arm(`block_refs r`, `(r.to_types is null or block_ref_listed(r.to_types, r.to_id))
			and `+rowNamesNoNode(`r.node_kind`),
			VisibleKind("block", `r.from_node`, backlinkSeen)),
		blockTupleArm(target, excludeKinds),
	}
	// An answered ask's shaped, its tie to a block of its issue, which the store states from the
	// ask's node and the view's tuple arm answers while the block_refs row of the pair, marked with
	// that node, stands (migration 20261125163553). An ask's shaped declares no targets, so it
	// carries no types test.
	if target.kind == BlockNodeKind {
		arms = append(arms, askShapedArm(target, excludeKinds))
	}
	for _, item := range itemKinds {
		if target.kind == "issue" && target.blocks == "" && item == ItemComment {
			arms = append(arms, issueCommentBlockArm(target, exclude))
			continue
		}
		source := VisibleKind(item.BlockKind(), `r.from_node`, backlinkSeen)
		if item == ItemComment {
			source += ` and not ` + directPost(`r.comment_id`)
		}
		arms = append(arms, arm(itemBlockLinks(item), itemBlockCurrent, source))
	}
	return arms
}

// heldMentionsArm is the refs arm, read through refs_to (to_kind, to_id): every mention whose
// source is a node kind this build reads, but one that starts at a message (releaseOneEdge) and
// the item mentions a block of that item holds, whose blocks' own edges are counted in their
// place (heldByABlock). heldByABlock belongs on this arm alone: it is gated on kind = 'mentions'
// and from_kind in artifact, comment, ask, and refs is the only arm of the view that can emit that
// pair, every other arm fixing from_kind as a literal that is none of the three. Its exists
// probes carry no position filter, as the view's readers do not. The source-kind filter is this
// arm's alone for the same reason: every other arm's from_kind is a literal, or one of a list of
// literals (storedSQL), of a kind nodeRegistry resolves, so the filter would drop nothing there.
// Its source's predicate is VisibleEnd's over the kinds a refs row's source can be (refsSources).
// An issue's own count takes the same rule over sets (heldIssueMentionsArm).
//
// The rows a block holds are left out before the visibility predicate of their source is read,
// in a subquery of their own that `offset 0` keeps the planner from merging into the arm: the
// planner orders one filter's tests by their estimated cost, and it put the predicate's read of
// the source's node first. On production that read ran for each of the 2,454 rows pointing at
// one issue of 5,083 backlinks before heldByABlock dropped every one of them, a third of the time
// of that issue's count. Leaving a held row out first counts the same rows, since a row the count
// keeps passes both tests in either order.
func heldMentionsArm(target backlinkTarget, exclude string) string {
	if target.kind == "issue" && target.blocks == "" {
		return heldIssueMentionsArm(target, exclude)
	}
	return target.readOnce(func(toIDIs string) string {
		return `select r.to_id, r.from_kind, r.from_id from refs r
			where r.to_kind = '` + target.kind + `' and r.to_id` + toIDIs + ` and r.from_kind = any($2) and ` + releaseOneEdge("r") + exclude + `
			and not ` + heldByABlock("r") + `
			offset 0`
	}, VisibleEnd(refsSources, `r.from_kind`, `r.from_id`, false, backlinkSeen)+` and not `+directPostSource(`r.from_kind`, `r.from_id`))
}

// blockTupleArm is the same links as the block_refs arm, in the store: every current relation a
// block states but its membership of its document, which is the artifact's own part_of arm, and
// its placement under the block holding it, which is no edge of the view, each counted only while
// the block_refs row of its pair carries the block's node (blockRefCarries), as the view's tuple
// arm joins it. The types test is the same one with the attribute node's targets as its input,
// as the view's tuple arm makes it (migration 20261109215947), and a mention is no attribute of
// any block type, so it is listed without the lookup. Its own test of the citing block is the
// view's state rule and this registry's predicate made out of one read of that block's node row
// (liveVisibleNode).
//
// The current relations are read once for the node, as the view's own tuple arm reads them
// (currentRelations), and kept while their newest tuple asserts: a test of each tuple for its
// relation's newest sorts that relation's history once for each tuple, and its generic plan reads
// every tuple pointing at the node again for each block citing it.
func blockTupleArm(target backlinkTarget, excludeKinds []string) string {
	return carriedTupleArm(target, excludeKinds, BlockNodeKind,
		`t.kind <> '`+TupleInDocument+`' and t.kind <> '`+graphstore.TuplePartOf+`'`,
		`(r.kind = 'mentions' or block_ref_listed(block_pointer_targets(r.from_id, r.kind), r.to_id))`)
}

// askShapedArm is an answered ask's shaped in the store, read as blockTupleArm reads a block's
// links: the current relations of that kind from an ask pointing at the node, read once for it
// (currentRelations), each kept while its newest tuple asserts, while the block_refs row of its
// pair, marked with the ask's node, carries it (blockRefCarries), and while the ask's node is live
// and the acting person may see it (liveVisibleNode).
func askShapedArm(target backlinkTarget, excludeKinds []string) string {
	return carriedTupleArm(target, excludeKinds, graphstore.KindAsk, `t.kind = '`+TupleShaped+`'`, "")
}

// carriedTupleArm is the arm blockTupleArm and askShapedArm share: the current relations out of a
// node of fromKind pointing at the target node that pass relations, the caller's filter of the
// tuples, less the kinds excludeKinds names, read once for the node (currentRelationsFrom, whose
// test of fromKind no index keys), each kept while its newest tuple asserts, listed holds of it (the
// caller's own test, or none where it is empty), the block_refs row of its pair carries fromKind's
// node (blockRefCarries), and that node is live and the acting person may see it (liveVisibleNode).
//
// An arm over an item's blocks reads those two tests for each relation, one block at a time
// (readOnce). The node's own arm reads them in one pass over three sets instead (carriedInOnePass),
// because an index probe of each for each relation was most of the count's work: on a
// production-shaped issue cited by 18,400 blocks, 147,200 of the 196,729 buffers the count read.
func carriedTupleArm(target backlinkTarget, excludeKinds []string, fromKind, relations, listed string) string {
	exclude := ""
	if len(excludeKinds) > 0 {
		exclude = ` and not (t.kind = any($4))`
	}
	kept := `r.asserted`
	if listed != "" {
		kept += ` and ` + listed
	}
	if target.blocks != "" {
		return target.readOnce(func(toIDIs string) string {
			return currentRelationsFrom(target.kind, toIDIs, fromKind, relations+exclude)
		}, kept+` and `+blockRefCarries(fromKind, "r")+` and `+liveVisibleNode(fromKind, `r.from_id`))
	}
	return carriedInOnePass(target, fromKind, relations+exclude, kept)
}

// carriedInOnePass is the node's own arm of carriedTupleArm: of the current relations out of a
// node of fromKind pointing at the addresses bound as $1 that pass narrow and keep kept (related),
// their to_id, from_id and kind, each at most once, the ones blockRefCarries and
// liveVisibleNode hold of, each one row of its to_id. It reads three sets, each once: the
// relations, the block_refs rows of fromKind's nodes that point at the addresses bound as $1
// (block_refs_to_source), and the node rows of the relations' sources, by the array of their ids
// (graph_nodes_pkey), each kept while it is live and the acting person may see it. A relation
// stands where it is among the first and a row of the second names its source, kind and target,
// so the rows are grouped by those three; it counts where a node of the third is its source,
// which a window over each source reads. A grouping and a window read every row once whatever the
// planner estimates of them, where a join it estimated small would probe a set for each relation.
// The grouping leads with the source in byte order (`collate "C"`), the window's partition, so the
// window reads the grouping's own order and sorts nothing again; the default collation is
// deterministic, so it groups exactly the rows byte order groups (currentRelations).
//
// The arms of the union inside are written with `union all` on lines of their own: a count's
// statement is its arms joined by " union all " (backlinkCountSQL), which refstest's
// WithBlockTupleArmTwice splits on.
func carriedInOnePass(target backlinkTarget, fromKind, narrow, kept string) string {
	related := `select r.to_id, r.from_id, r.kind from (` +
		currentRelationsFrom(target.kind, target.addressed(), fromKind, narrow) + `) r where ` + kept
	return `select ` + target.countedAt(`edge.to_id`) + ` from (
		with related as materialized (` + related + `)
		select side.to_id, bool_or(side.stated) and bool_or(side.carried) as stands,
			bool_or(bool_or(side.live)) over (partition by side.from_id collate "C") as live
		from (
			select related.to_id, related.from_id, related.kind, true as stated, false as carried, false as live
			from related
			union all
			select projected.to_id, projected.node_address, projected.kind, false, true, false
			from block_refs projected
			where projected.to_kind = '` + target.kind + `' and projected.to_id` + target.addressed() + `
				and projected.node_kind = '` + fromKind + `'
			union all
			select null, live.id, null, false, false, true
			from graph_nodes live
			where live.kind = '` + fromKind + `' and live.id = any (array(select related.from_id from related))
				and live.state <> '` + graphstore.StateGone + `' and ` + VisibleKindRow(fromKind, "live", backlinkSeen) + `
		) side
		group by side.from_id collate "C", side.to_id, side.kind
	) edge where edge.stands and edge.live`
}
