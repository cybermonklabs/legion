package pmdoc

import (
	"errors"
	"fmt"
	"testing"
	"unsafe"

	"github.com/reearth/ygo/crdt"
)

// An agent edit runs docs' batch over a sparse
// document whose untouched top-level blocks are stand-ins, and must answer exactly what the same
// batch over the whole document answers. The tests below hold that: what a stand-in is (its size,
// its identity and its place), what an operation answers over a document holding them, what the
// change from the live document to the one the operations left reads as (SparseRuns), and that a
// step needing a block no edit read refuses rather than answering as if the block were empty.

// TestANodeStaysInItsSizeClass holds the stand-in's two fields (live and span) to costing no
// allocation: a Node holding them falls in the size class Go's allocator gives the node's content
// alone, the fields before them (Type, Attrs, Text, Marks and Children), so a stand-in makes no
// node of any document this package reads cost a larger class. The classes are compared rather
// than a size named, since the content is the schema's to grow.
func TestANodeStaysInItsSizeClass(t *testing.T) {
	t.Parallel()
	content, size := unsafe.Offsetof(Node{}.live), unsafe.Sizeof(Node{})
	if contentClass, class := goSizeClassOf(t, content), goSizeClassOf(t, size); class != contentClass {
		t.Errorf("a Node is %d bytes, in Go's %d-byte size class, where its content, %d bytes, is in the %d-byte class: the stand-in's fields must cost no larger class",
			size, class, content, contentClass)
	}
}

// goSizeClasses is the start of the Go runtime's small-object size classes in bytes
// (runtime/sizeclasses.go), enough to hold a Node.
var goSizeClasses = [...]uintptr{8, 16, 24, 32, 48, 64, 80, 96, 112, 128, 144, 160, 176, 192, 208, 224, 240, 256, 288, 320, 352, 384, 416, 448, 480, 512}

// goSizeClassOf is the size class Go's allocator gives an object of size bytes.
func goSizeClassOf(t *testing.T, size uintptr) uintptr {
	t.Helper()
	for _, class := range goSizeClasses {
		if size <= class {
			return class
		}
	}
	t.Fatalf("%d bytes is past the size classes this test lists", size)
	return 0
}

// TestAStandInIsALeafOfItsSize holds what a stand-in answers before it is filled: its live index,
// that it is unfilled, the positions it takes wherever a size or a walk reads it, and that it
// equals a stand-in for the same block of the same document and nothing else.
func TestAStandInIsALeafOfItsSize(t *testing.T) {
	t.Parallel()
	standIn := StandIn(3, 17)
	if index, ok := standIn.LiveIndex(); !ok || index != 3 {
		t.Errorf("the stand-in for block 3 answers live index %d, %v; want 3, true", index, ok)
	}
	if !standIn.Unfilled() {
		t.Error("a stand-in no Fill was given answers Unfilled false")
	}
	if size := nodeSize(standIn); size != 17 {
		t.Errorf("a stand-in of 17 positions measures %d", size)
	}
	if count, _ := walkedDimensions(standIn); count != 1 {
		t.Errorf("a walk of a stand-in visits %d nodes; want 1, as it visits one leaf", count)
	}
	visited := 0
	walk(document(paragraphOf(textOf("Before.")), StandIn(1, 17)), func(node *Node, _ []int, pos, end int) bool {
		visited++
		if node.Unfilled() && (pos != 9 || end != 26) {
			t.Errorf("the stand-in after a paragraph of 9 positions stands at %d-%d; want 9-26", pos, end)
		}
		return true
	})
	if visited != 4 {
		t.Errorf("a walk of a document of one paragraph and one stand-in visits %d nodes; want 4", visited)
	}

	ordinary := paragraphOf(textOf("Ordinary."))
	if index, ok := ordinary.LiveIndex(); ok {
		t.Errorf("an ordinary node answers live index %d, true; it stands for no live block", index)
	}
	if ordinary.Unfilled() {
		t.Error("an ordinary node answers Unfilled true")
	}
	if (*Node)(nil).Unfilled() {
		t.Error("no node answers Unfilled true")
	}

	for _, row := range []struct {
		name  string
		other *Node
		equal bool
	}{
		{"the same block of the same size", StandIn(3, 17), true},
		{"another block of the same size", StandIn(4, 17), false},
		{"the same block of another size", StandIn(3, 18), false},
		{"an ordinary node", paragraphOf(textOf("Seventeen len")), false},
	} {
		if got := standIn.Equal(row.other); got != row.equal {
			t.Errorf("a stand-in equals %s: %v; want %v", row.name, got, row.equal)
		}
		if got := row.other.Equal(standIn); got != row.equal {
			t.Errorf("%s equals a stand-in: %v; want %v", row.name, got, row.equal)
		}
	}

	for _, row := range []struct {
		name  string
		index int
		size  int
	}{{"a negative index", -1, 2}, {"a negative size", 0, -1}} {
		if got := StandIn(row.index, row.size); got != nil {
			t.Errorf("a stand-in of %s is %v; no block of any document has one, so it is no node", row.name, got)
		}
	}
}

// TestFillGivesAStandInItsBlock holds that a stand-in takes its block in place, so every tree
// holding its pointer holds the block, that it keeps the block it stands for, and that it refuses
// a block it does not stand for.
func TestFillGivesAStandInItsBlock(t *testing.T) {
	t.Parallel()
	whole := document(paragraphOf(textOf("First.")), headingOf(2, "Second"), paragraphOf(textOf("Third.")))
	sparse := sparseOf(whole)
	shared := document(sparse.Children...)
	block := cloneNode(whole.Children[1])
	if err := sparse.Children[1].Fill(block); err != nil {
		t.Fatalf("fill block 1: %v", err)
	}
	if !sparse.Children[1].Equal(whole.Children[1]) {
		t.Error("a filled stand-in does not read as the block it was given")
	}
	if !shared.Children[1].Equal(whole.Children[1]) {
		t.Error("a tree sharing the stand-in's pointer does not hold the block the fill gave it")
	}
	if index, ok := sparse.Children[1].LiveIndex(); !ok || index != 1 {
		t.Errorf("a filled stand-in answers live index %d, %v; want 1, true", index, ok)
	}
	if sparse.Children[1].Unfilled() {
		t.Error("a filled stand-in answers Unfilled true")
	}
	if size := nodeSize(sparse.Children[1]); size != nodeSize(whole.Children[1]) {
		t.Errorf("a filled stand-in measures %d; its block measures %d", size, nodeSize(whole.Children[1]))
	}
	if _, ok := cloneNode(sparse.Children[1]).LiveIndex(); ok {
		t.Error("a copy of a filled stand-in stands for a live block; a copy is a block the edit changed")
	}
	if _, ok := shallowCopy(sparse.Children[1]).LiveIndex(); ok {
		t.Error("a shallow copy of a filled stand-in stands for a live block")
	}

	for _, row := range []struct {
		name string
		node *Node
		with *Node
	}{
		{"a stand-in filled already", sparse.Children[1], cloneNode(whole.Children[1])},
		{"an ordinary node", paragraphOf(textOf("Ordinary.")), cloneNode(whole.Children[1])},
		{"a block of another size", StandIn(0, 99), cloneNode(whole.Children[0])},
		{"no block at all", StandIn(0, 8), nil},
		{"an unfilled stand-in", StandIn(0, 8), StandIn(0, 8)},
	} {
		if err := row.node.Fill(row.with); err == nil {
			t.Errorf("filling %s was accepted; it is a fault, not a block to keep", row.name)
		} else if !errors.Is(err, ErrStandIn) {
			t.Errorf("filling %s answers %v; want ErrStandIn", row.name, err)
		}
	}
}

// TestASparseDocumentIsValidOnlyWhereItsStandInsStandAtTheTop holds ValidateDocument's rule: a
// stand-in is a document's own child and nothing else, and validating one costs nothing.
func TestASparseDocumentIsValidOnlyWhereItsStandInsStandAtTheTop(t *testing.T) {
	t.Parallel()
	whole := document(paragraphOf(textOf("First.")), headingOf(2, "Second"))
	if _, err := ValidateDocument(sparseOf(whole), "test"); err != nil {
		t.Errorf("a sparse document is refused: %v", err)
	}
	nested := document(&Node{Type: "blockquote", Children: []*Node{StandIn(0, 4)}})
	_, err := ValidateDocument(nested, "test")
	if err == nil || !errors.Is(err, ErrSchema) {
		t.Errorf("a stand-in inside a blockquote answers %v; want ErrSchema", err)
	}
}

// TestTheOperationsOnASparseDocumentAnswerWhatTheWholeTreeAnswers is the parity of docs' batch
// over a sparse document: for every corpus document and every top-level block, each operation
// docs/edits.go applies, run over the whole tree and over a sparse document with that block (and,
// where the row needs a second, the block it is moved beside) filled, answers the same tree - once
// every stand-in the answer still holds is filled from the whole tree - and the same error. The
// same operation over a range inside a block no edit read answers ErrStandIn and no tree.
func TestTheOperationsOnASparseDocumentAnswerWhatTheWholeTreeAnswers(t *testing.T) {
	t.Parallel()
	for _, named := range corpusTrees(t) {
		t.Run(named.name, func(t *testing.T) {
			t.Parallel()
			whole := named.tree
			for index := range whole.Children {
				for _, row := range sparseOperationRows(whole, index) {
					runSparseOperationRow(t, whole, index, row)
				}
			}
		})
	}
}

// sparseOperationRow is one operation of docs' batch, run over a document whose blocks fills are
// filled in: the answer is the tree it leaves, whether it applied at all, and its refusal.
type sparseOperationRow struct {
	name  string
	fills []int
	run   func(valid ValidDocument) (*Node, bool, error)
	// standIn says the row's range lies inside a block the fills leave unfilled, so a sparse
	// document answers ErrStandIn where the whole tree answers a tree.
	standIn bool
}

// sparseOperationRows is each operation docs/edits.go applies to the top-level block index of
// whole, and the same operation aimed at a block no edit reads.
func sparseOperationRows(whole *Node, index int) []sparseOperationRow {
	block := whole.Children[index]
	start := 0
	for _, before := range whole.Children[:index] {
		start += nodeSize(before)
	}
	end := start + nodeSize(block)
	own := Range{From: start, To: end}
	id := block.ID()
	fills := []int{index}
	rows := []sparseOperationRow{
		{name: "delete the block by id", fills: fills, run: func(valid ValidDocument) (*Node, bool, error) {
			return applied(valid.DeleteBlock(id))
		}},
		{name: "retype the block to a callout", fills: fills, run: func(valid ValidDocument) (*Node, bool, error) {
			return applied(valid.RetypeBlock(id, "callout", map[string]any{"kind": "warning", "title": "Retyped"}))
		}},
		{name: "the block's descendant ids", fills: fills, run: func(valid ValidDocument) (*Node, bool, error) {
			_, err := valid.BlockDescendantIDs(id)
			return nil, false, err
		}},
	}
	if _, typed := typedBlock(block.Type); typed && id != "" {
		rows = append(rows,
			sparseOperationRow{name: "set block attributes on the typed block", fills: fills, run: func(valid ValidDocument) (*Node, bool, error) {
				return applied(valid.SetBlockAttributes(id, nil))
			}},
			sparseOperationRow{name: "set block body on the typed block", fills: fills, run: func(valid ValidDocument) (*Node, bool, error) {
				return applied(valid.SetBlockBody(id, block.Children, nil))
			}},
		)
	}
	for _, text := range textblockRangesIn(whole, own, 2) {
		short := Range{From: text.From, To: min(text.To, text.From+3)}
		rows = append(rows,
			sparseOperationRow{name: fmt.Sprintf("splice a short text over %d-%d", short.From, short.To), fills: fills, run: func(valid ValidDocument) (*Node, bool, error) {
				return applied(valid.Splice(short, document(paragraphOf(textOf("spliced")))))
			}},
			sparseOperationRow{name: fmt.Sprintf("delete the textblock at %d-%d", text.From, text.To), fills: fills, run: func(valid ValidDocument) (*Node, bool, error) {
				return valid.DeleteTextblock(text)
			}},
			sparseOperationRow{name: fmt.Sprintf("the block boundary before %d-%d", text.From, text.To), fills: fills, run: func(valid ValidDocument) (*Node, bool, error) {
				_, err := valid.BlockBoundary(text, false)
				return nil, false, err
			}},
			sparseOperationRow{name: fmt.Sprintf("the block boundary after %d-%d", text.From, text.To), fills: fills, run: func(valid ValidDocument) (*Node, bool, error) {
				_, err := valid.BlockBoundary(text, true)
				return nil, false, err
			}},
			sparseOperationRow{name: fmt.Sprintf("insert a paragraph at the block boundary after %d-%d", text.From, text.To), fills: fills, run: func(valid ValidDocument) (*Node, bool, error) {
				boundary, err := valid.BlockBoundary(text, true)
				if err != nil {
					return nil, false, err
				}
				return applied(valid.InsertAt(boundary, document(paragraphOf(textOf("inserted")))))
			}},
			sparseOperationRow{name: fmt.Sprintf("the list boundary after %d-%d", text.From, text.To), fills: fills, run: func(valid ValidDocument) (*Node, bool, error) {
				_, err := valid.ListBoundary(text, true)
				return nil, false, err
			}},
			sparseOperationRow{name: fmt.Sprintf("insert table rows beside %d-%d", text.From, text.To), fills: fills, run: func(valid ValidDocument) (*Node, bool, error) {
				return valid.InsertTableRows(text, "| inserted | row |", true, NewWriteBudget())
			}},
			sparseOperationRow{name: fmt.Sprintf("mark the text at %d-%d", text.From, text.To), fills: fills, run: func(valid ValidDocument) (*Node, bool, error) {
				return applied(MarkTreeRange(valid.Node(), text, Mark{Type: "proofFlagged", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("f1")}}}))
			}},
		)
	}
	// A move needs the block it moves beside as well: its own target range is a position the move
	// reads, and the block holding it is one the edit read.
	for _, beside := range []int{index - 1, index + 1} {
		if beside < 0 || beside >= len(whole.Children) {
			continue
		}
		at, after := blockRangeIn(whole, beside), beside > index
		rows = append(rows, sparseOperationRow{
			name:  fmt.Sprintf("move the block beside block %d (after %v)", beside, after),
			fills: []int{index, beside},
			run: func(valid ValidDocument) (*Node, bool, error) {
				return applied(valid.MoveBlock(id, at, after))
			},
		})
	}
	// The same operations over a range inside a block the edit did not read: a document of one
	// block has none, and every other document has the block before or after this one.
	unread := -1
	for _, other := range []int{index + 1, index - 1} {
		if unread < 0 && other >= 0 && other < len(whole.Children) && nodeSize(whole.Children[other]) > 2 {
			unread = other
		}
	}
	if unread < 0 {
		return rows
	}
	inside := blockRangeIn(whole, unread)
	inside = Range{From: inside.From + 1, To: inside.To - 1}
	// A mark from inside the block the edit read over the whole unread block, ending or starting
	// at the unread block's edge, covers that block's text though neither end lies inside it.
	other := blockRangeIn(whole, unread)
	covering := Range{From: own.From + 1, To: other.To}
	if unread < index {
		covering = Range{From: other.From, To: own.To - 1}
	}
	rows = append(rows,
		sparseOperationRow{name: fmt.Sprintf("mark a range covering the unread block %d whole", unread), fills: fills, standIn: true, run: func(valid ValidDocument) (*Node, bool, error) {
			return applied(MarkTreeRange(valid.Node(), covering, Mark{Type: "proofFlagged", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("f1")}}}))
		}},
		sparseOperationRow{name: fmt.Sprintf("splice inside the unread block %d", unread), fills: fills, standIn: true, run: func(valid ValidDocument) (*Node, bool, error) {
			return applied(valid.Splice(inside, document(paragraphOf(textOf("spliced")))))
		}},
		sparseOperationRow{name: fmt.Sprintf("delete the textblock inside the unread block %d", unread), fills: fills, standIn: true, run: func(valid ValidDocument) (*Node, bool, error) {
			return valid.DeleteTextblock(inside)
		}},
		sparseOperationRow{name: fmt.Sprintf("the block boundary inside the unread block %d", unread), fills: fills, standIn: true, run: func(valid ValidDocument) (*Node, bool, error) {
			_, err := valid.BlockBoundary(inside, true)
			return nil, false, err
		}},
		sparseOperationRow{name: fmt.Sprintf("the list boundary inside the unread block %d", unread), fills: fills, standIn: true, run: func(valid ValidDocument) (*Node, bool, error) {
			_, err := valid.ListBoundary(inside, true)
			return nil, false, err
		}},
		sparseOperationRow{name: fmt.Sprintf("insert table rows inside the unread block %d", unread), fills: fills, standIn: true, run: func(valid ValidDocument) (*Node, bool, error) {
			return valid.InsertTableRows(inside, "| inserted | row |", true, NewWriteBudget())
		}},
		sparseOperationRow{name: fmt.Sprintf("move the block inside the unread block %d", unread), fills: fills, standIn: true, run: func(valid ValidDocument) (*Node, bool, error) {
			return applied(valid.MoveBlock(id, inside, true))
		}},
		sparseOperationRow{name: fmt.Sprintf("mark the text inside the unread block %d", unread), fills: fills, standIn: true, run: func(valid ValidDocument) (*Node, bool, error) {
			return applied(MarkTreeRange(valid.Node(), inside, Mark{Type: "proofFlagged", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("f1")}}}))
		}},
		sparseOperationRow{name: "delete a block no document holds", fills: fills, standIn: true, run: func(valid ValidDocument) (*Node, bool, error) {
			return applied(valid.DeleteBlock("no-such-block"))
		}},
	)
	return rows
}

// runSparseOperationRow runs one row over the whole tree and over the sparse document its fills
// name, and holds the two to one answer.
func runSparseOperationRow(t *testing.T, whole *Node, index int, row sparseOperationRow) {
	t.Helper()
	wholeValid, err := ValidateDocument(cloneNode(whole), "test")
	if err != nil {
		t.Fatalf("the whole tree is no document: %v", err)
	}
	wantTree, wantApplied, wantErr := row.run(wholeValid)

	sparse := sparseOf(whole)
	for _, fill := range row.fills {
		if err := sparse.Children[fill].Fill(cloneNode(whole.Children[fill])); err != nil {
			t.Fatalf("fill block %d: %v", fill, err)
		}
	}
	sparseValid, err := ValidateDocument(sparse, "test")
	if err != nil {
		t.Fatalf("block %d: the sparse document is no document: %v", index, err)
	}
	gotTree, gotApplied, gotErr := row.run(sparseValid)

	where := fmt.Sprintf("block %d, %s", index, row.name)
	if row.standIn {
		if !errors.Is(gotErr, ErrStandIn) {
			t.Errorf("%s: answers %v; want ErrStandIn, since the range lies in a block the edit did not read", where, gotErr)
		}
		if gotTree != nil {
			t.Errorf("%s: answers a tree beside its refusal", where)
		}
		return
	}
	if gotApplied != wantApplied {
		t.Errorf("%s: applied %v on the sparse document and %v on the whole tree", where, gotApplied, wantApplied)
	}
	if diff := errorDiff(wantErr, gotErr); diff != "" {
		t.Errorf("%s: %s", where, diff)
	}
	if gotTree == nil || wantTree == nil {
		if (gotTree == nil) != (wantTree == nil) {
			t.Errorf("%s: a tree on one document and none on the other (sparse %v, whole %v)", where, gotTree != nil, wantTree != nil)
		}
		return
	}
	if err := fillRemaining(gotTree, whole); err != nil {
		t.Fatalf("%s: %v", where, err)
	}
	if !gotTree.Equal(wantTree) {
		t.Errorf("%s: the sparse document answers %q; the whole tree answers %q", where, renderedOrNil(gotTree), renderedOrNil(wantTree))
	}
}

// TestSparseRunsReadTheChangeTheOperationsLeft holds SparseRuns over the changes an operation
// leaves of a sparse document: the runs and blocks it answers make, of the live document, the
// document the operations left.
func TestSparseRunsReadTheChangeTheOperationsLeft(t *testing.T) {
	t.Parallel()
	whole := document(
		paragraphOf(textOf("Zero.")),
		paragraphOf(textOf("One.")),
		paragraphOf(textOf("Two.")),
		paragraphOf(textOf("Three.")),
	)
	changed := paragraphOf(textOf("Changed."))
	inserted := paragraphOf(textOf("Inserted."))
	for _, row := range []struct {
		name     string
		children func(sparse []*Node) []*Node
		runs     []BlockRun
		blocks   []*Node
	}{
		{
			name:     "every block kept",
			children: func(sparse []*Node) []*Node { return sparse },
			runs:     []BlockRun{{Edit: BlockKept, Blocks: 4}},
		},
		{
			name:     "one block changed",
			children: func(sparse []*Node) []*Node { return []*Node{sparse[0], changed, sparse[2], sparse[3]} },
			runs:     []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockChanged, Blocks: 1}, {Edit: BlockKept, Blocks: 2}},
			blocks:   []*Node{changed},
		},
		{
			name:     "one block inserted",
			children: func(sparse []*Node) []*Node { return []*Node{sparse[0], inserted, sparse[1], sparse[2], sparse[3]} },
			runs:     []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 3}},
			blocks:   []*Node{inserted},
		},
		{
			name:     "one block deleted",
			children: func(sparse []*Node) []*Node { return []*Node{sparse[0], sparse[2], sparse[3]} },
			runs:     []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockDeleted, Blocks: 1}, {Edit: BlockKept, Blocks: 2}},
		},
		{
			name:     "one block split in two",
			children: func(sparse []*Node) []*Node { return []*Node{sparse[0], changed, inserted, sparse[2], sparse[3]} },
			runs:     []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockChanged, Blocks: 1}, {Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 2}},
			blocks:   []*Node{changed, inserted},
		},
		{
			name:     "two blocks joined into one",
			children: func(sparse []*Node) []*Node { return []*Node{sparse[0], changed, sparse[3]} },
			runs:     []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockChanged, Blocks: 1}, {Edit: BlockDeleted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}},
			blocks:   []*Node{changed},
		},
		{
			name:     "the document emptied and written again",
			children: func([]*Node) []*Node { return []*Node{changed} },
			runs:     []BlockRun{{Edit: BlockChanged, Blocks: 1}, {Edit: BlockDeleted, Blocks: 3}},
			blocks:   []*Node{changed},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sparse := sparseOf(whole)
			next := document(row.children(sparse.Children)...)
			runs, blocks := sparseRuns(next, len(whole.Children))
			if fmt.Sprint(runs) != fmt.Sprint(row.runs) {
				t.Errorf("the change reads as %v; want %v", runs, row.runs)
			}
			if len(blocks) != len(row.blocks) {
				t.Fatalf("the change brings %d blocks; want %d", len(blocks), len(row.blocks))
			}
			for index, block := range blocks {
				if block != row.blocks[index] {
					t.Errorf("block %d of the change is not the node the document holds", index)
				}
			}
			built, err := substitutedTree(cloneNode(whole), runs, blocks)
			if err != nil {
				t.Fatalf("the runs do not cover the live document: %v", err)
			}
			filled := cloneSparse(next)
			if err := fillRemaining(filled, whole); err != nil {
				t.Fatal(err)
			}
			if !built.Equal(filled) {
				t.Errorf("the live document with the runs applied is %q; the sparse document holds %q", renderedOrNil(built), renderedOrNil(filled))
			}
		})
	}

	// A block a move left where no kept block stands for it is a deletion and an insertion, which
	// is how BlockRun reads a move.
	sparse := sparseOf(whole)
	for index, child := range sparse.Children {
		if err := child.Fill(cloneNode(whole.Children[index])); err != nil {
			t.Fatal(err)
		}
	}
	moved := document(sparse.Children[0], sparse.Children[2], sparse.Children[1], sparse.Children[3])
	runs, blocks := sparseRuns(moved, len(whole.Children))
	built, err := substitutedTree(cloneNode(whole), runs, blocks)
	if err != nil {
		t.Fatalf("the runs of a move do not cover the live document: %v", err)
	}
	if !built.Equal(moved) {
		t.Errorf("a move reads as %v, which makes %q; the document holds %q", runs, renderedOrNil(built), renderedOrNil(moved))
	}
}

// TestAMoveTowardTheStartWritesOnlyTheMovedBlock: a block moved toward the start reads as the
// insertion of that block and the deletion of its old place, and the blocks it passes are kept, so
// a write of the change re-creates the moved block alone and none a browser may be typing into.
// The moved block is the one the edit read; where keeping it or the block it passed keeps as many
// blocks, the block the edit did not read is the one kept. A move toward the end reads the same way.
func TestAMoveTowardTheStartWritesOnlyTheMovedBlock(t *testing.T) {
	t.Parallel()
	whole := document(
		paragraphOf(textOf("Zero.")),
		paragraphOf(textOf("One.")),
		paragraphOf(textOf("Two.")),
		paragraphOf(textOf("Three.")),
	)
	for _, row := range []struct {
		name  string
		order []int
		runs  []BlockRun
		moved int
	}{
		{
			name:  "the last block moved to the start",
			order: []int{3, 0, 1, 2},
			runs:  []BlockRun{{Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 3}, {Edit: BlockDeleted, Blocks: 1}},
			moved: 3,
		},
		{
			name:  "the last block moved up past two",
			order: []int{0, 3, 1, 2},
			runs:  []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 2}, {Edit: BlockDeleted, Blocks: 1}},
			moved: 3,
		},
		{
			name:  "the last block moved up past one",
			order: []int{0, 1, 3, 2},
			runs:  []BlockRun{{Edit: BlockKept, Blocks: 2}, {Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}, {Edit: BlockDeleted, Blocks: 1}},
			moved: 3,
		},
		{
			name:  "the first block moved to the end",
			order: []int{1, 2, 3, 0},
			runs:  []BlockRun{{Edit: BlockDeleted, Blocks: 1}, {Edit: BlockKept, Blocks: 3}, {Edit: BlockInserted, Blocks: 1}},
			moved: 0,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sparse := sparseOf(whole)
			if err := sparse.Children[row.moved].Fill(cloneNode(whole.Children[row.moved])); err != nil {
				t.Fatal(err)
			}
			children := make([]*Node, 0, len(row.order))
			for _, index := range row.order {
				children = append(children, sparse.Children[index])
			}
			moved := document(children...)
			runs, blocks := sparseRuns(moved, len(whole.Children))
			if fmt.Sprint(runs) != fmt.Sprint(row.runs) {
				t.Errorf("the move reads as %v; want %v", runs, row.runs)
			}
			if len(blocks) != 1 || blocks[0] != sparse.Children[row.moved] {
				t.Fatalf("the move brings %d blocks; want block %d alone", len(blocks), row.moved)
			}
			built, err := substitutedTree(cloneNode(whole), runs, blocks)
			if err != nil {
				t.Fatalf("the runs of the move do not cover the live document: %v", err)
			}
			filled := cloneSparse(moved)
			if err := fillRemaining(filled, whole); err != nil {
				t.Fatal(err)
			}
			if !built.Equal(filled) {
				t.Errorf("the move reads as %v, which makes %q; the document holds %q", runs, renderedOrNil(built), renderedOrNil(filled))
			}
		})
	}
}

// TestUpdateDocumentBlocksWritesOnlyTheBlocksTheEditRead checks the sparse updater: a write
// of the change an operation made reads none of the blocks the edit did not read, and leaves the
// live document holding what the same operation over the whole tree leaves.
func TestUpdateDocumentBlocksWritesOnlyTheBlocksTheEditRead(t *testing.T) {
	t.Parallel()
	for _, named := range corpusTrees(t) {
		t.Run(named.name, func(t *testing.T) {
			t.Parallel()
			whole := named.tree
			index := len(whole.Children) / 2
			text := textblockRangesIn(whole, blockRangeIn(whole, index), 1)
			if len(text) == 0 {
				t.Skip("the block holds no textblock to splice in")
			}
			doc, fragment := yjsDocument(t, whole)
			sparse := sparseOf(whole)
			if err := sparse.Children[index].Fill(cloneNode(whole.Children[index])); err != nil {
				t.Fatalf("fill block %d: %v", index, err)
			}
			valid, err := ValidateDocument(sparse, "test")
			if err != nil {
				t.Fatalf("the sparse document is no document: %v", err)
			}
			next, err := valid.Splice(text[0], document(paragraphOf(textOf("spliced"))))
			if err != nil {
				t.Fatalf("splice block %d: %v", index, err)
			}
			nextValid, err := ValidateDocument(next, "test")
			if err != nil {
				t.Fatalf("the spliced sparse document is no document: %v", err)
			}
			runs, blocks := sparseRuns(next, len(whole.Children))
			if _, ok := newBlocks(runs, len(whole.Children)); !ok {
				t.Fatalf("the change %v does not cover the live document's %d blocks", runs, len(whole.Children))
			}
			if err := doc.TransactE(func(txn *crdt.Transaction) error {
				return UpdateDocumentBlocks(txn, fragment, nextValid.Sparse(), runs)
			}); err != nil {
				t.Fatalf("write the change: %v", err)
			}
			var stored *Node
			if err := doc.TransactE(func(txn *crdt.Transaction) error {
				var err error
				stored, err = ReadInTransaction(txn, fragment)
				return err
			}); err != nil {
				t.Fatalf("read the document back: %v", err)
			}
			wholeValid, err := ValidateDocument(cloneNode(whole), "test")
			if err != nil {
				t.Fatalf("the whole tree is no document: %v", err)
			}
			want, err := wholeValid.Splice(text[0], document(paragraphOf(textOf("spliced"))))
			if err != nil {
				t.Fatalf("splice the whole tree: %v", err)
			}
			// The two are compared as the document holds them, so that a read's own rules - a
			// typed block's written defaults among them - are the same on both sides.
			wantDoc, wantFragment := yjsDocument(t, want)
			var wantStored *Node
			if err := wantDoc.TransactE(func(txn *crdt.Transaction) error {
				var err error
				wantStored, err = ReadInTransaction(txn, wantFragment)
				return err
			}); err != nil {
				t.Fatalf("read the whole operation's document back: %v", err)
			}
			if !stored.Equal(wantStored) {
				t.Errorf("the document holds %q after the block write; the whole operation leaves %q", renderedOrNil(stored), renderedOrNil(wantStored))
			}
			if len(blocks) != 1 || blocks[0] != next.Children[index] {
				t.Errorf("the change brings %d blocks; want the one block the splice changed", len(blocks))
			}
			// A write of a block no edit read would empty that block, so it is refused rather
			// than written.
			unread, unreadBlocks := []BlockRun{{Edit: BlockChanged, Blocks: len(whole.Children)}}, sparseOf(whole).Children
			if err := doc.TransactE(func(txn *crdt.Transaction) error {
				return UpdateDocumentBlocks(txn, fragment, ValidDocument{doc: document(unreadBlocks...)}.Sparse(), unread)
			}); !errors.Is(err, ErrStandIn) {
				t.Errorf("writing the blocks the edit did not read answers %v; want ErrStandIn", err)
			}
		})
	}
}

// TestTheWholeDocumentReadersRefuseASparseDocument holds that a step reading the whole document
// refuses one holding a block no edit read, rather than answering as if that block were empty.
func TestTheWholeDocumentReadersRefuseASparseDocument(t *testing.T) {
	t.Parallel()
	whole := document(paragraphOf(textOf("First.")), headingOf(2, "Second"), paragraphOf(textOf("Third.")))
	sparse := sparseOf(whole)
	if err := sparse.Children[0].Fill(cloneNode(whole.Children[0])); err != nil {
		t.Fatalf("fill block 0: %v", err)
	}
	valid, err := ValidateDocument(sparse, "test")
	if err != nil {
		t.Fatalf("the sparse document is no document: %v", err)
	}
	doc, fragment := yjsDocument(t, whole)
	for _, row := range []struct {
		name string
		run  func() error
	}{
		{"Render", func() error { _, err := Render(sparse); return err }},
		{"RenderWithBlockOffsets", func() error { _, _, err := RenderWithBlockOffsets(sparse); return err }},
		{"RenderWithLayout", func() error { _, _, _, err := RenderWithLayout(sparse); return err }},
		{"EncodeTokenJSON", func() error { _, err := EncodeTokenJSON(sparse, nil); return err }},
		{"TokenJSON", func() error { _, err := valid.TokenJSON(nil); return err }},
		{"ReadBack", func() error { _, err := ReadBack(sparse); return err }},
		{"RefuseMisreadWrite", func() error { return RefuseMisreadWrite(whole, sparse) }},
		{"the quote finder", func() error { _, err := valid.QuoteFinder().Find("First", nil, nil); return err }},
		{"FindQuote", func() error { _, err := FindQuote(sparse, "First", nil, nil); return err }},
		{"FindHeading", func() error { _, err := valid.FindHeading("Second", nil); return err }},
		{"TableDescendantIDs", func() error { _, err := valid.TableDescendantIDs(); return err }},
		{"Update", func() error {
			return doc.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, sparse) })
		}},
		{"UpdateDocument", func() error {
			return doc.TransactE(func(txn *crdt.Transaction) error { return UpdateDocument(txn, fragment, valid, whole) })
		}},
	} {
		if err := row.run(); !errors.Is(err, ErrStandIn) {
			t.Errorf("%s over a sparse document answers %v; want ErrStandIn", row.name, err)
		}
	}
	// A refusal of a sparse document is no refusal of the caller's write: a step that answers one
	// is this package's own fault, and docs answers ErrSchema as invalid input.
	if err := RefuseMisreadWrite(whole, sparse); errors.Is(err, ErrSchema) {
		t.Errorf("the refusal of a sparse document is ErrSchema: %v", err)
	}
	// A block no edit read may hold the id, so a lookup that found none says so.
	if _, err := valid.DeleteBlock("no-such-block"); !errors.Is(err, ErrStandIn) {
		t.Errorf("deleting a block no document holds answers %v; want ErrStandIn", err)
	}
	if _, err := valid.BlockRange("no-such-block"); !errors.Is(err, ErrStandIn) {
		t.Errorf("the range of a block no document holds answers %v; want ErrStandIn", err)
	}
	if _, err := valid.DeleteTableRow("no-such-block", 0); !errors.Is(err, ErrStandIn) {
		t.Errorf("deleting a row of a block no document holds answers %v; want ErrStandIn", err)
	}
	if _, err := valid.DeleteTableColumn("no-such-block", 0); !errors.Is(err, ErrStandIn) {
		t.Errorf("deleting a column of a block no document holds answers %v; want ErrStandIn", err)
	}
	if _, err := RetypeBlock(sparse, "no-such-block", "callout", nil); !errors.Is(err, ErrStandIn) {
		t.Errorf("retyping a block no document holds answers %v; want ErrStandIn", err)
	}
	if _, err := SetBlockAttributes(sparse, "no-such-block", nil); !errors.Is(err, ErrStandIn) {
		t.Errorf("setting attributes on a block no document holds answers %v; want ErrStandIn", err)
	}
	if _, err := SetBlockBody(sparse, "no-such-block", nil, nil); !errors.Is(err, ErrStandIn) {
		t.Errorf("setting body on a block no document holds answers %v; want ErrStandIn", err)
	}
	if _, _, err := valid.InsertInto("no-such-block", func(string) (*Node, error) { return paragraphOf(textOf("Added.")), nil }); !errors.Is(err, ErrStandIn) {
		t.Errorf("inserting into a block no document holds answers %v; want ErrStandIn", err)
	}
	if _, err := valid.BlockRemoval("no-such-block", nil); !errors.Is(err, ErrStandIn) {
		t.Errorf("the removal of a block no document holds answers %v; want ErrStandIn", err)
	}
	if _, err := BlockPathOf(sparse, "no-such-block"); !errors.Is(err, ErrStandIn) {
		t.Errorf("the path of a block no document holds answers %v; want ErrStandIn", err)
	}
	// The whole tree, which holds every block, answers ErrTargetNotFound.
	wholeValid, err := ValidateDocument(whole, "test")
	if err != nil {
		t.Fatalf("the whole tree is no document: %v", err)
	}
	if _, err := wholeValid.DeleteBlock("no-such-block"); !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("deleting a block the whole tree does not hold answers %v; want ErrTargetNotFound", err)
	}
	if _, err := SetBlockAttributes(whole, "no-such-block", nil); !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("setting attributes on a block the whole tree does not hold answers %v; want ErrTargetNotFound", err)
	}
	if _, err := SetBlockBody(whole, "no-such-block", nil, nil); !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("setting body on a block the whole tree does not hold answers %v; want ErrTargetNotFound", err)
	}
	if _, _, err := wholeValid.InsertInto("no-such-block", func(string) (*Node, error) { return paragraphOf(textOf("Added.")), nil }); !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("inserting into a block the whole tree does not hold answers %v; want ErrTargetNotFound", err)
	}
	if _, err := wholeValid.BlockRemoval("no-such-block", nil); !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("the removal of a block the whole tree does not hold answers %v; want ErrTargetNotFound", err)
	}
	if _, err := BlockPathOf(whole, "no-such-block"); !errors.Is(err, ErrTargetNotFound) {
		t.Errorf("the path of a block the whole tree does not hold answers %v; want ErrTargetNotFound", err)
	}
}

// TestASparseListItemMoveAgreesItsListsAsTheWholeMoveDoes holds the move of a two-paragraph list
// item over an agent edit's sparse document, whose layout's blocks are measured, to the move of
// the whole tree (ValidDocument.MoveBlock): each list the move touched agrees with how its
// markdown reads back, read from the touched blocks alone, so an item moved into a loose list
// leaves its source list tight, and one moved out of a loose list into a tight list makes that
// list loose, while the blocks the move did not touch stay unread.
func TestASparseListItemMoveAgreesItsListsAsTheWholeMoveDoes(t *testing.T) {
	t.Parallel()
	itemID := func(t *testing.T, doc *Node, text string) string {
		t.Helper()
		var id string
		Walk(doc, func(node *Node) bool {
			if node.Type == "list_item" && len(node.Children) > 0 && len(node.Children[0].Children) > 0 && node.Children[0].Children[0].Text == text {
				id = node.ID()
			}
			return id == ""
		})
		if id == "" {
			t.Fatalf("no list item holds %q", text)
		}
		return id
	}
	for _, row := range []struct{ name, markdown string }{
		{"a two-paragraph item moved into a loose list", "- one\n- two\n\n  The second paragraph of two.\n\nMiddle paragraph.\n\n- three\n\n- four\n\nLast paragraph.\n"},
		{"a two-paragraph item moved out of a loose list into a tight list", "- one\n\n- two\n\n  The second paragraph of two.\n\nMiddle paragraph.\n\n- three\n- four\n\nLast paragraph.\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			whole, err := Parse(row.markdown)
			if err != nil {
				t.Fatal(err)
			}
			EnsureBlockIDs(whole)
			if len(whole.Children) != 4 {
				t.Fatalf("the document holds %d top-level blocks, want two lists and two paragraphs", len(whole.Children))
			}
			moved := itemID(t, whole, "two")
			target, err := blockRange(whole, itemID(t, whole, "three"))
			if err != nil {
				t.Fatal(err)
			}
			wholeValid, err := ValidateDocument(cloneNode(whole), "the whole move")
			if err != nil {
				t.Fatal(err)
			}
			want, err := wholeValid.MoveBlock(moved, target, true)
			if err != nil {
				t.Fatalf("the whole move: %v", err)
			}
			markdown, _, layout, err := RenderWithLayout(whole)
			if err != nil {
				t.Fatal(err)
			}
			if err := layout.MeasureBlocks(markdown, func(index int) (*Node, error) { return whole.Children[index], nil }); err != nil || !layout.BlocksMeasured() {
				t.Fatalf("measure the layout's blocks: %v (measured %t)", err, layout.BlocksMeasured())
			}
			live := sparseOf(whole)
			for _, index := range []int{0, 2} {
				if err := live.Children[index].Fill(cloneNode(whole.Children[index])); err != nil {
					t.Fatal(err)
				}
			}
			valid, err := layout.ValidateSparseDocument(sparseDocument(live), "the sparse move")
			if err != nil {
				t.Fatal(err)
			}
			got, err := valid.MoveBlock(moved, target, true, nil)
			if err != nil {
				t.Fatalf("the sparse move: %v", err)
			}
			out := got.node()
			if !out.Children[1].Unfilled() || !out.Children[3].Unfilled() {
				t.Fatal("the sparse move read a block it did not touch")
			}
			if err := fillRemaining(out, whole); err != nil {
				t.Fatal(err)
			}
			if !out.EqualWithBlockIDs(want) {
				gotText, _ := Render(out)
				wantText, _ := Render(want)
				t.Errorf("the sparse move left lists of spreads %v, %v; the whole move %v, %v\nsparse:\n%s\nwhole:\n%s",
					listSpread(out.Children[0]), listSpread(out.Children[2]), listSpread(want.Children[0]), listSpread(want.Children[2]), gotText, wantText)
			}
		})
	}
}

// sparseOf is the sparse document of tree: a stand-in for each of its top-level blocks, at the
// index and size the whole tree gives it, and none of their content.
func sparseOf(tree *Node) *Node {
	children := make([]*Node, len(tree.Children))
	for index, block := range tree.Children {
		children[index] = StandIn(index, nodeSize(block))
	}
	return &Node{Type: tree.Type, Attrs: tree.Attrs, Children: children}
}

// cloneSparse is a document holding the same top-level blocks as doc: the stand-ins themselves,
// which a fill of the copy leaves doc's own unfilled.
func cloneSparse(doc *Node) *Node {
	children := make([]*Node, len(doc.Children))
	for index, child := range doc.Children {
		if live, ok := child.LiveIndex(); ok && child.Unfilled() {
			children[index] = StandIn(live, child.standInSize())
			continue
		}
		children[index] = child
	}
	return &Node{Type: doc.Type, Attrs: doc.Attrs, Children: children}
}

// fillRemaining fills every stand-in doc still holds from the block whole holds at its live index,
// so that a document an operation left is compared with the whole tree's answer.
func fillRemaining(doc *Node, whole *Node) error {
	for _, child := range doc.Children {
		if !child.Unfilled() {
			continue
		}
		index, _ := child.LiveIndex()
		if index < 0 || index >= len(whole.Children) {
			return fmt.Errorf("the answer holds a stand-in for block %d of %d", index, len(whole.Children))
		}
		if err := child.Fill(cloneNode(whole.Children[index])); err != nil {
			return err
		}
	}
	return nil
}

// blockRangeIn is the ProseMirror range of doc's top-level block index.
func blockRangeIn(doc *Node, index int) Range {
	start := 0
	for _, block := range doc.Children[:index] {
		start += nodeSize(block)
	}
	return Range{From: start, To: start + nodeSize(doc.Children[index])}
}

// textblockRangesIn is the text range of each of the first limit textblocks of doc that lie within
// r, as textblockRanges reads them over a whole document.
func textblockRangesIn(doc *Node, r Range, limit int) []Range {
	var ranges []Range
	for _, text := range textblockRanges(doc, 0) {
		if len(ranges) >= limit {
			break
		}
		if text.From >= r.From && text.To <= r.To {
			ranges = append(ranges, text)
		}
	}
	return ranges
}

//nolint:paralleltest // UseStagedBlockForTest installs a schema manifest the whole test process reads.
func TestASparseFragmentKeepsOnlyTheStagedElementsItsCurrentDocumentHolds(t *testing.T) {
	restore, err := UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	whole, err := Parse("Before.\n\n:::future{#held}\nAlready here.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	wholeMarkdown, _, layout, err := RenderWithLayout(whole)
	if err != nil {
		t.Fatal(err)
	}
	measureLayout(t, wholeMarkdown, layout, whole)
	for _, row := range []struct {
		name string
		edit func(*Node)
		want bool
	}{
		{"untouched", func(*Node) {}, true},
		{"moved", func(doc *Node) { doc.Children[0], doc.Children[1] = doc.Children[1], doc.Children[0] }, true},
		{"removed", func(doc *Node) { doc.Children = doc.Children[:1] }, false},
		{"replaced", func(doc *Node) { doc.Children[1] = paragraphOf(textOf("No staged element.")) }, false},
		{"filled", func(doc *Node) {
			if err := doc.Children[1].Fill(cloneNode(whole.Children[1])); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"written by an earlier operation", func(doc *Node) {
			doc.Children = []*Node{doc.Children[0], cloneNode(whole.Children[1])}
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			live := sparseOf(whole)
			row.edit(live)
			unread := 0
			for _, block := range live.Children {
				if block.Unfilled() {
					unread++
				}
			}
			fragment, err := layout.ParseSparseFragment(":::future{#new}\nAdded beside it.\n:::\n", false, "", NewWriteBudget(), sparseDocument(live))
			if (err == nil) != row.want {
				t.Fatalf("sparse fragment = %v, want accepted=%t", err, row.want)
			}
			if !row.want && !errors.Is(err, ErrSchema) {
				t.Fatalf("sparse fragment = %v, want the staged-element schema refusal", err)
			}
			if row.want {
				valid, err := layout.ValidateSparseDocument(sparseDocument(live), "the sparse fragment's insert")
				if err != nil {
					t.Fatal(err)
				}
				end := Size(live)
				if _, err := valid.Splice(Range{From: end, To: end}, fragment); err != nil {
					t.Fatalf("insert the parsed staged fragment: %v", err)
				}
			}
			after := 0
			for _, block := range live.Children {
				if block.Unfilled() {
					after++
				}
			}
			if after != unread {
				t.Errorf("the fragment read %d untouched block(s)", unread-after)
			}
		})
	}
	if _, err := (*Layout)(nil).ParseSparseFragment(":::future{#new}\nAdded.\n:::\n", false, "", NewWriteBudget(), sparseDocument(sparseOf(whole))); !errors.Is(err, ErrStandIn) {
		t.Errorf("a staged fragment with no layout = %v, want ErrStandIn rather than an empty-document verdict", err)
	}

	t.Run("typed transforms use the sparse layout for staged elements", func(t *testing.T) {
		// Document with an untouched future block, a target paragraph, and a callout.
		withHeld, err := Parse("Target.\n\n:::callout{#c1 kind=\"note\"}\nBody.\n:::\n\n:::future{#held}\nAlready here.\n:::\n")
		if err != nil {
			t.Fatal(err)
		}
		heldMarkdown, _, heldLayout, err := RenderWithLayout(withHeld)
		if err != nil {
			t.Fatal(err)
		}
		measureLayout(t, heldMarkdown, heldLayout, withHeld)
		// Fill blocks 0 and 1, leaving block 2 (future) as an unfilled stand-in.
		liveHeld := sparseOf(withHeld)
		if err := liveHeld.Children[0].Fill(cloneNode(withHeld.Children[0])); err != nil {
			t.Fatal(err)
		}
		if err := liveHeld.Children[1].Fill(cloneNode(withHeld.Children[1])); err != nil {
			t.Fatal(err)
		}
		validHeld, err := heldLayout.ValidateSparseDocument(sparseDocument(liveHeld), "staged typed transforms")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := validHeld.RetypeBlock(liveHeld.Children[0].ID(), "future", nil); err != nil {
			t.Errorf("valid.RetypeBlock with future in untouched stand-in = %v, want accepted", err)
		}
		futureChild := cloneNode(withHeld.Children[2])
		if _, err := validHeld.valid.SetBlockBody("c1", []*Node{paragraphOf(textOf("Body.")), futureChild}, nil); err != nil {
			t.Errorf("valid.SetBlockBody adding future with future in untouched stand-in = %v, want accepted", err)
		}
		if !liveHeld.Children[2].Unfilled() {
			t.Error("typed transform read the untouched future stand-in")
		}
		// Without a layout, plain RetypeBlock/SetBlockBody over a sparse doc still return ErrStandIn.
		if _, err := RetypeBlock(liveHeld, liveHeld.Children[0].ID(), "future", nil); !errors.Is(err, ErrStandIn) {
			t.Errorf("plain RetypeBlock without layout over sparse doc = %v, want ErrStandIn", err)
		}
		if _, err := SetBlockBody(liveHeld, "c1", []*Node{paragraphOf(textOf("Body.")), futureChild}, nil); !errors.Is(err, ErrStandIn) {
			t.Errorf("plain SetBlockBody without layout over sparse doc = %v, want ErrStandIn", err)
		}

		// Document with no future block at all: valid.RetypeBlock and valid.SetBlockBody must refuse
		// with ErrSchema (not ErrStandIn), while leaving untouched stand-ins unread.
		withoutHeld, err := Parse("Target.\n\n:::callout{#c1 kind=\"note\"}\nBody.\n:::\n\nUntouched.\n")
		if err != nil {
			t.Fatal(err)
		}
		plainMarkdown, _, plainLayout, err := RenderWithLayout(withoutHeld)
		if err != nil {
			t.Fatal(err)
		}
		measureLayout(t, plainMarkdown, plainLayout, withoutHeld)
		livePlain := sparseOf(withoutHeld)
		if err := livePlain.Children[0].Fill(cloneNode(withoutHeld.Children[0])); err != nil {
			t.Fatal(err)
		}
		if err := livePlain.Children[1].Fill(cloneNode(withoutHeld.Children[1])); err != nil {
			t.Fatal(err)
		}
		validPlain, err := plainLayout.ValidateSparseDocument(sparseDocument(livePlain), "staged refusal")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := validPlain.RetypeBlock(livePlain.Children[0].ID(), "future", nil); !errors.Is(err, ErrSchema) || errors.Is(err, ErrStandIn) {
			t.Errorf("valid.RetypeBlock without future held = %v, want ErrSchema (not ErrStandIn)", err)
		}
		if _, err := validPlain.valid.SetBlockBody("c1", []*Node{paragraphOf(textOf("Body.")), futureChild}, nil); !errors.Is(err, ErrSchema) || errors.Is(err, ErrStandIn) {
			t.Errorf("valid.SetBlockBody without future held = %v, want ErrSchema (not ErrStandIn)", err)
		}
		if _, err := validPlain.valid.SetBlockAttributes("c1", map[string]any{"kind": "warning"}); err != nil {
			t.Errorf("valid.SetBlockAttributes on sparse doc = %v, want accepted", err)
		}
		if !livePlain.Children[2].Unfilled() {
			t.Error("typed transform read the untouched stand-in")
		}
	})
}
