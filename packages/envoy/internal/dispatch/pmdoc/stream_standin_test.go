package pmdoc

import (
	"errors"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// TestTheStreamedPassesRefuseABlockNoEditRead holds the streamed passes to the stand-in rule. A
// change that brings a block no edit read - SparseRuns gives such blocks for the blocks a move up
// passes over - is refused with ErrStandIn by each substituted finder read that walks it, and so is
// a streamed token whose touched block is a stand-in: a stand-in holds none of its block's
// content, so no pass can count its positions or read its text. The control fills every block the
// change brings, as an agent edit does before it reads, and the finder answers the bounds of the
// document the change makes.
func TestTheStreamedPassesRefuseABlockNoEditRead(t *testing.T) {
	t.Parallel()
	whole := document(paragraphOf(textOf("Alpha")), paragraphOf(textOf("Bravo")), paragraphOf(textOf("Charlie")), paragraphOf(textOf("Delta")))
	doc, fragment := yjsDocument(t, whole)
	sparse := sparseOf(whole)
	if err := sparse.Children[3].Fill(cloneNode(whole.Children[3])); err != nil {
		t.Fatal(err)
	}
	moved := document(sparse.Children[3], sparse.Children[0], sparse.Children[1], sparse.Children[2])
	runs, blocks := SparseRuns(moved, len(whole.Children))
	if !slices.ContainsFunc(blocks, (*Node).Unfilled) {
		t.Fatalf("UNKNOWN: the move up brings no unfilled stand-in (runs %v), so no row below could fail", runs)
	}
	var bounds []Range
	pos := 0
	for _, child := range moved.Children {
		bounds = append(bounds, Range{From: pos, To: pos + nodeSize(child)})
		pos += nodeSize(child)
	}
	reads := []struct {
		name string
		read func(*LiveFinder) error
	}{
		{"BlockBounds", func(f *LiveFinder) error { _, err := f.BlockBounds(nil); return err }},
		{"BlockIndexes", func(f *LiveFinder) error { _, _, err := f.BlockIndexes(Range{From: 1, To: pos - 1}); return err }},
		{"Quote", func(f *LiveFinder) error { _, err := f.Quote("Bravo", nil, nil); return err }},
		{"BlockIndex", func(f *LiveFinder) error { _, _, err := f.BlockIndex("no-such-block", false); return err }},
	}
	for _, read := range reads {
		var err error
		doc.Transact(func(txn *crdt.Transaction) { err = read.read(NewSubstitutedFinder(txn, fragment, runs, blocks)) })
		if !errors.Is(err, ErrStandIn) {
			t.Errorf("the substituted finder's %s over a change bringing a block no edit read answers %v; want ErrStandIn", read.name, err)
		}
	}
	var tokenErr error
	doc.Transact(func(txn *crdt.Transaction) {
		_, tokenErr = StreamDocumentToken(txn, fragment, []int{0}, []*Node{StandIn(0, nodeSize(whole.Children[0]))})
	})
	if !errors.Is(tokenErr, ErrStandIn) {
		t.Errorf("StreamDocumentToken with a stand-in as its touched block answers %v; want ErrStandIn", tokenErr)
	}
	for _, block := range blocks {
		if block.Unfilled() {
			index, _ := block.LiveIndex()
			if err := block.Fill(cloneNode(whole.Children[index])); err != nil {
				t.Fatal(err)
			}
		}
	}
	var got []Range
	var err error
	doc.Transact(func(txn *crdt.Transaction) {
		got, err = NewSubstitutedFinder(txn, fragment, runs, blocks).BlockBounds(nil)
	})
	if err != nil || !slices.Equal(got, bounds) {
		t.Errorf("with every block the change brings filled, BlockBounds answers %v, %v; want %v", got, err, bounds)
	}
}
