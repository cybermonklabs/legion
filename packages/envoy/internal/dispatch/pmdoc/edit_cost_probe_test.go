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

// blockPrimitives is the edit-cost probe for the per-block operations an agent edit runs.
// Tests discover (*Layout).BlockPrimitivesForTest and its exported methods by reflection so
// they compile in the edit-cost Job's comparison checkout without those implementation symbols.
// A tree with no probe leaves each primitive to its whole stand-in; a probe that lacks a method
// fails the test that reads it.
//
// BlockPrimitivesForTest is a method of *Layout of type
// func() any, called on a zero Layout, and the value it answers has these methods, each taking and
// answering only types both trees have; a method of another type fails the test that reads it
// (primitive, headPrimitive). Where a method takes a *crdt.Doc and a *crdt.YXmlFragment, the
// fragment is that document's. The probe opens a transaction so the test needs no transaction
// type, while the production primitive runs in the edit's existing transaction.
// Every *Node a method answers is the caller's own.
//
//   - The streamed token.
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
//   - Block reads. ReadBlockInTransaction(doc *crdt.Doc, fragment *crdt.YXmlFragment, index int) (*Node, bool, error):
//     the top-level element at index read into an owned *Node by ReadUnshared's rules (a string
//     embed reads as text), and whether ReadInTransaction would refuse that block: its text holds
//     content other than a string or a format (an embed, binary, Any, JSON, a type). The error is
//     the refusal ReadUnshared gives reading that block.
//   - Locators that allocate nothing in proportion to document text. Each answers what the whole tree answers,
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
//   - Locators over the document a change makes: later operations see the batch's blocks as
//     earlier operations left them, with every other block streamed from the live document.
//     Each takes the change as runs []BlockRun over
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
//     again (docs' MarkQuote). MarkTreeRange(doc *Node, r Range, mark Mark) (*Node, error):
//     doc with mark written over the text r covers, which is the tree the document doc was read
//     from reads back as after MarkRange writes that mark over r, block ids included, with
//     MarkRange's own refusals for the same inputs.
//   - The touched-block read. ReadTouchedBlock(markdown string, layout *Layout, index int) ([]*Node, bool, error):
//     the server's read of the bytes of top-level block index of markdown, the rendering layout
//     was recorded with, at its position (the first block as the document's start, every other
//     with front matter off) with the document's footnote labels as stand-in definitions, and the
//     read's refusal; and whether the layout's records say those bytes read there as the whole
//     parse reads them. Where they say so and the whole parse reads the document, the nodes are
//     those ParseRendering of the whole markdown reads from the block's bytes (renderingBlocks),
//     block ids aside. StoredVerdictCause(layout *Layout, doc *Node) string: the cause the stored
//     read-back verdict from the blocks gives an edit of doc, the document layout was recorded
//     with, that leaves it as it stands, which runs the whole judgment, or "" where the blocks
//     decide the verdict; where the records do not say a block reads at its place, or the whole
//     parse refuses, that verdict or the agent edit's splice takes the whole path
//     (serverWholePath).
//     AgreeWithReadBack(before *Node, layout *Layout, doc *Node, first, last int, halves bool) *Node:
//     pmdoc.AgreeWithReadBack(before, doc, first, last, halves), from the touched blocks first to
//     last and the layout of before's whole render for the untouched ones.
//     StaleSpreads(before *Node, layout *Layout) (map[string]bool, bool): staleSpreads(before), from
//     the layout of before's whole render.
//   - Path-copying operations. Each answers what the method of the same name of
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
//   - UpdateDocument of the touched blocks has no method: no pmdoc test reads it; the docs
//     tests reach it through the edit path.
//   - The agent edit's splice. AgentSplice(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int):
//     Layout.Splice of the agent edit, narrowed (per-block span charges, G4 and G5 narrowed, the
//     verbatim-text decline): the markdown, offsets and layout RenderWithLayout answers for the new
//     document and ok, or ok false and the cause of the decline ("verbatim text" for uncontained
//     verbatim text); and the indexes in the new document of blocks it rendered beyond the runs' changed
//     and inserted ones (G5's later lists whose flag flips), ascending. read is Layout.Splice's.
//   - Read-back padding on the parser's count. ReadBackPadding(doc *Node, layout *Layout) ([]int, []int):
//     for each top-level block of doc, whose whole render recorded layout, the cells the parser
//     pads reading that block's spanless rendering (render(block, 0) parsed on readBackBudget),
//     and the cells it pads reading its ordinary rendering (render(block, maxSpanCells)).
//   - Element weights. LayoutMeasure(markdown string, layout *Layout) (int, int, int, DocumentSize):
//     over the blocks of markdown, the rendering layout was recorded with, the summed element
//     weight, the summed node count the parser's guard reads, the summed table padding on a write's
//     budget, and the DocumentSize those give, which is MeasureDocument(markdown)'s.
//     ReadsBack(before *Node, layout *Layout, after *Node, runs []BlockRun) bool: whether
//     ReadBack(after) succeeds, from the untouched blocks' readsBack the layout of before keeps and
//     the touched blocks' read-back on the budget the untouched ones seed; runs is the change from
//     before to after.
//   - The touched-block read-back verdict. MisreadVerdict(before *Node, layout *Layout, after *Node, runs []BlockRun) error:
//     RefuseMisreadWrite(before, after) from the touched blocks, the same refusal and text, or nil.
//   - Offsets. No method: AgentSplice and Layout.Splice return them.
//   - Per-block mention reads. BlockMentions(markdown string, layout *Layout, origins text.Origins, resolver mentions.Resolver) ([]text.Located, error):
//     the union of each block's mention candidates, offsets mapped to the document, resolved by
//     resolver: mentions.Mentions(markdown, origins, resolver). BlockQuestionBlocks(markdown string, layout *Layout) []QuestionBlock:
//     QuestionBlocks(markdown). LayoutSince(doc *Node, layout *Layout) int: the larger of the root
//     node's since and the largest block since layout keeps, DocumentSince(doc).
//   - Methods with no whole-document stand-in; tests fail when a required method is missing.
//     VerbatimTextCause(block *Node, first bool) string: the cause ("verbatim text") a
//     top-level block holding text the renderer writes as it stands gives, first saying whether it
//     is the document's first block, or "". ParseRenderingFragment(markdown string, frontMatter bool) (*Node, error):
//     parses one block's bytes as ParseRendering reads them, front matter recognised only
//     where frontMatter says. WholeWork(run func()) (int, int): runs run and answers how many times
//     it entered RefuseMisreadWrite's whole check and how many renders of a whole document it made
//     (renderDocument of a document, not ReadBackBlock's one-block wrapper).
//     BlockMentionsIn(markdown string, layout *Layout, first, last int, origins text.Origins, resolver mentions.Resolver) ([]text.Located, int, error)
//     and BlockQuestionBlocksIn(markdown string, layout *Layout, first, last int) ([]QuestionBlock, int):
//     the version's index reading the blocks a write derived:
//     mentions and the question blocks of the top-level blocks first to last, and of each block
//     after them the scan no longer stands at the recorded state of, with the last block read.
//     TasksRecorded(layout *Layout) (TaskProgress, bool): Layout.Tasks and whether the layout
//     records every block it is summed from.
//     BlockPointersOf(id, blockType string, attrs Attrs) []BlockPointer: the `block[]` references
//     one typed block holds, read off its id, type and attributes, which is what BlockPointers
//     lists for that block in a tree, the repeated-id rule aside.
//     Approval-carry reads. AskAttributeBlocks(layout *Layout, names []string) ([]int, bool):
//     the top-level blocks holding an ask block that carries one of names, in document order,
//     and whether the layout can say. MarkedCheckBlocks(layout *Layout) []int and
//     MarkedCheckIDs(layout *Layout, index int) []string: the top-level blocks holding a check
//     block that carries a mark (`subject` or `program` written), and the ids of those checks in
//     one of them, both in document order.
//     SpliceSum(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) ([32]byte, bool, string):
//     sha256.Sum256 of the markdown AgentSplice answers for that change, with AgentSplice's ok
//     and cause.
//     FindQuoteBare(doc *crdt.Doc, fragment *crdt.YXmlFragment, quote string, occurrence, near *int) (Range, error):
//     the quote locator for a caller that tries another locator after a miss - FindQuote's
//     range, and a miss that names no nearest block and reads no whole document.
//     Sparse-document methods, required directly by their tests.
//     SparseDocument(bounds []Range) (any, error): the sparse document an agent edit starts from
//     over a live document whose top-level blocks take bounds, each block a stand-in holding none
//     of its content; the other sparse methods take it as any. SparseFill(sparse any, index int,
//     block *Node) error: the stand-in at index given its block in place, refusing a place holding
//     no unfilled stand-in and a block of another size. SparseLiveIndex(sparse any, index int)
//     (int, bool, bool): the live block the block at index stands for, whether it stands for one,
//     and whether it is still unfilled. SparseSplicing(sparse any, index, deleted int, blocks
//     []*Node) any: that document with deleted blocks from index replaced by blocks, sharing every
//     other. SparseRuns(sparse any, liveBlocks int) ([]BlockRun, []*Node): the change from the live
//     document of liveBlocks blocks to that sparse document, as every per-block primitive takes a
//     change. BlockIDCensus(doc *crdt.Doc, fragment *crdt.YXmlFragment) (map[string]int, []int, error):
//     how many blocks of the live document carry each stored block id (blockIDCounts of the whole
//     tree) and the top-level index of every block EnsureBlockIDsCount would stamp anything in,
//     ascending, read in one streamed pass.
//     BlockIDCensusSize(doc *crdt.Doc, fragment *crdt.YXmlFragment) (ids, blocks, repairs int, error):
//     that same census with nothing copied out of it, which an allocation measure of the pass
//     itself calls: how many block ids it holds, how many top-level blocks, and how many of them a
//     stamp would write into. SparseStamp(doc *crdt.Doc, fragment *crdt.YXmlFragment, sparse any) (int, error):
//     EnsureBlockIDsCount of that sparse document against the census, giving the ids the whole
//     document's stamp gives and the count it gives.
//     SparseRepeatedBlockID(doc *crdt.Doc, fragment *crdt.YXmlFragment, live, next any, named *Node) error:
//     RepeatedBlockID(live, next, named) over the sparse document before and after one operation.
//     StreamedMarks(doc *crdt.Doc, fragment *crdt.YXmlFragment, touched []int, blocks []*Node) ([]string, []MarkAttrs, error):
//     the type and attributes of every mark the token pass reads beside its token, in document order,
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

// primitive selects the production probe or the actual whole computation for measurement and
// named base controls. Equality rows use frozen two-tree inputs through equalityPrimitive.
func primitive[F any](t testing.TB, p blockPrimitives, name string, standIn F) F {
	t.Helper()
	if !p.probe.IsValid() {
		return standIn
	}
	method := p.probe.MethodByName(name)
	if !method.IsValid() {
		t.Fatalf("missing probe method %s: BlockPrimitivesForTest answers %v, which has no method %s (%v)", name, p.probe.Type(), name, reflect.TypeOf(standIn))
	}
	if want := reflect.TypeOf(standIn); method.Type() != want {
		t.Fatalf("probe method %s is %v; the contract's is %v", name, method.Type(), want)
	}
	return method.Interface().(F)
}

// headPrimitive returns the required probe method name of type F, failing if it is missing.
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

// failAsExpectedAtBase prints `EDITCOST-EXPECTED <check> <row>` before failing the row.
// scripts/edit-cost-job/verdict reads the marker to distinguish an expected comparison-build
// failure from an unrelated one.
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
		_, refused = active.Load().readElement(element, readTextInTransaction, 1, true)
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

// wholeMarkTreeRange writes tree into a private Yjs document, marks it with MarkRange and reads
// it back. This supplies an independent whole-document answer for the tree operation.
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

func wholeReadTouchedBlock(markdown string, layout *Layout, index int) ([]*Node, bool, error) {
	groups, err := renderingBlocks(markdown, layout)
	if err != nil {
		return nil, true, err
	}
	if index < 0 || index >= len(groups) {
		return nil, true, fmt.Errorf("block %d of %d blocks", index, len(groups))
	}
	return groups[index], true, nil
}

// wholeStoredVerdictCause stands in for a tree that judges every stored version whole.
func wholeStoredVerdictCause(*Layout, *Node) string {
	return "the whole judgment"
}

// serverWholePath is the cause the server takes the whole path with for an edit of doc, the
// document r renders: the stored read-back verdict's (StoredVerdictCause), or, where that verdict
// decides from the blocks, the agent edit's decline before it splices, which a document whose
// labels fold takes; "" where neither takes it.
func serverWholePath(stored func(*Layout, *Node) string, agentSplice func(string, []BlockOffset, *Layout, []BlockRun, func(int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int), r editCostRendering, doc *Node) string {
	if cause := stored(r.layout, doc); cause != "" {
		return cause
	}
	keep := []BlockRun{{Edit: BlockKept, Blocks: len(r.layout.ends)}}
	if _, _, _, ok, why, _ := agentSplice(r.markdown, r.offsets, r.layout, keep, func(index int) (*Node, error) { return doc.Children[index], nil }); !ok {
		return why
	}
	return ""
}

// renderingBlocks is the whole parse of markdown, the rendering layout was recorded with, as
// ParseRendering reads it (the read-back's budget), its top-level nodes grouped by the layout's
// block whose bytes each starts in: the nodes each block's bytes read as in the whole document. A
// node that starts at no byte, the empty paragraph a parse gives a document whose bytes hold no
// block, is read from no block's bytes and stands in no group.
func renderingBlocks(markdown string, layout *Layout) ([][]*Node, error) {
	var starts []int
	tree, err := active.Load().parseMarkdown(blockReader, markdown, fromStart, dropLeadingMark, true, "", readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int, offsets markdownOffsets) {
		starts = startsInMarkdown(sourceStarts(doc, root, rest), offsets)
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
		if starts[index] < 0 {
			continue
		}
		block := 0
		for block < len(layout.ends)-1 && starts[index] > int(layout.ends[block]) {
			block++
		}
		groups[block] = append(groups[block], child)
	}
	return groups, nil
}

func wholeAgreeWithReadBack(before *Node, _ *Layout, doc *Node, first, last int, halves bool) *Node {
	return CurrentSchemaContext().AgreeWithReadBack(before, doc, first, last, halves)
}

func wholeStaleSpreads(before *Node, _ *Layout) (map[string]bool, bool) {
	return active.Load().staleSpreads(before, nil)
}

// ownCopy is doc's tree deep-copied: the document each whole operation below runs on, so that the
// answer a path-copying operation is held to cannot change with its input. A path-copying edit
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

// wholeAgentSplice adapts Layout.Splice, reporting no cause or extra rendered neighbour.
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
	r, err := active.Load().render(doc, spanCells)
	if err != nil {
		return -1
	}
	budget := readBackBudget()
	_, _ = active.Load().parseMarkdown(blockReader, r.b.String(), fromStart, dropLeadingMark, true, "", budget, nil)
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
	root, count, pc, err := blockReader.readWithManifest(active.Load(), source[rest:], unclosed, budget, 0)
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
