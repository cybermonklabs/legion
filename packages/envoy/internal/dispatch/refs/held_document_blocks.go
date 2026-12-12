package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// blockParentDifference is one block whose part_of in the store is not what the render gives:
// where the block sits in the arrays the read was handed, the far ends the store still asserts
// and the render does not give, and whether the render's own parent is among the far ends it
// asserts. A block the store already places where the render does answers no difference at all.
type blockParentDifference struct {
	block   int
	retract []blockFarEnd
	holds   bool
}

// heldBlockParentDifferences is each block of a document whose parent in the store is not the
// one the render gives, read the way the store reads a current relation - the newest tuple per
// far end, kept while it asserts (graphstore.CurrentTupleRead) - but in one statement for every
// block of the document rather than one per block, which on a document of thousands of blocks
// would be thousands of round trips. The lateral is keyed on the block's address and part_of: it
// reads through graph_tuples_current under a custom plan, where the bound kind proves that
// index's predicate, and through graph_tuples_as_of_out under a generic plan, which sees no kind.
//
// blockIDs are the blocks that are nodes of the store, in document order, and parentIDs the
// block each of them sits in, nil for a block the document itself holds. The statement builds
// both addresses from refKey, as the insert of document_blocks does, so the caller hands over
// one ref_key and not one address per block. askIDs, nil or as long as blockIDs, names the ask
// whose node a reading in an answered ask takes for its parent in place of the block holding it
// (planBlockParents' askParents), nil for every other block.
//
// The comparison is the statement's: a block answers a row only where the store asserts a far
// end the render does not give, or asserts none the render does, so an edit that moved nothing
// reads back no row and a document of thousands of blocks costs its probe and nothing more. The
// having clause is that rule, and the two array_aggs carry the far ends the pass retracts.
func heldBlockParentDifferences(
	ctx context.Context,
	q store.Queryer,
	refKey string,
	blockIDs []string,
	parentIDs []*string,
	askIDs []*string,
) ([]blockParentDifference, error) {
	rows, err := q.Query(ctx, `
		select block.ordinality,
		       array_agg(current.to_kind) filter (where not current.wanted),
		       array_agg(current.to_id) filter (where not current.wanted),
		       coalesce(bool_or(current.wanted), false)
		from (
			select b.ordinality, b.parent, b.ask, $7 || '#' || b.id as address,
			       case when b.ask is not null then b.ask
			            when b.parent is null then $7 else $7 || '#' || b.parent end as parent_address
			from unnest($1::text[], $2::text[], $8::text[]) with ordinality as b (id, parent, ask)
			offset 0
		) block
		left join lateral (
			select held.to_kind, held.to_id,
			       held.to_kind = case when block.ask is not null then $9 when block.parent is null then $6 else $3 end
			       and held.to_id = block.parent_address
			         as wanted
			from (
				`+graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.asserted`,
		`t.from_kind = $3 and t.from_id = block.address and t.kind = $4
				  and t.to_kind <> $5`)+`
			) held
			where held.asserted
		) current on true
		group by block.ordinality
		having not coalesce(bool_or(current.wanted), false)
		    or count(*) filter (where not current.wanted) > 0
		order by block.ordinality
	`, blockIDs, parentIDs, BlockNodeKind, graphstore.TuplePartOf, graphstore.KindValue, "artifact", refKey, askIDs, graphstore.KindAsk)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var differences []blockParentDifference
	for rows.Next() {
		var ordinality int64
		var kinds, ids []string
		var holds bool
		if err := rows.Scan(&ordinality, &kinds, &ids, &holds); err != nil {
			return nil, err
		}
		difference := blockParentDifference{block: int(ordinality) - 1, holds: holds}
		for index, kind := range kinds {
			difference.retract = append(difference.retract, blockFarEnd{kind: kind, id: ids[index]})
		}
		differences = append(differences, difference)
	}
	return differences, rows.Err()
}

// heldLinkKinds is the kinds a pair of a version writes into block_refs, the kinds whose links
// the release before this one drops by deleting their rows: a mention and a pointer of each
// `block[]` attribute the store's type nodes declare, which BlockRefKinds reads by a statement of
// its own in the caller's transaction, and a decision's ties, its decided_by, from_ask and shaped
// (typedKinds, TypedFacts.pairs). It is the census's own reading of the tuples a block_refs row
// states (graphcensus's blockRefKinds and tieKinds). A tuple of any other kind out of a block is
// no link of the version's: a requirement's constrained_by (graphstore.TupleConstrainedBy, the
// pointer route's), a changed_by_run a write made for a run appended
// (graphstore.TupleChangedByRun), a decision's kept_by (the Keep's), a reading's authored_by
// (PlanDecisionNodes) and an ask block copy's copied_from (docs' claimCopies). No block_refs row
// projects any of them, so no pair of a version writes them and the reconcile of the links
// retracts none of them (unheldLinks). A copy's copied_from is retracted where its block goes
// instead, by the pass that states the block gone (heldCopiedFrom), or, where the version's write
// deferred that pass, by a settlement's claim if one reads the block's row first.
func heldLinkKinds(ctx context.Context, q store.Queryer) ([]string, error) {
	blockRefKinds, err := BlockRefKinds(ctx, q)
	if err != nil {
		return nil, err
	}
	return append(blockRefKinds, typedKinds...), nil
}

// heldCopiedFrom is, for each of ids, blocks of the document refKey names that a version no longer
// holds, the asks its node states it was copied from now (graphstore.TupleCopiedFrom, read the way
// the store reads a current relation, graphstore.CurrentTupleRead), by block id, in far-end order.
// A block whose node states none, or that is no node of the store, is absent. The index pass reads
// it for the blocks it states gone (planBlockNodes), so a version indexed in its own write - an
// agent's edit, an upload, a settlement's version - ends the relation of a copy it drops in that
// write and under the same event: no later write reads that block's row, which the drop deletes,
// to end it then. A version whose write defers its block index (docs' indexDeferredVersion, which
// runs PlanDecisionNodes and no index pass) leaves the row and the relation standing, and the
// first settlement to read the row, whose claim retracts the relation (docs' claimCopies), or the
// block-index reconciliation's index pass ends it. One probe a block, through
// graph_tuples_current, whose predicate the kind written into the text proves.
func heldCopiedFrom(ctx context.Context, q store.Queryer, refKey string, ids []string) (map[string][]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select gone.id, copied.to_id
		from (
			select g.id, $1 || '#' || g.id as address from unnest($2::text[]) as g (id)
			offset 0
		) gone
		cross join lateral (`+graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_id, t.asserted`,
		`t.from_kind = '`+BlockNodeKind+`' and t.from_id = gone.address
			  and t.kind = '`+graphstore.TupleCopiedFrom+`' and t.to_kind = '`+graphstore.KindAsk+`'`)+`
		) copied
		where copied.asserted
		order by gone.id, copied.to_id
	`, refKey, ids)
	if err != nil {
		return nil, fmt.Errorf("read the copies the blocks of %s a version drops hold: %w", refKey, err)
	}
	defer rows.Close()
	held := map[string][]string{}
	for rows.Next() {
		var id, ask string
		if err := rows.Scan(&id, &ask); err != nil {
			return nil, fmt.Errorf("scan a copy a block of %s a version drops holds: %w", refKey, err)
		}
		held[id] = append(held[id], ask)
	}
	return held, rows.Err()
}

// heldDocumentBlocks is the blocks the store still places in the document refKey names, by block
// id: each block node that states itself a member of the document (an in_document tuple into the
// document's artifact address) and that the store holds present, at any state but gone. One whose
// address does not start with the document's ref_key is no block the pass addresses and is left
// out. Their links are no part of this read: the owner write reads and retracts them
// (unheldLinks), those whose far end the request role does not see included.
//
// The state read is every state but gone, not live alone: a write marks a block proposed,
// settled or overtaken, and the index pass keeps such a state unless the pass itself makes the
// block gone (blockNode). A block in one of those states that another release's version dropped
// is as gone as a live one, and a read of the live blocks alone would leave it standing in that
// state for ever, with nothing projecting it.
//
// It is the store's own side of the document, and IndexBlocks reads it only where that side is
// stale (blockStand.stale): another release indexed the document after the store last stated its
// blocks, and that release deleted the rows of the blocks and the links its version dropped and
// retracted nothing, so no row is left to say what the store still holds. The pass's input stays
// the version's render: this read is what the store would otherwise go on asserting against it,
// as heldBlockParentDifferences is for the parents. The members come through
// graph_tuples_as_of_in in one probe.
//
// Each member probes its own node through graph_nodes' primary key, in a subquery behind an
// offset 0 the planner cannot flatten. Joined plainly, the planner took `kind = 'block'` alone
// for the index's condition wherever the table's statistics counted few blocks, and read every
// block node again for each member, its id left to a join filter: on a document of 1,000 blocks
// that removed 499,500 rows, and a document of 150,000 blocks is the read this pass makes
// (TestTheHeldDocumentReadProbesEachMembersNodeOnce).
func heldDocumentBlocks(ctx context.Context, q store.Queryer, refKey string) ([]string, error) {
	rows, err := q.Query(ctx, `
		select member.id
		from (
			select distinct t.from_id as id from graph_tuples t
			where t.to_kind = 'artifact' and t.to_id = $1
			  and t.kind = '`+TupleInDocument+`' and t.from_kind = '`+BlockNodeKind+`'
		) member
		cross join lateral (
			select n.state from graph_nodes n
			where n.kind = '`+BlockNodeKind+`' and n.id = member.id
			offset 0
		) node
		where node.state <> '`+graphstore.StateGone+`'
		order by member.id
	`, refKey)
	if err != nil {
		return nil, fmt.Errorf("read what the store states of the blocks of %s: %w", refKey, err)
	}
	defer rows.Close()
	prefix := refKey + "#"
	var held []string
	for rows.Next() {
		var address string
		if err := rows.Scan(&address); err != nil {
			return nil, fmt.Errorf("scan what the store states of a block of %s: %w", refKey, err)
		}
		if id, ours := strings.CutPrefix(address, prefix); ours {
			held = append(held, id)
		}
	}
	return held, rows.Err()
}

// goneSinceStated is, in id order, each block the store holds present in the document (held) that
// the version holds no node of (nodes, its unique blocks) and that the rows did not hold either
// (deleted, the blocks of the rows the version dropped, which IndexBlocks states gone itself): a
// block another release's version dropped after the store last stated the document. That release
// deleted the block's row and stated nothing, so its node stands, and it is gone exactly as a
// block the rows dropped is, by the version that does not hold it.
func goneSinceStated(held []string, nodes []model.ArtifactBlock, deleted []string) []string {
	if len(held) == 0 {
		return nil
	}
	holds := make(map[string]struct{}, len(nodes)+len(deleted))
	for _, block := range nodes {
		holds[block.ID] = struct{}{}
	}
	for _, id := range deleted {
		holds[id] = struct{}{}
	}
	var gone []string
	for _, id := range held {
		if _, kept := holds[id]; !kept {
			gone = append(gone, id)
		}
	}
	slices.Sort(gone)
	return gone
}

// unheldLinks retracts the links of the blocks held, of the kinds a version's pairs write (kinds,
// heldLinkKinds), that no pair of the version keeps, inside the owner write rather than a
// viewer-bound read. Nothing of a hidden far end comes back to the request. Membership,
// placement, authored_by and copied_from are not block_refs projections, and neither is any other
// tuple another writer states out of a block (heldLinkKinds), which the retraction leaves standing.
func unheldLinks(held, kinds []string, refKey string, pairs []blockPair, stated []graphstore.UncausedTuple, at time.Time, writer model.Actor) *graphstore.UnheldLinks {
	if len(held) == 0 {
		return nil
	}
	blocks := slices.Sorted(slices.Values(held))
	addresses := make([]string, len(blocks))
	for index, id := range blocks {
		addresses[index] = blockNodeAddress(refKey, id)
	}
	kept := make([]graphstore.Tuple, 0, len(pairs)+len(stated))
	for _, pair := range pairs {
		fromKind, address := pair.from(refKey)
		kept = append(kept, graphstore.Tuple{FromKind: fromKind, FromID: address, Kind: pair.kind, ToKind: pair.target.Kind, ToID: pair.target.ID})
	}
	prefix := refKey + "#"
	for _, tuple := range stated {
		if strings.HasPrefix(tuple.FromID, prefix) && !tuple.Asserted {
			kept = append(kept, tuple.Tuple)
		}
	}
	return &graphstore.UnheldLinks{
		FromKind: BlockNodeKind, FromIDs: addresses, Kinds: kinds,
		Except: []string{TupleInDocument, graphstore.TuplePartOf, graphstore.TupleAuthoredBy, graphstore.TupleCopiedFrom},
		Kept:   kept, At: at, Who: writer,
	}
}
