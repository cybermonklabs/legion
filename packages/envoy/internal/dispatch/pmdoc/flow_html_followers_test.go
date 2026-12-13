package pmdoc

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// followerShape is a tight list item holding the HTML paragraph, first or after another
// paragraph, and blocks after it: item is the item's path among the document's nodes, at is the
// HTML paragraph's index among the item's blocks.
type followerShape struct {
	name string
	item string
	at   int
	doc  func(item func(...*Node) *Node, tail *Node) *Node
}

// A whole block of HTML of kind 6 or 7 runs to a blank line, so in a tight list item it is written
// before one wherever another block of the item follows it, and that block stays the item's own,
// apart from the HTML. Both readers then read that item spread, and nothing else changes: each
// reader's reading of the same tree with a plain paragraph in place of the HTML (the control)
// gives every other list's and item's spread, whatever the authored tree holds - a paragraph
// after words, or one after the plain paragraph, is written after a blank line there already, and
// so is a footnote definition's or a typed block's own blank line. A block of kind 1 to 5 ends on
// its own last line, so the next block is written as it is after the control's paragraph. Each
// reader reads the item's blocks as the tree holds them, and the HTML's whole value in its
// paragraph.
func TestAWholeBlockOfHTMLKeepsTheNextBlockOfItsTightItemApart(t *testing.T) {
	t.Parallel()
	quote := func(children ...*Node) *Node { return &Node{Type: "blockquote", Children: children} }
	ordered := func(start float64, items ...*Node) *Node {
		return &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(start), Spread: Some(false)}}, Children: items}
	}
	task := func(children ...*Node) *Node {
		return &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: Some(false), Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}}, Children: children}
	}
	tight := func(children ...*Node) *Node { return listItem(false, children...) }
	reference := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "x"}, {Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("a")}}}}}
	cell := func(kind, value string) *Node { return &Node{Type: kind, Children: []*Node{paragraph(value)}} }
	followers := []struct {
		name   string
		blocks func() []*Node
	}{
		{"nothing", func() []*Node { return nil }},
		{"a sublist", func() []*Node { return []*Node{bulletList(false, listItem(false, paragraph("child")))} }},
		{"a paragraph", func() []*Node { return []*Node{paragraph("follow")} }},
		{"a quote", func() []*Node { return []*Node{quote(paragraph("quoted"))} }},
		{"a fence", func() []*Node {
			return []*Node{{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}, Children: []*Node{{Type: "text", Text: "code"}}}}
		}},
		{"a rule", func() []*Node { return []*Node{{Type: "hr"}} }},
		{"a heading", func() []*Node {
			return []*Node{{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(2.0)}}, Children: []*Node{{Type: "text", Text: "head"}}}}
		}},
		{"a typed block", func() []*Node {
			return []*Node{{Type: "requirement", Attrs: Attrs{BlockID: Some("r1")}, Children: []*Node{paragraph("req")}}}
		}},
		{"a footnote definition", func() []*Node { return []*Node{footnoteDefinition("a", paragraph("note"))} }},
		{"an ordered list at one", func() []*Node { return []*Node{ordered(1, listItem(false, paragraph("one")))} }},
		{"a table", func() []*Node {
			return []*Node{{Type: "table", Children: []*Node{
				{Type: "table_header_row", Children: []*Node{cell("table_header", "k")}},
				{Type: "table_row", Children: []*Node{cell("table_cell", "v")}},
			}}}
		}},
	}
	shapes := []followerShape{
		{"a bullet item's first block", "0.0", 0, func(item func(...*Node) *Node, tail *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{bulletList(false, item(), tight(paragraph("right"))), tail}}
		}},
		{"a bullet item's later block", "0.0", 1, func(item func(...*Node) *Node, tail *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{bulletList(false, item(paragraph("words")), tight(paragraph("right"))), tail}}
		}},
		{"a 10. item's first block", "0.1", 0, func(item func(...*Node) *Node, tail *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{ordered(9, tight(paragraph("nine")), item(), tight(paragraph("right"))), tail}}
		}},
		{"a 10. item's later block", "0.1", 1, func(item func(...*Node) *Node, tail *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{ordered(9, tight(paragraph("nine")), item(paragraph("words")), tight(paragraph("right"))), tail}}
		}},
		{"a task item's later block", "0.0", 1, func(item func(...*Node) *Node, tail *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{bulletList(false, task(item(paragraph("todo")).Children...), tight(paragraph("right"))), tail}}
		}},
		{"a nested item's first block", "0.0.1.0", 0, func(item func(...*Node) *Node, tail *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{bulletList(false, tight(paragraph("outer"), bulletList(false, item())), tight(paragraph("right"))), tail}}
		}},
		{"a quoted item's first block", "0.0.0", 0, func(item func(...*Node) *Node, tail *Node) *Node {
			return &Node{Type: "doc", Children: []*Node{quote(bulletList(false, item(), tight(paragraph("right")))), tail}}
		}},
	}
	values := []struct {
		value     string
		runsBlank bool
	}{
		{"<pre>\ncode\n</pre>", false}, {"<!--\nc\n-->", false}, {"<?php\necho 1;\n?>", false}, {"<!DOCTYPE\nhtml>", false},
		{"<![CDATA[\nx\n]]>", false}, {"<div>\nbody\n</div>", true}, {"<span>\nbody\n</span>", true},
	}
	type row struct {
		label          string
		doc, control   *Node
		item           string
		at             int
		spreadsAlone   bool
		written        string
		controlWritten string
	}
	var rows []row
	for _, shape := range shapes {
		for _, follower := range followers {
			tail := paragraph("After")
			if follower.name == "a footnote definition" {
				tail = reference
			}
			build := func(html *Node) *Node {
				return shape.doc(func(before ...*Node) *Node {
					return tight(append(append(before, html), follower.blocks()...)...)
				}, tail)
			}
			control := build(paragraph("plain"))
			controlWritten, err := Render(control)
			if err != nil {
				t.Fatalf("%s before %s, plain: %v", shape.name, follower.name, err)
			}
			for _, value := range values {
				doc := build(flowHTMLParagraph("html", value.value))
				markdown, offsets, err := RenderWithBlockOffsets(doc)
				if err != nil {
					t.Fatalf("%q in %s before %s: %v", value.value, shape.name, follower.name, err)
				}
				laidOut, laidOffsets, _, err := RenderWithLayout(doc)
				if err != nil || laidOut != markdown || !reflect.DeepEqual(laidOffsets, offsets) {
					t.Fatalf("%q in %s before %s: RenderWithLayout answers %q %v (%v), RenderWithBlockOffsets %q %v", value.value, shape.name, follower.name, laidOut, laidOffsets, err, markdown, offsets)
				}
				rows = append(rows, row{
					label: fmt.Sprintf("%q in %s before %s", value.value, shape.name, follower.name),
					doc:   doc, control: control, item: shape.item, at: shape.at,
					spreadsAlone: value.runsBlank && follower.name != "nothing",
					written:      markdown, controlWritten: controlWritten,
				})
			}
		}
	}
	readings := make([]string, 0, 2*len(rows))
	for _, row := range rows {
		readings = append(readings, row.written, row.controlWritten)
	}
	engine := engineReadings(t, readings)
	for index, row := range rows {
		goWritten, err := FromJSON(DisplayJSON(row.written, DisplayLatest))
		if err != nil {
			t.Fatalf("%s: Go's display reading of %q: %v", row.label, row.written, err)
		}
		goControl, err := FromJSON(DisplayJSON(row.controlWritten, DisplayLatest))
		if err != nil {
			t.Fatalf("%s: Go's display reading of %q: %v", row.label, row.controlWritten, err)
		}
		for _, reader := range []struct {
			name             string
			written, control *Node
		}{
			{"Go's reader", goWritten, goControl},
			{"the browser editor", engine[2*index], engine[2*index+1]},
		} {
			if reader.written == nil || reader.control == nil {
				t.Errorf("%s: %s cannot read %q or its control %q", row.label, reader.name, row.written, row.controlWritten)
				continue
			}
			want := listSpreads(reader.control)
			if row.spreadsAlone {
				want[row.item] = true
			}
			if got := listSpreads(reader.written); !reflect.DeepEqual(got, want) {
				t.Errorf("%s writes %q, where %s reads the spreads %v, want %v (the control %q reads %v)",
					row.label, row.written, reader.name, got, want, row.controlWritten, listSpreads(reader.control))
			}
			if problem := itemReadsAsAuthored(reader.written, row.doc, row.item, row.at); problem != "" {
				t.Errorf("%s writes %q, where %s reads %s", row.label, row.written, reader.name, problem)
			}
		}
	}
}

// itemReadsAsAuthored is what reading's list item at the path item reads otherwise than authored's
// does - its blocks' types, or the HTML paragraph's value at the index at - or "" where the two
// agree. A footnote definition's place is the reader's own, so the item's blocks are compared
// without them.
func itemReadsAsAuthored(reading, authored *Node, item string, at int) string {
	read, want := nodeAt(reading, item), nodeAt(authored, item)
	if read == nil || want == nil {
		return fmt.Sprintf("no list item at %s", item)
	}
	types := func(item *Node) []string {
		var kinds []string
		for _, child := range item.Children {
			if child.Type != "footnote_definition" {
				kinds = append(kinds, child.Type)
			}
		}
		return kinds
	}
	if got, expected := types(read), types(want); !reflect.DeepEqual(got, expected) {
		return fmt.Sprintf("the item's blocks %v, want %v", got, expected)
	}
	html := read.Children[at]
	value := attrsOf[HTMLAttrs](want.Children[at].Children[0].Attrs.Core).Value.Value()
	if len(html.Children) != 1 || html.Children[0].Type != "html" || attrsOf[HTMLAttrs](html.Children[0].Attrs.Core).Value.Value() != value {
		return fmt.Sprintf("the item's block %d as %s, want the HTML %q alone", at, strings.TrimSpace(fmt.Sprint(html.Children)), value)
	}
	return ""
}

// nodeAt is the node at path, indexes among each node's children joined with dots, or nil.
func nodeAt(doc *Node, path string) *Node {
	node := doc
	for _, part := range strings.Split(path, ".") {
		var index int
		if _, err := fmt.Sscan(part, &index); err != nil || index >= len(node.Children) {
			return nil
		}
		node = node.Children[index]
	}
	return node
}
