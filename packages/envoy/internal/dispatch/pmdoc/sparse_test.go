package pmdoc

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// An agent edit runs docs' batch over a sparse
// document whose untouched top-level blocks are stand-ins, and must answer exactly what the same
// batch over the whole document answers. The tests below hold that: what a stand-in is (its size,
// its identity and its place), what an operation answers over a document holding them, what the
// change from the live document to the one the operations left reads as (SparseRuns), and that a
// step needing a block no edit read refuses rather than answering as if the block were empty.

// TestAStandInIsALeafOfItsSize holds what a stand-in answers before it is filled: its live index,
// that it is unfilled, the positions it takes wherever a size or a walk reads it, and that it
// equals a stand-in for the same block of the same document and nothing else.
func TestAStandInIsALeafOfItsSize(t *testing.T) {
	t.Parallel()
	sparse, err := NewSparseDocument([]Range{{From: 0, To: 9}, {From: 9, To: 26}})
	if err != nil {
		t.Fatal(err)
	}
	standIn := sparse.doc.Children[1]
	if index, ok := sparse.LiveIndex(1); !ok || index != 1 {
		t.Errorf("the stand-in for block 1 answers live index %d, %v; want 1, true", index, ok)
	}
	if !standIn.unfilled() {
		t.Error("a stand-in no Fill was given answers unfilled false")
	}
	if _, read := sparse.Block(1); read {
		t.Error("a stand-in no Fill was given reads as a block")
	}
	if size := nodeSize(standIn); size != 17 {
		t.Errorf("a stand-in of 17 positions measures %d", size)
	}
	if count, _ := walkedDimensions(standIn); count != 1 {
		t.Errorf("a walk of a stand-in visits %d nodes; want 1, as it visits one leaf", count)
	}
	visited := 0
	walk(document(paragraphOf(textOf("Before.")), standIn), func(node *Node, _ []int, pos, end int) bool {
		visited++
		if node.unfilled() && (pos != 9 || end != 26) {
			t.Errorf("the stand-in after a paragraph of 9 positions stands at %d-%d; want 9-26", pos, end)
		}
		return true
	})
	if visited != 4 {
		t.Errorf("a walk of a document of one paragraph and one stand-in visits %d nodes; want 4", visited)
	}

	ordinary := paragraphOf(textOf("Ordinary."))
	if ordinary.unfilled() {
		t.Error("an ordinary node answers unfilled true")
	}
	if (*Node)(nil).unfilled() {
		t.Error("no node answers unfilled true")
	}
	if _, ok := WholeDocument(document(ordinary)).LiveIndex(0); ok {
		t.Error("a block of a tree read whole stands for a live block")
	}

	for _, row := range []struct {
		name  string
		other *Node
		equal bool
	}{
		{"the same block of the same size", newStandIn(1, 17), true},
		{"another block of the same size", newStandIn(2, 17), false},
		{"the same block of another size", newStandIn(1, 18), false},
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
		name   string
		bounds []Range
	}{
		{"a block of negative size", []Range{{From: 0, To: -1}}},
		{"a block that does not start where the one before it ends", []Range{{From: 0, To: 4}, {From: 5, To: 9}}},
		{"a first block that does not start the document", []Range{{From: 1, To: 4}}},
	} {
		if got, err := NewSparseDocument(row.bounds); !errors.Is(err, ErrStandIn) || got != nil {
			t.Errorf("a sparse document of %s answers %v, %v; no document has such bounds", row.name, got, err)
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
	shared := sparse.derived(document(sparse.doc.Children...))
	if err := sparse.Fill(1, cloneNode(whole.Children[1])); err != nil {
		t.Fatalf("fill block 1: %v", err)
	}
	filled, read := sparse.Block(1)
	if !read || !filled.Equal(whole.Children[1]) {
		t.Error("a filled stand-in does not read as the block it was given")
	}
	if got, read := shared.Block(1); !read || !got.Equal(whole.Children[1]) {
		t.Error("a tree sharing the stand-in's pointer does not hold the block the fill gave it")
	}
	if index, ok := sparse.LiveIndex(1); !ok || index != 1 {
		t.Errorf("a filled stand-in answers live index %d, %v; want 1, true", index, ok)
	}
	if index, ok := shared.LiveIndex(1); !ok || index != 1 {
		t.Errorf("a filled stand-in answers live index %d, %v in a tree sharing it; want 1, true", index, ok)
	}
	if size := nodeSize(filled); size != nodeSize(whole.Children[1]) {
		t.Errorf("a filled stand-in measures %d; its block measures %d", size, nodeSize(whole.Children[1]))
	}
	for _, row := range []struct {
		name string
		copy *Node
	}{{"a copy", cloneNode(filled)}, {"a shallow copy", shallowCopy(filled)}} {
		if _, ok := sparse.Replacing(map[int]*Node{1: row.copy}).LiveIndex(1); ok {
			t.Errorf("%s of a filled stand-in stands for a live block; a copy is a block the edit changed", row.name)
		}
	}

	for _, row := range []struct {
		name  string
		index int
		with  *Node
	}{
		{"a stand-in filled already", 1, cloneNode(whole.Children[1])},
		{"a place past the document's blocks", 3, cloneNode(whole.Children[1])},
		{"a negative place", -1, cloneNode(whole.Children[1])},
		{"a block of another size", 0, paragraphOf(textOf("A longer first block."))},
		{"no block at all", 0, nil},
		{"an unfilled stand-in", 0, newStandIn(0, nodeSize(whole.Children[0]))},
	} {
		if err := sparse.Fill(row.index, row.with); err == nil {
			t.Errorf("filling %s was accepted; it is a fault, not a block to keep", row.name)
		} else if !errors.Is(err, ErrStandIn) {
			t.Errorf("filling %s answers %v; want ErrStandIn", row.name, err)
		}
	}
	if err := WholeDocument(cloneNode(whole)).Fill(0, cloneNode(whole.Children[0])); !errors.Is(err, ErrStandIn) {
		t.Errorf("filling a tree read whole answers %v; want ErrStandIn", err)
	}
}

// TestASparseDocumentIsValidOnlyWhereItsStandInsStandAtTheTop holds ValidateDocument's rule: a
// stand-in is a document's own child and nothing else, and validating one costs nothing.
func TestASparseDocumentIsValidOnlyWhereItsStandInsStandAtTheTop(t *testing.T) {
	t.Parallel()
	whole := document(paragraphOf(textOf("First.")), headingOf(2, "Second"))
	if _, err := ValidateDocument(sparseOf(whole).doc, "test"); err != nil {
		t.Errorf("a sparse document is refused: %v", err)
	}
	nested := document(&Node{Type: "blockquote", Children: []*Node{newStandIn(0, 4)}})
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
	if _, typed := active.Load().typedBlock(block.Type); typed && id != "" {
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
	fillFrom(t, sparse, whole, row.fills...)
	sparseValid, err := ValidateDocument(sparse.doc, "test")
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
	got, err := filledFrom(gotTree, whole)
	if err != nil {
		t.Fatalf("%s: %v", where, err)
	}
	if !got.Equal(wantTree) {
		t.Errorf("%s: the sparse document answers %q; the whole tree answers %q", where, renderedOrNil(got), renderedOrNil(wantTree))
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
			next := sparse.derived(document(row.children(sparse.doc.Children)...))
			runs, blocks := next.Runs(len(whole.Children))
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
			filled, err := filledFrom(next.doc, whole)
			if err != nil {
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
	fillFrom(t, sparse, whole, 0, 1, 2, 3)
	children := sparse.doc.Children
	moved := sparse.derived(document(children[0], children[2], children[1], children[3]))
	runs, blocks := moved.Runs(len(whole.Children))
	built, err := substitutedTree(cloneNode(whole), runs, blocks)
	if err != nil {
		t.Fatalf("the runs of a move do not cover the live document: %v", err)
	}
	if !built.Equal(moved.doc) {
		t.Errorf("a move reads as %v, which makes %q; the document holds %q", runs, renderedOrNil(built), renderedOrNil(moved.doc))
	}
}

// TestAMoveTowardTheStartWritesOnlyTheMovedBlock: a block moved toward the start reads as the
// insertion of that block and the deletion of its old place, and the blocks it passes are kept, so
// a write of the change re-creates the moved block alone and none a browser may be typing into.
// Where keeping the moved block or a block it passed keeps as many blocks, the block it passed is
// the one kept, whether the edit read it or not. A move toward the end reads the same way.
func TestAMoveTowardTheStartWritesOnlyTheMovedBlock(t *testing.T) {
	t.Parallel()
	whole := document(
		paragraphOf(textOf("Zero.")),
		paragraphOf(textOf("One.")),
		paragraphOf(textOf("Two.")),
		paragraphOf(textOf("Three.")),
	)
	EnsureBlockIDs(whole)
	for _, row := range []struct {
		name   string
		moved  int
		beside int
		after  bool
		// read is the blocks the edit read beside the moved one, as a comparison of the documents
		// before and after the move reads the blocks whose places differ.
		read []int
		runs []BlockRun
	}{
		{
			name:   "the last block moved to the start",
			moved:  3,
			beside: 0,
			runs:   []BlockRun{{Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 3}, {Edit: BlockDeleted, Blocks: 1}},
		},
		{
			name:   "the last block moved up past two",
			moved:  3,
			beside: 1,
			runs:   []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 2}, {Edit: BlockDeleted, Blocks: 1}},
		},
		{
			name:   "the last block moved up past one",
			moved:  3,
			beside: 2,
			runs:   []BlockRun{{Edit: BlockKept, Blocks: 2}, {Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}, {Edit: BlockDeleted, Blocks: 1}},
		},
		{
			name:   "the first block moved to the end",
			moved:  0,
			beside: 3,
			after:  true,
			runs:   []BlockRun{{Edit: BlockDeleted, Blocks: 1}, {Edit: BlockKept, Blocks: 3}, {Edit: BlockInserted, Blocks: 1}},
		},
		{
			name:   "the second block moved up one place, the block it passed read",
			moved:  1,
			beside: 0,
			read:   []int{0},
			runs:   []BlockRun{{Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}, {Edit: BlockDeleted, Blocks: 1}, {Edit: BlockKept, Blocks: 2}},
		},
		{
			name:   "the second block moved down one place, the block it passed read",
			moved:  1,
			beside: 2,
			after:  true,
			read:   []int{2},
			runs:   []BlockRun{{Edit: BlockKept, Blocks: 1}, {Edit: BlockDeleted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}, {Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 1}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sparse := sparseOf(whole)
			fillFrom(t, sparse, whole, append([]int{row.moved}, row.read...)...)
			valid, err := CurrentSchemaContext().ValidateSparseDocument(sparse, "move")
			if err != nil {
				t.Fatal(err)
			}
			moved, err := valid.MoveBlock(whole.Children[row.moved].ID(), blockRangeIn(whole, row.beside), row.after, nil)
			if err != nil {
				t.Fatalf("the move: %v", err)
			}
			runs, blocks := moved.Runs(len(whole.Children))
			if fmt.Sprint(runs) != fmt.Sprint(row.runs) {
				t.Errorf("the move reads as %v; want %v", runs, row.runs)
			}
			if len(blocks) != 1 || blocks[0] != sparse.doc.Children[row.moved] {
				t.Fatalf("the move re-creates %q; want block %d alone", renderedOrNil(document(blocks...)), row.moved)
			}
			built, err := substitutedTree(cloneNode(whole), runs, blocks)
			if err != nil {
				t.Fatalf("the runs of the move do not cover the live document: %v", err)
			}
			filled, err := filledFrom(moved.doc, whole)
			if err != nil {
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
			fillFrom(t, sparse, whole, index)
			valid, err := ValidateDocument(sparse.doc, "test")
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
			runs, blocks := sparse.derived(next).Runs(len(whole.Children))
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
			unread, unreadBlocks := []BlockRun{{Edit: BlockChanged, Blocks: len(whole.Children)}}, sparseOf(whole).doc.Children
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
	read := sparseOf(whole)
	fillFrom(t, read, whole, 0)
	sparse := read.doc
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
			fillFrom(t, live, whole, 0, 2)
			valid, err := layout.ValidateSparseDocument(live, "the sparse move")
			if err != nil {
				t.Fatal(err)
			}
			got, err := valid.MoveBlock(moved, target, true, nil)
			if err != nil {
				t.Fatalf("the sparse move: %v", err)
			}
			if unread := got.Unread(); len(unread) != 2 {
				t.Fatalf("the sparse move left %v unread; want blocks 1 and 3, which it did not touch", unread)
			}
			out, err := filledFrom(got.node(), whole)
			if err != nil {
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
// index and size the whole tree gives it, and none of their content, under tree's own root
// attributes.
func sparseOf(tree *Node) *SparseDocument {
	bounds := make([]Range, len(tree.Children))
	pos := 0
	for index, block := range tree.Children {
		bounds[index] = Range{From: pos, To: pos + nodeSize(block)}
		pos = bounds[index].To
	}
	sparse, err := NewSparseDocument(bounds)
	if err != nil {
		panic(fmt.Sprintf("the sparse document of a tree: %v", err))
	}
	sparse.doc.Attrs = tree.Attrs
	return sparse
}

// fillFrom fills sparse's stand-ins at indexes with copies of whole's blocks there.
func fillFrom(t testing.TB, sparse *SparseDocument, whole *Node, indexes ...int) {
	t.Helper()
	for _, index := range indexes {
		if err := sparse.Fill(index, cloneNode(whole.Children[index])); err != nil {
			t.Fatalf("fill block %d: %v", index, err)
		}
	}
}

// filledFrom is doc, a document an operation left, under a root of its own with every stand-in it
// still holds replaced by a copy of the block whole holds at its live index, so that it is compared
// with the whole tree's answer. doc itself is left as it is.
func filledFrom(doc *Node, whole *Node) (*Node, error) {
	out := *doc
	out.Children = slices.Clone(doc.Children)
	for at, child := range out.Children {
		if !child.unfilled() {
			continue
		}
		index := child.standInIndex()
		if index < 0 || index >= len(whole.Children) {
			return nil, fmt.Errorf("the answer holds a stand-in for block %d of %d", index, len(whole.Children))
		}
		out.Children[at] = cloneNode(whole.Children[index])
	}
	return &out, nil
}

// sparseTree is doc, a tree built by hand whose stand-ins (newStandIn) are all unfilled, as a
// sparse document: its blocks of ordinary nodes stand for no live block.
func sparseTree(doc *Node) *SparseDocument {
	return &SparseDocument{doc: doc, slots: &sparseSlots{}}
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
		edit func(*SparseDocument) *SparseDocument
		want bool
	}{
		{"untouched", func(doc *SparseDocument) *SparseDocument { return doc }, true},
		{"moved", func(doc *SparseDocument) *SparseDocument {
			return doc.derived(document(doc.doc.Children[1], doc.doc.Children[0]))
		}, true},
		{"removed", func(doc *SparseDocument) *SparseDocument { return doc.derived(document(doc.doc.Children[0])) }, false},
		{"replaced", func(doc *SparseDocument) *SparseDocument {
			return doc.Replacing(map[int]*Node{1: paragraphOf(textOf("No staged element."))})
		}, false},
		{"filled", func(doc *SparseDocument) *SparseDocument {
			fillFrom(t, doc, whole, 1)
			return doc
		}, true},
		{"written by an earlier operation", func(doc *SparseDocument) *SparseDocument {
			return doc.Replacing(map[int]*Node{1: cloneNode(whole.Children[1])})
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			live := row.edit(sparseOf(whole))
			unread := len(live.Unread())
			fragment, err := layout.ParseSparseFragment(":::future{#new}\nAdded beside it.\n:::\n", false, "", NewWriteBudget(), live)
			if (err == nil) != row.want {
				t.Fatalf("sparse fragment = %v, want accepted=%t", err, row.want)
			}
			if !row.want && !errors.Is(err, ErrSchema) {
				t.Fatalf("sparse fragment = %v, want the staged-element schema refusal", err)
			}
			if row.want {
				valid, err := layout.ValidateSparseDocument(live, "the sparse fragment's insert")
				if err != nil {
					t.Fatal(err)
				}
				end := live.Size()
				if _, err := valid.Splice(Range{From: end, To: end}, fragment); err != nil {
					t.Fatalf("insert the parsed staged fragment: %v", err)
				}
			}
			if after := len(live.Unread()); after != unread {
				t.Errorf("the fragment read %d untouched block(s)", unread-after)
			}
		})
	}
	if _, err := (*Layout)(nil).ParseSparseFragment(":::future{#new}\nAdded.\n:::\n", false, "", NewWriteBudget(), sparseOf(whole)); !errors.Is(err, ErrStandIn) {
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
		fillFrom(t, liveHeld, withHeld, 0, 1)
		validHeld, err := heldLayout.ValidateSparseDocument(liveHeld, "staged typed transforms")
		if err != nil {
			t.Fatal(err)
		}
		target := withHeld.Children[0].ID()
		if _, err := validHeld.RetypeBlock(target, "future", nil); err != nil {
			t.Errorf("valid.RetypeBlock with future in untouched stand-in = %v, want accepted", err)
		}
		futureChild := cloneNode(withHeld.Children[2])
		if _, err := validHeld.valid.SetBlockBody("c1", []*Node{paragraphOf(textOf("Body.")), futureChild}, nil); err != nil {
			t.Errorf("valid.SetBlockBody adding future with future in untouched stand-in = %v, want accepted", err)
		}
		if _, read := liveHeld.Block(2); read {
			t.Error("typed transform read the untouched future stand-in")
		}
		// Without a layout, plain RetypeBlock/SetBlockBody over a sparse doc still return ErrStandIn.
		if _, err := RetypeBlock(liveHeld.doc, target, "future", nil); !errors.Is(err, ErrStandIn) {
			t.Errorf("plain RetypeBlock without layout over sparse doc = %v, want ErrStandIn", err)
		}
		if _, err := SetBlockBody(liveHeld.doc, "c1", []*Node{paragraphOf(textOf("Body.")), futureChild}, nil); !errors.Is(err, ErrStandIn) {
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
		fillFrom(t, livePlain, withoutHeld, 0, 1)
		validPlain, err := plainLayout.ValidateSparseDocument(livePlain, "staged refusal")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := validPlain.RetypeBlock(withoutHeld.Children[0].ID(), "future", nil); !errors.Is(err, ErrSchema) || errors.Is(err, ErrStandIn) {
			t.Errorf("valid.RetypeBlock without future held = %v, want ErrSchema (not ErrStandIn)", err)
		}
		if _, err := validPlain.valid.SetBlockBody("c1", []*Node{paragraphOf(textOf("Body.")), futureChild}, nil); !errors.Is(err, ErrSchema) || errors.Is(err, ErrStandIn) {
			t.Errorf("valid.SetBlockBody without future held = %v, want ErrSchema (not ErrStandIn)", err)
		}
		if _, err := validPlain.valid.SetBlockAttributes("c1", map[string]any{"kind": "warning"}); err != nil {
			t.Errorf("valid.SetBlockAttributes on sparse doc = %v, want accepted", err)
		}
		if _, read := livePlain.Block(2); read {
			t.Error("typed transform read the untouched stand-in")
		}
	})
}

// TestAStagedFragmentOverTotalsAfterASpliceAnswersAsTheWholeParse holds the staged-element check
// of a sparse fragment over a layout holding totals into which an earlier splice measured a block
// this edit did not read. That block still stands unread, so its elements are still held, and the
// check answers what a parse beside the whole document answers: accepted where an unread block
// holds the staged attribute, the schema refusal where none does.
func TestAStagedFragmentOverTotalsAfterASpliceAnswersAsTheWholeParse(t *testing.T) {
	t.Parallel()
	workspace := Element{Kind: AttributeElement, Block: "plan_task", Name: "workspace"}
	if !CurrentSchemaContext().manifest.uncreatable[workspace] {
		t.Fatalf("UNKNOWN: this build creates %s, so no row below could fail", workspace)
	}
	const fragment = ":::plan_task{#new workspace=\"pod\"}\nShip this.\n:::\n"
	for _, row := range []struct {
		name     string
		markdown string
	}{
		{"an unread block holds the staged attribute", "Alpha paragraph opens.\n\nBravo paragraph follows.\n\n:::plan_task{#t1 workspace=\"pod\"}\nShip it.\n:::\n"},
		{"no block holds the staged attribute", "Alpha paragraph opens.\n\nBravo paragraph follows.\n\n:::plan_task{#t1}\nShip it.\n:::\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc, err := Parse(row.markdown)
			if err != nil {
				t.Fatal(err)
			}
			r, _, ok := freshTotals(t, doc)
			if !ok {
				t.Fatal("the document measures no totals")
			}
			change := newBlockChanger(doc, "changed", "block 1 changed").keep(1).replace(paragraphOf(textOf("Bravo paragraph now follows."))).done()
			earlier := r.layout.ForEdit()
			if err := earlier.MeasureBlock(r.markdown, 1, doc.Children[1]); err != nil {
				t.Fatalf("measure the changed block: %v", err)
			}
			markdown, _, spliced, ok, cause, _ := earlier.AgentSplice(r.markdown, r.offsets, change.runs, func(index int) (*Node, error) { return change.next.Children[index], nil })
			if !ok || !spliced.HoldsDocumentTotals() {
				t.Fatalf("the earlier splice declined (%q) or holds no totals", cause)
			}
			if _, measured := spliced.partial.blocks[1]; !measured {
				t.Fatal("UNKNOWN: the earlier splice measured no block 1, so the row tests nothing")
			}
			edit := spliced.ForEdit()
			live := sparseOf(change.next)
			fillFrom(t, live, change.next, 0)
			read, _ := live.Block(0)
			if err := edit.MeasureBlock(markdown, 0, read); err != nil {
				t.Fatalf("measure the block the edit read: %v", err)
			}
			_, got := edit.ParseSparseFragment(fragment, false, "", NewWriteBudget(), live)
			_, want := CurrentSchemaContext().ParseFragmentHolding(fragment, false, NewWriteBudget(), change.next)
			if (got == nil) != (want == nil) || got != nil && (!errors.Is(got, ErrSchema) || errors.Is(got, ErrStandIn)) {
				t.Errorf("the sparse fragment answers %v; the whole parse answers %v", got, want)
			}
		})
	}
}

// TestASparseMarkerReadsTheListsBeforeItsList holds MarkerAt over a sparse document to the marker
// the whole tree answers for an item of a top-level list that follows other lists, whose marker
// the renderer alternates over them (otherListMarkers). The lists before it that the edit did not
// read are read through read, and with no read the answer is ErrStandIn rather than the marker of
// a list that stands alone.
func TestASparseMarkerReadsTheListsBeforeItsList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown string
		other          bool
	}{
		{"the second of two bullet lists", "- One\n- Two\n\n* Three\n* Four\n", true},
		{"the second of two ordered lists", "1. One\n2. Two\n\n1) Three\n2) Four\n", true},
		{"the third of three bullet lists after a paragraph", "Intro.\n\n- One\n\n* Two\n\n- Three\n", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			whole, err := Parse(row.markdown)
			if err != nil {
				t.Fatal(err)
			}
			last := len(whole.Children) - 1
			start := blockRangeIn(whole, last).From
			position := -1
			walk(whole, func(node *Node, _ []int, pos, _ int) bool {
				if pos > start && node.Type == "paragraph" {
					position = pos + 1
				}
				return position < 0
			})
			want, wantFound := MarkerAt(whole, position)
			if !wantFound || want.Other != row.other {
				t.Fatalf("UNKNOWN: the whole tree answers %+v (%t) for the last list's first item, want Other %t", want, wantFound, row.other)
			}
			sparse := sparseOf(whole)
			fillFrom(t, sparse, whole, last)
			if _, _, err := sparse.MarkerAt(position, nil); !errors.Is(err, ErrStandIn) {
				t.Errorf("with no read, MarkerAt answers %v; want ErrStandIn", err)
			}
			got, found, err := sparse.MarkerAt(position, func(live int) error {
				fillFrom(t, sparse, whole, live)
				return nil
			})
			if err != nil || found != wantFound || got != want {
				t.Errorf("the sparse MarkerAt answers %+v, %t, %v; the whole tree answers %+v, %t", got, found, err, want, wantFound)
			}
		})
	}
}

// TestTheSparseRootStaysInsideItsDocument holds the position readers of a sparse document to what
// the whole tree answers, with the document's own node never in an answer: ContainingTextblock's
// last ancestor, and a boundary's Holder and Parent where the whole tree answers its root, are a
// node of the root's type holding no block, so no reader outside this package walks the stand-ins
// of the blocks the edit did not read.
func TestTheSparseRootStaysInsideItsDocument(t *testing.T) {
	t.Parallel()
	type boundaryReader interface {
		BlockBoundary(target Range, after bool) (Boundary, error)
		ListBoundary(target Range, after bool) (Boundary, error)
	}
	for _, named := range corpusTrees(t) {
		t.Run(named.name, func(t *testing.T) {
			t.Parallel()
			whole := named.tree
			wholeValid, err := ValidateDocument(cloneNode(whole), "test")
			if err != nil {
				t.Fatal(err)
			}
			for index := range whole.Children {
				sparse := sparseOf(whole)
				fillFrom(t, sparse, whole, index)
				valid, err := CurrentSchemaContext().ValidateSparseDocument(sparse, "test")
				if err != nil {
					t.Fatalf("block %d: %v", index, err)
				}
				for _, text := range textblockRangesIn(whole, blockRangeIn(whole, index), 4) {
					where := fmt.Sprintf("block %d, textblock %d-%d", index, text.From, text.To)
					want, wantOK := ContainingTextblock(whole, text.From)
					got, gotOK := sparse.ContainingTextblock(text.From)
					if gotOK != wantOK {
						t.Fatalf("%s: the sparse document finds a textblock %t; the whole tree %t", where, gotOK, wantOK)
					}
					if !gotOK {
						continue
					}
					if got.Content != want.Content || !got.Node.Equal(want.Node) || len(got.Ancestors) != len(want.Ancestors) {
						t.Fatalf("%s: the sparse textblock is %+v; the whole tree's %+v", where, got, want)
					}
					last := len(got.Ancestors) - 1
					for depth, ancestor := range got.Ancestors[:last] {
						if !ancestor.Equal(want.Ancestors[depth]) {
							t.Errorf("%s: ancestor %d differs from the whole tree's", where, depth)
						}
					}
					if root := got.Ancestors[last]; root == sparse.doc || root.Type != whole.Type || len(root.Children) != 0 {
						t.Errorf("%s: the last ancestor is the sparse root (%t) or holds %d blocks", where, root == sparse.doc, len(root.Children))
					}
					for _, boundary := range []struct {
						name string
						run  func(boundaryReader) (Boundary, error)
					}{
						{"the block boundary before", func(d boundaryReader) (Boundary, error) { return d.BlockBoundary(text, false) }},
						{"the block boundary after", func(d boundaryReader) (Boundary, error) { return d.BlockBoundary(text, true) }},
						{"the list boundary after", func(d boundaryReader) (Boundary, error) { return d.ListBoundary(text, true) }},
					} {
						want, wantErr := boundary.run(wholeValid)
						got, gotErr := boundary.run(valid)
						if (gotErr == nil) != (wantErr == nil) || got.Position != want.Position || got.Index != want.Index {
							t.Errorf("%s, %s: the sparse boundary is %d/%d (%v); the whole tree's %d/%d (%v)", where, boundary.name, got.Position, got.Index, gotErr, want.Position, want.Index, wantErr)
							continue
						}
						for _, held := range []struct {
							name      string
							got, want *Node
						}{{"holder", got.Holder, want.Holder}, {"parent", got.Parent, want.Parent}} {
							switch {
							case (held.got == nil) != (held.want == nil):
								t.Errorf("%s, %s: the sparse %s is %v; the whole tree's %v", where, boundary.name, held.name, held.got, held.want)
							case held.got == nil:
							case held.want == wholeValid.doc:
								if held.got == sparse.doc || held.got.Type != whole.Type || len(held.got.Children) != 0 {
									t.Errorf("%s, %s: the %s is the sparse root (%t) or holds %d blocks", where, boundary.name, held.name, held.got == sparse.doc, len(held.got.Children))
								}
							case !held.got.Equal(held.want):
								t.Errorf("%s, %s: the sparse %s differs from the whole tree's", where, boundary.name, held.name)
							}
						}
					}
				}
			}
		})
	}
}
