package pmdoc

import (
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func setsBlockText(at int, text string) func(*Node) {
	return func(tree *Node) { tree.Children[at].Children = []*Node{{Type: "text", Text: text}} }
}

func dropsBlock(at int) func(*Node) {
	return func(tree *Node) { tree.Children = slices.Delete(tree.Children, at, at+1) }
}

func addsBlock(at int, text string) func(*Node) {
	return func(tree *Node) {
		tree.Children = slices.Insert(tree.Children, at, &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: text}}})
	}
}

func changedFragment(t *testing.T, doc *crdt.Doc, frag *crdt.YXmlFragment, changes ...func(*Node)) (before, after *Node) {
	t.Helper()
	before, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	after = before.Clone()
	for _, change := range changes {
		change(after)
	}
	writeUpdate(t, doc, frag, after)
	return before, after
}

func TestAWriteClashesWithAChangeOfABlockThatItChangedToo(t *testing.T) {
	t.Parallel()
	type changes = []func(*Node)
	for _, row := range []struct {
		name   string
		write  changes
		others changes
		block  string
		list   bool
		merged bool
	}{
		{name: "another block", write: changes{setsBlockText(1, "Two edited.")}, others: changes{setsBlockText(0, "One!")}},
		{name: "the same block", write: changes{setsBlockText(1, "Two edited.")}, others: changes{setsBlockText(1, "Two.!")}, block: "Two.", merged: true},
		{name: "the same block after another operation", write: changes{setsBlockText(1, "Two edited."), setsBlockText(2, "Three edited.")}, others: changes{setsBlockText(1, "Two.!")}, block: "Two.", merged: true},
		{name: "a block that the write removes", write: changes{dropsBlock(1)}, others: changes{setsBlockText(1, "Two.!")}, block: "Two."},
		{name: "a block that is removed", write: changes{setsBlockText(1, "Two edited.")}, others: changes{dropsBlock(1)}, block: "Two.", merged: true},
		{name: "a block that is taken out and put in again", write: changes{setsBlockText(1, "Two edited.")}, others: changes{dropsBlock(1), addsBlock(1, "Two.")}, block: "Two.", merged: true},
		{name: "words that are removed and brought back", write: changes{setsBlockText(1, "Dos.")}, others: changes{setsBlockText(1, "x"), setsBlockText(1, "Two.")}, merged: true},
		{name: "a new block above", write: changes{setsBlockText(1, "Two edited.")}, others: changes{addsBlock(0, "Zero.")}},
		{name: "a change beside a new block of the write", write: changes{addsBlock(1, "New.")}, others: changes{setsBlockText(1, "Two.!")}},
		{name: "a new block of each", write: changes{addsBlock(1, "New.")}, others: changes{addsBlock(3, "Four.")}, list: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc, frag, _, _ := liveMarkdown(t, "One.\n\nTwo.\n\nThree.\n")
			own := crdt.New()
			if err := crdt.ApplyUpdateV1(own, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
				t.Fatal(err)
			}
			ownFrag := own.GetXmlFragment("prosemirror")
			read, err := Read(ownFrag)
			if err != nil {
				t.Fatal(err)
			}
			written := ReadBlocks(ownFrag, read)
			if !written.Empty() {
				t.Fatal("a write that changed nothing is not empty")
			}
			for _, change := range row.write {
				before, after := changedFragment(t, own, ownFrag, change)
				written = written.With(ownFrag, before, after)
			}
			for _, change := range row.others {
				changedFragment(t, doc, frag, change)
			}
			unshared := unsharedReader(nil)
			block := func(element *crdt.YXmlElement) (*Node, error) { return unshared.element(element, nil, 1) }

			clash := written.Clash(frag, block)
			if (clash != nil) != (row.block != "" || row.list) {
				t.Fatalf("clash = %+v, want the block %q or the list: %t", clash, row.block, row.list)
			}
			if clash != nil && (clash.List != row.list || clash.Read != nil && TextContent(clash.Read) != row.block || !row.list && clash.Read == nil) {
				t.Errorf("clash = %+v, want the block %q or the list: %t", clash, row.block, row.list)
			}
			if err := crdt.ApplyUpdateV1(doc, crdt.EncodeStateAsUpdateV1(own, nil), nil); err != nil {
				t.Fatal(err)
			}
			if clash, err := written.ClashMerged(frag, block); err != nil || (clash != nil) != row.merged {
				t.Errorf("clash in the merged text = %+v, %v, want one: %t", clash, err, row.merged)
			}
		})
	}
}
