package docs

import (
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The write's rendering by splice (dispatch://INFRA-7453, section 6, the `writtenRendering` row,
// P7). An agent edit used to render the whole document for every operation: once to weigh what it
// left, once more for the read-back it answers with. The head renders the blocks the batch
// changed into the rendering the write already holds - the read point's for its first operation,
// and the one the operation before it left for each later one - through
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
// there is nothing to splice into (the plan's P2, "Where the rendering state holds no layout at
// all").
const wholeCauseNoRendering = "no rendering"

// wholeCauseIDRepair marks the whole render an operation makes where its block-id repair stamped
// an id (stampAskBlockIDs): the stamp writes into the blocks of the very tree the write's
// rendering describes, and a typed block writes its id in its directive, so that rendering no
// longer describes those blocks and no splice may keep them.
const wholeCauseIDRepair = "id repair"

// wholeCauseUnreadableChange marks the whole render an operation makes where what its batch left
// is no change of top-level blocks the runs can describe (blockRuns): a block of either tree
// carrying no id, or one id carried by two of them.
const wholeCauseUnreadableChange = "the change names no blocks"

// blockRuns is the change from before's top-level blocks to after's, in document order
// (pmdoc.BlockRun), and false where after is no change of before that runs describe.
//
// The two sides are matched by block id, which every block of both carries by the time a batch
// has run (stampAskBlockIDs before it, pmdoc.EnsureBlockIDs after it): a block whose id stands in
// both is that same block, kept where the two trees share its node - an operation copies the path
// to its change and shares every other block (the plan's P5) - and changed otherwise; an id only
// after holds is an insertion and one only before holds a deletion. A block that moved is a
// deletion and an insertion, as pmdoc.BlockRun has it, so the runs take each old block once and
// in order.
func blockRuns(before, after *pmdoc.Node) ([]pmdoc.BlockRun, bool) {
	if before == nil || after == nil {
		return nil, false
	}
	old := before.Children
	at := make(map[string]int, len(old))
	for index, block := range old {
		id, _ := block.Attrs[pmdoc.BlockIDAttr].(string)
		if id == "" {
			return nil, false
		}
		if _, repeated := at[id]; repeated {
			return nil, false
		}
		at[id] = index
	}
	var runs []pmdoc.BlockRun
	taken := 0
	deleteThrough := func(end int) {
		if end > taken {
			runs = pmdoc.AppendBlockRun(runs, pmdoc.BlockDeleted, end-taken)
			taken = end
		}
	}
	for _, block := range after.Children {
		id, _ := block.Attrs[pmdoc.BlockIDAttr].(string)
		index, held := at[id]
		if id == "" || !held || index < taken {
			runs = pmdoc.AppendBlockRun(runs, pmdoc.BlockInserted, 1)
			continue
		}
		deleteThrough(index)
		taken = index + 1
		edit := pmdoc.BlockChanged
		if old[index] == block {
			edit = pmdoc.BlockKept
		}
		runs = pmdoc.AppendBlockRun(runs, edit, 1)
	}
	deleteThrough(len(old))
	return runs, true
}

// spliceWritten is the rendering of after, the document an operation's batch left, spliced into
// held, the rendering the write holds of the document that batch started from, or nil and the
// cause the splice declined for. repaired says the operation's block-id stamp wrote into the
// blocks held describes, where no block may be kept.
//
// The blocks the splice rendered are recorded by id (the recorder's `rendered`), the change's
// changed and inserted ones and the later lists AgentSplice rendered again beside them, so a path
// that renders a block it did not touch shows.
func spliceWritten(held *layoutRendering, before, after *pmdoc.Node, repaired bool) (*renderedTree, string) {
	if held == nil || held.layout == nil {
		return nil, wholeCauseNoRendering
	}
	if repaired {
		return nil, wholeCauseIDRepair
	}
	runs, ok := blockRuns(before, after)
	if !ok {
		return nil, wholeCauseUnreadableChange
	}
	read := func(index int) (*pmdoc.Node, error) {
		if index < 0 || index >= len(after.Children) {
			return nil, pmdoc.ErrSchema
		}
		return after.Children[index], nil
	}
	markdown, offsets, layout, ok, cause, again := held.layout.AgentSplice(held.markdown, held.offsets, runs, read)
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
		name, _ := after.Children[index].Attrs[pmdoc.BlockIDAttr].(string)
		return name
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
