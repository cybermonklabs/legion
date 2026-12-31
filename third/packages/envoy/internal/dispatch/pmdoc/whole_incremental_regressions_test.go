package pmdoc

import (
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type parityWork struct {
	written, spliced, fromBlocks, unmeasured int
}

func (w *parityWork) add(did parityWork) {
	w.written += did.written
	w.spliced += did.spliced
	w.fromBlocks += did.fromBlocks
	w.unmeasured += did.unmeasured
}

func parityRow(name string, tree *Node, ops ...func(*Node) parityOp) parityCase {
	ensureBlockIDs(tree, parityMint("row"))
	c := parityCase{name: name, attrs: tree.Attrs, blocks: tree.Children}
	for _, op := range ops {
		c.ops = append(c.ops, op(tree))
	}
	return c
}

const parityTwice = "Twice "

func doubleParityMarks(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
	var texts []*crdt.YXmlText
	var collect func(int, crdt.XMLNode) bool
	collect = func(_ int, child crdt.XMLNode) bool {
		switch node := child.(type) {
		case *crdt.YXmlText:
			texts = append(texts, node)
		case *crdt.YXmlElement:
			node.EachChild(collect)
		}
		return true
	}
	fragment.EachChild(collect)
	for _, node := range texts {
		at := 0
		runs, err := yTextDeltaInTransaction(node)
		if err != nil {
			return err
		}
		for _, run := range runs {
			value, _ := run.Insert.(string)
			length := text.Units16(value)
			if strings.HasPrefix(value, parityTwice) {
				again := crdt.Attributes{}
				for name, attrs := range run.Attributes {
					again[name+"--AAAAAAAA"] = attrs
				}
				node.Format(txn, at, length, again)
			}
			at += length
		}
	}
	return nil
}

func parityItemID(tree *Node, text string) string {
	id := ""
	Walk(tree, func(node *Node) bool {
		if id == "" && node.Type == "list_item" && len(node.Children) > 0 && len(node.Children[0].Children) > 0 && node.Children[0].Children[0].Text == text {
			id = node.ID()
		}
		return id == ""
	})
	return id
}

func parityRegressionRows(t *testing.T) []parityCase {
	t.Helper()
	SetBlockIDGenerator(parityMint("r"))
	parse := func(markdown string) *Node {
		tree, err := Parse(markdown)
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	document := func(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }
	replace := func(quote, with string) func(*Node) parityOp {
		return func(*Node) parityOp { return parityOp{kind: "replace", quote: quote, with: with} }
	}
	insert := func(quote string, after bool, with string) func(*Node) parityOp {
		return func(*Node) parityOp { return parityOp{kind: "insert", quote: quote, after: after, with: with} }
	}
	moveItem := func(item, quote string, after bool) func(*Node) parityOp {
		return func(tree *Node) parityOp {
			return parityOp{kind: "move", block: parityItemID(tree, item), quote: quote, after: after}
		}
	}
	moveTop := func(index int, quote string, after bool) func(*Node) parityOp {
		return func(tree *Node) parityOp {
			return parityOp{kind: "move", block: tree.Children[index].ID(), quote: quote, after: after}
		}
	}
	deleteTop := func(index int) func(*Node) parityOp {
		return func(tree *Node) parityOp { return parityOp{kind: "delete_block", block: tree.Children[index].ID()} }
	}
	doing := func(c parityCase, work parityWork) parityCase {
		c.work = &work
		return c
	}
	breakOnly := func() *Node { return &Node{Type: "paragraph", Children: []*Node{{Type: "hardbreak"}}} }
	twice := func(mark Mark) *Node {
		return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: parityTwice + "marked", Marks: []Mark{mark}}}}
	}
	link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com")}}}
	spliced, whole := parityWork{written: 1, spliced: 1, fromBlocks: 1}, parityWork{written: 1, unmeasured: 1}
	rows := []parityCase{
		doing(parityRow("an edit after a line break alone that follows an empty first paragraph", document(&Node{Type: "paragraph"}, breakOnly(), paragraph("One."), paragraph("Two.")), replace("Two.", "Deux.")), spliced),
		doing(parityRow("an edit after a line break alone that follows a first paragraph", document(paragraph("Intro."), breakOnly(), paragraph("One."), paragraph("Two.")), replace("Two.", "Deux.")), spliced),
		doing(parityRow("an edit before a line break alone in the last paragraph", document(paragraph("One."), paragraph("Two."), breakOnly()), replace("One.", "Un.")), spliced),
		doing(parityRow("an edit after a first paragraph that holds a line break alone", document(breakOnly(), paragraph("One."), paragraph("Two.")), replace("Two.", "Deux.")), spliced),
		doing(parityRow("a deleted paragraph that holds a line break alone", document(&Node{Type: "paragraph"}, breakOnly(), paragraph("One."), paragraph("Two.")), deleteTop(1)), spliced),
		doing(parityRow("two edits after a deleted line break alone", document(paragraph("Intro."), breakOnly(), paragraph("One."), paragraph("Two.")), deleteTop(1), replace("Two.", "Deux."), replace("One.", "Un.")), parityWork{written: 3, spliced: 3, fromBlocks: 3}),
		doing(parityRow("a move that uncovers a line break alone after a text that carries strike_through twice", document(twice(Mark{Type: "strike_through"}), breakOnly(), paragraph("One.")), moveTop(2, "marked", false)), parityWork{}),
		parityRow("a table moved between two texts that carry a mark twice, one before a line break alone", document(twice(Mark{Type: "strong"}), parse("| head | col |\n| --- | --- |\n| x | y |\n").Children[0], twice(Mark{Type: "strike_through"}), breakOnly(), paritySpannedTable(2, 1, 2, "spans")), moveTop(4, "col", true)),
	}
	for _, mark := range []Mark{{Type: "strike_through"}, {Type: "strong"}, {Type: "emphasis"}, {Type: "inlineCode"}, link} {
		rows = append(rows,
			doing(parityRow("an edit after a text that carries "+mark.Type+" twice", document(paragraph("Intro."), twice(mark), paragraph("One."), paragraph("Two.")), replace("Two.", "Deux.")), whole),
			doing(parityRow("an edit of the block after a text that carries "+mark.Type+" twice", document(paragraph("Intro."), twice(mark), paragraph("One."), paragraph("Two.")), replace("One.", "Un.")), whole),
			doing(parityRow("an edit after a first text that carries "+mark.Type+" twice", document(twice(mark), paragraph("One."), paragraph("Two.")), replace("Two.", "Deux.")), whole),
			doing(parityRow("an edit before a last text that carries "+mark.Type+" twice", document(paragraph("One."), paragraph("Two."), twice(mark)), replace("One.", "Un.")), whole),
			doing(parityRow("an edit of a text that carries "+mark.Type+" twice", document(paragraph("Intro."), twice(mark), paragraph("One.")), replace("marked", "changed")), parityWork{}),
			doing(parityRow("a deleted text that carries "+mark.Type+" twice", document(paragraph("Intro."), twice(mark), paragraph("One.")), deleteTop(1), replace("One.", "Un.")), parityWork{written: 2, spliced: 1, fromBlocks: 1, unmeasured: 1}),
			doing(parityRow("an edit after a list item that carries "+mark.Type+" twice", document(paragraph("Intro."), bulletList(false, listItem(false, twice(mark))), paragraph("One."), paragraph("Two.")), replace("Two.", "Deux.")), whole),
		)
	}
	return append(rows, []parityCase{
		parityRow("a quote that ends at a paragraph's trailing white space", parse("Ship it.&#32;\n\nAfter.\n"), replace("Ship it.\n", "Shipped.")),
		parityRow("a quote that ends at a list item's trailing white space", parse("- Ship it.&#32;\n- Other.\n\nAfter.\n"), replace("Ship it.\n", "Shipped.")),
		parityRow("a quote that ends at a heading's trailing white space", parse("## Ship it.&#32;\n\nAfter.\n"), replace("Ship it.\n", "Shipped.")),
		doing(parityRow("a heading inserted after a code span whose line break starts a heading", document(&Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "a\n# b", Marks: []Mark{{Type: "inlineCode"}}}}}, paragraph("x")), insert("x", false, "## New heading")),
			parityWork{written: 1, unmeasured: 1}),
		parityRow("a heading inserted after a code span holding a tilde fence", document(&Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "a\n~~~", Marks: []Mark{{Type: "inlineCode"}}}}}, paragraph("x")), insert("x", false, "## New heading")),
		parityRow("a two-paragraph list item moved into a loose list", parse("* x\n\n* y\n\nBetween.\n\n- p one\n\n  p two\n"), moveItem("p one", "x", true)),
		parityRow("a two-paragraph list item moved out of a loose list into a tight list", parse("* p one\n\n  p two\n\n* r\n\nBetween.\n\n- s\n- t\n"), moveItem("p one", "s", true)),
		parityRow("a block whose text starts with U+FEFF moved to the first place", document(paragraph("First."), paragraph("\ufeffSecond."), paragraph("Third.")), moveTop(1, "First.", false)),
		parityRow("a block whose text starts with U+FEFF moved from the first place", document(paragraph("\ufeffFirst."), paragraph("Second."), paragraph("Third.")), moveTop(0, "Second.", true)),
		parityRow("a move of a block the document does not hold", document(paragraph("Plain.")), func(*Node) parityOp { return parityOp{kind: "move", block: "gone", quote: "Plain.", after: true} }),
		parityRow("a footnote definition inserted before a paragraph", parse("Plain 2 with **strong 2** and *emphasis 2* and [a link 2](https://example.com/2) and `code 2`.\n"), insert("and `code 2`.", false, "[^a]: Added.")),
		parityRow("a deleted table whose spans charged cells", document(paragraph("First paragraph."), paritySpannedTable(2, 1, 1, "spans"), paragraph("Last paragraph.")), deleteTop(1)),
		parityRow("a definition repeating an existing footnote label in the same spelling added", parse("Text[^a] here.\n\n[^a]: One.\n\nLast.\n"), insert("One.", true, "[^a]: Two.")),
		doing(parityRow("a definition repeating an existing footnote label in the same spelling deleted", parse("Text[^a] here.\n\n[^a]: One.\n\n[^a]: Two.\n\nLast.\n"), deleteTop(2)),
			parityWork{written: 1, spliced: 1, fromBlocks: 1}),
		doing(parityRow("a footnote definition's text edited, its label kept, a kept paragraph calling it", parse("Text[^a] here.\n\n[^a]: One.\n\nLast.\n"), replace("One.", "Uno.")),
			parityWork{written: 1, spliced: 1, fromBlocks: 1}),
		doing(parityRow("the only definition of a label a kept paragraph references deleted", parse("Text[^a] here.\n\n[^a]: One.\n\nLast.\n"), deleteTop(1)), parityWork{}),
		parityRow("the document's only block deleted", parse("Only.\n"), deleteTop(0)),
		parityRow("the document's only block, a footnote definition, deleted", parse("[^a]: Note.\n"), deleteTop(0)),
		doing(parityRow("a plain paragraph inserted first", document(paragraph("First."), paragraph("Second.")), insert("First.", false, "New paragraph.")),
			parityWork{written: 1, spliced: 1, fromBlocks: 1}),
	}...)
}
