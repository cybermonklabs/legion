package refs

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// QueueStandingTexts records the text of each block of the document once more, at version, where the newest text that
// is recorded of the block is another one, or its deletion. The pass of the release before leaves that: it dates a
// text by the first version that held it, although a batch of a pass that did not end has recorded a later text.
func QueueStandingTexts(b *store.WriteBatch, artifactID string, version int) {
	b.Queue(fmt.Sprintf("record the texts that stand at version %d of %s over later ones", version, artifactID), `
		insert into document_block_text_store (artifact_id, block_id, version, kept_text)
		select d.artifact_id, d.block_id, $2::int, stands.text
		from document_blocks d
		cross join lateral (
			select t.version from document_block_history t
			where t.artifact_id = d.artifact_id and t.block_id = d.block_id
			order by t.version desc
			limit 1
		) newest
		join document_block_history stands
		  on stands.artifact_id = d.artifact_id and stands.block_id = d.block_id and stands.version = d.changed_version
		join document_block_history latest
		  on latest.artifact_id = d.artifact_id and latest.block_id = d.block_id and latest.version = newest.version
		where d.artifact_id = $1::uuid and newest.version > d.changed_version
		  and latest.text_sha256 is distinct from stands.text_sha256
		on conflict (artifact_id, block_id, version) do update set kept_text = excluded.kept_text
	`, artifactID, version)
}

// CurrentPreventionsSQL is the read of every prevented_by tuple the store asserts now at a block
// whose id is one of the SQL array blocks, each a check that covers a risk, as checked: the newest
// tuple of each relation into those blocks, kept while it asserts (graphstore.CurrentTupleRead).
// columns is what it answers, written over checked's from_kind, from_id, kind, to_kind and to_id.
// Every retraction of such a tuple reads them through PreventionRetractions.
func CurrentPreventionsSQL(columns, blocks string) string {
	return `select ` + columns + `
		from (
			` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id, t.kind, t.from_kind, t.from_id`,
		`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.asserted`,
		`t.to_kind = '`+BlockNodeKind+`' and t.to_id = any(`+blocks+`) and t.kind = '`+graphstore.TuplePreventedBy+`'`) + `
		) checked
		where checked.asserted`
}

// PreventionRetractions is the retraction of every prevented_by tuple the store asserts now at a
// block of the SQL array blocks, whose parameters are args (CurrentPreventionsSQL), read through
// q before its writer's write phase: each dated at, signed by writer and caused by no event
// (graphstore.NoEvent), in the order of its check and then of its risk. A writer that states them
// under an event causes them by it with the rest of its facts (graphstore.Caused,
// graphstore.QueueCaused). It is a writer's read, which answers no reader and so binds no
// visibility predicate: the one read of the three writers that retract such tuples, each under the
// owner lock (store.LockOwner) of the checks' document it took first - the index pass at the
// blocks a version drops (retractGonePointers, through the plan's own reader), a retirement at the
// blocks of the document it retires (docs' retiredPreventions, in its transaction), and the
// backfill at the checks a process of the release before dropped or retired without retracting
// them (graphcensus' writeEndedPreventions, in its transaction). Each logs what it retracts in its
// own words, and appends the retractions in its write phase, after the read.
func PreventionRetractions(ctx context.Context, q store.Queryer, blocks string, args []any, at time.Time, writer model.Actor) ([]graphstore.Tuple, error) {
	rows, err := queryAsOwner(ctx, q, store.OwnerStatesDerivedGraph, CurrentPreventionsSQL(`checked.from_kind, checked.from_id, checked.to_id`, blocks)+`
		order by checked.to_id, checked.from_kind, checked.from_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the prevented_by tuples at the checks: %w", err)
	}
	retracted, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphstore.Tuple, error) {
		tuple := graphstore.Tuple{
			Kind: graphstore.LinkPreventedBy, ToKind: BlockNodeKind,
			At: at, Who: writer, SourceEvent: graphstore.NoEvent, Asserted: false,
		}
		err := row.Scan(&tuple.FromKind, &tuple.FromID, &tuple.ToID)
		return tuple, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the prevented_by tuples at the checks: %w", err)
	}
	return retracted, nil
}

// retractGonePointers is the retraction of every pointer tuple a block the version no longer holds
// leaves behind (spec requirement r-constraint-risk): each asserted prevented_by whose
// far end is one of the blocks at addresses, a check that covered a risk (PreventionRetractions),
// and each asserted constrained_by whose near end is one of them, a requirement held to a
// constraint. A constrained_by points at a constraint, never at a block, so the one a gone block
// takes with it starts there. Each retraction is dated at, the version's time, and signed by
// writer, as a dropped pair of block_refs is.
//
// The read is the plan's own (PlanBlocks), through q in the version writer's read phase, and the
// retractions ride with the facts the pass states for the version's event (BlockIndexing.Stated),
// which the writer appends in the same write phase as the node write that states each block gone
// (graphstore.QueueCaused after Queue's graphstore.QueueNodes), so no result is read back between
// two statements of that phase. Nothing writes a pointer at those blocks between the read and the
// write phase: the pass holds the document's owner lock (store.LockOwner) from before its read,
// and a prevented_by write takes the owner lock of its check's document before it reads that
// document (api's LockReasoningOwners).
//
// It logs how many it retracts at each block, with the block's address, and answers the number to
// no reader: the risk a check covered may be one only its author may see, and a count served
// beside the block would tell another reader it is there.
func retractGonePointers(ctx context.Context, q store.Queryer, addresses []string, at time.Time, writer model.Actor) ([]graphstore.UncausedTuple, error) {
	if len(addresses) == 0 {
		return nil, nil
	}
	prevented, err := PreventionRetractions(ctx, q, `$1`, []any{addresses}, at, writer)
	if err != nil {
		return nil, err
	}
	rows, err := queryAsOwner(ctx, q, store.OwnerStatesDerivedGraph, `
		select held.from_kind, held.from_id, held.to_kind, held.to_id
		from (
			`+graphstore.CurrentTupleRead(`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id`, `t.from_kind, t.from_id, t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = '`+BlockNodeKind+`' and t.from_id = any($1) and t.kind = '`+graphstore.TupleConstrainedBy+`'
				and t.to_kind <> '`+graphstore.KindValue+`'`)+`
		) held
		where held.asserted
	`, addresses)
	if err != nil {
		return nil, err
	}
	constrained, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphstore.Tuple, error) {
		tuple := graphstore.Tuple{Kind: graphstore.LinkConstrainedBy, At: at, Who: writer, Asserted: false}
		err := row.Scan(&tuple.FromKind, &tuple.FromID, &tuple.ToKind, &tuple.ToID)
		return tuple, err
	})
	if err != nil {
		return nil, err
	}
	retracted := make([]graphstore.UncausedTuple, 0, len(prevented)+len(constrained))
	perBlock := map[string]int{}
	for _, tuple := range prevented {
		retracted = append(retracted, graphstore.UncausedTuple{Tuple: tuple, Derived: true})
		perBlock[tuple.ToID]++
	}
	for _, tuple := range constrained {
		retracted = append(retracted, graphstore.UncausedTuple{Tuple: tuple, Derived: true})
		perBlock[tuple.FromID]++
	}
	for _, block := range slices.Sorted(maps.Keys(perBlock)) {
		slog.Info("dispatch: a block the version no longer holds takes its pointers with it",
			"block", block, "retracted", perBlock[block])
	}
	return retracted, nil
}

// blockPair is one link a block holds: the block's id, the edge's kind and its target, and the
// block types it points at (nil: any). nodeKind and nodeAddress name the node the link hangs on
// where it is not the block's own: an ask block's shaped hangs on the ask's node, whose row is
// marked ('ask', <ask id>) (TypedFacts.pairs).
type blockPair struct {
	blockID     string
	kind        graphstore.LinkKind
	target      Target
	toTypes     []string
	nodeKind    string
	nodeAddress string
}

// from is the node the pair's tuple is stated out of: the node it names of its own (an ask's, for
// an ask block's shaped), and the block's own otherwise, whose address is its document's ref_key
// and its id whether or not the row names it.
func (p blockPair) from(refKey string) (kind, address string) {
	if p.nodeKind != "" && p.nodeKind != BlockNodeKind {
		return p.nodeKind, p.nodeAddress
	}
	return BlockNodeKind, blockNodeAddress(refKey, p.blockID)
}

// blockPairKey is how block_refs keys a pair: all of it but the block types it points at, which
// a surviving pair takes from the version being indexed, and the node it hangs on, which the
// insert writes and a pair that survives on another node moves (planBlockRefs).
type blockPairKey struct {
	blockID string
	kind    graphstore.LinkKind
	target  Target
}

// key is the pair as block_refs keys it.
func (p blockPair) key() blockPairKey {
	return blockPairKey{blockID: p.blockID, kind: p.kind, target: p.target}
}

// pairScope is the rows of a document's block_refs one reconcile may delete (planBlockRefs):
// those of the tuple kinds kinds held by the blocks blocks, which are sorted.
type pairScope struct {
	kinds, blocks []string
}

// reaches says the reconcile may delete pair's row: every row where there is no scope, and where
// there is one, a row of one of its kinds held by one of its blocks.
func (s *pairScope) reaches(pair blockPair) bool {
	if s == nil {
		return true
	}
	_, held := slices.BinarySearch(s.blocks, pair.blockID)
	return held && slices.Contains(s.kinds, pair.kind.String())
}

// heldTarget is a target as one block holds it.
type heldTarget struct {
	blockID string
	target  Target
}

// blockPairs is each distinct link the pointers of nodes and the mentions in located write: a
// pointer from its typed block (pointerPairs), a mention from the innermost of nodes holding its
// start. A mention no block holds, and an external URL, write none; nor does a block's mention of
// a target its own pointers account for (PlanBlocks).
func blockPairs(nodes versionNodes, located []text.Located, pointers []Pointer) []blockPair {
	pairs, pointed := pointerPairs(nodes, pointers)
	pairs = slices.Grow(pairs, len(located))

	starts := make([]int, len(located))
	for i, mention := range located {
		starts[i] = mention.Offset
	}
	holders := innermostBlocks(nodes, starts)
	mentions := make([]heldTarget, 0, len(located))
	counts := make(map[heldTarget]int, len(located))
	for i, mention := range located {
		if holders[i] < 0 {
			continue
		}
		target, ok := TargetOf(mention.Ref)
		if !ok {
			continue
		}
		held := heldTarget{blockID: nodes.id(holders[i]), target: target}
		if counts[held] == 0 {
			mentions = append(mentions, held)
		}
		counts[held]++
	}
	for _, held := range mentions {
		if counts[held] > pointed[held] {
			pairs = append(pairs, blockPair{blockID: held.blockID, kind: graphstore.LinkMentions, target: held.target})
		}
	}
	return pairs
}

// pointerPairs is each distinct link the pointers of nodes write, from its typed block, and the
// number of each block's pointer values naming each target. A pinned and an unpinned value of one
// attribute name one target, and write one pair. No attribute is named mentions (pmdoc), so no
// pointer's pair is a mention's. A pointer writes a pair only from the node uniqueBlocks keeps for
// its block id, the first holder of the id with an offset, and only when that node is the typed
// block holding it (its type is the pointer's BlockType). pmdoc.BlockPointers already lists none
// of a typed block repeating the id of a typed block before it. The type check keeps a typed
// block's pointers off a first holder of its id that is not typed (a paragraph, a heading). It is
// not what makes the two paths agree: a typed block's id reads back from the markdown as the tree
// holds it (pmdoc.TypedBlockIDAttribute), so the version write, indexing the tree, and the
// reconciliation, reading the markdown back, list the same pointers under that id and resolve it
// to the same node of the same render, and without the check both would write the same wrong edge
// from that holder. A holder with no offset (a list item, a table cell) is never a node, so a typed
// block after it is the id's node and keeps its pointers. One whose block is no node (an id past
// the bound, say) or not its own writes nothing and is charged against no mention.
func pointerPairs(nodes versionNodes, pointers []Pointer) ([]blockPair, map[heldTarget]int) {
	if len(pointers) == 0 {
		return nil, nil
	}
	type pointerKey struct {
		held heldTarget
		kind graphstore.LinkKind
	}
	written := make(map[pointerKey]struct{}, len(pointers))
	holders := make(map[string]int, len(pointers))
	for _, pointer := range pointers {
		holders[pointer.Block] = -1
	}
	for position, block := range nodes.blocks {
		if at, named := holders[block.ID]; named && at < 0 && nodes.node(position) {
			holders[block.ID] = position
		}
	}
	pairs := make([]blockPair, 0, len(pointers))
	pointed := make(map[heldTarget]int, len(pointers))
	for _, pointer := range pointers {
		if at := holders[pointer.Block]; at < 0 || nodes.blocks[at].Type != pointer.BlockType {
			continue
		}
		target, _ := TargetOf(pointer.Target)
		held := heldTarget{blockID: pointer.Block, target: target}
		pointed[held]++
		key := pointerKey{held: held, kind: pointer.Kind}
		if _, dup := written[key]; dup {
			continue
		}
		written[key] = struct{}{}
		pairs = append(pairs, blockPair{blockID: pointer.Block, kind: pointer.Kind, target: target, toTypes: pointer.Targets})
	}
	return pairs, pointed
}

// BlockLinks lists each link from a block of document fromArtifact to a block of document
// toArtifact (artifact uuids; the two may be one document), newest first, then by the source
// block's node id, then by the target's. A link counts only while both of its blocks are current
// blocks of their documents: a deleted block's links drop out, and its stored mentions bring them
// back when a version holds its id again. A link whose target no current version holds but whose
// moved_to tuples reach a block of toArtifact (graphstore.MovedTo) counts as a link to that block,
// which it names, so a citation written before its target moved still reaches it (R8); only a
// target no row holds is followed through moved_to_reach (movedTarget), so a link to a block that
// stands costs the probe alone. A mention whose target's moves end at an ask whose row names
// toArtifact - the heading of a section that cites an answered ask a person removed - counts as a
// link to that ask, which it names. A pointer's link counts only while the block it reaches has a
// type the pointer allows, tested as the arm of graph_edges that answers the row tests it
// (blockRefListed), and a pointer reaches no ask. A link either of whose ends who may not see
// drops out the same way, since that end resolves to no node.
//
// It reads no document's address and follows no document's move: it takes the two documents by
// uuid, and a document the pre-mortem conversion retired, whose address moved to a lens, keeps
// its row, its uuid, its versions and its blocks, so the links to its blocks from a third document
// read as they did before it was retired.
func BlockLinks(ctx context.Context, q store.Queryer, who model.Actor, fromArtifact, toArtifact string) ([]model.BlockLink, error) {
	rows, err := q.Query(ctx, `
		select r.kind, r.from_node, coalesce(t.node_id, k.id::text), case when t.node_id is null then '`+graphstore.KindAsk+`' else 'block' end,
		       r.created_at, r.created_version
		from block_refs r
		join document_blocks f on f.artifact_id = r.artifact_id and f.block_id = r.block_id
		cross join lateral (`+movedTarget(`r.to_id`)+`
		) target
		left join document_blocks t on t.node_id = target.node_id and t.artifact_id = $2::uuid
		left join asks k on k.id = case when target.ask_id is not null then target.ask_id::uuid end and k.block_artifact_id = $2::uuid
		where r.artifact_id = $1::uuid and r.to_kind = 'block'
		  and (t.node_id is not null and `+blockRefListed("r", "t.node_id")+` or k.id is not null and r.kind = 'mentions')
		order by r.created_at desc, r.from_node, coalesce(t.node_id, k.id::text)`, fromArtifact, toArtifact)
	if err != nil {
		return nil, fmt.Errorf("list the block links from %s to %s: %w", fromArtifact, toArtifact, err)
	}
	type linkRow struct {
		kind, from, to, toKind string
		createdAt              time.Time
		createdVersion         int
	}
	var links []linkRow
	var ends []edgeRow
	for rows.Next() {
		var link linkRow
		if err := rows.Scan(&link.kind, &link.from, &link.to, &link.toKind, &link.createdAt, &link.createdVersion); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan a block link: %w", err)
		}
		links = append(links, link)
		ends = append(ends, edgeRow{otherKind: "block", otherID: link.from}, edgeRow{otherKind: link.toKind, otherID: link.to})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the block links from %s to %s: %w", fromArtifact, toArtifact, err)
	}
	nodes, err := resolveNodes(ctx, q, who, true, allScopes, ends)
	if err != nil {
		return nil, err
	}
	result := make([]model.BlockLink, 0, len(links))
	for _, link := range links {
		from, fromFound := nodes[[2]string{"block", link.from}]
		to, toFound := nodes[[2]string{link.toKind, link.to}]
		if !fromFound || !toFound {
			// A block deleted between the two reads: its links drop out as they would have.
			continue
		}
		result = append(result, model.BlockLink{
			Kind:           link.kind,
			From:           from.GraphNode,
			To:             to.GraphNode,
			CreatedAt:      link.createdAt,
			CreatedVersion: link.createdVersion,
		})
	}
	return result, nil
}
