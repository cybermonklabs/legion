package pmdoc

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/yuin/goldmark/ast"
)

// blockPrimitives is the edit-cost probe for the per-block operations an agent edit runs.
// Tests discover (*Layout).BlockPrimitivesForTest and its exported methods by reflection so
// they compile in the edit-cost Job's comparison checkout without those implementation symbols.
// A missing probe or method leaves that primitive unavailable.
//
// BlockPrimitivesForTest is a method of *Layout of type
// func() any, called on a zero Layout, and the value it answers has these methods, each taking and
// answering only types both trees have; a method of another type fails the test that reads it
// (primitive, headPrimitive).
// Every *Node a method answers is the caller's own.
//
//   - The touched-block parse. ParseTouchedBlocks(markdown string, layout *Layout, touched []int) ([]*Node, error):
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
//     (renderDocument of a document, not ReadBackBlock's or renderSpanless' one-block wrappers).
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
//     Sparse-document methods, required directly by their tests.
//     SparseStandIn(index, size int) *Node: the block a sparse
//     document stands in for the live document's top-level block index, size ProseMirror positions
//     long, holding none of its content. SparseFill(standIn, block *Node) error: that stand-in
//     given its block in place, refusing a node that is no unfilled stand-in and a block of
//     another size. SparseLiveIndex(node *Node) (int, bool, bool): the live block a node stands
//     for, whether it stands for one, and whether it is still unfilled.
//     SparseRuns(doc *Node, liveBlocks int) ([]BlockRun, []*Node): the change from the live
//     document of liveBlocks blocks to that sparse document, as every per-block primitive takes a
//     change.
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

// primitive returns the probe's method name, of standIn's type, or the whole computation standIn
// when the method is unavailable. The same parity test can therefore run in either checkout.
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

// The whole computations that stand in for each primitive where the tree holds none.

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
	tree, err := parseMarkdown(blockReader, markdown, fromStart, dropLeadingMark, true, "", readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int, offsets markdownOffsets) {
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
	r, err := render(doc, spanCells)
	if err != nil {
		return -1
	}
	budget := readBackBudget()
	_, _ = parseUnstamped(r.b.String(), budget)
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
