package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// An edit splices its changed blocks into the rendering the write already holds:
// the read point's for its first operation, then the preceding operation's result.
// The splice runs through
// pmdoc.Layout.AgentSplice, which writes exactly the bytes a whole render writes and answers the
// layout of the new document beside them. That one string is the version's markdown, the
// read-back's bytes and offsets, and the layout the growth weigh measures from (Layout.Measure),
// so no untouched block is rendered or parsed.
//
// A splice the layout declines renders the document whole, counted with the cause the decline
// names (pmdoc's causes, "verbatim text" among them), so a person reading an edit's log line sees
// why it paid for a whole render.

// wholeCauseNoRendering marks the whole render an operation makes where nothing vouches for a
// rendering of the state it started from: a room whose own render failed holds no layout, so
// there is nothing to splice into.
const wholeCauseNoRendering = "no rendering"

// wholeCauseRefusedContent marks the whole read a batch makes of a document holding content the
// transaction reader refuses (pmdoc.Layout.TransactionReaderRefused): the batch reads every block
// through ReadUnshared before it starts (sparseBatch.fillAll), and the splice declines with the
// same cause.
const wholeCauseRefusedContent = "refused content"

// wholeCauseAbandonReplay marks the whole render an operation makes where an abandon's replay
// dropped the rendering the write held: the read point held pending work, which that replay
// retries, so nothing vouches for a rendering of the state it rebuilt (liveWrite.abandoned).
const wholeCauseAbandonReplay = "abandon replay"

// wholeCauseIDRepair marks the whole render an operation makes where its block-id repair stamped
// an id (stampSparseAskBlockIDs): the stamp writes into the blocks of the very tree the write's
// rendering describes, and a typed block writes its id in its directive, so that rendering no
// longer describes those blocks and no splice may keep them.
const wholeCauseIDRepair = "id repair"

// spliceWritten is the rendering of after, the document an operation's batch left, spliced into
// held, the rendering the write holds of the document that batch started from, or nil and the
// cause the splice declined for. missing is the cause to answer where the write holds no
// rendering at all (liveWrite.spliceInto). repaired says the operation's block-id stamp wrote
// into the blocks held describes, where no block may be kept.
//
// sparse is the sparse document the batch ran on: the change is read from the stand-ins each
// tree of the batch shares (pmdoc.SparseRuns), so a block the batch never read is kept by
// pointer and never matched by id, and a block the splice asks for that the batch never read is
// read then (sparseBatch.spliceRead).
//
// The blocks the splice rendered are recorded by id (the recorder's `rendered`), the change's
// changed and inserted ones and the later lists AgentSplice rendered again beside them, so a path
// that renders a block it did not touch shows.
func spliceWritten(held *layoutRendering, missing string, sparse *sparseBatch, after *pmdoc.Node, repaired bool) (*renderedTree, string) {
	if held == nil || held.layout == nil {
		return nil, missing
	}
	if repaired {
		return nil, wholeCauseIDRepair
	}
	runs, _ := sparse.runs(after)
	read := sparse.spliceRead(after)
	// The batch's own copy of held's layout, where it holds the totals and the blocks the batch
	// measured (heldBatchLayout), is the one spliced, so the new rendering's layout carries the
	// new document's totals for the version this write stores (storeVersionTotals).
	layout := held.layout
	if sparse.layout.SameRendering(layout) {
		layout = sparse.layout
	}
	markdown, offsets, layout, ok, cause, again := layout.AgentSplice(held.markdown, held.offsets, runs, read)
	if !ok {
		return nil, cause
	}
	recordSplicedBlocks(after, runs, again)
	return &renderedTree{tree: after, markdown: markdown, offsets: offsets, layout: layout}, ""
}

// recordSplicedBlocks records one render for each block the splice rendered: the changed and
// inserted blocks of runs, and the blocks at again, the indexes in the new document of the later
// lists AgentSplice rendered because the change flipped their marker flag.
func recordSplicedBlocks(after *pmdoc.Node, runs []pmdoc.BlockRun, again []int) {
	work := currentBlockWork()
	if work == nil {
		return
	}
	id := func(index int) string {
		if index < 0 || index >= len(after.Children) {
			return ""
		}
		return after.Children[index].ID()
	}
	index := 0
	for _, run := range runs {
		switch run.Edit {
		case pmdoc.BlockDeleted:
		case pmdoc.BlockKept:
			index += run.Blocks
		default:
			for range run.Blocks {
				work.renderedBlock(id(index), "")
				index++
			}
		}
	}
	for _, at := range again {
		work.renderedBlock(id(at), "")
	}
}
