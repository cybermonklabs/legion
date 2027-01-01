package pmdoc

import (
	"errors"
	"slices"
	"testing"
)

const pathCopyFixture = "# Title\n\n" +
	"Intro paragraph.\n\n" +
	"- [ ] one\n- two\n  - nested\n\n" +
	"| A | B |\n| --- | --- |\n| a1 | b1 |\n| a2 | b2 |\n\n" +
	":::callout{#c1 kind=\"note\" title=\"T\"}\nCallout body.\n:::\n\n" +
	"> Quoted.\n\n" +
	"Closing paragraph.\n"

func quoteRange(t *testing.T, doc *Node, quote string) Range {
	t.Helper()
	r, err := FindQuote(doc, quote, nil, nil)
	if err != nil {
		t.Fatalf("find %q: %v", quote, err)
	}
	return r
}

func idRange(t *testing.T, doc *Node, id string) Range {
	t.Helper()
	r, err := blockRange(doc, id)
	if err != nil {
		t.Fatalf("range of block %q: %v", id, err)
	}
	return r
}

func listItemOfText(t *testing.T, doc *Node, text string) *Node {
	t.Helper()
	var found *Node
	Walk(doc, func(node *Node) bool {
		if node.Type == "list_item" && len(node.Children) > 0 && TextContent(node.Children[0]) == text {
			found = node
		}
		return found == nil
	})
	if found == nil {
		t.Fatalf("no list item opens with %q", text)
	}
	return found
}

func inlineReplacement(text string) *Node {
	return &Node{Type: "doc", Children: []*Node{paragraph(text)}}
}

func parsedFragment(t *testing.T, markdown string) *Node {
	t.Helper()
	fragment, err := ParseFragment(markdown, NewWriteBudget())
	if err != nil {
		t.Fatalf("parse fragment %q: %v", markdown, err)
	}
	return fragment
}

func TestAnOperationSharesEveryTopLevelBlockItLeavesAndChangesNoneOfItsInput(t *testing.T) {
	t.Parallel()
	all := []int{0, 1, 2, 3, 4, 5, 6}
	without := func(indexes ...int) []int {
		return slices.DeleteFunc(slices.Clone(all), func(index int) bool { return slices.Contains(indexes, index) })
	}
	for _, test := range []struct {
		name   string
		run    func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error)
		kept   []int
		blocks int
		check  func(t *testing.T, doc, out *Node)
	}{
		{
			name: "a replace inside a paragraph",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return valid.Splice(quoteRange(t, doc, "Intro"), inlineReplacement("Opening"))
			},
			kept: without(1), blocks: 7,
		},
		{
			name: "a replace at the start of a heading",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return valid.Splice(quoteRange(t, doc, "Title"), inlineReplacement("Heading"))
			},
			kept: without(0), blocks: 7,
		},
		{
			name: "a replace inside a nested list item",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return valid.Splice(quoteRange(t, doc, "nested"), inlineReplacement("deep"))
			},
			kept: without(2), blocks: 7,
			check: func(t *testing.T, doc, out *Node) {
				if out.Children[2].Children[0] != doc.Children[2].Children[0] {
					t.Fatal("the list item the replace did not reach is a copy")
				}
			},
		},
		{
			name: "a replace inside a table cell",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return valid.Splice(quoteRange(t, doc, "a1"), inlineReplacement("z1"))
			},
			kept: without(3), blocks: 7,
			check: func(t *testing.T, doc, out *Node) {
				if out.Children[3].Children[2] != doc.Children[3].Children[2] {
					t.Fatal("the table row the replace did not reach is a copy")
				}
			},
		},
		{
			name: "a replace inside a typed block",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return valid.Splice(quoteRange(t, doc, "Callout body"), inlineReplacement("Aside"))
			},
			kept: without(4), blocks: 7,
		},
		{
			name: "a replace across two blocks that joins them",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				from, to := quoteRange(t, doc, "Quoted"), quoteRange(t, doc, "Closing")
				return valid.Splice(Range{From: from.From + 1, To: to.From + 3}, inlineReplacement("-"))
			},
			kept: without(5, 6), blocks: 6,
		},
		{
			name: "a block inserted at a top-level boundary",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				at := nodeSize(doc.Children[0])
				return valid.Splice(Range{From: at, To: at}, inlineReplacement("Inserted."))
			},
			kept: all, blocks: 8,
		},
		{
			name: "a block inserted after a paragraph",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				boundary, err := valid.BlockBoundary(idRange(t, doc, doc.Children[1].ID()), true)
				if err != nil {
					return nil, err
				}
				return valid.InsertAt(boundary, parsedFragment(t, "Inserted.\n"))
			},
			kept: all, blocks: 8,
		},
		{
			name: "a list item inserted into a list",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				boundary, err := valid.ListBoundary(quoteRange(t, doc, "two"), true)
				if err != nil {
					return nil, err
				}
				return valid.Splice(Range{From: boundary.Position, To: boundary.Position}, parsedFragment(t, "- three\n"))
			},
			kept: without(2), blocks: 7,
		},
		{
			name: "a table row inserted",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				out, supported, err := valid.InsertTableRows(quoteRange(t, doc, "a1"), "| a3 | b3 |\n", true, nil, NewWriteBudget())
				if err == nil && !supported {
					t.Fatal("the table row insert was not supported")
				}
				return out, err
			},
			kept: without(3), blocks: 7,
		},
		{
			name: "a body row deleted",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return valid.DeleteTableRow(doc.Children[3].ID(), 2)
			},
			kept: without(3), blocks: 7,
		},
		{
			name: "the header row deleted, which promotes the first body row",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return valid.DeleteTableRow(doc.Children[3].ID(), 0)
			},
			kept: without(3), blocks: 7,
			check: func(t *testing.T, doc, out *Node) {
				header := out.Children[3].Children[0]
				if header.Type != "table_header_row" || header.Children[0].Type != "table_header" {
					t.Fatalf("the promoted row is %s holding %s", header.Type, header.Children[0].Type)
				}
				if header.Children[0].Children[0] != doc.Children[3].Children[1].Children[0].Children[0] {
					t.Fatal("the promoted cell's paragraph is a copy")
				}
			},
		},
		{
			name: "a table column deleted",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return valid.DeleteTableColumn(doc.Children[3].ID(), 0)
			},
			kept: without(3), blocks: 7,
		},
		{
			name: "a top-level block deleted",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return valid.DeleteBlock(doc.Children[1].ID())
			},
			kept: without(1), blocks: 6,
		},
		{
			name: "a typed block deleted keeping its body",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return valid.DeleteBlockKeeping("c1", map[string]struct{}{"c1": {}})
			},
			kept: without(4), blocks: 7,
			check: func(t *testing.T, doc, out *Node) {
				if out.Children[4] != doc.Children[4].Children[0] {
					t.Fatal("the kept body paragraph is a copy")
				}
			},
		},
		{
			name: "a top-level textblock deleted by its whole text",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				out, removed, err := valid.DeleteTextblock(quoteRange(t, doc, "Closing paragraph."))
				if err == nil && !removed {
					t.Fatal("the textblock was not removed")
				}
				return out, err
			},
			kept: without(6), blocks: 6,
		},
		{
			name: "a nested list item deleted by its whole text",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				out, removed, err := valid.DeleteTextblock(quoteRange(t, doc, "nested"))
				if err == nil && !removed {
					t.Fatal("the nested item was not removed")
				}
				return out, err
			},
			kept: without(2), blocks: 7,
		},
		{
			name: "a top-level block moved to the front",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return valid.MoveBlock(doc.Children[6].ID(), idRange(t, doc, doc.Children[0].ID()), false, nil)
			},
			kept: all, blocks: 7,
			check: func(t *testing.T, doc, out *Node) {
				if out.Children[0] != doc.Children[6] || out.Children[1] != doc.Children[0] {
					t.Fatal("the moved block is not the document's own block at the front")
				}
			},
		},
		{
			name: "a move onto the block's own place",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				inside := quoteRange(t, doc, "Intro").From + 1
				return valid.MoveBlock(doc.Children[1].ID(), Range{From: inside, To: inside}, false, nil)
			},
			kept: all, blocks: 7,
			check: func(t *testing.T, doc, out *Node) {
				if !slices.Equal(out.Children, doc.Children) {
					t.Fatal("a move that changes nothing reordered the blocks")
				}
			},
		},
		{
			name: "a list item moved inside its list",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				one := listItemOfText(t, doc, "one")
				return valid.MoveBlock(listItemOfText(t, doc, "two").ID(), idRange(t, doc, one.ID()), false, nil)
			},
			kept: without(2), blocks: 7,
			check: func(t *testing.T, doc, out *Node) {
				if out.Children[2].Children[0].ID() != doc.Children[2].Children[1].ID() {
					t.Fatal("the moved list item lost its original ID")
				}
			},
		},
		{
			name: "a paragraph moved into a list item",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return valid.MoveBlock(doc.Children[1].ID(), quoteRange(t, doc, "two"), true, nil)
			},
			kept: without(1, 2), blocks: 6,
		},
		{
			name: "a paragraph retyped",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return RetypeBlock(doc, doc.Children[1].ID(), "callout", map[string]any{"kind": "note"})
			},
			kept: without(1), blocks: 7,
		},
		{
			name: "a task item checked",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return valid.SetTaskChecked(quoteRange(t, doc, "one").From, true)
			},
			kept: without(2), blocks: 7,
			check: func(t *testing.T, _, out *Node) {
				if checked, task := attrsOf[ListItemAttrs](listItemOfText(t, out, "one").Attrs.Core).Checked.Get(); !task || !checked {
					t.Fatalf("the task item holds checked=%t, task=%t; want a checked task", checked, task)
				}
			},
		},
		{
			name: "a heading's level set",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				return valid.SetHeadingLevel(quoteRange(t, doc, "Title").From, 2)
			},
			kept: without(0), blocks: 7,
			check: func(t *testing.T, _, out *Node) {
				if level := HeadingLevel(out.Children[0]); level != 2 {
					t.Fatalf("the heading's level is %d, want 2", level)
				}
			},
		},
		{
			name: "blocks inserted into a typed block",
			run: func(t *testing.T, doc *Node, valid ValidDocument) (*Node, error) {
				out, _, err := valid.InsertInto("c1", func(string) (*Node, error) { return parsedFragment(t, "Added.\n"), nil })
				return out, err
			},
			kept: without(4), blocks: 7,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			doc, err := Parse(pathCopyFixture)
			if err != nil {
				t.Fatal(err)
			}
			valid, err := ValidateDocument(doc, "test")
			if err != nil {
				t.Fatal(err)
			}
			before, rendered := cloneNode(doc), renderedMarkdown(t, doc)
			out, err := test.run(t, doc, valid)
			if err != nil {
				t.Fatalf("the operation refused: %v", err)
			}
			if !doc.EqualWithBlockIDs(before) || renderedMarkdown(t, doc) != rendered {
				t.Fatalf("the operation changed its input: it renders %q, want %q", renderedMarkdown(t, doc), rendered)
			}
			if out == doc {
				t.Fatal("the operation answered its input's own root")
			}
			if err := out.Validate(); err != nil {
				t.Fatalf("the document the operation made fails validation of the whole tree: %v", err)
			}
			var kept []int
			for index, block := range doc.Children {
				if slices.Contains(out.Children, block) {
					kept = append(kept, index)
				}
			}
			if !slices.Equal(kept, test.kept) {
				t.Fatalf("the document holds the input's top-level blocks %v itself, want %v", kept, test.kept)
			}
			if len(out.Children) != test.blocks {
				t.Fatalf("the document holds %d top-level blocks, want %d", len(out.Children), test.blocks)
			}
			if test.check != nil {
				test.check(t, doc, out)
			}
		})
	}
}

func TestARefusedOperationChangesNoneOfItsInput(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, fixture string
		run           func(t *testing.T, doc *Node, valid ValidDocument) error
		refusal       error
	}{
		{
			name:    "a move whose block its new parent cannot hold",
			fixture: ":::requirement{#r1}\nThe read succeeds.\n:::\n\n## Latency\n",
			run: func(t *testing.T, doc *Node, valid ValidDocument) error {
				_, err := valid.MoveBlock(doc.Children[1].ID(), quoteRange(t, doc, "The read succeeds."), true, nil)
				return err
			},
			refusal: ErrSchema,
		},
		{
			name:    "a move that empties its anchor list",
			fixture: "- only\n\nAfter.\n",
			run: func(t *testing.T, doc *Node, valid ValidDocument) error {
				_, err := valid.MoveBlock(doc.Children[0].Children[0].ID(), idRange(t, doc, doc.Children[0].ID()), true, nil)
				return err
			},
			refusal: ErrSchema,
		},
		{
			name:    "an inserted list item the document cannot hold",
			fixture: "One.\n\nTwo.\n",
			run: func(t *testing.T, doc *Node, valid ValidDocument) error {
				boundary, err := valid.BlockBoundary(idRange(t, doc, doc.Children[0].ID()), true)
				if err != nil {
					return err
				}
				_, err = valid.InsertAt(boundary, &Node{Type: "doc", Children: []*Node{{Type: "list_item", Children: []*Node{paragraph("x")}}}})
				return err
			},
			refusal: ErrSchema,
		},
		{
			name:    "a kept table row that cannot stand beside top-level blocks",
			fixture: "| a |\n| --- |\n| b |\n| c |\n",
			run: func(t *testing.T, doc *Node, valid ValidDocument) error {
				table := doc.Children[0]
				_, err := valid.DeleteBlockKeeping(table.ID(), heldExcept(t, doc, table.ID(), table.Children[2].ID()))
				return err
			},
			refusal: ErrKeptBlocksDoNotFit,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			doc, err := Parse(test.fixture)
			if err != nil {
				t.Fatal(err)
			}
			valid, err := ValidateDocument(doc, "test")
			if err != nil {
				t.Fatal(err)
			}
			before, rendered := cloneNode(doc), renderedMarkdown(t, doc)
			if err := test.run(t, doc, valid); !errors.Is(err, test.refusal) {
				t.Fatalf("the operation answered %v, want %v", err, test.refusal)
			}
			if !doc.EqualWithBlockIDs(before) || renderedMarkdown(t, doc) != rendered {
				t.Fatalf("the refused operation changed its input: it renders %q, want %q", renderedMarkdown(t, doc), rendered)
			}
		})
	}
}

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
		before := cloneNode(doc)
		out, err := validOf(t, doc).MoveBlock(doc.Children[moved].ID(), idRange(t, doc, doc.Children[anchor].ID()), after, nil)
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

func TestAPromotedHeaderCellOwnsItsAttributes(t *testing.T) {
	t.Parallel()
	doc := parseFixture(t, "| A | B |\n| --- | --- |\n| a1 | b1 |\n| a2 | b2 |\n")
	cell := doc.Children[0].Children[1].Children[0]
	attrs := attrsOf[TableCellAttrs](cell.Attrs.Core)
	attrs.Colwidth = Some([]float64{80})
	cell.Attrs.Core = attrs
	cell.Attrs.carried = map[string]any{"extension": "held"}
	before := cloneNode(doc)
	out, err := validOf(t, doc).DeleteTableRow(doc.Children[0].ID(), 0)
	if err != nil {
		t.Fatal(err)
	}
	promoted := out.Children[0].Children[0].Children[0]
	attrsOf[TableCellAttrs](promoted.Attrs.Core).Colwidth.Value()[0] = 120
	promoted.Attrs.carried["extension"] = "changed"
	if !doc.EqualWithBlockIDs(before) {
		t.Fatal("the promoted header cell shares the widths or the carried attributes of the cell it was")
	}
}
