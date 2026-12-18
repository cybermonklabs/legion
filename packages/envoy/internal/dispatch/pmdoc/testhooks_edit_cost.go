package pmdoc

import (
	"bytes"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// BlockPrimitivesForTest answers the edit-cost probe: the value whose exported methods
// are the per-block primitives an agent edit runs in place of the whole-document computations,
// which the package's tests reach by reflection alone. The contract those methods answer, and the
// name of each, is the doc comment of blockPrimitives in edit_cost_probe_test.go.
// A missing method means the probe provides no primitive of that name, so the same test file
// can also run in the edit-cost Job's comparison checkout.
//
// It is a method of *Layout, called on a zero one, and reads nothing of that layout.
func (*Layout) BlockPrimitivesForTest() any {
	return editCostPrimitives{}
}

// editCostPrimitives exposes the probe's methods using types shared with the comparison checkout.
type editCostPrimitives struct{}

// VerbatimTextCause flags a block holding text the renderer writes as it stands.
func (editCostPrimitives) VerbatimTextCause(block *Node, first bool) string {
	return VerbatimTextCause(block, first)
}

// NarrowedVerbatimBlocks applies the contained-verbatim rule (verbatim_contained.go):
// the top-level blocks of tree the narrowed flag marks, and whether the blocks' parses define
// two footnote labels the parser reads as one.
func (editCostPrimitives) NarrowedVerbatimBlocks(tree *Node) ([]int, bool, error) {
	return NarrowedVerbatimBlocks(tree)
}

// ParseTouchedBlocks parses touched blocks from the rendering layout was recorded with.
func (editCostPrimitives) ParseTouchedBlocks(markdown string, layout *Layout, touched []int) ([]*Node, error) {
	return layout.ParseBlocks(markdown, touched)
}

// ParseRenderingFragment parses one block's bytes, front matter recognised only where
// frontMatter says.
func (editCostPrimitives) ParseRenderingFragment(markdown string, frontMatter bool) (*Node, error) {
	return ParseRenderingFragment(markdown, frontMatter)
}

// AgreeWithReadBack applies the layout's read-back agreement over the blocks first to last.
func (editCostPrimitives) AgreeWithReadBack(before *Node, layout *Layout, doc *Node, first, last int, halves bool) *Node {
	return layout.AgreeWithReadBack(before, doc, first, last, halves)
}

// StaleSpreads reads stale spreads from the blocks of before through its layout.
func (editCostPrimitives) StaleSpreads(before *Node, layout *Layout) (map[string]bool, bool) {
	return layout.StaleSpreads(before)
}

// PathCopySplice is Splice, which copies the path to its change.
func (editCostPrimitives) PathCopySplice(doc ValidDocument, r Range, with *Node) (*Node, error) {
	return doc.Splice(r, with)
}

// PathCopyDeleteBlock is ValidDocument.DeleteBlock.
func (editCostPrimitives) PathCopyDeleteBlock(doc ValidDocument, id string) (*Node, error) {
	return doc.DeleteBlock(id)
}

// PathCopyDeleteTextblock is ValidDocument.DeleteTextblock.
func (editCostPrimitives) PathCopyDeleteTextblock(doc ValidDocument, r Range) (*Node, bool, error) {
	return doc.DeleteTextblock(r)
}

// PathCopyInsertTableRows is ValidDocument.InsertTableRows, on a budget of its own.
func (editCostPrimitives) PathCopyInsertTableRows(doc ValidDocument, target Range, markdown string, after bool) (*Node, bool, error) {
	return doc.InsertTableRows(target, markdown, after, NewWriteBudget())
}

// PathCopyDeleteTableRow is ValidDocument.DeleteTableRow.
func (editCostPrimitives) PathCopyDeleteTableRow(doc ValidDocument, id string, index int) (*Node, error) {
	return doc.DeleteTableRow(id, index)
}

// PathCopyDeleteTableColumn is ValidDocument.DeleteTableColumn.
func (editCostPrimitives) PathCopyDeleteTableColumn(doc ValidDocument, id string, index int) (*Node, error) {
	return doc.DeleteTableColumn(id, index)
}

// PathCopyMoveBlock is ValidDocument.MoveBlock.
func (editCostPrimitives) PathCopyMoveBlock(doc ValidDocument, id string, target Range, after bool) (*Node, error) {
	return doc.MoveBlock(id, target, after)
}

// PathCopyRetypeBlock is RetypeBlock.
func (editCostPrimitives) PathCopyRetypeBlock(doc ValidDocument, id, typeName string, attributes map[string]any) (*Node, error) {
	return RetypeBlock(doc.Node(), id, typeName, attributes)
}

// AgentSplice exposes Layout.AgentSplice: the rendering of the new document, the
// cause of a decline and the blocks it rendered beyond the change's own.
func (editCostPrimitives) AgentSplice(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int) {
	return layout.AgentSplice(markdown, offsets, runs, read)
}

// LayoutSince is the document's since from the layout's per-block values.
func (editCostPrimitives) LayoutSince(doc *Node, layout *Layout) int {
	return layout.Since(doc)
}

// BlockMentions is the union of each top-level block's mention candidates, located and resolved
// by a scan of that block alone: mentions.Mentions of the whole markdown.
func (editCostPrimitives) BlockMentions(markdown string, layout *Layout, origins text.Origins, resolver mentions.Resolver) ([]text.Located, error) {
	return layout.Mentions(markdown, origins, resolver)
}

// BlockQuestionBlocks is the question blocks the document's top-level blocks declare, which the
// measure of each of them read: QuestionBlocks of the whole markdown. layout's records must be
// measured (MeasureBlocks), which the probe's renders do.
func (editCostPrimitives) BlockQuestionBlocks(_ string, layout *Layout) []QuestionBlock {
	return measuredAnswer(layout.QuestionBlocks())
}

// BlockMentionsIn is the index's scan of the top-level blocks first to last, and of each block
// after them the scan no longer stands at the recorded state of, with the last block it read.
func (editCostPrimitives) BlockMentionsIn(markdown string, layout *Layout, first, last int, origins text.Origins, resolver mentions.Resolver) ([]text.Located, int, error) {
	return layout.MentionsIn(markdown, first, last, origins, resolver)
}

// BlockQuestionBlocksIn is the question blocks those same blocks declare, with the last block
// read.
func (editCostPrimitives) BlockQuestionBlocksIn(markdown string, layout *Layout, first, last int) ([]QuestionBlock, int) {
	return layout.QuestionBlocksIn(markdown, first, last)
}

// TasksRecorded is the task items the layout's blocks hold and whether it records them all.
func (editCostPrimitives) TasksRecorded(layout *Layout) (TaskProgress, bool) {
	return layout.TasksRecorded()
}

// BlockPointersOf is the pointers of one typed block, read off its id, type and attributes.
func (editCostPrimitives) BlockPointersOf(id, blockType string, attrs Attrs) []BlockPointer {
	return BlockPointersOf(id, blockType, attrs)
}

// AskAttributeBlocks is the top-level blocks the layout says hold an ask block carrying one of
// names, and whether it can say.
func (editCostPrimitives) AskAttributeBlocks(layout *Layout, names []string) ([]int, bool) {
	return layout.AskAttributeBlocks(names)
}

// MarkedCheckBlocks is the top-level blocks holding a check block that carries a mark, and
// MarkedCheckIDs the ids of those checks in one of them. layout's records must be measured.
func (editCostPrimitives) MarkedCheckBlocks(layout *Layout) []int {
	return measuredAnswer(layout.MarkedCheckBlocks())
}

func (editCostPrimitives) MarkedCheckIDs(layout *Layout, index int) []string {
	return measuredAnswer(layout.MarkedCheckIDs(index))
}

// MeasureBlocks is Layout.MeasureBlocks: the probe's renders measure each layout's records, which
// every other primitive reads, once each, from the document they rendered.
func (editCostPrimitives) MeasureBlocks(markdown string, layout *Layout, read func(index int) (*Node, error)) error {
	return layout.MeasureBlocks(markdown, read)
}

// measuredAnswer is a layout reader's answer, which the probe asks only of a layout whose records
// are measured: a reader that cannot say fails the probe rather than answer none.
func measuredAnswer[T any](answer T, ok bool) T {
	if !ok {
		panic("pmdoc: the edit-cost probe read a layout whose records are not measured")
	}
	return answer
}

// SpliceSum is the SHA-256 of the markdown the agent edit's splice answers, taken over the
// splice's own bytes.
func (editCostPrimitives) SpliceSum(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) ([32]byte, bool, string) {
	return layout.SpliceSum(markdown, offsets, runs, read)
}

// SparseStandIn is the sparse document's stand-in for the live document's top-level block index,
// size positions long, and SparseFill gives one the block a read of the live document gave.
func (editCostPrimitives) SparseStandIn(index, size int) *Node {
	return StandIn(index, size)
}

// SparseFill fills a stand-in in place with the block it stands for.
func (editCostPrimitives) SparseFill(standIn, block *Node) error {
	return standIn.Fill(block)
}

// SparseLiveIndex is the live block a node of a sparse document stands for, and whether it
// stands for one, with whether it is still unfilled.
func (editCostPrimitives) SparseLiveIndex(node *Node) (int, bool, bool) {
	index, ok := node.LiveIndex()
	return index, ok, node.Unfilled()
}

// SparseRuns is the change from the live document of liveBlocks blocks to the sparse document
// doc, as the runs and blocks every per-block primitive takes.
func (editCostPrimitives) SparseRuns(doc *Node, liveBlocks int) ([]BlockRun, []*Node) {
	return SparseRuns(doc, liveBlocks)
}

// ReadBackPadding is the two padding counts for each top-level block, as the layout keeps them.
func (editCostPrimitives) ReadBackPadding(doc *Node, layout *Layout) ([]int, []int) {
	return layout.readBackPadding()
}

// LayoutMeasure measures the document from its layout's blocks.
func (editCostPrimitives) LayoutMeasure(markdown string, layout *Layout) (int, int, int, DocumentSize) {
	return layout.Measure(markdown)
}

// ReadsBack is the read-back verdict of the write, from its blocks.
func (editCostPrimitives) ReadsBack(before *Node, layout *Layout, after *Node, runs []BlockRun) bool {
	return layout.ReadsBack(before, after, runs)
}

// MisreadVerdict is the write's refusal, from the touched blocks.
func (editCostPrimitives) MisreadVerdict(before *Node, layout *Layout, after *Node, runs []BlockRun) error {
	return layout.RefuseMisreadWrite(before, after, runs)
}

// WholeWork runs run and answers how many times it entered RefuseMisreadWrite's whole check and
// how many whole documents it rendered (observeWholeReadBack, observeWholeRender).
func (editCostPrimitives) WholeWork(run func()) (int, int) {
	count := measureWholeWork(run)
	return count.checks, count.renders
}

func measureWholeWork(run func()) wholeWork {
	count := &wholeWork{}
	id := goroutineID()
	prev, had := wholeWorkCounts.Load(id)
	wholeWorkCounts.Store(id, count)
	wholeWorkScopes.Add(1)
	defer func() {
		wholeWorkScopes.Add(-1)
		if had {
			wholeWorkCounts.Store(id, prev)
		} else {
			wholeWorkCounts.Delete(id)
		}
	}()
	run()
	return *count
}

// wholeWork is the work one measurement call counts on its own goroutine: RefuseMisreadWrite's
// whole checks and the whole documents rendered.
type wholeWork struct{ checks, renders int }

// wholeWorkScopes is how many WholeWork calls are running. While none
// is - every process but a test that counts, and every goroutine of a test process while it is
// not counting - the observers below read one atomic counter and return.
var wholeWorkScopes atomic.Int64

// wholeWorkCounts is the counts of each running WholeWork call, under
// the id of the goroutine running it: a test counts the work of its own goroutine alone, so it
// counts none of what the tests beside it do (every one of them runs in parallel).
var wholeWorkCounts sync.Map

// observeWholeRender records a render of a whole document (renderDocument), which a render of
// one block alone is not (renderBlockAlone).
func observeWholeRender() {
	if count := countingWholeWork(); count != nil {
		count.renders++
	}
}

// observeWholeReadBack records an entry into RefuseMisreadWrite's whole check, the read-back of
// the whole document before a write and the whole document after it.
func observeWholeReadBack() {
	if count := countingWholeWork(); count != nil {
		count.checks++
	}
}

// countingWholeWork is the counts of the WholeWork call running on this goroutine, or nil.
func countingWholeWork() *wholeWork {
	if wholeWorkScopes.Load() == 0 {
		return nil
	}
	count, ok := wholeWorkCounts.Load(goroutineID())
	if !ok {
		return nil
	}
	return count.(*wholeWork)
}

// goroutineID is the id of the calling goroutine, read from the header of its own stack
// ("goroutine 18 [running]:"), which is the one thing that tells one goroutine from another in
// Go. WholeWork counts the work of the goroutine that calls it, so that a test counting it runs
// beside the package's other tests; nothing else here reads it.
func goroutineID() uint64 {
	var buffer [64]byte
	header := buffer[:runtime.Stack(buffer[:], false)]
	fields := bytes.Fields(header)
	if len(fields) < 2 {
		return 0
	}
	id, err := strconv.ParseUint(string(fields[1]), 10, 64)
	if err != nil {
		return 0
	}
	return id
}
