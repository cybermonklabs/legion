package refs

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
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

// heldByABlock is true of a document's, comment's or ask's mention edge (graph_edges row alias)
// when a block of that item holds a link of any kind to the same target, listed or
// not: that block's own edge is listed and counted in its place, so each link shows once. A
// typed block's pointer is also written in the document's text, so the document's mention of the
// target is hidden behind the pointer's edge, and stays hidden while the pointer's target has a
// type the pointer does not allow (block_ref_listed). An item the block index has not reached
// holds no block link, so its own edge stays; an ask's question part holds the links its row
// holds, so the row's edge is the one hidden.
func heldByABlock(alias string) string {
	return mentionHeld(alias, func(table, column string) string {
		return `exists (
		select 1 from ` + table + ` b where b.to_kind = ` + alias + `.to_kind and b.to_id = ` + alias + `.to_id
		and b.` + column + `::text = ` + alias + `.from_id)`
	})
}

func heldByABlockOfTheIssue(alias, param string) string {
	return mentionHeld(alias, func(table, column string) string {
		return alias + `.from_id in (select b.` + column + `::text from ` + table + ` b where b.to_kind = 'issue' and b.to_id = ` + param + `)`
	})
}

func mentionHeld(alias string, holds func(table, column string) string) string {
	holders := []string{`(` + alias + `.from_kind = 'artifact' and ` + holds("block_refs", "artifact_id") + `)`}
	for _, item := range itemKinds {
		tables, _ := item.tables()
		holders = append(holders, `(`+alias+`.from_kind = '`+string(item)+`' and `+holds(tables.refs, tables.item)+`)`)
	}
	return `(` + alias + `.kind = 'mentions' and (` + strings.Join(holders, " or ") + `))`
}

// edgeFrom is the from end of the graph_edges row alias as the from side names a node everywhere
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

// fromOneOf is whether the graph_edges row alias comes from a source that keys names. It names the
// sources by the view's own from_id alone, so an index that starts with the source finds them: an
// exception for each document would read every link that any document holds. A changed_by_run
// names its document by the ref_key (edgeFrom), so the documents of those keys count by theirs too.
func fromOneOf(alias string, keys []inEdgeKey, bind func(any) string) string {
	ids, documents := make([]string, len(keys)), []uuid.UUID{}
	for index, edge := range keys {
		ids[index] = edge.fromID
		if edge.kind != graphstore.TupleChangedByRun || edge.fromKind != graphstore.KindArtifact {
			continue
		}
		if document, err := uuid.Parse(edge.fromID); err == nil {
			documents = append(documents, document)
		}
	}
	sources := bind(ids)
	if len(documents) > 0 {
		sources = `array(select unnest(` + sources + `::text[]) union all
			select named.ref_key from artifacts named where named.id = any(` + bind(documents) + `::uuid[]))`
	}
	return alias + `.from_id = any(` + sources + `)`
}

// blockRefListed is whether the block_refs row alias is listed: the types test of a typed
// block's pointer, made the way the arm of graph_edges that answers the row makes it, so a read
// of the rows themselves and a read of the view cannot answer one link differently. target is
// the node id of the block the link reaches: the row's own to_id, or, for a read that follows a
// target no row holds through its moved_to tuples (refs.BlockLinks), the block it reaches there.
//
// A row that names its node is the tuple arm's (migration 20261109215947): a mention is listed
// whatever its target's type, and a pointer only while block_ref_listed holds of the targets the
// attribute node declares now (block_pointer_targets), so a change of an attribute's targets
// reaches every link of that attribute at its next read, with no pass over documents nobody
// edits. A row that names no node, which a build before the store wrote, is the old block_refs
// arm's, whose test reads the to_types the index copied into the row: such a row follows a
// change of the targets only once a version is indexed again. Beyond a mention it tests no row's
// kind, as the view does not, so a decision's decided_by and from_ask, whose attributes declare no
// targets, are listed as graph_edges lists them; the references read admits only a text link
// (textLink): a mention, or a pointer of a kind the schema declares (blockRefLinked).
func blockRefListed(alias, target string) string {
	return blockRefListedAmong(alias, target, blockPointerTargets(alias))
}

func blockPointerTargets(alias string) string {
	return `block_pointer_targets(` + alias + `.from_node, ` + alias + `.kind)`
}

func blockRefListedAmong(alias, target, declared string) string {
	return `(case when ` + alias + `.node_kind is null
		then ` + alias + `.to_types is null or block_ref_listed(` + alias + `.to_types, ` + target + `)
		else ` + alias + `.kind = 'mentions' or block_ref_listed(` + declared + `, ` + target + `) end)`
}

func textLink(alias, linkKinds string) string {
	return `(` + alias + `.kind = 'mentions' or ` + alias + `.kind = any(` + linkKinds + `::text[]))`
}

func isTextLink(kind string) bool {
	return kind == "mentions" || slices.Contains(pmdoc.LinkKinds(), kind)
}

// documentBlockIDs is the node id of every current block of the document whose ref_key is the
// numbered parameter param: the set an "in" read of the document reads once, and then reads the
// links into each of its blocks by, one id at a time (keyedBlockArm), as the ask parts that cite
// them are read (asksCitingTheDocument). A deleted block has no row, so the edges at it drop out
// of every list until a version holds its id again.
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
// ones. A removed block keeps its row with no position. A read that takes the links of an item's
// blocks from their own table does not ask for it, since a write that removes a block deletes the
// links that the block held, in the same transaction; the view graph_edges still asks.
const itemBlockCurrent = `b.position is not null`

// keyedBlockArm is the arm of an "in" read over the current blocks of the node read, of storage
// kind blockKind, whose node ids ids selects (documentBlockIDs, itemBlockIDs): each edge that
// ends at one of those blocks, at that block, narrowed by source, the read's filter of a source
// written over the arm's rows aliased g. It reads the ids once, and then, for each id, every arm
// of graph_edges that can end at a block of that kind through its own index of targets, keyed by
// to_kind and to_id (a reply by replies_to_block). As in the view (migration 20261105014808), a
// document block's pointer is listed while block_ref_listed lists it, and a reply to an ask's part
// is told from one to a comment's block by its prefix; a link that an item's block holds is listed
// without a test of that block (itemBlockCurrent). The view's arm over block_refs answers only
// the rows that name no node (rowNamesNoNode), and its tuple arm the links of the rows that do
// (keyedTupleArm), so this reads both, each by the row's target, as the view answers them; and the
// view answers the store's own relations into the block from the tuples alone, a lens invoked on
// it and a risk whose check it is, which this reads by the tuple's far end (keyedStoreArm). Each
// edge comes once: a node's block ids are distinct, document_blocks being keyed by document and
// block and an item's blocks table holding one row for each item and block id.
func keyedBlockArm(blockKind, ids, source string) string {
	arms := []string{
		`select r.from_kind, r.from_id, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
				from refs r where r.to_kind = '` + blockKind + `' and r.to_id = k.node_id`,
		`select 'block', b.from_node, b.kind, b.to_kind, b.to_id, b.created_at, b.source_seq
				from block_refs b where b.to_kind = '` + blockKind + `' and b.to_id = k.node_id
				and (b.to_types is null or block_ref_listed(b.to_types, b.to_id)) and ` + rowNamesNoNode(`b.node_kind`),
	}
	for _, item := range itemKinds {
		tables, _ := item.tables()
		arms = append(arms, `select '`+item.BlockKind()+`', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
				from `+tables.refs+` r
				where r.to_kind = '`+blockKind+`' and r.to_id = k.node_id`)
	}
	// A reply names a block of an item, never a document's block.
	for _, item := range itemKinds {
		if item.BlockKind() == blockKind {
			arms = append(arms, blockRepliesArm(item))
		}
	}
	arms = append(arms, keyedTupleArm(blockKind), keyedStoreArm(blockKind))
	return `select g.kind, g.from_kind, g.from_id, g.created_at, g.source_seq, g.to_id, null::text
			from ` + ids + ` k (node_id)
			cross join lateral (
				` + strings.Join(arms, `
				union all
				`) + `
			) g (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq)
			where ` + source
}

const (
	blockRefTupleRelation = `t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id`
	blockRefTupleFilter   = `t.from_kind = b.node_kind and t.from_id = b.node_address and t.kind = b.kind
					and t.to_kind = b.to_kind and t.to_id = b.to_id and t.to_kind <> '` + graphstore.KindValue + `'`
)

// keyedTupleArm is graph_edges' tuple arm (migration 20261126050007, which restates
// 20261125163554's arm with the store's own class beside it, keyedStoreArm) for the edges that
// end at the block k.node_id, of storage kind blockKind: its class block_ref, the links of the
// block_refs rows that name their node, read by the row's target through block_refs_to_source as
// the arm beside it reads the rows that name none. Such a row is the projection of the tuple of
// the node it names (node_kind and node_address), a block's link or an answered ask's shaped, and
// while the row stands the view answers the edge from that node, as the tuple states it: while the
// newest tuple of its relation asserts (graphstore.CurrentTupleRead), while the node is not
// gone, as the view's join to graph_nodes keeps it, and, for a
// pointer, while block_ref_listed lists its target among the targets its attribute declares now.
// Its time and its sequence are that tuple's, as the view answers them. The source's visibility is
// the read's filter of a source, as for every other arm.
func keyedTupleArm(blockKind string) string {
	return `select b.node_kind, b.node_address, b.kind, b.to_kind, b.to_id, newest.at, newest.legacy_source_seq
				from block_refs b
				cross join lateral (` + graphstore.CurrentTupleRead(blockRefTupleRelation,
		`t.at, t.legacy_source_seq, t.asserted`,
		blockRefTupleFilter) + `
				) newest
				where b.to_kind = '` + blockKind + `' and b.to_id = k.node_id and b.node_kind is not null and newest.asserted
				and (b.kind = 'mentions' or block_ref_listed(block_pointer_targets(b.node_address, b.kind), b.to_id))
				and exists (select 1 from graph_nodes live
					where live.kind = b.node_kind and live.id = b.node_address and live.state <> '` + graphstore.StateGone + `')`
}

// keyedStoreArm is graph_edges' two arms of the store alone (migration 20261126050007) for the
// edges that end at the block k.node_id, of storage kind blockKind: its tuple arm's class store,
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
	pointers := store.QuoteLiterals(storeArmPointers)
	return `select ` + graphstore.AddressKindSQL(`newest.from_kind`, `newest.from_id`) + `,
				       newest.from_id, newest.kind, newest.to_kind, newest.to_id, newest.at, newest.legacy_source_seq
				from (` + graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`,
		`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.at, t.legacy_source_seq, t.asserted`,
		`t.to_kind = '`+blockKind+`' and t.to_id = k.node_id
					and (t.kind in (`+pointers+`) or t.kind in (`+storeSourcedKinds+`) and `+storeSourced("t")+`)`) + `
				) newest
				where newest.asserted and exists (select 1 from graph_nodes live
					where live.kind = newest.from_kind and live.id = newest.from_id and live.state <> '` + graphstore.StateGone + `')`
}

// storeArmPointers are the relations keyedStoreArm reads out of a node of any kind: each pointer
// graphstore.PointerKinds lists, read once, and changed_by_run. changed_by_run is listed because
// the view's store class answers it from the tuples alone, out of any node, as it answers each
// pointer (migration 20261126050007), and TupleKinds (backlink_counts.go) reads the store's own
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

func edgeTuple(alias string) string {
	out := func(kind string, kinds ...string) string {
		return `(` + alias + `.from_kind = '` + kind + `' and ` + alias + `.kind in (` + store.QuoteLiterals(kinds) + `))`
	}
	block, finding := alias+`.from_kind = '`+BlockNodeKind+`'`, graphstore.FindingIDSQL(alias+`.from_id`)
	return `(` + strings.Join([]string{
		`(not (` + block + ` and ` + finding + `) and (` + alias + `.kind in (` + store.QuoteLiterals(storeArmPointers) + `)
				or ` + alias + `.kind in (` + storeSourcedKinds + `) and ` + alias + `.from_kind in (` + storeSources + `)))`,
		`(` + block + ` and ` + finding + ` and ` + alias + `.kind in (` + storeSourcedKinds + `))`,
		`(` + block + ` and ` + alias + `.kind <> '` + graphstore.TuplePartOf + `')`,
		out(graphstore.KindComment, graphstore.TupleAnchoredTo, graphstore.TupleOwnedBy),
		out(graphstore.KindAsk, graphstore.TupleAnchoredTo, graphstore.TupleOwnedBy),
		out(graphstore.KindAsk, graphstore.TupleFollowedBy),
		out(graphstore.KindAsk, graphstore.TupleShaped),
	}, `
				or `) + `)`
}

func edgeTupleStands(alias, param string) string {
	return `exists (select 1 from graph_nodes live where live.kind = ` + alias + `.from_kind and live.id = ` + alias + `.from_id
				and live.state <> '` + graphstore.StateGone + `' offset 0)
			and case when ` + alias + `.kind in (` + store.QuoteLiterals(storeArmPointers) + `, ` + storeSourcedKinds + `) then true
				when ` + alias + `.from_kind = '` + BlockNodeKind + `' or ` + alias + `.kind = '` + graphstore.TupleShaped + `' then (` + alias + `.kind, ` + alias + `.from_kind, ` + alias + `.from_id) in (
					select p.kind, p.node_kind, p.node_address from block_refs p
					where p.to_kind = 'issue' and p.to_id = ` + param + ` and p.node_kind is not null and ` + blockRefListed("p", "p.to_id") + `)
				else true end`
}

// blockRepliesArm is graph_edges' arm of the replies to a block of an item of kind owner, keyed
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
			from `
	switch {
	case query.Direction == "in":
		source := `not ` + heldByABlock("g")
		if document && query.WholeDocuments {
			source = `g.from_kind not in ` + blockNodeKinds
		}
		// The citer is the far end of an inbound edge, and the from side of an edge names an
		// artifact by its uuid (edgeFrom).
		from := edgeFrom("g")
		source += ` and ` + releaseOneEdge("g") + ` and ` + gatedEnd("g.from_kind", from, false, seen)
		own := source
		if itemBlocks && !readsAnswersAlone(query) {
			own += ` and not ` + repliesToABlockOf(item, "g", blocks)
		}
		if len(query.list.keys) > 0 {
			own += ` and ` + fromOneOf("g", query.list.keys, binder(&args))
		}
		arms = `select g.kind, g.from_kind, ` + from + `, g.created_at, g.source_seq, null::text, g.dependency_kind
			from ` + nodeEdges("to", query.Kind, id) + ` and ` + own
		switch {
		case document:
			arms += `
			union all
			` + keyedBlockArm("block", documentBlockIDs(id), source+` and `+gatedKind("block", "g.to_id", seen))
			if query.WholeDocuments {
				// An ask's row holds its question's links alone, so the only edge from an ask
				// that cites the document in an option or in its answer is that part's.
				arms += `
			union all
			` + asksCitingTheDocument(id, seen)
			}
		case itemBlocks:
			arms += `
			union all
			` + keyedBlockArm(item.BlockKind(), itemBlockIDs(item, blocks), source+` and `+gatedKind(item.BlockKind(), "g.to_id", seen))
			if item == ItemComment {
				arms += `
			union all
			select moved.kind, moved.from_kind, moved.from_id, moved.created_at, moved.source_seq, 'comment/' || substr(moved.at_block, 9), null::text
			from (` + keyedBlockArm(ItemMessage.BlockKind(), movedBlockIDs(blocks), source+` and `+gatedKind(ItemMessage.BlockKind(), "g.to_id", seen)) + `
			) moved (kind, from_kind, from_id, created_at, source_seq, at_block, dependency_kind)`
			}
		}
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
	case query.Direction == "out":
		arms = edgesOut + nodeEdges("from", query.Kind, id) +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen)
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
