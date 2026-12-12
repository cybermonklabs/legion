package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/yuin/goldmark/ast"
)

// blockPrimitives is the edit-cost probe: the per-block
// primitives P1 to P10 that an agent edit runs in place of the whole-document computations, as the
// tests of edit_cost_test.go and edit_cost_alloc_test.go reach them. Only the head holds them, so no
// test file names one: the probe is the value (*Layout).BlockPrimitivesForTest answers, found by
// reflection (reflect.ValueOf(&Layout{}).MethodByName("BlockPrimitivesForTest")), and each primitive
// is one exported method of that value, looked up by name. A tree whose Layout has no
// BlockPrimitivesForTest, the base, holds no primitive; a probe that lacks one method holds no
// primitive of that name.
//
// The contract the head implements. BlockPrimitivesForTest is a method of *Layout of type
// func() any, called on a zero Layout, and the value it answers has these methods, each taking and
// answering only types both trees have; a method of another type fails the test that reads it
// (primitive, headPrimitive). Where a method takes a *crdt.Doc and a *crdt.YXmlFragment, the
// fragment is that document's, and the method opens its own transaction on the document (the head's
// primitive runs inside the transaction an edit holds; the probe opens one so the test needs no
// transaction type). Every *Node a method answers is the caller's own.
//
//   - P1, the streamed token.
//     StreamedToken(doc *crdt.Doc, fragment *crdt.YXmlFragment, touched []int, blocks []*Node) (string, error):
//     "sha256:" and the lowercase hex SHA-256 of exactly the bytes ValidDocument.TokenJSON(nil)
//     writes for the document fragment holds with its top-level block touched[i] replaced by
//     blocks[i] (touched ascending, one node for each), each touched block encoded from its node
//     and every other block straight from its Yjs element, with no Node read and nothing allocated
//     in proportion to the document. The error is TokenJSON's for that document, or the read's.
//     StreamedBlockToken(doc *crdt.Doc, fragment *crdt.YXmlFragment, id string) (string, bool, error):
//     a block precondition's token, "sha256:" and the hex SHA-256 of the token span of the last
//     node in pre-order whose BlockIDAttr is id (docs' spanTokens), encoded from that node alone;
//     false where no node carries id.
//   - P2, block reads. ReadBlockInTransaction(doc *crdt.Doc, fragment *crdt.YXmlFragment, index int) (*Node, bool, error):
//     the top-level element at index read into an owned *Node by ReadUnshared's rules (a string
//     embed reads as text), and whether ReadInTransaction would refuse that block: its text holds
//     content other than a string or a format (an embed, binary, Any, JSON, a type). The error is
//     the refusal ReadUnshared gives reading that block.
//   - P3, locators that allocate nothing in proportion. Each answers what the whole tree answers,
//     range, position and error alike.
//     BlockIndex(doc *crdt.Doc, fragment *crdt.YXmlFragment, id string, last bool) (int, bool):
//     the top-level index of the block holding a node whose BlockIDAttr is id, nested ones
//     included: the first holder in document order (an operation's), or with last the last
//     holder in pre-order (a precondition's); false where none holds it.
//     RangeBlocks(doc *crdt.Doc, fragment *crdt.YXmlFragment, target Range) (first, last int, err error):
//     ValidDocument.BlockIndexes over the document read whole: the top-level blocks a located
//     range spans, which an edit reads, and ErrTargetNotFound where an end lies in no block.
//     BlockBounds(doc *crdt.Doc, fragment *crdt.YXmlFragment, dst []Range) ([]Range, error):
//     dst with the ProseMirror range of every top-level block appended, in document order, as
//     the document read whole positions them.
//     FindQuote(doc *crdt.Doc, fragment *crdt.YXmlFragment, quote string, occurrence, near *int) (Range, error):
//     QuoteFinder.Find over the document read whole.
//     FindListItem(doc *crdt.Doc, fragment *crdt.YXmlFragment, quote string, occurrence *int) (Range, error):
//     QuoteFinder.FindListItem over the document read whole (the edit route's lookup after a miss).
//     FindHeading(doc *crdt.Doc, fragment *crdt.YXmlFragment, title string, occurrence *int) (Range, error):
//     FindHeading over the document read whole (a `heading:Title` anchor).
//     AnchorQuotes(doc *crdt.Doc, fragment *crdt.YXmlFragment, keys []MarkRef) map[MarkRef]MarkFound:
//     FindMarks over the document read whole: each key found with its range, quote and attributes,
//     a key not found (an orphan) absent.
//   - P3 over the document a change makes (the plan's section 6: a later operation of one edit
//     locates its targets over the batch's blocks as the operations before it left them, every
//     other block streamed from the live document). Each takes the change as runs []BlockRun over
//     the live document's top-level blocks and blocks []*Node, the new block of every changed and
//     inserted run in order, and answers what the locator of the same name answers over that
//     document read whole, position, index, occurrence and refusal alike:
//     SubstitutedBlockIndex(doc *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, id string, last bool) (int, bool);
//     SubstitutedRangeBlocks(doc *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, target Range) (first, last int, err error);
//     SubstitutedBlockBounds(doc *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, dst []Range) ([]Range, error);
//     SubstitutedQuote(doc *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, quote string, occurrence, near *int) (Range, error);
//     SubstitutedListItem(doc *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, quote string, occurrence *int) (Range, error);
//     SubstitutedHeading(doc *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, title string, occurrence *int) (Range, error).
//   - The tree a mark write leaves, which an anchored write reads in place of reading its document
//     again (the plan's section 9, MarkQuote). MarkTreeRange(doc *Node, r Range, mark Mark) (*Node, error):
//     doc with mark written over the text r covers, which is the tree the document doc was read
//     from reads back as after MarkRange writes that mark over r, block ids included, with
//     MarkRange's own refusals for the same inputs.
//   - P4, the touched-block parse. ParseTouchedBlocks(markdown string, layout *Layout, touched []int) ([]*Node, error):
//     the bytes of each top-level block at the ascending indexes touched of markdown, the
//     rendering layout was recorded with, parsed at its position (the first block as the
//     document's start, every other with front matter off) with the document's footnote labels
//     as stand-in definitions: in order, the top-level nodes ParseRendering of the whole markdown
//     reads from those blocks' bytes (renderingBlocks), block ids aside; the error is the whole
//     parse's refusal.
//     AgreeWithReadBack(before *Node, layout *Layout, doc *Node, first, last int, halves bool) *Node:
//     pmdoc.AgreeWithReadBack(before, doc, first, last, halves), from the touched blocks first to
//     last and the layout of before's whole render for the untouched ones.
//     StaleSpreads(before *Node, layout *Layout) (map[string]bool, bool): staleSpreads(before), from
//     the layout of before's whole render.
//   - P5, operations copy the path. Each answers what the method of the same name of
//     ValidDocument answers (the whole operation), tree and refusal alike, leaves doc's tree as it
//     was, and shares by pointer every top-level block it does not change:
//     PathCopySplice(doc ValidDocument, r Range, with *Node) (*Node, error);
//     PathCopyDeleteBlock(doc ValidDocument, id string) (*Node, error);
//     PathCopyDeleteTextblock(doc ValidDocument, r Range) (*Node, bool, error);
//     PathCopyInsertTableRows(doc ValidDocument, target Range, markdown string, after bool) (*Node, bool, error),
//     on a fresh NewWriteBudget;
//     PathCopyDeleteTableRow(doc ValidDocument, id string, index int) (*Node, error);
//     PathCopyDeleteTableColumn(doc ValidDocument, id string, index int) (*Node, error);
//     PathCopyMoveBlock(doc ValidDocument, id string, target Range, after bool) (*Node, error);
//     PathCopyRetypeBlock(doc ValidDocument, id, typeName string, attributes map[string]any) (*Node, error),
//     which answers what RetypeBlock(doc.Node(), id, typeName, attributes) answers.
//   - P6, UpdateDocument of the touched blocks, has no method: no pmdoc test reads it; the docs
//     tests reach it through the edit path.
//   - P7, the agent edit's Layout.Splice. AgentSplice(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int):
//     Layout.Splice of the agent edit, narrowed (per-block span charges, G4 and G5 narrowed, the
//     verbatim-text decline): the markdown, offsets and layout RenderWithLayout answers for the new
//     document and ok, or ok false and the cause of the decline ("verbatim text" for the seventh
//     case); and the indexes in the new document of the blocks it rendered beyond the runs' changed
//     and inserted ones (G5's later lists whose flag flips), ascending. read is Layout.Splice's.
//   - P8, read-back padding on the parser's count. ReadBackPadding(doc *Node, layout *Layout) ([]int, []int):
//     for each top-level block of doc, whose whole render recorded layout, the cells the parser
//     pads reading that block's spanless rendering (render(block, 0) parsed on readBackBudget),
//     and the cells it pads reading its ordinary rendering (render(block, maxSpanCells)).
//   - P8b, element weights. LayoutMeasure(markdown string, layout *Layout) (int, int, int, DocumentSize):
//     over the blocks of markdown, the rendering layout was recorded with, the summed element
//     weight, the summed node count the parser's guard reads, the summed table padding on a write's
//     budget, and the DocumentSize those give, which is MeasureDocument(markdown)'s.
//     ReadsBack(before *Node, layout *Layout, after *Node, runs []BlockRun) bool: whether
//     ReadBack(after) succeeds, from the untouched blocks' readsBack the layout of before keeps and
//     the touched blocks' read-back on the budget the untouched ones seed; runs is the change from
//     before to after.
//   - P9, the touched-block read-back verdict. MisreadVerdict(before *Node, layout *Layout, after *Node, runs []BlockRun) error:
//     RefuseMisreadWrite(before, after) from the touched blocks, the same refusal and text, or nil.
//   - P10, offsets. No method: the offsets are the ones AgentSplice and Layout.Splice answer.
//   - The layout's per-block reads of section 9. BlockMentions(markdown string, layout *Layout, origins text.Origins, resolver mentions.Resolver) ([]text.Located, error):
//     the union of each block's mention candidates, offsets mapped to the document, resolved by
//     resolver: mentions.Mentions(markdown, origins, resolver). BlockQuestionBlocks(markdown string, layout *Layout) []QuestionBlock:
//     QuestionBlocks(markdown). LayoutSince(doc *Node, layout *Layout) int: the larger of the root
//     node's since and the largest block since layout keeps, DocumentSince(doc).
//   - Head only, where no base seam stands in (their tests fail at the base naming the method).
//     VerbatimTextCause(block *Node, first bool) string: P7's flag, the cause ("verbatim text") a
//     top-level block holding text the renderer writes as it stands gives, first saying whether it
//     is the document's first block, or "". ParseRenderingFragment(markdown string, frontMatter bool) (*Node, error):
//     P4's parse of one block's bytes as ParseRendering reads them, front matter recognised only
//     where frontMatter says. WholeWork(run func()) (int, int): runs run and answers how many times
//     it entered RefuseMisreadWrite's whole check and how many renders of a whole document it made
//     (renderDocument of a document, not ReadBackBlock's or renderSpanless' one-block wrappers).
//     BlockMentionsIn(markdown string, layout *Layout, first, last int, origins text.Origins, resolver mentions.Resolver) ([]text.Located, int, error)
//     and BlockQuestionBlocksIn(markdown string, layout *Layout, first, last int) ([]QuestionBlock, int):
//     the version's index reading the blocks a write derived (the plan's section 8) - the
//     mentions and the question blocks of the top-level blocks first to last, and of each block
//     after them the scan no longer stands at the recorded state of, with the last block read.
//     TasksRecorded(layout *Layout) (TaskProgress, bool): Layout.Tasks and whether the layout
//     records every block it is summed from.
//     BlockPointersOf(id, blockType string, attrs Attrs) []BlockPointer: the `block[]` references
//     one typed block holds, read off its id, type and attributes, which is what BlockPointers
//     lists for that block in a tree, the repeated-id rule aside.
//     The approval carry's reads of section 6. AskAttributeBlocks(layout *Layout, names []string) ([]int, bool):
//     the top-level blocks holding an ask block that carries one of names, in document order,
//     and whether the layout can say. MarkedCheckBlocks(layout *Layout) []int and
//     MarkedCheckIDs(layout *Layout, index int) []string: the top-level blocks holding a check
//     block that carries a mark (`subject` or `program` written), and the ids of those checks in
//     one of them, both in document order.
//     SpliceSum(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) ([32]byte, bool, string):
//     sha256.Sum256 of the markdown AgentSplice answers for that change, with AgentSplice's ok
//     and cause.
//     FindQuoteBare(doc *crdt.Doc, fragment *crdt.YXmlFragment, quote string, occurrence, near *int) (Range, error):
//     P3's quote locator for a caller that tries another locator after a miss - FindQuote's
//     range, and a miss that names no nearest block and reads no whole document.
//     The sparse document of section 6, which the base cannot build at all (it has no stand-in),
//     so every one of these is head only. SparseStandIn(index, size int) *Node: the block a sparse
//     document stands in for the live document's top-level block index, size ProseMirror positions
//     long, holding none of its content. SparseFill(standIn, block *Node) error: that stand-in
//     given its block in place, refusing a node that is no unfilled stand-in and a block of
//     another size. SparseLiveIndex(node *Node) (int, bool, bool): the live block a node stands
//     for, whether it stands for one, and whether it is still unfilled.
//     SparseRuns(doc *Node, liveBlocks int) ([]BlockRun, []*Node): the change from the live
//     document of liveBlocks blocks to that sparse document, as every per-block primitive takes a
//     change. BlockIDCensus(doc *crdt.Doc, fragment *crdt.YXmlFragment) (map[string]int, []int, error):
//     how many blocks of the live document carry each stored block id (blockIDCounts of the whole
//     tree) and the top-level index of every block EnsureBlockIDsCount would stamp anything in,
//     ascending, read in one streamed pass.
//     BlockIDCensusSize(doc *crdt.Doc, fragment *crdt.YXmlFragment) (ids, blocks, repairs int, error):
//     that same census with nothing copied out of it, which an allocation measure of the pass
//     itself calls: how many block ids it holds, how many top-level blocks, and how many of them a
//     stamp would write into. SparseStamp(doc *crdt.Doc, fragment *crdt.YXmlFragment, sparse *Node) (int, error):
//     EnsureBlockIDsCount of that sparse document against the census, giving the ids the whole
//     document's stamp gives and the count it gives.
//     SparseRepeatedBlockID(doc *crdt.Doc, fragment *crdt.YXmlFragment, live, next, named *Node) error:
//     RepeatedBlockID(live, next, named) over the sparse document before and after one operation.
//     StreamedMarks(doc *crdt.Doc, fragment *crdt.YXmlFragment, touched []int, blocks []*Node) ([]string, []MarkAttrs, error):
//     the type and attributes of every mark P1's pass reads beside its token, in document order,
//     which is the sequence Walk over the whole tree's nodes' Marks gives.
type blockPrimitives struct {
	// probe is the value BlockPrimitivesForTest answered, invalid where the tree has none.
	probe reflect.Value
}

// editCostProbe is this tree's probe: the one BlockPrimitivesForTest answers, or none.
func editCostProbe(t testing.TB) blockPrimitives {
	t.Helper()
	method := reflect.ValueOf(&Layout{}).MethodByName("BlockPrimitivesForTest")
	if !method.IsValid() {
		return blockPrimitives{}
	}
	if want := reflect.TypeFor[func() any](); method.Type() != want {
		t.Fatalf("(*Layout).BlockPrimitivesForTest is %v; the probe's contract is %v", method.Type(), want)
	}
	answered := method.Call(nil)[0]
	if answered.IsNil() {
		t.Fatal("(*Layout).BlockPrimitivesForTest answered nil")
	}
	return blockPrimitives{probe: answered.Elem()}
}

// primitive is the probe's method name, of standIn's type, or standIn, the whole computation, where
// the tree holds no such primitive: so a parity test compares the head's primitive at the head and
// the whole computation at the base.
func primitive[F any](t testing.TB, p blockPrimitives, name string, standIn F) F {
	t.Helper()
	if !p.probe.IsValid() {
		return standIn
	}
	method := p.probe.MethodByName(name)
	if !method.IsValid() {
		t.Logf("probe: no method %s; the whole computation stands in for it", name)
		return standIn
	}
	if want := reflect.TypeOf(standIn); method.Type() != want {
		t.Fatalf("probe method %s is %v; the contract's is %v", name, method.Type(), want)
	}
	return method.Interface().(F)
}

// headPrimitive is the probe's method name, of type F, for a test only the head runs: where the
// tree holds no such method, the base, the test fails naming it.
func headPrimitive[F any](t testing.TB, p blockPrimitives, name string) F {
	t.Helper()
	want := reflect.TypeFor[F]()
	if !p.probe.IsValid() {
		t.Fatalf("missing probe method %s: this tree's Layout has no BlockPrimitivesForTest, so it holds no %s (%v); this test runs only at the head", name, name, want)
	}
	method := p.probe.MethodByName(name)
	if !method.IsValid() {
		t.Fatalf("missing probe method %s: BlockPrimitivesForTest answers %v, which has no method %s (%v); this test runs only at the head", name, p.probe.Type(), name, want)
	}
	if method.Type() != want {
		t.Fatalf("probe method %s is %v; the contract's is %v", name, method.Type(), want)
	}
	return method.Interface().(F)
}

// failAsExpectedAtBase is the one way a new-behaviour test fails on the assertion its base fails
// on: its failure message carries the marker `EDITCOST-EXPECTED <check> <row>`, which section 10's
// verdict reads to tell the base's expected failure from any other.
func failAsExpectedAtBase(t testing.TB, check, row, format string, args ...any) {
	t.Helper()
	t.Fatalf("EDITCOST-EXPECTED %s %s: %s", check, row, fmt.Sprintf(format, args...))
}

// documentToken is "sha256:" and the lowercase hex SHA-256 of encoded, as docs' tokenHash writes it.
func documentToken(encoded []byte) string {
	sum := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// The whole computations that stand in for each primitive where the tree holds none.

func wholeStreamedToken(_ *crdt.Doc, fragment *crdt.YXmlFragment, touched []int, blocks []*Node) (string, error) {
	whole, err := ReadUnshared(fragment)
	if err != nil {
		return "", err
	}
	if len(touched) != len(blocks) {
		return "", fmt.Errorf("%d touched indexes, %d blocks", len(touched), len(blocks))
	}
	if len(touched) > 0 {
		tree := whole.Node()
		next := &Node{Type: tree.Type, Attrs: tree.Attrs, Children: slices.Clone(tree.Children)}
		for at, index := range touched {
			if index < 0 || index >= len(next.Children) {
				return "", fmt.Errorf("touched index %d of %d blocks", index, len(next.Children))
			}
			next.Children[index] = blocks[at]
		}
		if whole, err = ValidateDocument(next, "StreamedToken"); err != nil {
			return "", err
		}
	}
	encoded, err := whole.TokenJSON(nil)
	if err != nil {
		return "", err
	}
	return documentToken(encoded), nil
}

func wholeStreamedBlockToken(_ *crdt.Doc, fragment *crdt.YXmlFragment, id string) (string, bool, error) {
	whole, err := ReadUnshared(fragment)
	if err != nil {
		return "", false, err
	}
	var spans []TokenSpan
	encoded, err := whole.TokenJSON(&spans)
	if err != nil {
		return "", false, err
	}
	for index := len(spans) - 1; index >= 0; index-- {
		if spans[index].ID == id {
			return documentToken(encoded[spans[index].Start:spans[index].End]), true, nil
		}
	}
	return "", false, nil
}

func wholeReadBlockInTransaction(doc *crdt.Doc, fragment *crdt.YXmlFragment, index int) (*Node, bool, error) {
	children := fragment.Children()
	if index < 0 || index >= len(children) {
		return nil, false, fmt.Errorf("block %d of %d", index, len(children))
	}
	whole, err := ReadUnshared(fragment)
	if err != nil {
		return nil, false, err
	}
	element, ok := children[index].(*crdt.YXmlElement)
	if !ok {
		return nil, false, fmt.Errorf("top-level child %d is %T", index, children[index])
	}
	var refused error
	doc.Transact(func(*crdt.Transaction) {
		_, refused = readElement(element, readTextInTransaction, 1, true)
	})
	return whole.Node().Children[index], refused != nil, nil
}

func wholeBlockIndex(_ *crdt.Doc, fragment *crdt.YXmlFragment, id string, last bool) (int, bool) {
	whole, err := ReadUnshared(fragment)
	if err != nil {
		return 0, false
	}
	found := -1
	for index, block := range whole.Node().Children {
		Walk(block, func(node *Node) bool {
			if holder := node.ID(); holder == id && (last || found < 0) {
				found = index
			}
			return true
		})
		if found >= 0 && !last {
			break
		}
	}
	return found, found >= 0
}

func wholeRangeBlocks(_ *crdt.Doc, fragment *crdt.YXmlFragment, target Range) (first, last int, err error) {
	whole, err := ReadUnshared(fragment)
	if err != nil {
		return 0, 0, err
	}
	return whole.BlockIndexes(target)
}

func wholeBlockBounds(_ *crdt.Doc, fragment *crdt.YXmlFragment, dst []Range) ([]Range, error) {
	whole, err := ReadUnshared(fragment)
	if err != nil {
		return dst, err
	}
	position := 0
	for _, block := range whole.Node().Children {
		end := position + nodeSize(block)
		dst = append(dst, Range{From: position, To: end})
		position = end
	}
	return dst, nil
}

func wholeFindQuote(_ *crdt.Doc, fragment *crdt.YXmlFragment, quote string, occurrence, near *int) (Range, error) {
	whole, err := ReadUnshared(fragment)
	if err != nil {
		return Range{}, err
	}
	return whole.QuoteFinder().Find(quote, occurrence, near)
}

func wholeFindListItem(_ *crdt.Doc, fragment *crdt.YXmlFragment, quote string, occurrence *int) (Range, error) {
	whole, err := ReadUnshared(fragment)
	if err != nil {
		return Range{}, err
	}
	found, _, err := whole.QuoteFinder().FindListItem(quote, occurrence)
	return found, err
}

func wholeFindHeading(_ *crdt.Doc, fragment *crdt.YXmlFragment, title string, occurrence *int) (Range, error) {
	whole, err := ReadUnshared(fragment)
	if err != nil {
		return Range{}, err
	}
	return whole.FindHeading(title, occurrence)
}

func wholeAnchorQuotes(_ *crdt.Doc, fragment *crdt.YXmlFragment, keys []MarkRef) map[MarkRef]MarkFound {
	whole, err := ReadUnshared(fragment)
	if err != nil {
		return nil
	}
	return FindMarks(whole.Node(), keys)
}

// wholeSubstitutedDocument is the document a change makes of the one fragment holds, read whole:
// the live document's top-level blocks with each run of the change applied in order - a kept run's
// blocks as they stand, a changed and an inserted run's taken from blocks, a deleted run's left
// out - validated as a read of a document is. It is the whole document each substituted locator
// below answers over.
func wholeSubstitutedDocument(fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node) (ValidDocument, error) {
	whole, err := ReadUnshared(fragment)
	if err != nil {
		return ValidDocument{}, err
	}
	tree := whole.Node()
	next := &Node{Type: tree.Type, Attrs: tree.Attrs}
	old, taken := 0, 0
	for _, run := range runs {
		switch run.Edit {
		case BlockKept, BlockChanged, BlockDeleted:
			if old+run.Blocks > len(tree.Children) {
				return ValidDocument{}, fmt.Errorf("a run of %d blocks at block %d of %d", run.Blocks, old, len(tree.Children))
			}
		}
		switch run.Edit {
		case BlockKept:
			next.Children = append(next.Children, tree.Children[old:old+run.Blocks]...)
			old += run.Blocks
		case BlockChanged, BlockInserted:
			if taken+run.Blocks > len(blocks) {
				return ValidDocument{}, fmt.Errorf("a run of %d new blocks at block %d of %d", run.Blocks, taken, len(blocks))
			}
			next.Children = append(next.Children, blocks[taken:taken+run.Blocks]...)
			taken += run.Blocks
			if run.Edit == BlockChanged {
				old += run.Blocks
			}
		case BlockDeleted:
			old += run.Blocks
		default:
			return ValidDocument{}, fmt.Errorf("a run of edit %d", run.Edit)
		}
	}
	if old != len(tree.Children) || taken != len(blocks) {
		return ValidDocument{}, fmt.Errorf("the change's runs take %d of the document's %d blocks and %d of its %d new ones", old, len(tree.Children), taken, len(blocks))
	}
	return ValidateDocument(next, "a substituted document")
}

func wholeSubstitutedBlockIndex(_ *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, id string, last bool) (int, bool) {
	whole, err := wholeSubstitutedDocument(fragment, runs, blocks)
	if err != nil {
		return 0, false
	}
	found := -1
	for index, block := range whole.Node().Children {
		Walk(block, func(node *Node) bool {
			if holder := node.ID(); holder == id && (last || found < 0) {
				found = index
			}
			return true
		})
		if found >= 0 && !last {
			break
		}
	}
	return found, found >= 0
}

func wholeSubstitutedRangeBlocks(_ *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, target Range) (first, last int, err error) {
	whole, err := wholeSubstitutedDocument(fragment, runs, blocks)
	if err != nil {
		return 0, 0, err
	}
	return whole.BlockIndexes(target)
}

func wholeSubstitutedBlockBounds(_ *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, dst []Range) ([]Range, error) {
	whole, err := wholeSubstitutedDocument(fragment, runs, blocks)
	if err != nil {
		return dst, err
	}
	position := 0
	for _, block := range whole.Node().Children {
		end := position + nodeSize(block)
		dst = append(dst, Range{From: position, To: end})
		position = end
	}
	return dst, nil
}

func wholeSubstitutedQuote(_ *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, quote string, occurrence, near *int) (Range, error) {
	whole, err := wholeSubstitutedDocument(fragment, runs, blocks)
	if err != nil {
		return Range{}, err
	}
	return whole.QuoteFinder().Find(quote, occurrence, near)
}

func wholeSubstitutedListItem(_ *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, quote string, occurrence *int) (Range, error) {
	whole, err := wholeSubstitutedDocument(fragment, runs, blocks)
	if err != nil {
		return Range{}, err
	}
	found, _, err := whole.QuoteFinder().FindListItem(quote, occurrence)
	return found, err
}

func wholeSubstitutedHeading(_ *crdt.Doc, fragment *crdt.YXmlFragment, runs []BlockRun, blocks []*Node, title string, occurrence *int) (Range, error) {
	whole, err := wholeSubstitutedDocument(fragment, runs, blocks)
	if err != nil {
		return Range{}, err
	}
	return whole.FindHeading(title, occurrence)
}

// wholeMarkTreeRange is the tree a mark write leaves, computed whole: tree written into a Yjs
// document of its own, marked there by MarkRange and read back, which is what an anchored write
// did before it held the marked tree itself.
func wholeMarkTreeRange(tree *Node, r Range, mark Mark) (*Node, error) {
	doc := crdt.New(crdt.WithClientID(1))
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, tree) }); err != nil {
		return nil, err
	}
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return MarkRange(txn, fragment, r, mark) }); err != nil {
		return nil, err
	}
	marked, err := ReadUnshared(fragment)
	if err != nil {
		return nil, err
	}
	return marked.Node(), nil
}

func wholeParseTouchedBlocks(markdown string, layout *Layout, touched []int) ([]*Node, error) {
	groups, err := renderingBlocks(markdown, layout)
	if err != nil {
		return nil, err
	}
	var blocks []*Node
	for _, index := range touched {
		if index < 0 || index >= len(groups) {
			return nil, fmt.Errorf("touched index %d of %d blocks", index, len(groups))
		}
		blocks = append(blocks, groups[index]...)
	}
	return blocks, nil
}

// renderingBlocks is the whole parse of markdown, the rendering layout was recorded with, as
// ParseRendering reads it (the read-back's budget), its top-level nodes grouped by the layout's
// block whose bytes each starts in: the nodes each block's bytes read as in the whole document. A
// node that starts at no byte (the empty paragraph of a document with no blocks) is the first
// block's.
func renderingBlocks(markdown string, layout *Layout) ([][]*Node, error) {
	var starts []int
	tree, err := parseMarkdown(blockReader, markdown, fromStart, true, "", readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int) {
		starts = startsInMarkdown(sourceStarts(doc, root, rest), markdown)
	})
	if err != nil {
		return nil, err
	}
	EnsureBlockIDs(tree)
	groups := make([][]*Node, len(layout.ends))
	if len(groups) == 0 {
		return groups, nil
	}
	for index, child := range tree.Children {
		block := 0
		for block < len(layout.ends)-1 && starts[index] > int(layout.ends[block]) {
			block++
		}
		groups[block] = append(groups[block], child)
	}
	return groups, nil
}

func wholeAgreeWithReadBack(before *Node, _ *Layout, doc *Node, first, last int, halves bool) *Node {
	return AgreeWithReadBack(before, doc, first, last, halves)
}

func wholeStaleSpreads(before *Node, _ *Layout) (map[string]bool, bool) {
	return staleSpreads(before)
}

// ownCopy is doc's tree deep-copied: the document each whole operation below runs on, so that the
// answer a path-copying operation is held to is one no defect of that operation can move. P5
// shares by pointer every top-level block it does not change, so an operation that writes into a
// node it shares with its input changes the input tree; the whole operation it is compared with
// reads a copy of that tree taken before the call and answers what the document held.
func ownCopy(doc ValidDocument) ValidDocument {
	return ValidDocument{doc: cloneNode(doc.Node())}
}

func wholePathCopySplice(doc ValidDocument, r Range, with *Node) (*Node, error) {
	return ownCopy(doc).Splice(r, with)
}

func wholePathCopyDeleteBlock(doc ValidDocument, id string) (*Node, error) {
	return ownCopy(doc).DeleteBlock(id)
}

func wholePathCopyDeleteTextblock(doc ValidDocument, r Range) (*Node, bool, error) {
	return ownCopy(doc).DeleteTextblock(r)
}

func wholePathCopyInsertTableRows(doc ValidDocument, target Range, markdown string, after bool) (*Node, bool, error) {
	return ownCopy(doc).InsertTableRows(target, markdown, after, NewWriteBudget())
}

func wholePathCopyDeleteTableRow(doc ValidDocument, id string, index int) (*Node, error) {
	return ownCopy(doc).DeleteTableRow(id, index)
}

func wholePathCopyDeleteTableColumn(doc ValidDocument, id string, index int) (*Node, error) {
	return ownCopy(doc).DeleteTableColumn(id, index)
}

func wholePathCopyMoveBlock(doc ValidDocument, id string, target Range, after bool) (*Node, error) {
	return ownCopy(doc).MoveBlock(id, target, after)
}

func wholePathCopyRetypeBlock(doc ValidDocument, id, typeName string, attributes map[string]any) (*Node, error) {
	return RetypeBlock(ownCopy(doc).Node(), id, typeName, attributes)
}

// wholeAgentSplice is the base's own Layout.Splice, which names no cause and renders no neighbour.
func wholeAgentSplice(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int) {
	spliced, splicedOffsets, splicedLayout, ok := layout.Splice(markdown, offsets, runs, read)
	if !ok {
		return "", nil, nil, false, "the base's Layout.Splice declined", nil
	}
	return spliced, splicedOffsets, splicedLayout, true, "", nil
}

func wholeReadBackPadding(doc *Node, _ *Layout) ([]int, []int) {
	spanless, written := make([]int, len(doc.Children)), make([]int, len(doc.Children))
	for index, block := range doc.Children {
		spanless[index], written[index] = blockReadBackPadding(block)
	}
	return spanless, written
}

// blockReadBackPadding is the cells the parser pads reading block's rendering alone, spanless and
// as written, each on a read-back's own budget: -1 where the block does not render.
func blockReadBackPadding(block *Node) (spanless, written int) {
	doc := &Node{Type: "doc", Children: []*Node{block}}
	return renderingPadding(doc, 0), renderingPadding(doc, maxSpanCells)
}

// renderingPadding is the cells the parser pads reading doc's rendering with spanCells for its
// spans, counted on a read-back's budget (readBackBudget) whether or not the parse passes its limit,
// or -1 where doc does not render.
func renderingPadding(doc *Node, spanCells int) int {
	r, err := render(doc, spanCells)
	if err != nil {
		return -1
	}
	budget := readBackBudget()
	_, _ = parseUnstamped(r.b.String(), fromStart, true, budget)
	return budget.cells
}

func wholeLayoutMeasure(markdown string, _ *Layout) (int, int, int, DocumentSize) {
	measure := wholeParseMeasure(markdown)
	return measure.weight, measure.nodes, measure.padding, MeasureDocument(markdown)
}

// parseMeasure is what the whole parse MeasureDocument makes counts of markdown: the weight of
// its tree, where it finishes, the nodes its guard reads and the table padding on a write's budget.
type parseMeasure struct {
	weight, nodes, padding int
	// finished says the parse built its whole tree: no error, the guard not passed, no padding
	// refused.
	finished bool
}

func wholeParseMeasure(markdown string) parseMeasure {
	budget := NewWriteBudget()
	source := []byte(markdown)
	_, rest, unclosed := parseFrontmatterBlock(source)
	root, count, pc, err := blockReader.read(source[rest:], unclosed, budget, 0)
	measure := parseMeasure{nodes: budget.elements.nodes, padding: budget.cells}
	if err != nil || count == nil || count.passed() {
		return measure
	}
	if refused, _ := pc.Get(tablePaddingErrorKey).(error); refused != nil {
		return measure
	}
	for node := root; node != nil; node = nextInTree(root, node) {
		measure.weight += nodeWeight(node, source[rest:])
	}
	measure.finished = true
	return measure
}

func wholeReadsBack(_ *Node, _ *Layout, after *Node, _ []BlockRun) bool {
	_, err := ReadBack(after)
	return err == nil
}

func wholeMisreadVerdict(before *Node, _ *Layout, after *Node, _ []BlockRun) error {
	return RefuseMisreadWrite(before, after)
}

func wholeBlockMentions(markdown string, _ *Layout, origins text.Origins, resolver mentions.Resolver) ([]text.Located, error) {
	return mentions.Mentions(markdown, origins, resolver)
}

func wholeBlockQuestionBlocks(markdown string, _ *Layout) []QuestionBlock {
	return QuestionBlocks(markdown)
}

func wholeLayoutSince(doc *Node, _ *Layout) int {
	return DocumentSince(doc)
}

// sameRefusal reports whether two answers refuse alike: both nil, or both errors of one text
// (sameError) that agree on ErrSchema.
func sameRefusal(got, want error) bool {
	return sameError(got, want) && (got == nil || errors.Is(got, ErrSchema) == errors.Is(want, ErrSchema))
}
