package pmdoc

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestASparseScalarChangeAnswersAsItsWholeDocumentAndSharesEveryOtherBlock(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		quote string
		block int
		run   func(valid ValidSparseDocument, position int) (*SparseDocument, error)
	}{
		{
			name: "a heading's level", quote: "Title", block: 0,
			run: func(valid ValidSparseDocument, position int) (*SparseDocument, error) {
				return valid.SetHeadingLevel(position, 3)
			},
		},
		{
			name: "a task item checked", quote: "one", block: 2,
			run: func(valid ValidSparseDocument, position int) (*SparseDocument, error) {
				return valid.SetTaskChecked(position, true)
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			whole, err := Parse(pathCopyFixture)
			if err != nil {
				t.Fatal(err)
			}
			_, _, layout := measuredReadbackLayout(t, whole)
			wholeValid, err := ValidateDocument(whole, "test")
			if err != nil {
				t.Fatal(err)
			}
			position := quoteRange(t, whole, test.quote).From
			wholeOut, err := test.run(wholeValid.Sparse(), position)
			if err != nil {
				t.Fatalf("the whole document refused: %v", err)
			}
			wholeTree, err := wholeOut.Whole()
			if err != nil {
				t.Fatal(err)
			}
			sparse := sparseValidationDocument(t, whole, test.block)
			input := slices.Clone(sparse.node().Children)
			valid, err := layout.ValidateSparseDocument(sparse, "test")
			if err != nil {
				t.Fatal(err)
			}
			out, err := test.run(valid, position)
			if err != nil {
				t.Fatalf("the sparse document reading block %d refused: %v", test.block, err)
			}
			if !wholeTree.EqualWithBlockIDs(wholeOfSparse(out, whole)) {
				t.Fatal("the sparse answer, with its unread blocks put back, differs from the whole document's")
			}
			if !slices.Equal(sparse.node().Children, input) || !sparse.node().Children[test.block].EqualWithBlockIDs(whole.Children[test.block]) {
				t.Fatal("the change altered the sparse document it was given")
			}
			if len(out.node().Children) != len(input) {
				t.Fatalf("the answer holds %d top-level blocks, want %d", len(out.node().Children), len(input))
			}
			for index, block := range out.node().Children {
				if shared := block == input[index]; shared == (index == test.block) {
					t.Fatalf("top-level block %d is shared=%t; want every block but %d shared", index, shared, test.block)
				}
			}
			if unread := len(out.Unread()); unread != len(whole.Children)-1 {
				t.Fatalf("the answer holds %d unread blocks, want %d", unread, len(whole.Children)-1)
			}
			elsewhere, err := layout.ValidateSparseDocument(sparseValidationDocument(t, whole, 1), "test")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := test.run(elsewhere, position); !errors.Is(err, ErrStandIn) || errors.Is(err, ErrSchema) || errors.Is(err, ErrTargetNotFound) {
				t.Fatalf("a change inside an unread block answered %v, want ErrStandIn alone", err)
			}
		})
	}
}

func markerRunFixture(t *testing.T) *Node {
	t.Helper()
	doc, err := Parse("Far.\n\nNear.\n\n- alpha\n\n* beta\n\n- gamma\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Children) != 5 {
		t.Fatalf("the fixture parses as %d top-level blocks, want 5", len(doc.Children))
	}
	doc.Children = slices.Insert(doc.Children, 3, paragraph(""))
	return doc
}

func TestASparseListMarkerAlternatesWithTheListsBeforeIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		quote string
		block int
		other bool
	}{
		{quote: "alpha", block: 2, other: false},
		{quote: "beta", block: 4, other: true},
		{quote: "gamma", block: 5, other: false},
	} {
		t.Run(test.quote, func(t *testing.T) {
			t.Parallel()
			whole := markerRunFixture(t)
			position := quoteRange(t, whole, test.quote).From
			want, _, found := markerAt(whole, position)
			if !found || want.Kind != MarkerBullet || want.Other != test.other {
				t.Fatalf("the whole marker is %+v, found=%t; want a bullet marker with other=%t", want, found, test.other)
			}
			sparse := sparseValidationDocument(t, whole, test.block)
			read := func(live int) error { return sparse.Fill(live, whole.Children[live]) }
			got, found, err := sparse.MarkerAt(position, read)
			if err != nil || !found || got != want {
				t.Fatalf("the sparse marker is %+v, found=%t, %v; want %+v", got, found, err, want)
			}
			if _, filled := sparse.Block(0); filled {
				t.Fatal("the marker read a block before the paragraph that ends the run of lists")
			}
			for index := 1; index < test.block; index++ {
				if _, filled := sparse.Block(index); !filled {
					t.Fatalf("block %d, inside the run the marker depends on, was left unread", index)
				}
			}
		})
	}
}

func TestASparseListMarkerRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	whole := markerRunFixture(t)
	beta := quoteRange(t, whole, "beta").From
	for _, test := range []struct {
		name     string
		position int
		read     func(sparse *SparseDocument) func(int) error
	}{
		{
			name: "no reader for a list before it", position: beta,
			read: func(*SparseDocument) func(int) error { return nil },
		},
		{
			name: "a reader that leaves the block unread", position: beta,
			read: func(*SparseDocument) func(int) error { return func(int) error { return nil } },
		},
		{
			name: "a position inside an unread block", position: quoteRange(t, whole, "Near").From,
			read: func(sparse *SparseDocument) func(int) error {
				return func(live int) error { return sparse.Fill(live, whole.Children[live]) }
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sparse := sparseValidationDocument(t, whole, 4)
			marker, found, err := sparse.MarkerAt(test.position, test.read(sparse))
			if !errors.Is(err, ErrStandIn) || found || marker != (BlockMarker{}) {
				t.Fatalf("the marker answered %+v, found=%t, %v; want ErrStandIn and no marker", marker, found, err)
			}
		})
	}
}

func TestSparseDerivedSettlingAnswersAsTheWholeAndLeavesUnreadBlocksAlone(t *testing.T) {
	t.Parallel()
	whole, err := Parse("Intro.\n\n| h |\n| :- |\n| old |\n\nTail.\n")
	if err != nil {
		t.Fatal(err)
	}
	table := cloneNode(whole.Children[1])
	added := cloneNode(table.Children[1])
	added.Attrs = Attrs{}
	cell := added.Children[0]
	cell.Attrs = Attrs{Core: TableCellAttrs{Alignment: Null[string](), Colspan: Some(float64(1)), Rowspan: Some(float64(1)), Colwidth: Null[[]float64]()}}
	cell.Children[0].Children = []*Node{{Type: "text", Text: "new"}}
	table.Children = append(table.Children, added)
	before := sparseValidationDocument(t, whole, 1)
	after := before.Replacing(map[int]*Node{1: table})
	settled := SettleDerivedSparse(before, after, nil)
	wholeAfter := &Node{Type: whole.Type, Attrs: whole.Attrs, Children: []*Node{whole.Children[0], table, whole.Children[2]}}
	if !SettleDerived(whole, wholeAfter, nil).EqualWithBlockIDs(wholeOfSparse(settled, whole)) {
		t.Fatal("the sparse settling, with its unread blocks put back, differs from the whole settling")
	}
	if alignment := attrsOf[TableCellAttrs](settled.node().Children[1].Children[2].Children[0].Attrs.Core).Alignment.Value(); alignment != "left" {
		t.Fatalf("the new cell's alignment = %v, want left", alignment)
	}
	if alignment := attrsOf[TableCellAttrs](cell.Attrs.Core).Alignment; alignment != Null[string]() {
		t.Fatalf("the settling changed its input's new cell to %v", alignment)
	}
	for _, index := range []int{0, 2} {
		if block := settled.node().Children[index]; block != after.node().Children[index] || !block.unfilled() {
			t.Fatalf("unread block %d was replaced or read by the settling", index)
		}
	}
	unchanged := before.Replacing(map[int]*Node{1: cloneNode(whole.Children[1])})
	if SettleDerivedSparse(before, unchanged, nil) != unchanged {
		t.Fatal("a settling that changes nothing answered another document")
	}
}

func TestASparseTableIndexRefusalReadsOnlyTheTable(t *testing.T) {
	t.Parallel()
	whole, err := Parse(sparseOperationFixture)
	if err != nil {
		t.Fatal(err)
	}
	_, _, layout := measuredReadbackLayout(t, whole)
	id := whole.Children[2].ID()
	want := validOf(t, whole).Sparse().TableIndexErrorFor(id, "row", "9", "is past the last row")
	read, err := layout.ValidateSparseDocument(sparseValidationDocument(t, whole, 2), "test")
	if err != nil {
		t.Fatal(err)
	}
	var index *TableIndexError
	if got := read.TableIndexErrorFor(id, "row", "9", "is past the last row"); !errors.As(got, &index) || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the sparse refusal is %v, want the whole document's %v", got, want)
	}
	unread, err := layout.ValidateSparseDocument(sparseValidationDocument(t, whole, 1), "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := unread.TableIndexErrorFor(id, "row", "9", "is past the last row"); !errors.Is(err, ErrStandIn) || errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("a table in an unread block answered %v, want ErrStandIn alone", err)
	}
}
