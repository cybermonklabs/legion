package pmdoc

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// The block-id census: the stamp and the repeated-id check of a
// sparse document answer what the whole document's answer, with the ids of the blocks no edit read
// taken from one streamed pass. The tests below drive both over every corpus document and over the
// rows that are hard: an id two blocks carry, a nested block with no id, an id PostgreSQL cannot
// store, and a write naming an id a block no edit read carries.

// censusRow is one document the census is taken of: its name, the tree a read of the live document
// gives and the census itself.
type censusRow struct {
	name   string
	whole  *Node
	census BlockIDCensus
}

// censusOf writes tree into a Yjs document, reads it back - the tree the census is of is the one
// the document holds, not the one the test wrote - and takes the census of it.
func censusOf(t *testing.T, name string, tree *Node) censusRow {
	t.Helper()
	doc, fragment := yjsDocument(t, tree)
	var whole *Node
	var census BlockIDCensus
	if err := doc.TransactE(func(txn *crdt.Transaction) error {
		var err error
		if whole, err = ReadInTransaction(txn, fragment); err != nil {
			return err
		}
		census, err = NewLiveFinder(txn, fragment).BlockIDCensus()
		return err
	}); err != nil {
		t.Fatalf("%s: the census of the live document: %v", name, err)
	}
	return censusRow{name: name, whole: whole, census: census}
}

// censusRows is every corpus document and the rows the stamp and the repeated-id check are hard
// on, each written into a Yjs document and read back once for every test below: the three of them
// drive the same documents, and writing each one three times costs the package minutes.
func censusRows(t *testing.T) []censusRow {
	t.Helper()
	builtCensusRows.Do(func() { builtCensusRows.rows = buildCensusRows(t) })
	return builtCensusRows.rows
}

// builtCensusRows holds those rows, built by the first test that asks for them. The tests read
// them and change none of them.
var builtCensusRows struct {
	sync.Once
	rows []censusRow
}

func buildCensusRows(t *testing.T) []censusRow {
	t.Helper()
	var rows []censusRow
	for _, named := range corpusTrees(t) {
		rows = append(rows, censusOf(t, named.name, named.tree))
	}
	for _, row := range []struct {
		name string
		tree *Node
	}{
		{"an id two blocks carry, the first of them untouched", document(
			withID(paragraphOf(textOf("First.")), "same"),
			withID(paragraphOf(textOf("Second.")), "other"),
			withID(paragraphOf(textOf("Third.")), "same"),
		)},
		{"a nested block with no id inside an untouched block", document(
			withID(paragraphOf(textOf("First.")), "first"),
			withID(&Node{Type: "blockquote", Children: []*Node{paragraphOf(textOf("Quoted."))}}, "quote"),
			withID(paragraphOf(textOf("Third.")), "third"),
		)},
		{"an id holding U+0000", document(
			withID(paragraphOf(textOf("First.")), "first"),
			withID(paragraphOf(textOf("Second.")), "with\x00nul"),
			withID(paragraphOf(textOf("Third.")), "third"),
		)},
		{"an empty id", document(
			withID(paragraphOf(textOf("First.")), "first"),
			withID(paragraphOf(textOf("Second.")), ""),
			withID(paragraphOf(textOf("Third.")), "third"),
		)},
		{"a block whose id is no string", document(
			withID(paragraphOf(textOf("First.")), "first"),
			&Node{Type: "paragraph", Attrs: Attrs{carried: carriedAttrs{BlockIDAttr: float64(7)}}, Children: []*Node{textOf("Second.")}},
		)},
		{"a top-level text run beside the blocks", document(
			withID(paragraphOf(textOf("First.")), "first"),
			withID(&Node{Type: "bullet_list", Children: []*Node{
				withID(&Node{Type: "list_item", Children: []*Node{paragraphOf(textOf("Item."))}}, "item"),
			}}, "list"),
		)},
	} {
		rows = append(rows, censusOf(t, row.name, row.tree))
	}
	return rows
}

// withID is node carrying the block id id.
func withID(node *Node, id string) *Node {
	node.SetID(id)
	return node
}

// The sparse batch visits block bounds directly instead of collecting a second document-sized
// slice. The ranges and their indexes are the collected pass's, and a stopped visitor sees no
// later block.
func TestEachBlockBoundMatchesTheCollectedBounds(t *testing.T) {
	t.Parallel()
	for _, named := range corpusTrees(t) {
		doc, fragment := yjsDocument(t, named.tree)
		if err := doc.TransactE(func(txn *crdt.Transaction) error {
			finder := NewLiveFinder(txn, fragment)
			bounds, err := finder.BlockBounds(nil)
			if err != nil {
				return err
			}
			var visited []Range
			if err := finder.EachBlockBound(func(index int, bound Range) bool {
				if index != len(visited) {
					t.Errorf("%s: bound %d follows %d visits", named.name, index, len(visited))
				}
				visited = append(visited, bound)
				return true
			}); err != nil {
				return err
			}
			if !slices.Equal(visited, bounds) {
				t.Errorf("%s: visited bounds %v, want %v", named.name, visited, bounds)
			}
			calls := 0
			if err := finder.EachBlockBound(func(index int, bound Range) bool {
				calls++
				if index != 0 || bound != bounds[0] {
					t.Errorf("%s: stopped pass first visited %d %v, want 0 %v", named.name, index, bound, bounds[0])
				}
				return false
			}); err != nil {
				return err
			}
			if calls != min(1, len(bounds)) {
				t.Errorf("%s: stopped pass visited %d bounds, want at most the first", named.name, calls)
			}
			return nil
		}); err != nil {
			t.Fatalf("%s: visit block bounds: %v", named.name, err)
		}
	}
}

// TestTheBlockIDCensusAnswersWhatTheWholeTreeAnswers holds the streamed census to the whole tree's
// counts and to the blocks a stamp of the whole tree writes into.
func TestTheBlockIDCensusAnswersWhatTheWholeTreeAnswers(t *testing.T) {
	t.Parallel()
	for _, row := range censusRows(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if blocks := row.census.Blocks(); blocks != len(row.whole.Children) {
				t.Errorf("the census counts %d top-level blocks; the document holds %d", blocks, len(row.whole.Children))
			}
			want := blockIDCounts(row.whole)
			for id, count := range want {
				if got := row.census.Count(id); got != count {
					t.Errorf("the census counts %q on %d blocks; the whole tree carries it on %d", id, got, count)
				}
			}
			for at := range row.census.held {
				if id := row.census.id(at); want[id] == 0 {
					t.Errorf("the census holds the id %q, which no block of the whole tree carries", id)
				}
			}
			if row.census.held != countStoredIDs(row.whole) {
				t.Errorf("the census holds %d ids; the whole tree carries %d", row.census.held, countStoredIDs(row.whole))
			}
			if got, want := fmt.Sprint(row.census.RepairBlocks()), fmt.Sprint(stampedBlocksOf(row.whole)); got != want {
				t.Errorf("the census names blocks %s for the stamp to write into; the whole tree's stamp writes into %s", got, want)
			}
			// Each block's own ids are the ids that block holds, in document order.
			for index, block := range row.whole.Children {
				if got, want := fmt.Sprint(censusBlockIDs(row.census, index)), fmt.Sprint(storedIDsIn(block)); got != want {
					t.Errorf("the census holds %s for block %d; the block carries %s", got, index, want)
				}
			}
		})
	}
}

// TestTheSparseStampWritesTheIDsTheWholeStampWrites holds EnsureBlockIDsSparse to
// EnsureBlockIDsCount: the same blocks keep their ids, the same ones take a new one, and the same
// count is answered.
func TestTheSparseStampWritesTheIDsTheWholeStampWrites(t *testing.T) {
	t.Parallel()
	for _, row := range censusRows(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			before := nodeIDsIn(row.whole)
			wholeStamped := cloneNode(row.whole)
			wantCount := EnsureBlockIDsCount(wholeStamped)

			sparse := sparseOf(row.whole)
			// An edit fills the blocks the census names for the stamp, and the blocks its
			// operations touched; here the first block stands for those.
			for _, index := range append([]int{0}, row.census.RepairBlocks()...) {
				if sparse.Children[index].Unfilled() {
					if err := sparse.Children[index].Fill(cloneNode(row.whole.Children[index])); err != nil {
						t.Fatalf("fill block %d: %v", index, err)
					}
				}
			}
			gotCount, err := EnsureBlockIDsSparse(sparse, row.census)
			if err != nil {
				t.Fatalf("stamp the sparse document: %v", err)
			}
			if gotCount != wantCount {
				t.Errorf("the sparse stamp writes %d ids; the whole stamp writes %d", gotCount, wantCount)
			}
			if err := fillRemaining(sparse, row.whole); err != nil {
				t.Fatal(err)
			}
			// The two stamps are compared node by node: the same nodes keep the id they carried,
			// and the others take one of their own, which no other node carries.
			got, want := nodeIDsIn(sparse), nodeIDsIn(wholeStamped)
			if len(got) != len(want) || len(got) != len(before) {
				t.Fatalf("the stamped documents hold %d and %d blocks; the document held %d", len(got), len(want), len(before))
			}
			minted := map[string]bool{}
			for index := range want {
				switch {
				case want[index] == before[index] && got[index] != before[index]:
					t.Errorf("block %d: the whole stamp keeps %q and the sparse stamp writes %q", index, before[index], got[index])
				case want[index] != before[index] && got[index] == before[index]:
					t.Errorf("block %d: the whole stamp writes over %q and the sparse stamp keeps it", index, before[index])
				case want[index] != before[index]:
					if minted[got[index]] || got[index] == "" {
						t.Errorf("block %d: the sparse stamp wrote %q, which another block carries", index, got[index])
					}
					minted[got[index]] = true
				}
			}
			// The ids the stamp wrote must reach the document, not the tree alone: a block it
			// wrote into is a block the change writes (SparseRuns), and UpdateDocumentBlocks
			// writes the blocks the runs name and no other, so the fragment carries what the
			// stamp left in the tree.
			next, err := ValidateDocument(sparse, "the sparse stamp")
			if err != nil {
				t.Fatalf("the stamped document is no document a write could store: %v", err)
			}
			runs, _ := SparseRuns(sparse, row.census.Blocks())
			live, fragment := yjsDocument(t, row.whole)
			if err := live.TransactE(func(txn *crdt.Transaction) error {
				return UpdateDocumentBlocks(txn, fragment, next, runs)
			}); err != nil {
				t.Fatalf("write the stamped blocks into the document: %v", err)
			}
			read, err := ReadUnshared(fragment)
			if err != nil {
				t.Fatalf("read the document the stamp wrote: %v", err)
			}
			if written := nodeIDsIn(read.Node()); fmt.Sprint(written) != fmt.Sprint(got) {
				t.Errorf("the document the write left carries the ids %v; the stamp wrote %v", written, got)
			}
		})
	}

	// A stamp that would write into a block no edit read is a fault: the caller was told which
	// blocks to fill (RepairBlocks) and did not.
	row := censusOf(t, "an id two blocks carry", document(
		withID(paragraphOf(textOf("First.")), "same"),
		withID(paragraphOf(textOf("Second.")), "same"),
	))
	if _, err := EnsureBlockIDsSparse(sparseOf(row.whole), row.census); err == nil {
		t.Error("stamping a document whose repeated id stands in a block no edit read was accepted")
	} else if !errors.Is(err, ErrStandIn) {
		t.Errorf("stamping such a document answers %v; want ErrStandIn", err)
	}
}

// TestTheSparseStampMintsTheIDsTheWholeStampMints holds EnsureBlockIDsSparse to
// EnsureBlockIDsCount id for id, with one minting sequence for both stamps: over every corpus row
// as it stands, and over documents an edit has changed - blocks moved, a block the edit read
// carrying the id of a block it did not read, before that block and after it, and a minted id such
// a block carries. The sparse stamp writes the very ids the whole stamp writes, in the same nodes
// and in the same order, or refuses (ErrStandIn) where the whole stamp would write into a block
// the edit did not read.
func TestTheSparseStampMintsTheIDsTheWholeStampMints(t *testing.T) {
	t.Parallel()
	block := func(id, text string) *Node { return withID(paragraphOf(textOf(text)), id) }
	unnamed := func(text string) *Node { return paragraphOf(textOf(text)) }
	same := func(blocks []*Node) []*Node { return blocks }
	type editedRow struct {
		name string
		row  censusRow
		// fill is the live blocks the edit read, beside the census's RepairBlocks, which an edit
		// reads unless leaveRepairs says it left them.
		fill         []int
		leaveRepairs bool
		// edit makes the edited document's top-level blocks of the live document's, in live
		// order; a block it returns twice stands twice.
		edit func(blocks []*Node) []*Node
		// minted is what the minting sequence gives before ids of its own.
		minted  []string
		refused bool
	}
	var rows []editedRow
	for _, row := range censusRows(t) {
		rows = append(rows, editedRow{name: row.name, row: row, fill: []int{0}, edit: same})
	}
	for _, row := range []struct {
		editedRow
		live *Node
	}{
		{editedRow{name: "a block moved before the blocks it followed", edit: func(b []*Node) []*Node {
			return []*Node{b[2], b[0], b[1]}
		}}, document(block("a", "A."), block("b", "B."), block("c", "C."))},
		{editedRow{name: "a repeated id's later holder moved before the unread block that keeps it", edit: func(b []*Node) []*Node {
			return []*Node{b[2], b[0], b[1]}
		}, refused: true}, document(block("x", "A."), block("y", "B."), block("x", "C."))},
		{editedRow{name: "a repeated id's later holder moved, still after the unread block that keeps it", edit: func(b []*Node) []*Node {
			return []*Node{b[0], b[2], b[1]}
		}}, document(block("x", "A."), block("y", "B."), block("x", "C."))},
		{editedRow{name: "an inserted block naming the id of an unread block after it", edit: func(b []*Node) []*Node {
			return []*Node{block("b", "New."), b[0], b[1]}
		}, refused: true}, document(block("a", "A."), block("b", "B."))},
		{editedRow{name: "an inserted block naming the id of an unread block before it", edit: func(b []*Node) []*Node {
			return []*Node{b[0], b[1], block("a", "New.")}
		}}, document(block("a", "A."), block("b", "B."))},
		{editedRow{name: "a read block naming the id of an unread block before it", fill: []int{1}, edit: func(b []*Node) []*Node {
			b[1].SetID("a")
			return b
		}}, document(block("a", "A."), block("b", "B."), block("c", "C."))},
		{editedRow{name: "a read block naming the id of an unread block after it", fill: []int{0}, edit: func(b []*Node) []*Node {
			b[0].SetID("c")
			return b
		}, refused: true}, document(block("a", "A."), block("b", "B."), block("c", "C."))},
		{editedRow{name: "a minted id an unread block before it carries", edit: same, minted: []string{"a", "a"}},
			document(block("a", "A."), unnamed("Unnamed."))},
		{editedRow{name: "a minted id an unread block after it carries", edit: same, minted: []string{"a"}, refused: true},
			document(unnamed("Unnamed."), block("a", "A."))},
		{editedRow{name: "a block a stamp writes into left unread", edit: same, leaveRepairs: true, refused: true},
			document(block("a", "A."), unnamed("Unnamed."), block("b", "B."))},
		{editedRow{name: "an unread block standing twice", edit: func(b []*Node) []*Node {
			return []*Node{b[0], b[1], b[0]}
		}, refused: true}, document(block("a", "A."), block("b", "B."))},
	} {
		row.row = censusOf(t, row.name, row.live)
		rows = append(rows, row.editedRow)
	}
	// mintingFrom is a minting sequence: first's ids in turn, then ids of its own.
	mintingFrom := func(first []string) func() string {
		minted := 0
		return func() string {
			minted++
			if minted <= len(first) {
				return first[minted-1]
			}
			return fmt.Sprintf("minted-%d", minted)
		}
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sparse := sparseOf(row.row.whole)
			fill := row.fill
			if !row.leaveRepairs {
				fill = append(append([]int{}, fill...), row.row.census.RepairBlocks()...)
			}
			for _, index := range fill {
				if sparse.Children[index].Unfilled() {
					if err := sparse.Children[index].Fill(cloneNode(row.row.whole.Children[index])); err != nil {
						t.Fatalf("fill block %d: %v", index, err)
					}
				}
			}
			sparse = document(row.edit(append([]*Node{}, sparse.Children...))...)
			var whole []*Node
			for _, node := range row.edit(cloneNode(row.row.whole).Children) {
				whole = append(whole, cloneNode(node))
			}
			wholeStamped := document(whole...)
			wantCount := ensureBlockIDs(wholeStamped, mintingFrom(row.minted))
			gotCount, err := ensureBlockIDsSparse(sparse, row.row.census, mintingFrom(row.minted))
			if row.refused {
				if !errors.Is(err, ErrStandIn) {
					t.Fatalf("the sparse stamp answers %d, %v; want ErrStandIn, since the whole stamp writes into a block the edit did not read", gotCount, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("stamp the sparse document: %v", err)
			}
			if gotCount != wantCount {
				t.Errorf("the sparse stamp writes %d ids; the whole stamp writes %d", gotCount, wantCount)
			}
			if err := fillRemaining(sparse, row.row.whole); err != nil {
				t.Fatal(err)
			}
			if got, want := nodeIDsIn(sparse), nodeIDsIn(wholeStamped); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("the sparse stamp leaves the ids %q; the whole stamp leaves %q", got, want)
			}
		})
	}
}

// TestTheSparseRepeatedBlockIDAnswersWhatTheWholeOneAnswers holds RepeatedBlockIDSparse to
// RepeatedBlockID: the same verdict and the same words, for a write that repeats an id and for one
// that does not.
func TestTheSparseRepeatedBlockIDAnswersWhatTheWholeOneAnswers(t *testing.T) {
	t.Parallel()
	for _, row := range censusRows(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ids := storedIDsIn(row.whole)
			// The ids a write may name: none, the document's first and its last, which a block
			// the edit did not read carries wherever the row fills another.
			named := []*Node{document(paragraphOf(textOf("Written.")))}
			for _, id := range pickIDs(ids) {
				named = append(named, document(withID(paragraphOf(textOf("Written.")), id)))
			}
			for _, index := range pickBlocks(len(row.whole.Children)) {
				sparse := sparseOf(row.whole)
				if err := sparse.Children[index].Fill(cloneNode(row.whole.Children[index])); err != nil {
					t.Fatalf("fill block %d: %v", index, err)
				}
				for _, fragment := range named {
					// The write inserts the fragment at the document's end, which is where an
					// insert of a block leaves it in either document.
					sparseNext := document(append(append([]*Node{}, sparse.Children...), cloneNode(fragment.Children[0]))...)
					wholeNext := document(append(append([]*Node{}, row.whole.Children...), cloneNode(fragment.Children[0]))...)
					got := RepeatedBlockIDSparse(sparse, sparseNext, fragment, row.census)
					want := RepeatedBlockID(row.whole, wholeNext, fragment)
					if diff := errorDiff(want, got); diff != "" {
						t.Errorf("block %d filled, writing %v: %s", index, storedIDsIn(fragment), diff)
					}
				}
			}
		})
	}
}

// pickIDs is the ids a written fragment is driven over: the document's first and its last.
func pickIDs(ids []string) []string {
	if len(ids) < 2 {
		return ids
	}
	return []string{ids[0], ids[len(ids)-1]}
}

// pickBlocks is the top-level blocks a row fills, one at a time: the first, the middle and the
// last, so that an id a block the edit did not read carries is among the ones a write names.
func pickBlocks(blocks int) []int {
	picked := []int{0}
	for _, index := range []int{blocks / 2, blocks - 1} {
		if index > picked[len(picked)-1] {
			picked = append(picked, index)
		}
	}
	return picked
}

// countStoredIDs is how many stored block ids tree carries.
func countStoredIDs(tree *Node) int {
	return len(storedIDsIn(tree))
}

// storedIDsIn is every stored block id of tree, in document order, as a stamp of the whole tree
// reads them.
func storedIDsIn(tree *Node) []string {
	var ids []string
	walkBlockIDs(tree, func(id string) bool {
		ids = append(ids, id)
		return true
	})
	return ids
}

// stampedBlocksOf is the top-level index of each block EnsureBlockIDsCount writes an id into,
// taken from the stamp itself: the block's ids before and after it differ.
func stampedBlocksOf(tree *Node) []int {
	stamped := cloneNode(tree)
	EnsureBlockIDsCount(stamped)
	var blocks []int
	for index, block := range tree.Children {
		if fmt.Sprint(storedIDsIn(block)) != fmt.Sprint(storedIDsIn(stamped.Children[index])) {
			blocks = append(blocks, index)
		}
	}
	return blocks
}

// nodeIDsIn is the block id of every node a stamp visits, in document order, "" where the node
// carries none a stamp would keep: the stamp's own node set, so two stamps of one document are
// compared node by node.
func nodeIDsIn(tree *Node) []string {
	var ids []string
	Walk(tree, func(node *Node) bool {
		if node.Type == "doc" || isInlineNodeType(node.Type) || node.Unfilled() {
			return true
		}
		id, ok := storedBlockID(node)
		if !ok {
			// An id no ask row or anchor can be stored under is minted again, as a missing one is.
			id = ""
		}
		ids = append(ids, id)
		return true
	})
	return ids
}

// censusBlockIDs is the ids the census holds for the live document's top-level block index.
func censusBlockIDs(census BlockIDCensus, index int) []string {
	start, end := census.blockIDs(index)
	var ids []string
	for at := start; at < end; at++ {
		ids = append(ids, census.id(at))
	}
	return ids
}
