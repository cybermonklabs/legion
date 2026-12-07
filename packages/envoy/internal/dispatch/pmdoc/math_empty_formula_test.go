package pmdoc

import (
	"testing"

	"github.com/reearth/ygo/crdt"
)

// The browser reads each of these as a list item holding an empty paragraph and a display formula
// with no source, as it reads the same text with a code fence, which a write takes. A creating
// build takes the formula too, and stores text that reads back to it.
func TestMathCreatingWriteTakesAnEmptyDisplayFormulaInAListItem(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, markdown := range []string{"- $$\n", "1. $$\n", "- $$\n  $$\n"} {
		got, err := ParseForWrite(markdown, nil)
		if err != nil {
			t.Errorf("a creating build refuses %q: %v", markdown, err)
			continue
		}
		back, err := ReadBack(got)
		if err != nil || !back.Equal(got) {
			t.Errorf("%q does not read back from its rendering: %v", markdown, err)
		}
	}
}

// A person who erases a formula's whole source in the editor leaves a formula with no source in
// the document. The reading build reads that document, and the text it stores and serves for it
// reads back to the tree it read.
func TestMathErasedFormulaReadsBackFromItsStoredText(t *testing.T) {
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	item := func(children ...*Node) *Node {
		return &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: Null[bool](), Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}}, Children: children}
	}
	for name, tree := range map[string]*Node{
		"inline formula": {Type: "doc", Children: []*Node{
			{Type: "paragraph", Children: []*Node{text("Before r"), {Type: "math_inline"}, text(" after.")}},
		}},
		"display formula in a tight list item": {Type: "doc", Children: []*Node{
			{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{
				item(&Node{Type: "paragraph", Children: []*Node{text("Item")}}, &Node{Type: "math_block"}),
			}},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			EnsureBlockIDs(tree)
			doc := crdt.New(crdt.WithClientID(5))
			fragment := doc.GetXmlFragment("prosemirror")
			// The editor's binding writes the tree; the Go writer of a creating build stands in for it.
			restore := CreateStagedForTest()
			var err error
			doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, tree) })
			restore()
			if err != nil {
				t.Fatal(err)
			}
			got, err := Read(fragment)
			if err != nil {
				t.Fatalf("the reading build cannot read the document: %v", err)
			}
			back, err := ReadBack(got)
			if err != nil || !back.Equal(got) {
				rendered, _ := Render(got)
				t.Fatalf("stored text %q does not read back to the document's tree: %v", rendered, err)
			}
		})
	}
}
