package pmdoc

import (
	"errors"
	"slices"
	"testing"
)

func TestMovingTheLeadingMarkKeepsEveryBlockAndLeavesTheInputAlone(t *testing.T) {
	t.Parallel()
	for _, first := range []bool{false, true} {
		doc := &Node{Type: "doc", Children: []*Node{paragraph("First."), paragraph("\ufeffSecond."), paragraph("Third.")}}
		moved, anchor, after := 1, 0, false
		if first {
			doc.Children[0].Children[0].Text = "\ufeffFirst."
			doc.Children[1].Children[0].Text = "Second."
			moved, anchor, after = 0, 1, true
		}
		for index, id := range []string{"first", "second", "third"} {
			doc.Children[index].SetID(id)
		}
		valid, err := ValidateDocument(doc, "test")
		if err != nil {
			t.Fatal(err)
		}
		before := cloneNode(doc)
		out, err := valid.MoveBlock(doc.Children[moved].ID(), idRange(t, doc, doc.Children[anchor].ID()), after, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !doc.EqualWithBlockIDs(before) {
			t.Fatal("moving a block holding the leading mark changed the input")
		}
		if !slices.Equal(out.Children, []*Node{doc.Children[1], doc.Children[0], doc.Children[2]}) {
			t.Fatal("the move did not keep the three original block nodes in their new order")
		}
	}
}

func TestCopiedOperationPathsOwnTheirMutableAttributes(t *testing.T) {
	t.Parallel()
	doc, err := Parse("| A | B |\n| --- | --- |\n| a1 | b1 |\n| a2 | b2 |\n\n:::callout{#c1 kind=\"note\" title=\"Held\"}\nBody.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	cell := doc.Children[0].Children[1].Children[0]
	attrs := attrsOf[TableCellAttrs](cell.Attrs.Core)
	attrs.Colwidth = Some([]float64{80})
	cell.Attrs.Core = attrs
	cell.Attrs.carried = map[string]any{"extension": "held"}
	valid, err := ValidateDocument(doc, "test")
	if err != nil {
		t.Fatal(err)
	}
	before := cloneNode(doc)
	out, err := valid.DeleteTableRow(doc.Children[0].ID(), 0)
	if err != nil {
		t.Fatal(err)
	}
	promoted := out.Children[0].Children[0].Children[0]
	widths := attrsOf[TableCellAttrs](promoted.Attrs.Core).Colwidth.Value()
	widths[0] = 120
	promoted.Attrs.carried["extension"] = "changed"
	if !doc.EqualWithBlockIDs(before) {
		t.Fatal("the promoted header cell aliases the original cell's widths or carried attributes")
	}
	if out.Children[1] != doc.Children[1] {
		t.Fatal("header promotion copied the unrelated callout")
	}
	out, err = SetBlockAttributes(doc, "c1", map[string]any{"title": "New"})
	if err != nil {
		t.Fatal(err)
	}
	out.Children[1].Attrs.Block["kind"] = "warning"
	if !doc.EqualWithBlockIDs(before) {
		t.Fatal("the patched typed block aliases the original block's attribute map")
	}
}

func TestPlainTransformsKeepTheirWholeDocumentStandInRefusal(t *testing.T) {
	t.Parallel()
	whole, err := Parse(pathCopyFixture)
	if err != nil {
		t.Fatal(err)
	}
	titleAt, taskAt := quoteRange(t, whole, "Title").From, quoteRange(t, whole, "one").From
	for _, test := range []struct {
		name string
		run  func(*Node) (*Node, error)
	}{
		{"retype", func(doc *Node) (*Node, error) {
			return RetypeBlock(doc, whole.Children[1].ID(), "callout", map[string]any{"kind": "note"})
		}},
		{"attributes", func(doc *Node) (*Node, error) { return SetBlockAttributes(doc, "c1", map[string]any{"title": "New"}) }},
		{"body", func(doc *Node) (*Node, error) { return SetBlockBody(doc, "c1", []*Node{paragraph("New.")}, nil) }},
		{"heading", func(doc *Node) (*Node, error) { return SetHeadingLevel(doc, titleAt, 2) }},
		{"task", func(doc *Node) (*Node, error) { return SetTaskChecked(doc, taskAt, true) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sparse := sparseValidationDocument(t, whole, 0, 1, 2, 3, 4, 5)
			if out, err := test.run(sparse.node()); out != nil || !errors.Is(err, ErrStandIn) {
				t.Fatalf("the plain transform answered %v, %v; want no result and ErrStandIn", out, err)
			}
		})
	}
}

func sparseValidationDocument(t *testing.T, whole *Node, read ...int) *SparseDocument {
	t.Helper()
	bounds := make([]Range, len(whole.Children))
	position := 0
	for index, block := range whole.Children {
		bounds[index] = Range{From: position, To: position + nodeSize(block)}
		position = bounds[index].To
	}
	sparse, err := NewSparseDocument(bounds)
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range read {
		if err := sparse.Fill(index, whole.Children[index]); err != nil {
			t.Fatal(err)
		}
	}
	return sparse
}
