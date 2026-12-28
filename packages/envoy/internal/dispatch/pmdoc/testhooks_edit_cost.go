package pmdoc

import (
	"bytes"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// BlockPrimitivesForTest answers the edit-cost probe: the value whose exported methods
// are the per-block primitives an agent edit runs in place of the whole-document computations,
// which the package's tests reach by reflection alone. The contract those methods answer, and the
// name of each, is the doc comment of blockPrimitives in edit_cost_probe_test.go.
// The comparison checkout holds no BlockPrimitivesForTest, which leaves its tests to the whole
// computations; a probe that lacks a method a test reads fails that test.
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

// StreamedToken is the document token of the tree fragment holds, with its top-level block
// touched[i] replaced by blocks[i].
func (editCostPrimitives) StreamedToken(doc *crdt.Doc, fragment *crdt.YXmlFragment, touched []int, blocks []*Node) (string, error) {
	var token string
	var err error
	doc.Transact(func(txn *crdt.Transaction) {
		token, err = StreamDocumentToken(txn, fragment, touched, blocks)
	})
	return token, err
}

// StreamedBlockToken is the block precondition token: the span of the last node in pre-order
// whose block id is id.
func (editCostPrimitives) StreamedBlockToken(doc *crdt.Doc, fragment *crdt.YXmlFragment, id string) (string, bool, error) {
	var token string
	var found bool
	var err error
	doc.Transact(func(txn *crdt.Transaction) {
		token, found, err = StreamBlockToken(txn, fragment, id)
	})
	return token, found, err
}

// ReadBlockInTransaction reads the top-level block at index, with the flag saying
// whether ReadInTransaction would refuse it.
func (editCostPrimitives) ReadBlockInTransaction(doc *crdt.Doc, fragment *crdt.YXmlFragment, index int) (*Node, bool, error) {
	children := fragment.Children()
	if index < 0 || index >= len(children) {
		return nil, false, fmt.Errorf("block %d of %d", index, len(children))
	}
	element, ok := children[index].(*crdt.YXmlElement)
	if !ok {
		return nil, false, fmt.Errorf("top-level child %d is %T", index, children[index])
	}
	var block *Node
	var refused bool
	var err error
	doc.Transact(func(txn *crdt.Transaction) {
		block, refused, err = ReadBlockInTransaction(txn, element)
	})
	return block, refused, err
}

// BlockIndex is the block-id locator: the top-level index of the first holder of id in document
// order, or with last the last holder in pre-order. The whole-tree answer it is compared with has
// no refusal, and a refused walk answers no holder, as that answer does for a document it cannot read.
func (editCostPrimitives) BlockIndex(doc *crdt.Doc, fragment *crdt.YXmlFragment, id string, last bool) (int, bool) {
	var index int
	var found bool
	var err error
	doc.Transact(func(txn *crdt.Transaction) {
		index, found, err = NewLiveFinder(txn, fragment).BlockIndex(id, last)
	})
	return index, found && err == nil
}

// RangeBlocks maps a located range to the top-level blocks it spans, which the edit
// reads: the indexes of the blocks holding target's two ends.
func (editCostPrimitives) RangeBlocks(doc *crdt.Doc, fragment *crdt.YXmlFragment, target Range) (first, last int, err error) {
	doc.Transact(func(txn *crdt.Transaction) {
		first, last, err = NewLiveFinder(txn, fragment).BlockIndexes(target)
	})
	return first, last, err
}

// BlockBounds is the ProseMirror range of every top-level block, in document order, which an
// edit's sparse document stands its untouched blocks in.
func (editCostPrimitives) BlockBounds(doc *crdt.Doc, fragment *crdt.YXmlFragment, dst []Range) (bounds []Range, err error) {
	doc.Transact(func(txn *crdt.Transaction) {
		bounds, err = NewLiveFinder(txn, fragment).BlockBounds(dst)
	})
	return bounds, err
}

func (editCostPrimitives) FindQuote(doc *crdt.Doc, fragment *crdt.YXmlFragment, quote string, occurrence, near *int) (Range, error) {
	var found Range
	var err error
	doc.Transact(func(txn *crdt.Transaction) {
		found, err = NewLiveFinder(txn, fragment).Quote(quote, occurrence, near)
	})
	return found, err
}

// FindQuoteBare locates a quote for a caller that tries another locator after a miss: the
// range Quote answers, and a miss that names no nearest block.
func (editCostPrimitives) FindQuoteBare(doc *crdt.Doc, fragment *crdt.YXmlFragment, quote string, occurrence, near *int) (Range, error) {
	var found Range
	var err error
	doc.Transact(func(txn *crdt.Transaction) {
		found, err = NewLiveFinder(txn, fragment).QuoteBare(quote, occurrence, near)
	})
	return found, err
}

// FindListItem is the list-item selector, which the edit route asks after a quote missed.
func (editCostPrimitives) FindListItem(doc *crdt.Doc, fragment *crdt.YXmlFragment, quote string, occurrence *int) (Range, error) {
	var found Range
	var err error
	doc.Transact(func(txn *crdt.Transaction) {
		found, _, err = NewLiveFinder(txn, fragment).FindListItem(quote, occurrence)
	})
	return found, err
}

// FindHeading is the `heading:Title` anchor locator.
func (editCostPrimitives) FindHeading(doc *crdt.Doc, fragment *crdt.YXmlFragment, title string, occurrence *int) (Range, error) {
	var found Range
	var err error
	doc.Transact(func(txn *crdt.Transaction) {
		found, err = NewLiveFinder(txn, fragment).Heading(title, occurrence)
	})
	return found, err
}

// SubstitutedBlockIndex locates a block id over the document a change makes
// (NewSubstitutedFinder): the blocks the change touched as it left them, every other block
// streamed from the live document. A refused walk answers no holder, as BlockIndex does.
func (editCostPrimitives) SubstitutedBlockIndex(doc *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, id string, last bool) (int, bool) {
	var index int
	var found bool
	var err error
	doc.Transact(func(txn *crdt.Transaction) {
		index, found, err = NewSubstitutedFinder(txn, fragment, runs, blocks).BlockIndex(id, last)
	})
	return index, found && err == nil
}

// SubstitutedRangeBlocks maps a located range to the top-level blocks it spans over
// the document a change makes.
func (editCostPrimitives) SubstitutedRangeBlocks(doc *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, target Range) (first, last int, err error) {
	doc.Transact(func(txn *crdt.Transaction) {
		first, last, err = NewSubstitutedFinder(txn, fragment, runs, blocks).BlockIndexes(target)
	})
	return first, last, err
}

// SubstitutedBlockBounds is the ProseMirror range of every top-level block over the document a
// change makes.
func (editCostPrimitives) SubstitutedBlockBounds(doc *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, dst []Range) (bounds []Range, err error) {
	doc.Transact(func(txn *crdt.Transaction) {
		bounds, err = NewSubstitutedFinder(txn, fragment, runs, blocks).BlockBounds(dst)
	})
	return bounds, err
}

// SubstitutedQuote locates a quote over the document a change makes.
func (editCostPrimitives) SubstitutedQuote(doc *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, quote string, occurrence, near *int) (Range, error) {
	var found Range
	var err error
	doc.Transact(func(txn *crdt.Transaction) {
		found, err = NewSubstitutedFinder(txn, fragment, runs, blocks).Quote(quote, occurrence, near)
	})
	return found, err
}

// SubstitutedListItem is the list-item selector over the document a change makes.
func (editCostPrimitives) SubstitutedListItem(doc *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, quote string, occurrence *int) (Range, error) {
	var found Range
	var err error
	doc.Transact(func(txn *crdt.Transaction) {
		found, _, err = NewSubstitutedFinder(txn, fragment, runs, blocks).FindListItem(quote, occurrence)
	})
	return found, err
}

// SubstitutedHeading is the `heading:Title` anchor locator over the document a change makes.
func (editCostPrimitives) SubstitutedHeading(doc *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, title string, occurrence *int) (Range, error) {
	var found Range
	var err error
	doc.Transact(func(txn *crdt.Transaction) {
		found, err = NewSubstitutedFinder(txn, fragment, runs, blocks).Heading(title, occurrence)
	})
	return found, err
}

// MarkTreeRange is the tree a mark write leaves: the tree the document doc reads as after
// MarkRange writes mark over r.
func (editCostPrimitives) MarkTreeRange(doc *Node, r Range, mark Mark) (*Node, error) {
	return MarkTreeRange(doc, r, mark)
}

// AnchorQuotes is the streamed anchor quotes read beside the token: what FindMarks answers for keys. A
// document the pass refuses answers nothing, as a refused read does.
func (editCostPrimitives) AnchorQuotes(doc *crdt.Doc, fragment *crdt.YXmlFragment, keys []MarkRef) map[MarkRef]MarkFound {
	var found map[MarkRef]MarkFound
	doc.Transact(func(txn *crdt.Transaction) {
		quotes, err := StreamAnchorQuotes(txn, fragment, keys)
		if err != nil {
			return
		}
		found = quotes
	})
	return found
}

// ReadTouchedBlock is the server's read of top-level block index of the rendering layout was
// recorded with (readTouchedBlock).
func (editCostPrimitives) ReadTouchedBlock(markdown string, layout *Layout, index int) ([]*Node, bool, error) {
	return readTouchedBlock(markdown, layout, index)
}

// readTouchedBlock is the server's read of top-level block index of markdown, the rendering
// layout was recorded with: that block's bytes read at its place with the layout's footnote
// labels standing in, as MeasureBlocks, the totals and the version's blocks call
// readRenderingBlock, and the read's refusal. It also answers whether the layout's records say
// those bytes read there as the whole parse reads them: every block of the layout reads at its
// place (measuredBlocks), no two labels its blocks define fold to one key (folded), and the
// block's own measured record holds a read that refused nothing (blockReadsBack).
func readTouchedBlock(markdown string, layout *Layout, index int) ([]*Node, bool, error) {
	own := markdown[layout.start(index):layout.ends[index]]
	nodes, measure := layout.manifest.readRenderingBlock(own, index == 0, blockStandIns(own, layout.footnoteKeys()))
	stands := layout.measuredBlocks && !layout.folded && layout.BlocksMeasured() &&
		layout.recorded().blocks[index].flags&blockReadsBack != 0
	return nodes, stands, measure.read
}

// StoredVerdictCause is the cause Layout.StoredVerdictFromBlocks gives an edit of doc, the
// document layout was recorded with, that leaves it as it stands: the whole judgment's cause, or
// "" where the blocks decide the verdict.
func (editCostPrimitives) StoredVerdictCause(layout *Layout, doc *Node) string {
	_, cause := layout.StoredVerdictFromBlocks(layout, WholeDocument(doc), WholeDocument(doc))
	return cause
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
	since, _ := layout.Since(WholeDocument(doc))
	return since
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

// BlockIDCensus is the census of the live document: how many blocks carry each stored block
// id, and the top-level index of every block a stamp of the whole document would write an id into.
func (editCostPrimitives) BlockIDCensus(doc *crdt.Doc, fragment *crdt.YXmlFragment) (counts map[string]int, repair []int, err error) {
	doc.Transact(func(txn *crdt.Transaction) {
		var census BlockIDCensus
		if census, err = NewLiveFinder(txn, fragment).BlockIDCensus(); err != nil {
			return
		}
		counts = make(map[string]int, census.held)
		for at := range census.held {
			counts[census.id(at)] = census.Count(census.id(at))
		}
		repair = census.RepairBlocks()
	})
	return counts, repair, err
}

// BlockIDCensusSize is that same census with nothing copied out of it: how many block ids it
// holds, how many top-level blocks, and how many of them a stamp would write into. It is what an
// allocation measure of the pass itself calls, where BlockIDCensus above builds a map of the
// document's ids for the caller and that map is the caller's own cost.
func (editCostPrimitives) BlockIDCensusSize(doc *crdt.Doc, fragment *crdt.YXmlFragment) (ids, blocks, repairs int, err error) {
	doc.Transact(func(txn *crdt.Transaction) {
		var census BlockIDCensus
		if census, err = NewLiveFinder(txn, fragment).BlockIDCensus(); err != nil {
			return
		}
		ids, blocks, repairs = census.held, census.Blocks(), len(census.RepairBlocks())
	})
	return ids, blocks, repairs, err
}

// SparseDocument is the sparse document an agent edit's batch starts from over a live document
// whose top-level blocks take bounds (NewSparseDocument). It answers the document as any, which
// the probe's other sparse methods take, so the contract names no type the comparison checkout
// lacks.
func (editCostPrimitives) SparseDocument(bounds []Range) (any, error) {
	return NewSparseDocument(bounds)
}

// SparseFill gives the stand-in at top-level index of sparse the block it stands for.
func (editCostPrimitives) SparseFill(sparse any, index int, block *Node) error {
	return sparse.(*SparseDocument).Fill(index, block)
}

// SparseLiveIndex is the live block the top-level block at index of sparse stands for, whether it
// stands for one, and whether it is still unfilled.
func (editCostPrimitives) SparseLiveIndex(sparse any, index int) (int, bool, bool) {
	d := sparse.(*SparseDocument)
	live, ok := d.LiveIndex(index)
	return live, ok, ok && d.doc.Children[index].unfilled()
}

// SparseSplicing is sparse with deleted top-level blocks from index replaced by blocks: an
// operation's document, sharing every other block of sparse.
func (editCostPrimitives) SparseSplicing(sparse any, index, deleted int, blocks []*Node) any {
	d := sparse.(*SparseDocument)
	children := d.node().Children
	return d.derived(&Node{Type: "doc", Children: slices.Concat(children[:index], blocks, children[index+deleted:])})
}

// SparseRuns is the change from the live document of liveBlocks blocks to sparse, as the runs and
// blocks every per-block primitive takes.
func (editCostPrimitives) SparseRuns(sparse any, liveBlocks int) ([]BlockRun, []*Node) {
	return sparse.(*SparseDocument).Runs(liveBlocks)
}

// SparseStamp is the stamp of the sparse document sparse against the live document's census: the
// ids EnsureBlockIDsCount gives the whole document, and how many it wrote.
func (editCostPrimitives) SparseStamp(doc *crdt.Doc, fragment *crdt.YXmlFragment, sparse any) (stamped int, err error) {
	doc.Transact(func(txn *crdt.Transaction) {
		var census BlockIDCensus
		if census, err = NewLiveFinder(txn, fragment).BlockIDCensus(); err != nil {
			return
		}
		stamped, err = EnsureBlockIDsSparse(sparse.(*SparseDocument), census)
	})
	return stamped, err
}

// SparseRepeatedBlockID is RepeatedBlockID's verdict over a sparse document: live and next are
// that document before and after an operation, and named is what the operation wrote.
func (editCostPrimitives) SparseRepeatedBlockID(doc *crdt.Doc, fragment *crdt.YXmlFragment, live, next any, named *Node) (err error) {
	doc.Transact(func(txn *crdt.Transaction) {
		var census BlockIDCensus
		if census, err = NewLiveFinder(txn, fragment).BlockIDCensus(); err != nil {
			return
		}
		err = RepeatedBlockIDSparse(live.(*SparseDocument), next.(*SparseDocument), named, census)
	})
	return err
}

// StreamedMarks is the marks the token pass reads beside its token, in document order: the type of
// each and its attributes, as a walk of the document's nodes over their marks gives them.
func (editCostPrimitives) StreamedMarks(doc *crdt.Doc, fragment *crdt.YXmlFragment, touched []int, blocks []*Node) (types []string, attrs []MarkAttrs, err error) {
	doc.Transact(func(txn *crdt.Transaction) {
		_, err = StreamDocumentTokenAndMarks(txn, fragment, touched, blocks, nil, func(markType string, markAttrs MarkAttrs) {
			types = append(types, markType)
			attrs = append(attrs, cloneMarkAttrs(markAttrs))
		})
	})
	return types, attrs, err
}

// StreamedMarkCount is the pass an agent edit takes its token and its anchor marks from
// (AnchorMark), with a visitor that keeps nothing: how many marks it read and its token, which is
// what the pass itself costs beside the visitor's own work.
func (editCostPrimitives) StreamedMarkCount(doc *crdt.Doc, fragment *crdt.YXmlFragment, touched []int, blocks []*Node) (marks int, token string, err error) {
	doc.Transact(func(txn *crdt.Transaction) {
		token, err = StreamDocumentTokenAndMarks(txn, fragment, touched, blocks, AnchorMark, func(string, MarkAttrs) { marks++ })
	})
	return marks, token, err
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
	return layout.RefuseMisreadWrite(WholeDocument(before), WholeDocument(after), runs)
}

// WholeWork runs run and answers how many times it entered RefuseMisreadWrite's whole check and
// how many whole documents it rendered (observeWholeReadBack, observeWholeRender).
func (editCostPrimitives) WholeWork(run func()) (int, int) {
	count := measureWholeWork(run)
	return count.checks, count.renders
}

// RenderActivityForTest runs run and answers how many whole renders (renderDocument),
// renderer.block calls, and whole parses (Parse/ParseRendering) ran on this goroutine.
func RenderActivityForTest(run func()) (wholeRenders, blockRenders, parses int) {
	count := measureWholeWork(run)
	return count.renders, count.blocks, count.parses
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
// whole checks, whole documents rendered, renderer.block invocations, and whole parses.
type wholeWork struct{ checks, renders, blocks, parses int }

// wholeWorkScopes is how many WholeWork or RenderActivityForTest calls are running. While none
// is - every process but a test that counts, and every goroutine of a test process while it is
// not counting - the observers below read one atomic counter and return.
var wholeWorkScopes atomic.Int64

// wholeWorkCounts is the counts of each running WholeWork or RenderActivityForTest call, under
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

// observeBlockRender records one renderer.block call, a block written at any depth.
func observeBlockRender() {
	if count := countingWholeWork(); count != nil {
		count.blocks++
	}
}

// observeParse records a whole parse of markdown (Parse, ParseRendering).
func observeParse() {
	if count := countingWholeWork(); count != nil {
		count.parses++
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

// TransactionReaderFlagsForTest lists the top-level indexes whose live text the transaction
// reader refuses, as the layout recorded them.
func (l *Layout) TransactionReaderFlagsForTest() []int {
	if l == nil {
		return nil
	}
	return append([]int(nil), l.readerRefused...)
}
