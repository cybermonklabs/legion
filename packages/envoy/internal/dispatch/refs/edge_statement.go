package refs

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var itemKinds = []ItemKind{ItemComment, ItemAsk}

func releaseOneEdge(alias string) string {
	return alias + `.from_kind not in ('` + string(ItemMessage) + `', '` + ItemMessage.BlockKind() + `')`
}

func movedPostEnds(alias, kind, id string) string {
	switch kind {
	case string(ItemComment):
		return alias + `.to_kind in ('` + string(ItemComment) + `', '` + string(ItemMessage) + `') and ` + alias + `.to_id = ` + id
	case ItemComment.BlockKind():
		message := messageBlockSpelling(id)
		return alias + `.to_kind in ('` + kind + `', '` + ItemMessage.BlockKind() + `') and ` + alias + `.to_id in (` + id + `, ` + message + `) and (` +
			alias + `.to_kind = '` + kind + `' and ` + alias + `.to_id = ` + id + ` or ` +
			alias + `.to_kind = '` + ItemMessage.BlockKind() + `' and ` + alias + `.to_id = ` + message + `)`
	}
	return alias + `.to_kind = '` + kind + `' and ` + alias + `.to_id = ` + id
}

func linkedToPost(alias, kind, id string) string {
	switch kind {
	case string(ItemComment):
		return alias + `.to_kind in ('` + kind + `', '` + string(ItemMessage) + `') and ` + alias + `.to_id collate "C" = ` + id
	case ItemComment.BlockKind():
		return `(` + LinkedTo(alias, `'`+kind+`'`, id) + ` or ` +
			LinkedTo(alias, `'`+ItemMessage.BlockKind()+`'`, `(select `+messageBlockSpelling(id)+`)`) + `)`
	}
	return LinkedTo(alias, `'`+kind+`'`, id)
}

// MovedPostTarget is the node a stored edge that ends at (kind, id) reaches: the comment of a moved
// post for its message, that comment's block for the message's, and (kind, id) for any other.
func MovedPostTarget(kind, id string) (string, string) {
	switch kind {
	case string(ItemMessage):
		return string(ItemComment), id
	case ItemMessage.BlockKind():
		return ItemComment.BlockKind(), movedPostBlockNode(id)
	}
	return kind, id
}

// EndsAt are the kinds and the ids a stored edge that reaches (kind, id) ends at, which
// MovedPostTarget maps to it: a comment's and its block's with those of the message it was.
func EndsAt(kind, id string) (kinds, ids []string) {
	switch kind {
	case string(ItemComment):
		return []string{kind, string(ItemMessage)}, []string{id}
	case ItemComment.BlockKind():
		if rest, found := strings.CutPrefix(id, string(ItemComment)+"/"); found {
			return []string{kind, ItemMessage.BlockKind()}, []string{id, string(ItemMessage) + "/" + rest}
		}
	}
	return []string{kind}, []string{id}
}

var (
	itemBlockKinds = blockKindList()
	blockNodeKinds = blockKindList("block")
)

func blockKindList(kinds ...string) string {
	listed := slices.Clone(kinds)
	for _, item := range []ItemKind{ItemComment, ItemMessage, ItemAsk} {
		listed = append(listed, item.BlockKind())
	}
	return `(` + store.QuoteLiterals(listed) + `)`
}

// edgeFrom is the from end of the graph_ties row alias as the from side names a node everywhere
// else: an artifact by its uuid (Query, resolveNodes). The view's tuple arm names a node as
// graph_nodes keys it, and the store keys a document's node by its ref_key
// (graphstore.ArtifactNode), so the one relation the store states out of a document with no
// projection row behind it - the changed_by_run a write made for a run appends
// (graphstore.TupleChangedByRun), the only kind of the view's store class whose from end may be a
// document - names the document by its ref_key. This reads that one back as the document's uuid,
// so an inbound read checks and resolves its from end as it does every other and lists the edge
// the run's count holds (changedByRun). A ref_key no artifact holds any more is left as it is, and
// the read drops its edge as it drops one at a node that no longer exists.
func edgeFrom(alias string) string {
	return `(case when ` + alias + `.from_kind = 'artifact' and ` + alias + `.kind = '` + graphstore.TupleChangedByRun + `'
		then coalesce((select edge_artifact.id::text from artifacts edge_artifact where edge_artifact.ref_key = ` + alias + `.from_id), ` + alias + `.from_id)
		else ` + alias + `.from_id end)`
}

func textLink(alias, linkKinds string) string {
	return `(` + alias + `.kind = 'mentions' or ` + alias + `.kind = any(` + linkKinds + `::text[]))`
}

func isTextLink(kind string) bool {
	return kind == "mentions" || slices.Contains(pmdoc.LinkKinds(), kind)
}

func documentBlockIDs(param string) string {
	return `(select d.node_id from document_blocks d join artifacts a on a.id = d.artifact_id where a.ref_key = ` + param + `)`
}

// itemBlockIDs is the node id of every current block of the item of kind whose uuid is the
// numbered parameter param: the set an "in" read of the item reads once, and then reads the links
// into each of its blocks by, one id at a time (keyedBlockArm), and the set the read's replies
// rule and answers fold test a reply's block against. A removed block keeps its row with no
// position, and the edges at it drop out of every list until a revision holds its id again.
func itemBlockIDs(kind ItemKind, param string) string {
	tables, _ := kind.tables()
	return `(select b.node_id from ` + tables.blocks + ` b where b.` + tables.item + ` = ` + param + `::uuid and ` + itemBlockCurrent + `)`
}

func movedBlockIDs(param string) string {
	return `(select '` + string(ItemMessage) + `/' || substr(b.node_id, ` + strconv.Itoa(len(ItemComment)+2) + `) from comment_blocks b
		where b.comment_id = ` + param + `::uuid and ` + itemBlockCurrent + `)`
}

// itemBlockCurrent is the condition that the item's block aliased b is one of its item's current
// ones. A removed block keeps its row with no position. A read of the links of an item's blocks does
// not ask for it, since a write that removes a block deletes the links that the block held.
const itemBlockCurrent = `b.position is not null`

// keyedBlockArm is the arm of an "in" read over the current blocks of the node read, of storage
// kind blockKind, whose node ids ids selects (documentBlockIDs, itemBlockIDs): each edge that
// ends at one of those blocks, at that block, narrowed by source, the read's filter of a source
// written over the arm's rows aliased g. It reads the ids once, and then, for each id, the links
// into it as links writes them (linkEdges, textEdges), the replies to it and the store's own
// relations into it (keyedStoreArm), each through an index of its targets.
func keyedBlockArm(blockKind, ids, source string, links func(string) string) string {
	arms := []string{links(LinkedTo("l", `'`+blockKind+`'`, `k.node_id`))}
	// A reply names a block of an item, never a document's block.
	for _, item := range itemKinds {
		if item.BlockKind() == blockKind {
			arms = append(arms, blockRepliesArm(item))
		}
	}
	arms = append(arms, keyedStoreArm(blockKind))
	return `select g.kind, g.from_kind, g.from_id, g.created_at, g.source_seq, g.to_id, null::text
			from ` + ids + ` k (node_id)
			cross join lateral (
				` + strings.Join(arms, `
				union all
				`) + `
			) g (` + linkEdgeColumns + `)
			where ` + source
}

const (
	blockRefTupleRelation = `t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id`
	blockRefTupleFilter   = `t.from_kind = b.node_kind and t.from_id = b.node_address and t.kind = b.kind
					and t.to_kind = b.to_kind and t.to_id = b.to_id and t.to_kind <> '` + graphstore.KindValue + `'`
)

// keyedStoreArm is graph_ties' two arms of the store alone for the edges
// that end at the block k.node_id, of storage kind blockKind: its tuple arm's class store,
// the relations the view answers from the tuples with no projection row behind them, and the arm
// beside it that answers the same relations out of a finding of a lens, as lens_block. A lens
// invoked on the block stands on it by its part_of, and a risk whose check the block is points at
// it by its prevented_by, so the "in" read of a document or an item lists both at the block, as
// the view does. Each relation is read by its far end and its kind through graph_tuples_as_of_in:
// the newest tuple of it, kept while that one asserts (graphstore.CurrentTupleRead), out of a node
// that is not gone, as the view's join to graph_nodes keeps it. A finding is a block row of the
// store whose id names its lens, and the view writes its kind as lens_block. The source's
// visibility, and a standing kind's staleness, is the read's filter of a source, as for every
// other arm (VisibleEnd over AnyKind). The kinds it reads are storeArmPointers out of any node,
// and storeArmPlacements and authored_by only out of a node of the store's own kinds or a finding.
func keyedStoreArm(blockKind string) string {
	return `select ` + graphstore.AddressKindSQL(`newest.from_kind`, `newest.from_id`) + `,
				       newest.from_id, newest.kind, newest.to_kind, newest.to_id, newest.at, newest.legacy_source_seq
				from (` + graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`,
		`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.at, t.legacy_source_seq, t.asserted`,
		`t.to_kind = '`+blockKind+`' and t.to_id = k.node_id
					and `+storeTie("t")) + `
				) newest
				where newest.asserted and ` + releaseOneEdge("newest") + ` and exists (select 1 from graph_nodes live
					where live.kind = newest.from_kind and live.id = newest.from_id and live.state <> '` + graphstore.StateGone + `')`
}

// storeArmPointers are the relations keyedStoreArm reads out of a node of any kind: each pointer
// graphstore.PointerKinds lists, read once, and changed_by_run. changed_by_run is listed because
// the view's store class answers it from the tuples alone, out of any node, as it answers each
// pointer, and TupleKinds (backlink_counts.go) reads the store's own
// kinds from this list and storeArmPlacements. It is no pointer: a write made for a run appends a
// changed_by_run out of each node it created or changed to the run's interaction (graphstore's
// changedByRunMarks and queueChangedByRun, in the append QueueWrite and QueueCaused queue), and no
// pointer route moves one, so graphstore's pointerRules holds no rule for it and PointerKinds does
// not list it. Each pointer of pointerRules is here by construction.
var storeArmPointers = append([]string{graphstore.TupleChangedByRun}, graphstore.PointerKinds()...)

// storeArmPlacements are the kinds of graphstore's pointerRules that keyedStoreArm leaves out of
// storeArmPointers: part_of, which the table holds as a placement, a
// risk's place under a pre-mortem lens, not as a pointer, so PointerKinds leaves it out. The arm
// reads it, beside authored_by, only out of a node of the store's own kinds or out of a finding,
// because the view renders no part_of tuple out of any other node: a session's, a page's and a
// block's placement are part_of tuples no arm of it renders (TupleKinds, backlink_counts.go).
// Add any new placement in graphstore's pointerRules to this list too.
var storeArmPlacements = []string{graphstore.TuplePartOf}

var storeSourcedKinds = store.QuoteLiterals(slices.Concat(storeArmPlacements, []string{graphstore.TupleAuthoredBy}))

var storeSources = store.QuoteLiterals([]string{graphstore.KindInteraction, graphstore.KindLens, graphstore.KindRisk, graphstore.KindConstraint})

func storeSourced(alias string) string {
	return `(` + alias + `.from_kind in (` + storeSources + `) or ` + alias + `.from_kind = '` + BlockNodeKind + `' and ` + graphstore.FindingIDSQL(alias+`.from_id`) + `)`
}

func storeTie(alias string) string {
	return alias + `.kind in (` + store.QuoteLiterals(storeArmPointers) + `, ` + storeSourcedKinds + `)
				and (` + alias + `.kind in (` + store.QuoteLiterals(storeArmPointers) + `) or ` + storeSourced(alias) + `)`
}

func sourceLives(alias string) string {
	return `exists (select 1 from graph_nodes live where live.kind = ` + alias + `.from_kind and live.id = ` + alias + `.from_id
				and live.state <> '` + graphstore.StateGone + `' offset 0)`
}

// blockRepliesArm is graph_ties' arm of the replies to a block of an item of kind owner, keyed
// by the block's node id k.node_id through the replies' partial index on replies_to_block
// (comments_replies_to_block). A comment answers a comment's block and an ask's part, both named
// in comments.replies_to_block, and the node id's prefix tells the two apart, as the view's two
// arms over comments tell them.
func blockRepliesArm(owner ItemKind) string {
	prefix := ` and x.replies_to_block not like 'ask/%'`
	if owner == ItemAsk {
		prefix = ` and x.replies_to_block like 'ask/%'`
	}
	return `select 'comment', x.id::text, 'replies_to', '` + owner.BlockKind() + `', x.replies_to_block, x.created_at, null::bigint
				from comments x where x.replies_to_block = k.node_id` + prefix
}

func repliesToABlockOf(owner ItemKind, alias, param string) string {
	return `(` + alias + `.kind = 'replies_to' and ` + alias + `.from_kind = 'comment' and ` + alias + `.from_id in (
		select r.id::text from comments r where r.replies_to_block in ` + itemBlockIDs(owner, param) + `))`
}

const edgeRowsOrder = " order by created_at desc, kind, other_kind, other_id, at_block"

func edgeRowsStatement(who model.Actor, argument []byte, query Query) (statement string, args []any, err error) {
	args = []any{query.ID}
	// The node's id, and the id again as the uuid an item's or a document's blocks are keyed
	// by, for the reads that need it.
	id, blocks := nodeIDParam, "$2"
	document := query.Kind == "artifact"
	item, itemBlocks := itemRead(query)
	if itemBlocks || (query.Direction == "out" && document) {
		args = append(args, query.ID)
	}
	// The acting credential, bound once and named by every predicate this read renders.
	seen := "$" + strconv.Itoa(len(args)+1)
	args = append(args, VisibilityArg(who))
	var arms string
	edgesOut := `select g.kind, g.to_kind, g.to_id, g.created_at, g.source_seq, null::text, g.dependency_kind
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
			from `
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
			from graph_edges g where g.from_kind = ` + kind
=======
			from graph_ties g where g.from_kind = ` + kind
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
	switch {
	case query.Direction == "in":
		links, source := linkEdges, ""
		if document && query.WholeDocuments {
			links, source = textEdges, `g.from_kind not in `+blockNodeKinds+` and `
		}
		// The citer is the far end of an inbound edge, and the from side of an edge names an
		// artifact by its uuid (edgeFrom).
		from := edgeFrom("g")
		own := source + releaseOneEdge("g") + ` and ` + gatedEnd("g.from_kind", from, false, seen)
		source += gatedEnd("g.from_kind", "g.from_id", false, seen)
		if itemBlocks && !readsAnswersAlone(query) {
			own += ` and not ` + repliesToABlockOf(item, "g", blocks)
		}
		listed, into := "", linkedToPost("l", query.Kind, `(select `+id+`::text)`)
		if len(query.list.keys) > 0 {
			ids := make([]string, len(query.list.keys))
			for index, edge := range query.list.keys {
				ids[index] = edge.fromID
			}
			bind := binder(&args)
			listed = ` and (g.from_kind = 'artifact' or g.from_id = any(` + bind(ids) + `))`
			into += ` and l.from_id = any(` + bind(query.list.texts) + `::uuid[])`
		}
		arms = `select g.kind, g.from_kind, ` + from + `, g.created_at, g.source_seq, null::text, g.dependency_kind
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
			from ` + nodeEdges("to", query.Kind, id) + ` and ` + own
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
			from graph_edges g where ` + movedPostEnds("g", query.Kind, `(select `+id+`::text)`) + ` and ` + own
=======
			from graph_ties g where ` + movedPostEnds("g", query.Kind, `(select `+id+`::text)`) + ` and ` + own + listed + `
			union all
			select g.kind, g.from_kind, g.from_id, g.created_at, g.source_seq, null::text, null::text
			from (` + links(into) + `) g (` + linkEdgeColumns + `) where ` + source + listed
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
		switch {
		case document:
			arms += `
			union all
			` + keyedBlockArm("block", documentBlockIDs(id), source+` and `+gatedKind("block", "g.to_id", seen), links)
		case itemBlocks:
			arms += `
			union all
			` + keyedBlockArm(item.BlockKind(), itemBlockIDs(item, blocks), source+` and `+gatedKind(item.BlockKind(), "g.to_id", seen), links)
			if item == ItemComment {
				arms += `
			union all
			select moved.kind, moved.from_kind, moved.from_id, moved.created_at, moved.source_seq, ` + commentBlockSpelling(`moved.at_block`) + `, null::text
			from (` + keyedBlockArm(ItemMessage.BlockKind(), movedBlockIDs(blocks), source+` and `+gatedKind(ItemMessage.BlockKind(), "g.to_id", seen), links) + `
			) moved (kind, from_kind, from_id, created_at, source_seq, at_block, dependency_kind)`
			}
		}
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
	case query.Direction == "out" && document:
		// The document's own edges name it by its uuid, but the one the store states out of it
		// with no projection row behind it, which names it by its ref_key (edgeFrom), read through
		// that ref_key.
		arms = edgesOut + nodeEdges("from", query.Kind, id) + ` and not ` + heldByABlock("g") +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen) + `
			union all
			` + edgesOut + `graph_edges g where g.from_kind = 'artifact' and g.kind = '` + graphstore.TupleChangedByRun + `'
			and g.from_id = (select a.ref_key from artifacts a where a.id = ` + blocks + `::uuid)` +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen) + `
			union all
			select b.kind, b.to_kind, b.to_id, b.created_at, b.source_seq, b.from_node, null::text
			from block_refs b where b.artifact_id = ` + blocks + `::uuid and ` + blockRefListed("b", "b.to_id") +
			` and ` + gatedKind("block", "b.from_node", seen) + ` and ` + gatedEnd("b.to_kind", "b.to_id", true, seen)
	case query.Direction == "out" && itemBlocks:
		tables, _ := item.tables()
		arms = edgesOut + nodeEdges("from", query.Kind, id) + ` and not ` + heldByABlock("g") +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen) + `
			union all
			select r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq, r.from_node, null::text
			from ` + tables.refs + ` r
			where r.` + tables.item + ` = ` + blocks + `::uuid` +
			` and ` + gatedKind(item.BlockKind(), "r.from_node", seen) + ` and ` + gatedEnd("r.to_kind", "r.to_id", true, seen)
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
	case query.Direction == "out" && document:
		// The document's own edges name it by its uuid, but the one the store states out of it
		// with no projection row behind it, which names it by its ref_key (edgeFrom), read through
		// that ref_key.
		arms = edgesOut + ` and g.from_id = ` + id + ` and not ` + heldByABlock("g") +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen) + `
			union all
			` + edgesOut + ` and g.kind = '` + graphstore.TupleChangedByRun + `'
			and g.from_id = (select a.ref_key from artifacts a where a.id = ` + blocks + `::uuid)` +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen) + `
			union all
			select b.kind, b.to_kind, b.to_id, b.created_at, b.source_seq, b.from_node, null::text
			from block_refs b where b.artifact_id = ` + blocks + `::uuid and ` + blockRefListed("b", "b.to_id") +
			` and ` + gatedKind("block", "b.from_node", seen) + ` and ` + gatedEnd("b.to_kind", "b.to_id", true, seen)
	case query.Direction == "out" && itemBlocks:
		tables, _ := item.tables()
		arms = edgesOut + ` and g.from_id = ` + id + ` and not ` + heldByABlock("g") +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen) + `
			union all
			select r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq, r.from_node, null::text
			from ` + tables.refs + ` r
			where r.` + tables.item + ` = ` + blocks + `::uuid` +
			` and ` + gatedKind(item.BlockKind(), "r.from_node", seen) + ` and ` + gatedEnd("r.to_kind", "r.to_id", true, seen)
=======
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
	case query.Direction == "out":
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
		arms = edgesOut + nodeEdges("from", query.Kind, id) +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen)
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
		arms = edgesOut + ` and g.from_id = ` + id +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen)
=======
		arms = edgesOut + ` and g.from_id = ` + id + ` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen)
		if document {
			refKey := `(select a.ref_key from artifacts a where a.id = ` + blocks + `::uuid)`
			arms += `
			union all
			` + edgesOut + ` and g.kind = '` + graphstore.TupleChangedByRun + `' and g.from_id = ` + refKey + `
			and ` + gatedEnd("g.to_kind", "g.to_id", true, seen) + `
			union all
			select g.kind, g.to_kind, g.to_id, g.at, g.legacy_source_seq, g.from_id, null::text
			from (` + decidedBlocks(refKey) + `) g
			where ` + gatedKind("block", "g.from_id", seen) + ` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen)
		}
		for _, text := range textsOf(query, blocks, binder(&args)) {
			arms += `
			union all
			` + textLinksOut(text, blockKindAt(query.Kind), seen)
		}
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
	default:
		return "", nil, fmt.Errorf("reference direction %q must be in or out", query.Direction)
	}
	arms = edgesByOldNames(query, arms, &args)
	var sql strings.Builder
	sql.WriteString(`select ` + EdgesTag + ` kind, other_kind, other_id, created_at, source_seq, at_block, dependency_kind from (` + arms + `)
		as e (kind, other_kind, other_id, created_at, source_seq, at_block, dependency_kind) where true`)
	if argument != nil {
		viewer := boundOnce(binder(&args), argument)
		if query.Direction == "out" {
			args = append(args, pmdoc.LinkKinds())
			sql.WriteString(" and (" + textLink("e", "$"+strconv.Itoa(len(args))) + " or " + sourceReadable("e.other_kind", "e.other_id", true, viewer) + ")")
		} else {
			sql.WriteString(" and " + sourceReadable("e.other_kind", "e.other_id", false, viewer))
		}
	}
	if len(query.Kinds) > 0 {
		args = append(args, query.Kinds)
		sql.WriteString(" and kind = any($" + strconv.Itoa(len(args)) + ")")
	}
	if len(query.ExcludeKinds) > 0 {
		args = append(args, query.ExcludeKinds)
		sql.WriteString(" and not (kind = any($" + strconv.Itoa(len(args)) + "))")
	}
	if query.DependencyKind != "" {
		args = append(args, query.DependencyKind)
		sql.WriteString(" and kind = 'depends_on' and dependency_kind = $" + strconv.Itoa(len(args)))
	}
	if foldsAnswers(query) {
		if query.Direction == "in" {
			sql.WriteString(" and not (kind = 'answers' and exists (select 1 from " + store.RowByKey("comments", "c", "id", store.CanonicalUUID("other_id")) + " where (c.reply_to::text = " + id)
			if itemBlocks {
				sql.WriteString(" or c.replies_to_block in " + itemBlockIDs(ItemComment, blocks))
			}
			sql.WriteString(")))")
		} else {
			whole, besideHead := edgeAnswers, `c.reply_to::text = other_id or `
			if !listsEdges(query, edgeAnswers) {
				whole, besideHead = edgeRepliesTo, `c.reply_to is distinct from c.answers and c.answers::text = other_id and `
			}
			sql.WriteString(` and not (kind = '` + whole + `' and exists (
				select 1 from ` + store.RowByKey(`comments`, `c`, `id`, store.CanonicalUUID(id)) + ` where (` + besideHead + `exists (
					select 1 from ` + store.RowByKeys(`comment_blocks`, `b`, store.Key{Column: `node_id`, Value: `c.replies_to_block`},
				store.Key{Column: `comment_id`, Value: store.CanonicalUUID(`other_id`)}) + `
					where b.position is not null))))`)
		}
	}
	if query.Since != nil {
		args = append(args, *query.Since)
		sql.WriteString(" and source_seq > $" + strconv.Itoa(len(args)))
	}
	if query.Through != nil {
		args = append(args, *query.Through)
		sql.WriteString(" and source_seq <= $" + strconv.Itoa(len(args)))
	}
	if len(query.list.keys) > 0 {
		bind := binder(&args)
		kinds, fromKinds, fromIDs, named := make([]string, len(query.list.keys)), make([]string, len(query.list.keys)),
			make([]string, len(query.list.keys)), make([]string, len(query.list.keys))
		for index, edge := range query.list.keys {
			kinds[index], fromKinds[index], fromIDs[index] = edge.kind, edge.fromKind, edge.fromID
			named[index] = edge.kind + " " + edge.fromKind + " " + edge.fromID
		}
		sql.WriteString(" and kind = any(" + bind(kinds) + ") and other_kind = any(" + bind(fromKinds) + ") and other_id = any(" + bind(fromIDs) + ")" +
			" and kind || ' ' || other_kind || ' ' || other_id = any(" + bind(named) + ")")
	}
	return sql.String(), args, nil
}

const nodeIDParam = "$1"

func plannedWithValues(args []any) []any {
	return append([]any{pgx.QueryExecModeDescribeExec}, args...)
}

func foldsAnswers(query Query) bool {
	return query.Kind == "comment" && listsEdges(query, edgeRepliesTo)
}
