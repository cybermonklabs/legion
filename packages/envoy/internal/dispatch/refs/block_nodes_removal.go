package refs

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RemovedDocumentBlocks is what the removal of the document record names states of that
// document's blocks, so the store holds after it what a version holding none of the blocks would
// have left before the document went: each block node the store holds in the document in any
// state but gone (heldDocumentBlocks), stated gone, each link the store states now out of one of
// them, retracted, and each copied_from one of them states now (heldCopiedFrom), retracted. These
// are the rules a version's index states a block it no longer holds by, applied with no block
// held (goneSinceStated, blockNode, unheldLinks, planBlockNodes): the node is restated gone
// whatever state it held and keeps its visibility, its made_at, its made_by and the supertag it
// holds (heldSupertags), each link is retracted as planBlockRefs retracts the pair of a row the
// version drops, and each copied_from as planBlockNodes retracts that of a block the version
// drops. Each block's membership of the document and its placement stay as such a version
// leaves them. Every statement is dated at and made by record's writer, the person who removes
// the document, in record's project or between its parties, which are the document's own. No
// block it states gone is marked changed by a run (blockNode's changed is false): the removal is
// a person's write for no run, and names no run as having changed what it removes. A document the
// store holds no block of answers nothing.
//
// The reads run through q inside the removal's transaction, before the document's row goes, and
// under the document's owner lock, which every writer of a document's blocks takes before it
// reads them (readBlockStand), so no version states a block between these reads and the commit.
// The nodes come in block id order, for the node write before the row (graphstore.PlanUncaused
// and graphstore.QueueNodes), and the retractions for the append under the removal's event: the
// links in block id order and in the read's order within a block, then the copied_from tuples in
// block id order and in far-end order within a block. Every address the store holds is inside
// MaxBlockNodeBytes, since a block past it is no node, so none is measured here.
func RemovedDocumentBlocks(ctx context.Context, q store.Queryer, record IndexedVersion, at time.Time) ([]graphstore.Node, []graphstore.UncausedTuple, error) {
	held, err := heldDocumentBlocks(ctx, q, record.RefKey)
	if err != nil || len(held) == 0 {
		return nil, nil, err
	}
	gone := goneSinceStated(held, nil, nil)
	supertags, err := heldSupertags(ctx, q, record.RefKey, gone)
	if err != nil {
		return nil, nil, err
	}
	copies, err := heldCopiedFrom(ctx, q, record.RefKey, gone)
	if err != nil {
		return nil, nil, err
	}
	nodes := make([]graphstore.Node, 0, len(gone))
	for _, id := range gone {
		supertag, known := supertags[id]
		if !known {
			supertag = BlockSupertag
		}
		nodes = append(nodes, blockNode(blockNodeAddress(record.RefKey, id), record, at, graphstore.StateGone, supertag, false))
	}
	retracted := unheldLinks(held, record.RefKey, nil, nil, at, record.Writer)
	for _, id := range gone {
		for _, ask := range copies[id] {
			retracted = append(retracted, graphstore.UncausedTuple{Tuple: graphstore.Tuple{
				FromKind: BlockNodeKind, FromID: blockNodeAddress(record.RefKey, id), Kind: graphstore.TupleCopiedFrom,
				ToKind: graphstore.KindAsk, ToID: ask, At: at, Who: record.Writer, Asserted: false,
			}})
		}
	}
	return nodes, retracted, nil
}
