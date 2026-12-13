package pmdoc

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/yuin/goldmark/ast"
)

// flowHTMLParagraph is a paragraph holding only value as an html node.
func flowHTMLParagraph(id, value string) *Node {
	node := &Node{Type: "paragraph", Children: []*Node{{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}}}
	node.Attrs.BlockID = Some(id)
	return node
}

// flowHTMLRead is how goldmark's block parser, which the display keeps, reads markdown: each block
// of HTML's value, the containers it stands in and its source range, and, by its text, the
// containers each paragraph stands in. Parse refuses a block of HTML, so the tree is read before
// its schema conversion.
type flowHTMLRead struct {
	values, holders []string
	from, to        []int
	paragraphs      map[string]string
}

func readFlowHTML(markdown string) flowHTMLRead {
	source := []byte(markdown)
	context, _ := blockReader.readContext(false, NewWriteBudget(), 0)
	root := readSource(blockReader.md.Parser(), source, context)
	read := flowHTMLRead{paragraphs: map[string]string{}}
	holder := func(node ast.Node) string {
		var kinds []string
		for parent := node.Parent(); parent != nil && parent.Kind() != ast.KindDocument; parent = parent.Parent() {
			kinds = append([]string{parent.Kind().String()}, kinds...)
		}
		return strings.Join(kinds, ">")
	}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch block := node.(type) {
		case *ast.HTMLBlock:
			lines := block.Lines()
			to := lines.At(lines.Len() - 1).Stop
			if block.HasClosure() {
				to = block.ClosureLine.Stop
			}
			read.values = append(read.values, displayHTMLOf(block, source).value)
			read.holders = append(read.holders, holder(node))
			read.from = append(read.from, lines.At(0).Start)
			read.to = append(read.to, strings.LastIndexFunc(markdown[:to], func(r rune) bool { return r != '\n' })+1)
		case *ast.Paragraph, *ast.TextBlock:
			read.paragraphs[strings.TrimRight(segmentsText(node.Lines(), source), "\n")] = holder(node)
		}
		return ast.WalkContinue, nil
	})
	return read
}

// A paragraph holding only multiline HTML that a reader takes as one whole block of HTML holding
// exactly that value is written with every later line behind its holder's prefix, so the block
// keeps its whole value in the list item, quote or footnote definition that holds it, or in the
// typed block one of those holds, and the blocks after it keep their places. So is such HTML once
// the words before it are deleted, as the one-tag `<div a="…">` row is. A block of kind 6 or 7
// runs to a blank line, so in a tight item it is written before one, which keeps the next block
// apart from it. Both writers answer the same markdown and ranges, the HTML paragraph's range is
// the block's own source, and a splice of a later top-level block reads as the whole render.
func TestMultilineFlowHTMLStaysInItsHolder(t *testing.T) {
	t.Parallel()
	values := []string{
		"<pre>\ncode\n</pre>",
		"<pre>\n\n  code  \n\tx\t\n> not a quote\n- not an item\n</pre>",
		"<div>\nbody\n</div>",
		"<span>\nbody\n</span>",
		"<!--\n \t \nc\n-->",
		"<div a=\"\nfoo\n\">",
	}
	quote := func(children ...*Node) *Node { return &Node{Type: "blockquote", Children: children} }
	ordered := func(items ...*Node) *Node {
		return &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(9.0), Spread: Some(false)}}, Children: items}
	}
	reference := func() *Node {
		return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "x"}, {Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("a")}}}}}
	}
	requirement := func(children ...*Node) *Node {
		return &Node{Type: "requirement", Attrs: Attrs{BlockID: Some("r1")}, Children: children}
	}
	callout := func(children ...*Node) *Node {
		return &Node{Type: "callout", Attrs: Attrs{BlockID: Some("c1")}, Children: children}
	}
	// Each holder places html in the blocks build makes, which the paragraph "After" follows, and
	// paragraphs names the containers each other paragraph reads in.
	holders := []struct {
		name       string
		holder     string
		build      func(html *Node) []*Node
		paragraphs map[string]string
	}{
		{"a spread item after words", "List>ListItem", func(html *Node) []*Node {
			return []*Node{bulletList(false, listItem(true, paragraph("words"), html), listItem(false, paragraph("right")))}
		}, map[string]string{"words": "List>ListItem", "right": "List>ListItem"}},
		{"an item's first block", "List>ListItem", func(html *Node) []*Node {
			return []*Node{bulletList(false, listItem(false, html), listItem(false, paragraph("right")))}
		}, map[string]string{"right": "List>ListItem"}},
		{"a tight item before a sublist", "List>ListItem", func(html *Node) []*Node {
			return []*Node{bulletList(false, listItem(false, html, bulletList(false, listItem(false, paragraph("child")))), listItem(false, paragraph("right")))}
		}, map[string]string{"child": "List>ListItem>List>ListItem", "right": "List>ListItem"}},
		{"an item with a two-digit marker", "List>ListItem", func(html *Node) []*Node {
			return []*Node{ordered(listItem(false, paragraph("nine")), listItem(true, paragraph("words"), html), listItem(false, paragraph("right")))}
		}, map[string]string{"nine": "List>ListItem", "words": "List>ListItem", "right": "List>ListItem"}},
		{"a nested item", "List>ListItem>List>ListItem", func(html *Node) []*Node {
			return []*Node{bulletList(false, listItem(false, paragraph("outer"), bulletList(false, listItem(true, paragraph("words"), html))), listItem(false, paragraph("right")))}
		}, map[string]string{"outer": "List>ListItem", "words": "List>ListItem>List>ListItem", "right": "List>ListItem"}},
		{"a quote", "Blockquote", func(html *Node) []*Node {
			return []*Node{quote(paragraph("words"), html), paragraph("right")}
		}, map[string]string{"words": "Blockquote", "right": ""}},
		{"a quote in a quote", "Blockquote>Blockquote", func(html *Node) []*Node {
			return []*Node{quote(quote(paragraph("words"), html)), paragraph("right")}
		}, map[string]string{"words": "Blockquote>Blockquote", "right": ""}},
		{"a quote in an item", "List>ListItem>Blockquote", func(html *Node) []*Node {
			return []*Node{bulletList(false, listItem(false, paragraph("outer"), quote(paragraph("words"), html)), listItem(false, paragraph("right")))}
		}, map[string]string{"outer": "List>ListItem", "words": "List>ListItem>Blockquote", "right": "List>ListItem"}},
		{"an item in a quote", "Blockquote>List>ListItem", func(html *Node) []*Node {
			return []*Node{quote(bulletList(false, listItem(true, paragraph("words"), html), listItem(false, paragraph("right"))))}
		}, map[string]string{"words": "Blockquote>List>ListItem", "right": "Blockquote>List>ListItem"}},
		{"a tight item before a quote", "List>ListItem", func(html *Node) []*Node {
			return []*Node{bulletList(false, listItem(false, html, quote(paragraph("quoted"))), listItem(false, paragraph("right")))}
		}, map[string]string{"quoted": "List>ListItem>Blockquote", "right": "List>ListItem"}},
		{"a footnote definition after words", "Footnote", func(html *Node) []*Node {
			return []*Node{reference(), footnoteDefinition("a", paragraph("words"), html)}
		}, map[string]string{"words": "Footnote"}},
		{"a footnote definition's first block", "Footnote", func(html *Node) []*Node {
			return []*Node{reference(), footnoteDefinition("a", html, paragraph("tail"))}
		}, map[string]string{"tail": "Footnote"}},
		{"a footnote definition in an item", "List>ListItem>Footnote", func(html *Node) []*Node {
			return []*Node{bulletList(false, listItem(false, reference(), footnoteDefinition("a", paragraph("words"), html, paragraph("tail"))), listItem(false, paragraph("right")))}
		}, map[string]string{"words": "List>ListItem>Footnote", "tail": "List>ListItem>Footnote", "right": "List>ListItem"}},
		{"a quote in a footnote definition", "Footnote>Blockquote", func(html *Node) []*Node {
			return []*Node{reference(), footnoteDefinition("a", quote(paragraph("words"), html, paragraph("tail")))}
		}, map[string]string{"words": "Footnote>Blockquote", "tail": "Footnote>Blockquote"}},
		{"a typed block in an item", "List>ListItem>TypedDirective", func(html *Node) []*Node {
			return []*Node{bulletList(false, listItem(false, paragraph("outer"), requirement(paragraph("words"), html, paragraph("tail"))), listItem(false, paragraph("right")))}
		}, map[string]string{"outer": "List>ListItem", "words": "List>ListItem>TypedDirective", "tail": "List>ListItem>TypedDirective", "right": "List>ListItem"}},
		{"a typed block in an item, last", "List>ListItem>TypedDirective", func(html *Node) []*Node {
			return []*Node{bulletList(false, listItem(false, paragraph("outer"), requirement(paragraph("words"), html)), listItem(false, paragraph("right")))}
		}, map[string]string{"outer": "List>ListItem", "words": "List>ListItem>TypedDirective", "right": "List>ListItem"}},
		{"a typed block in a quote", "Blockquote>TypedDirective", func(html *Node) []*Node {
			return []*Node{quote(requirement(paragraph("words"), html, paragraph("tail")), paragraph("quoted"))}
		}, map[string]string{"words": "Blockquote>TypedDirective", "tail": "Blockquote>TypedDirective", "quoted": "Blockquote"}},
		{"a typed block in a quote, last", "Blockquote>TypedDirective", func(html *Node) []*Node {
			return []*Node{quote(requirement(paragraph("words"), html))}
		}, map[string]string{"words": "Blockquote>TypedDirective"}},
		{"a typed block in a footnote definition", "Footnote>TypedDirective", func(html *Node) []*Node {
			return []*Node{reference(), footnoteDefinition("a", requirement(paragraph("words"), html, paragraph("tail")))}
		}, map[string]string{"words": "Footnote>TypedDirective", "tail": "Footnote>TypedDirective"}},
		{"a typed block in a footnote definition, last", "Footnote>TypedDirective", func(html *Node) []*Node {
			return []*Node{reference(), footnoteDefinition("a", requirement(paragraph("words"), html))}
		}, map[string]string{"words": "Footnote>TypedDirective"}},
		{"an item in a top-level typed block", "TypedDirective>List>ListItem", func(html *Node) []*Node {
			return []*Node{callout(bulletList(false, listItem(true, paragraph("words"), html), listItem(false, paragraph("right"))), paragraph("tail"))}
		}, map[string]string{"words": "TypedDirective>List>ListItem", "right": "TypedDirective>List>ListItem", "tail": "TypedDirective"}},
		{"a quote in a top-level typed block", "TypedDirective>Blockquote", func(html *Node) []*Node {
			return []*Node{callout(quote(paragraph("words"), html), paragraph("tail"))}
		}, map[string]string{"words": "TypedDirective>Blockquote", "tail": "TypedDirective"}},
		{"a footnote definition in a top-level typed block", "TypedDirective>Footnote", func(html *Node) []*Node {
			return []*Node{callout(reference(), footnoteDefinition("a", paragraph("words"), html), paragraph("tail"))}
		}, map[string]string{"words": "TypedDirective>Footnote", "tail": "TypedDirective"}},
	}
	for _, holder := range holders {
		for index, value := range values {
			t.Run(fmt.Sprintf("%s/%d", holder.name, index), func(t *testing.T) {
				doc := &Node{Type: "doc", Children: append(holder.build(flowHTMLParagraph("html", value)), paragraph("After"))}
				markdown, offsets, err := RenderWithBlockOffsets(doc)
				if err != nil {
					t.Fatal(err)
				}
				laidOut, laidOffsets, _, err := RenderWithLayout(doc)
				if err != nil {
					t.Fatal(err)
				}
				if laidOut != markdown || !reflect.DeepEqual(laidOffsets, offsets) {
					t.Fatalf("RenderWithLayout answers %q %+v, RenderWithBlockOffsets %q %+v", laidOut, laidOffsets, markdown, offsets)
				}
				read := readFlowHTML(markdown)
				if len(read.values) != 1 || read.values[0] != value || read.holders[0] != holder.holder {
					t.Fatalf("%q reads as HTML %q in %q, want %q in %q", markdown, read.values, read.holders, value, holder.holder)
				}
				for paragraph, want := range holder.paragraphs {
					if got, ok := read.paragraphs[paragraph]; !ok || got != want {
						t.Errorf("%q reads the paragraph %q in %q (read: %t), want %q", markdown, paragraph, got, ok, want)
					}
				}
				if got, ok := read.paragraphs["After"]; !ok || got != "" {
					t.Errorf("%q reads the paragraph After in %q (read: %t), want it at the top level", markdown, got, ok)
				}
				for _, offset := range offsets {
					if offset.ID == "html" && (offset.From != read.from[0] || offset.To != read.to[0]) {
						t.Errorf("the HTML paragraph's range is %d..%d (%q), the block of HTML is %d..%d (%q)",
							offset.From, offset.To, markdown[offset.From:offset.To], read.from[0], read.to[0], markdown[read.from[0]:read.to[0]])
					}
				}
				last := len(doc.Children) - 1
				spliceCase(t, holder.name, doc, map[int]*Node{last: paragraph("After, changed")}, true)
			})
		}
	}
}
