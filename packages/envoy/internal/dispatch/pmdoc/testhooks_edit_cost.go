package pmdoc

import (
	"bytes"
	"fmt"
	"reflect"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/reearth/ygo/crdt"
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
// order, or with last the last holder in pre-order.
func (editCostPrimitives) BlockIndex(doc *crdt.Doc, fragment *crdt.YXmlFragment, id string, last bool) (int, bool) {
	var index int
	var found bool
	doc.Transact(func(txn *crdt.Transaction) {
		index, found = NewLiveFinder(txn, fragment).BlockIndex(id, last)
	})
	return index, found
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

// FindQuote locates a quote.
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
// streamed from the live document.
func (editCostPrimitives) SubstitutedBlockIndex(doc *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, id string, last bool) (int, bool) {
	var index int
	var found bool
	doc.Transact(func(txn *crdt.Transaction) {
		index, found = NewSubstitutedFinder(txn, fragment, runs, blocks).BlockIndex(id, last)
	})
	return index, found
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
// render that wrote each of them read: QuestionBlocks of the whole markdown.
func (editCostPrimitives) BlockQuestionBlocks(_ string, layout *Layout) []QuestionBlock {
	return layout.QuestionBlocks()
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
// MarkedCheckIDs the ids of those checks in one of them.
func (editCostPrimitives) MarkedCheckBlocks(layout *Layout) []int {
	return layout.MarkedCheckBlocks()
}

func (editCostPrimitives) MarkedCheckIDs(layout *Layout, index int) []string {
	return layout.MarkedCheckIDs(index)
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

// SparseStamp is the stamp of the sparse document sparse against the live document's census: the
// ids EnsureBlockIDsCount gives the whole document, and how many it wrote.
func (editCostPrimitives) SparseStamp(doc *crdt.Doc, fragment *crdt.YXmlFragment, sparse *Node) (stamped int, err error) {
	doc.Transact(func(txn *crdt.Transaction) {
		var census BlockIDCensus
		if census, err = NewLiveFinder(txn, fragment).BlockIDCensus(); err != nil {
			return
		}
		stamped, err = EnsureBlockIDsSparse(sparse, census)
	})
	return stamped, err
}

// SparseRepeatedBlockID is RepeatedBlockID's verdict over a sparse document: live and next are
// that document before and after an operation, and named is what the operation wrote.
func (editCostPrimitives) SparseRepeatedBlockID(doc *crdt.Doc, fragment *crdt.YXmlFragment, live, next, named *Node) (err error) {
	doc.Transact(func(txn *crdt.Transaction) {
		var census BlockIDCensus
		if census, err = NewLiveFinder(txn, fragment).BlockIDCensus(); err != nil {
			return
		}
		err = RepeatedBlockIDSparse(live, next, named, census)
	})
	return err
}

// StreamedMarks is the marks the token pass reads beside its token, in document order: the type of
// each and its attributes, as a walk of the document's nodes over their marks gives them.
func (editCostPrimitives) StreamedMarks(doc *crdt.Doc, fragment *crdt.YXmlFragment, touched []int, blocks []*Node) (types []string, attrs []MarkAttrs, err error) {
	doc.Transact(func(txn *crdt.Transaction) {
		_, err = StreamDocumentTokenAndMarks(txn, fragment, touched, blocks, func(markType string, markAttrs MarkAttrs) {
			types = append(types, markType)
			attrs = append(attrs, cloneMarkAttrs(markAttrs))
		})
	})
	return types, attrs, err
}

// StreamedMarkCount is the same pass with a visitor that keeps nothing: how many marks it read
// and its token, which is what the pass itself costs beside the visitor's own work.
func (editCostPrimitives) StreamedMarkCount(doc *crdt.Doc, fragment *crdt.YXmlFragment, touched []int, blocks []*Node) (marks int, token string, err error) {
	doc.Transact(func(txn *crdt.Transaction) {
		token, err = StreamDocumentTokenAndMarks(txn, fragment, touched, blocks, func(string, MarkAttrs) { marks++ })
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
	return layout.RefuseMisreadWrite(before, after, runs)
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

// observeBlockRender records every entry to renderer.block.
func observeBlockRender() {
	if count := countingWholeWork(); count != nil {
		count.blocks++
	}
}

// observeParse records every entry to Parse or ParseRendering.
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

// TransactionReaderFlagsForTest lists the flags recorded from the live document's blocks.
func (l *Layout) TransactionReaderFlagsForTest() []int {
	if l == nil {
		return nil
	}
	return append([]int(nil), l.readerRefused...)
}

// AddedBytesForTest reports the storage of the layout's added per-block records. As layoutSize
// does, it counts slice capacities and retained payloads, not allocator rounding or map slack.
// Parts that use no resident field (the index streams its rows and pools its permutation)
// deliberately report zero. Packed flags are charged once, under "reads back". A node subtree a
// record retains - a narrowed block as written, an ask's wording facts - is charged once, under
// the first part that holds it, however many records point at it.
func (l *Layout) AddedBytesForTest() (int, map[string]int) {
	parts := map[string]int{
		"span charges": 0, "spanless padding": 0, "padding": 0, "weights": 0,
		"node counts": 0, "task counts": 0, "reads back": 0, "measurement parse": 0,
		"uncreatable elements": 0, "footnote labels": 0, "stored ask attributes": 0,
		"ask wording digests": 0, "marked check": 0, "transaction reader": 0,
		"pointer counts": 0, "mention candidates": 0, "declared question blocks": 0,
		"since": 0, "cached sums": 0, "node flags": 0, "parents": 0,
		"changed versions": 0, "other renderer": 0, "joined": 0, "cache stand": 0,
		"offset permutation": 0, "innermost holders": 0, "re-read cache": 0,
		"narrowed nodes": 0,
	}
	if l == nil {
		return 0, parts
	}
	records := cap(l.blocks)
	word := int(unsafe.Sizeof(int32(0)))
	parts["spanless padding"] = records * word
	parts["padding"] = records * 2 * word
	parts["weights"], parts["node counts"] = records*word, records*word
	parts["task counts"] = records * 2 * word
	parts["reads back"] = records * int(unsafe.Sizeof(blockRecordFlags(0)))
	parts["cached sums"] = sliceBytesForTest(l.blocks) - records*(7*word+int(unsafe.Sizeof(blockRecordFlags(0))))
	parts["since"] = sliceBytesForTest(l.since)
	parts["span charges"] = sliceBytesForTest(l.charges)
	parts["transaction reader"] = sliceBytesForTest(l.readerRefused)
	parts["transaction reader"] += sliceBytesForTest(l.readerErrors)
	for _, err := range l.readerErrors {
		if err != nil {
			parts["transaction reader"] += len(err.Error())
			if typ := reflect.TypeOf(err); typ.Kind() == reflect.Pointer {
				parts["transaction reader"] += int(typ.Elem().Size())
			}
		}
	}
	parts["uncreatable elements"] = sliceBytesForTest(l.uncreatable)
	for _, block := range l.uncreatable {
		parts["uncreatable elements"] += sliceBytesForTest(block.elements)
	}
	parts["footnote labels"] = sliceBytesForTest(l.labels) + sliceBytesForTest(l.sources)
	for _, block := range l.labels {
		parts["footnote labels"] += stringSliceBytesForTest(block.labels)
	}
	for _, block := range l.sources {
		parts["footnote labels"] += stringSliceBytesForTest(block.labels)
	}
	seen := map[*Node]bool{}
	parts["narrowed nodes"] = sliceBytesForTest(l.marked)
	for _, block := range l.marked {
		parts["narrowed nodes"] += nodeBytesForTest(block.node, seen)
	}
	parts["stored ask attributes"] = sliceBytesForTest(l.askAttributes)
	parts["marked check"] = sliceBytesForTest(l.checkMarks)
	for _, block := range l.checkMarks {
		parts["marked check"] += stringSliceBytesForTest(block.ids)
	}
	parts["mention candidates"] = sliceBytesForTest(l.carried)
	parts["declared question blocks"] = sliceBytesForTest(l.questions)
	for _, block := range l.questions {
		parts["declared question blocks"] += len(block.question.ID) + len(block.question.CopiedFrom)
	}
	parts["stored readings"] = sliceBytesForTest(l.stored)
	for _, block := range l.stored {
		parts["stored readings"] += sliceBytesForTest(block.found) + stringSliceBytesForTest(block.spreads) +
			sliceBytesForTest(block.read) + sliceBytesForTest(block.writtenSpreads) + sliceBytesForTest(block.readSpreads)
		for _, spread := range block.readSpreads {
			parts["stored readings"] += sliceBytesForTest(spread)
		}
	}
	parts["carry inputs"] = sliceBytesForTest(l.carryUnits)
	for _, block := range l.carryUnits {
		unit := block.unit
		parts["carry inputs"] += int(unsafe.Sizeof(*unit)) + sliceBytesForTest(unit.Nodes) +
			stringSliceBytesForTest(unit.Defs) + stringSliceBytesForTest(unit.Refs) +
			sliceBytesForTest(unit.Flip) + carryEscapesBytesForTest(unit.Escapes) +
			carryRecordBytesForTest(unit.Record)
		if variant := unit.leading; variant != nil {
			parts["carry inputs"] += int(unsafe.Sizeof(*variant)) + sliceBytesForTest(variant.text) +
				carryEscapesBytesForTest(variant.escapes)
		}
		for _, node := range unit.Nodes {
			parts["carry inputs"] += len(node.ID) + len(node.Type) +
				stringSliceBytesForTest(node.DropIDs) + stringSliceBytesForTest(node.ReadingIDs) +
				stringSliceBytesForTest(node.AdmittedReadings) + stringSliceBytesForTest(node.Defs)
			if node.Ask != nil {
				parts["ask wording digests"] += int(unsafe.Sizeof(node.Wording))
				parts["carry inputs"] -= int(unsafe.Sizeof(node.Wording))
				if wording := node.Wording; wording != nil {
					parts["ask wording digests"] += int(unsafe.Sizeof(*wording)) +
						len(wording.Question) + len(wording.Urgency) + sliceBytesForTest(wording.Options)
					for _, option := range wording.Options {
						parts["ask wording digests"] += len(option.ID) + len(option.Label) + len(option.Description)
					}
				}
				// The ask's wording facts share the fact's cloned attributes (carryAskFacts).
				parts["carry inputs"] += nodeBytesForTest(node.Ask, seen)
			} else {
				parts["carry inputs"] += blockValuesBytesForTest(node.Attrs.Block)
			}
		}
		for slot, variant := range unit.V {
			parts["carry inputs"] += cap(variant)
			if slot > 0 {
				parts["carry inputs"] += carryEscapesBytesForTest(unit.VEscapes[slot])
			}
		}
	}
	return len(l.ends), parts
}

// nodeBytesForTest is what the subtree under node holds that seen does not hold already: each
// node, its text, its marks, its children's slice and its typed attributes. It adds the subtree
// to seen, so a subtree two records retain is charged once.
func nodeBytesForTest(node *Node, seen map[*Node]bool) int {
	if node == nil || seen[node] {
		return 0
	}
	seen[node] = true
	bytes := int(unsafe.Sizeof(*node)) + len(node.Text) + sliceBytesForTest(node.Marks) +
		sliceBytesForTest(node.Children) + blockValuesBytesForTest(node.Attrs.Block)
	for _, child := range node.Children {
		bytes += nodeBytesForTest(child, seen)
	}
	return bytes
}

// blockValuesBytesForTest is what a typed block's attributes hold: each name, and each value's
// interface word pair, with a string's bytes and a list's strings.
func blockValuesBytesForTest(values BlockValues) int {
	bytes := 0
	for name, value := range values {
		bytes += len(name) + int(unsafe.Sizeof(value))
		switch value := value.(type) {
		case string:
			bytes += len(value)
		case []string:
			bytes += stringSliceBytesForTest(value)
		}
	}
	return bytes
}

func sliceBytesForTest[T any](values []T) int {
	var value T
	return cap(values) * int(unsafe.Sizeof(value))
}

func stringSliceBytesForTest(values []string) int {
	bytes := sliceBytesForTest(values)
	for _, value := range values {
		bytes += len(value)
	}
	return bytes
}

func carryEscapesBytesForTest(escapes []carryEscape) int {
	total := sliceBytesForTest(escapes)
	for _, escape := range escapes {
		total += len(escape.label)
	}
	return total
}

func carryRecordBytesForTest(r *carryRecord) int {
	if r == nil {
		return 0
	}
	total := int(unsafe.Sizeof(*r)) + len(r.typ) + len(r.checkbox) + len(r.definition) +
		sliceBytesForTest(r.children) + sliceBytesForTest(r.leaves)
	// A slot no case changes holds the opening as written, the string of slot 0, and an ask's
	// two attributes slots hold one string: each string is counted once.
	var attrsPtr [len(r.attrs)]*byte
	for slot, attrs := range r.attrs {
		ptr := unsafe.StringData(attrs)
		dup := false
		for _, seen := range attrsPtr[:slot] {
			if seen == ptr {
				dup = true
				break
			}
		}
		attrsPtr[slot] = ptr
		if !dup {
			total += len(attrs)
		}
	}
	if r.codeColons != nil {
		total += int(unsafe.Sizeof(*r.codeColons))
	}
	for _, leaf := range r.leaves {
		total += len(leaf.head.line) + len(leaf.head.footnote)
		var seenPtr [4]*byte
		seenCount := 0
		for _, lit := range leaf.literals {
			ptr := unsafe.StringData(lit.text)
			dup := false
			for i := range seenCount {
				if seenPtr[i] == ptr {
					dup = true
					break
				}
			}
			if !dup {
				seenPtr[seenCount] = ptr
				seenCount++
				total += len(lit.text) + carryEscapesBytesForTest(lit.escapes)
			}
		}
	}
	for _, child := range r.children {
		if child != &carryEmptyRecord {
			total += carryRecordBytesForTest(child)
		}
	}
	return total
}
