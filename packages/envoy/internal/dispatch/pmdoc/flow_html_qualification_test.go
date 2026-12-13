package pmdoc

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// qualificationHolder is a container a paragraph holding only one html node stands in, written by
// hand: the lines before the HTML's first line, the prefix of each later line, and blank, the
// prefix of a later line of spaces and tabs alone, which a footnote definition with no quote
// between writes without its own indentation, since its continuation takes no columns of such a
// line - and the lines after, which hold a paragraph `after` in the same container. tree
// builds the same document around the HTML paragraph, and holders is the containers the browser
// editor's block-level reading names above that paragraph.
type qualificationHolder struct {
	name                         string
	r1                           bool
	before, prefix, blank, after string
	holders                      []string
	tree                         func(html *Node) *Node
}

// qualificationHolders are the containers the qualification rows stand in: each R1 holder, a task
// item's first block after its checkbox, a top-level typed block and the document's level.
func qualificationHolders() []qualificationHolder {
	quote := func(children ...*Node) *Node { return &Node{Type: "blockquote", Children: children} }
	ordered := func(items ...*Node) *Node {
		return &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(9.0), Spread: Some(false)}}, Children: items}
	}
	task := func(children ...*Node) *Node {
		return &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: Some(false), Label: Some("•"), ListType: Some("bullet"), Spread: Some(false)}}, Children: children}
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
	doc := func(children ...*Node) *Node { return &Node{Type: "doc", Children: children} }
	after, right := func() *Node { return paragraph("after") }, func() *Node { return paragraph("right") }
	item, listItemHolders := []string{"list", "listItem"}, func(above ...string) []string { return append(above, "list", "listItem") }
	return []qualificationHolder{
		{"an item's first block", true, "- ", "  ", "  ", "\n\n  after\n- right\n", item,
			func(html *Node) *Node {
				return doc(bulletList(true, listItem(true, html, after()), listItem(false, right())))
			}},
		{"an item's later block", true, "- words\n\n  ", "  ", "  ", "\n\n  after\n- right\n", item,
			func(html *Node) *Node {
				return doc(bulletList(true, listItem(true, paragraph("words"), html, after()), listItem(false, right())))
			}},
		{"a 10. item", true, "9. nine\n10. ", "    ", "    ", "\n\n    after\n11. right\n", item,
			func(html *Node) *Node {
				return doc(ordered(listItem(false, paragraph("nine")), listItem(true, html, after()), listItem(false, right())))
			}},
		{"a quote's first block", true, "> ", "> ", "> ", "\n>\n> after\n\nright\n", []string{"blockquote"},
			func(html *Node) *Node { return doc(quote(html, after()), right()) }},
		{"a quote's later block", true, "> words\n>\n> ", "> ", "> ", "\n>\n> after\n\nright\n", []string{"blockquote"},
			func(html *Node) *Node { return doc(quote(paragraph("words"), html, after()), right()) }},
		{"a quote in a quote", true, "> > ", "> > ", "> > ", "\n> >\n> > after\n\nright\n", []string{"blockquote", "blockquote"},
			func(html *Node) *Node { return doc(quote(quote(html, after())), right()) }},
		{"a quote in an item", true, "- outer\n  > ", "  > ", "  > ", "\n  >\n  > after\n- right\n", []string{"list", "listItem", "blockquote"},
			func(html *Node) *Node {
				return doc(bulletList(false, listItem(false, paragraph("outer"), quote(html, after())), listItem(false, right())))
			}},
		{"an item in a quote", true, "> - ", ">   ", ">   ", "\n>\n>   after\n> - right\n", listItemHolders("blockquote"),
			func(html *Node) *Node {
				return doc(quote(bulletList(true, listItem(true, html, after()), listItem(false, right()))))
			}},
		{"a nested item", true, "- outer\n\n  - ", "    ", "    ", "\n\n    after\n- right\n", listItemHolders("list", "listItem"),
			func(html *Node) *Node {
				return doc(bulletList(true, listItem(true, paragraph("outer"), bulletList(true, listItem(true, html, after()))), listItem(false, right())))
			}},
		{"a footnote definition's first block", true, "x[^a]\n\n[^a]: ", "    ", "", "\n\n    after\n\nright\n", []string{"footnoteDefinition"},
			func(html *Node) *Node { return doc(reference(), footnoteDefinition("a", html, after()), right()) }},
		{"a footnote definition's later block", true, "x[^a]\n\n[^a]: words\n\n    ", "    ", "", "\n\n    after\n\nright\n", []string{"footnoteDefinition"},
			func(html *Node) *Node {
				return doc(reference(), footnoteDefinition("a", paragraph("words"), html, after()), right())
			}},
		{"a footnote definition in an item", true, "- x[^a]\n\n  [^a]: words\n\n      ", "      ", "  ", "\n\n      after\n- right\n", []string{"list", "listItem", "footnoteDefinition"},
			func(html *Node) *Node {
				return doc(bulletList(true, listItem(true, reference(), footnoteDefinition("a", paragraph("words"), html, after())), listItem(false, right())))
			}},
		{"a quote in a footnote definition", true, "x[^a]\n\n[^a]: > ", "    > ", "    > ", "\n    >\n    > after\n\nright\n", []string{"footnoteDefinition", "blockquote"},
			func(html *Node) *Node {
				return doc(reference(), footnoteDefinition("a", quote(html, after())), right())
			}},
		{"a typed block in an item", true, "- outer\n  :::requirement{#r1}\n  words\n\n  ", "  ", "  ", "\n\n  after\n  :::\n- right\n", []string{"list", "listItem", "containerDirective:requirement"},
			func(html *Node) *Node {
				return doc(bulletList(false, listItem(false, paragraph("outer"), requirement(paragraph("words"), html, after())), listItem(false, right())))
			}},
		{"a typed block in a quote", true, "> :::requirement{#r1}\n> words\n>\n> ", "> ", "> ", "\n>\n> after\n> :::\n\nright\n", []string{"blockquote", "containerDirective:requirement"},
			func(html *Node) *Node { return doc(quote(requirement(paragraph("words"), html, after())), right()) }},
		{"a typed block in a footnote definition", true, "x[^a]\n\n[^a]: :::requirement{#r1}\n    words\n\n    ", "    ", "", "\n\n    after\n    :::\n\nright\n", []string{"footnoteDefinition", "containerDirective:requirement"},
			func(html *Node) *Node {
				return doc(reference(), footnoteDefinition("a", requirement(paragraph("words"), html, after())), right())
			}},
		{"an item in a top-level typed block", true, ":::callout{#c1 kind=\"note\" title=\"\"}\n- ", "  ", "  ", "\n\n  after\n- right\n:::\n\nright\n", listItemHolders("containerDirective:callout"),
			func(html *Node) *Node {
				return doc(callout(bulletList(true, listItem(true, html, after()), listItem(false, right()))), right())
			}},
		{"a quote in a top-level typed block", true, ":::callout{#c1 kind=\"note\" title=\"\"}\n> ", "> ", "> ", "\n>\n> after\n:::\n\nright\n", []string{"containerDirective:callout", "blockquote"},
			func(html *Node) *Node { return doc(callout(quote(html, after())), right()) }},
		{"a footnote definition in a top-level typed block", true, ":::callout{#c1 kind=\"note\" title=\"\"}\nx[^a]\n\n[^a]: ", "    ", "", "\n\n    after\n:::\n\nright\n", []string{"containerDirective:callout", "footnoteDefinition"},
			func(html *Node) *Node {
				return doc(callout(reference(), footnoteDefinition("a", html, after())), right())
			}},
		{"a task item's later block", true, "- [ ] todo\n\n  ", "  ", "  ", "\n\n  after\n- right\n", item,
			func(html *Node) *Node {
				return doc(bulletList(true, task(paragraph("todo"), html, after()), listItem(false, right())))
			}},
		{"a task item's first block", false, "- [ ] ", "  ", "  ", "\n\n  after\n- right\n", item,
			func(html *Node) *Node { return doc(bulletList(true, task(html, after()), listItem(false, right()))) }},
		{"a top-level typed block", false, ":::requirement{#r1}\nwords\n\n", "", "", "\n\nafter\n:::\n\nright\n", []string{"containerDirective:requirement"},
			func(html *Node) *Node { return doc(requirement(paragraph("words"), html, after()), right()) }},
		{"the document", false, "words\n\n", "", "", "\n\nafter\n", nil,
			func(html *Node) *Node { return doc(paragraph("words"), html, after()) }},
	}
}

// qualificationValues are the rows' values: the flow fixtures, the frozen controls and edge forms
// of each kind of block of HTML, of whitespace and of line endings.
var qualificationValues = []string{
	"<pre>\ncode\n</pre>", "<pre>\n\n  code  \n\tx\t\n> not a quote\n- not an item\n</pre>", "<div>\nbody\n</div>",
	"<span>\nbody\n</span>", "<!--\n \t \nc\n-->", "<div a=\"\nfoo\n\">",
	"<span a=\"\nfoo\n\">", "<div>\n\nbody\n</div>", "<pre>\n</pre>\nmore", "<pre>\ncode\n</pre>\n", " <pre>\ncode\n</pre>",
	"<div>\n", "<div>", "<!-- c -->", "<kbd>Ctrl</kbd>\n<kbd>C</kbd>",
	"\t<div>\nbody\n</div>", "<custom-tag>\nbody\n</custom-tag>", "<custom-tag>\n\nbody\n</custom-tag>", "<span\t>\nbody\n</span>",
	"<?php\necho 1;\n?>", "<![CDATA[\nx\n]]>", "<!DOCTYPE html>\n<html>", "<script>\nlet a = 1;\n\nlet b;\n</script>",
	"<div>\r\nbody\r\n</div>", "<div>\rbody\r</div>",
}

// qualificationRow is one qualification row: a value in a holder, the document the renderer
// writes it in, the writing built by hand, and whether the browser editor's readings of that
// writing hold the R1 predicate (wholeFlowReading, and the value drawn as it is), with why not.
type qualificationRow struct {
	holder     qualificationHolder
	value      string
	tree       *Node
	candidate  string
	predicate  bool
	reading    string
	drawnExact bool
}

// qualificationRows is every value of qualificationValues in every holder of qualificationHolders,
// each judged by the browser editor's recorded readings of its writing built by hand.
func qualificationRows(t *testing.T) []qualificationRow {
	t.Helper()
	var rows []qualificationRow
	var candidates []string
	for _, holder := range qualificationHolders() {
		for _, value := range qualificationValues {
			lines := strings.Split(value, "\n")
			var b strings.Builder
			b.WriteString(holder.before + lines[0])
			for _, line := range lines[1:] {
				prefix := holder.prefix
				if strings.Trim(line, " \t") == "" {
					prefix = holder.blank
				}
				b.WriteString("\n" + prefix + line)
			}
			b.WriteString(holder.after)
			rows = append(rows, qualificationRow{holder: holder, value: value, tree: holder.tree(flowHTMLParagraph("html", value)), candidate: b.String()})
			candidates = append(candidates, b.String())
		}
	}
	blocks := engineBlockReadings(t, candidates)
	drawn := engineReadings(t, candidates)
	for index := range rows {
		row := &rows[index]
		row.reading = wholeFlowReading(blocks[index], row.value, row.holder.holders)
		if drawn[index] != nil {
			walkNodes(drawn[index], func(node *Node) bool {
				if node.Type == "html" && attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value() == row.value {
					row.drawnExact = true
				}
				return true
			})
		}
		row.predicate = row.holder.r1 && strings.Contains(row.value, "\n") && row.reading == "" && row.drawnExact
	}
	return rows
}

// The renderer writes a paragraph holding only one html node as a whole block of HTML in its
// container exactly where the browser editor's parser reads that block from a writing built by hand
// - the value's lines behind the container's prefix, and nothing else of the value changed - as
// one block of HTML holding the whole value in that container, and draws it with that value: in a
// list item, a quote or a footnote definition, or a typed block one of those holds, and never at
// the document's level, right in a top-level typed block, or after a task item's checkbox. A value
// whose first line opens a block that ends before its last line, or holds a blank line where its
// kind ends, a final line feed, spaces before its opening tag, a lone carriage return or one line
// alone, is no such block. The writer decides by its own port of that grammar (htmlFlowWhole);
// the browser editor's readings, recorded in testdata/engine-answers.json, judge each row.
func TestTheWriterTakesAWholeBlockOfHTMLWhereTheBrowserEditorReadsOne(t *testing.T) {
	t.Parallel()
	for _, row := range qualificationRows(t) {
		decision := nativeFlowDecision(t, row.tree)
		t.Logf("%q in %s: writer %t, browser %t (block-level reading: %s; drawn exact: %t), Go's block reader: %v",
			row.value, row.holder.name, decision, row.predicate, row.reading, row.drawnExact, goBlockReading(row.candidate))
		if decision != row.predicate {
			t.Errorf("%q in %s: the writer takes it as a whole block of HTML: %t, the browser editor reads one from %q: %t (%s; drawn exact: %t)",
				row.value, row.holder.name, decision, row.candidate, row.predicate, row.reading, row.drawnExact)
		}
	}
}

// wholeFlowReading is "" where blocks, the browser editor's block-level reading of a writing,
// holds exactly one block of HTML, holding value, right in the containers holders names, with the
// paragraph `after` there beside it, and otherwise what it holds instead.
func wholeFlowReading(blocks []engineBlock, value string, holders []string) string {
	var flows []engineBlock
	afterHeld := false
	for _, block := range blocks {
		if block.Type == "html" && block.Flow {
			flows = append(flows, block)
		}
		if block.Type == "paragraph" && block.Text == "after" && reflect.DeepEqual(block.Holders, holders) {
			afterHeld = true
		}
	}
	switch {
	case len(flows) != 1:
		return fmt.Sprintf("%d blocks of HTML", len(flows))
	case flows[0].Text != value:
		return fmt.Sprintf("the block of HTML %q", flows[0].Text)
	case !reflect.DeepEqual(flows[0].Holders, holders):
		return fmt.Sprintf("the block of HTML in %v", flows[0].Holders)
	case !afterHeld:
		return "the paragraph after it outside its containers"
	}
	return ""
}

// nativeFlowDecision reports whether the renderer writes the one paragraph doc holds that holds an
// html node alone as a whole block of HTML (flowHTMLOf), asked in the frames the renderer enters on
// its way to that paragraph, a task item's checkbox written right before it where it opens one.
func nativeFlowDecision(t *testing.T, doc *Node) bool {
	t.Helper()
	written := asWritten(doc)
	r := &renderer{loneCRHTML: loneCRHTML(doc, written)}
	r.b.WriteString("x")
	var decide func(nodes []*Node, prefix string, checkbox bool) (decision, found bool)
	decide = func(nodes []*Node, prefix string, checkbox bool) (bool, bool) {
		for index, n := range nodes {
			switch n.Type {
			case "paragraph":
				if len(n.Children) == 1 && n.Children[0].Type == "html" {
					if checkbox && index == 0 {
						r.checkboxEnd = r.b.Len()
					}
					flow, _ := r.flowHTMLOf(n)
					return flow != nil, true
				}
			case "blockquote":
				r.enter(n, prefix+"> ", false)
			case "footnote_definition":
				r.enter(n, prefix+definitionIndent, false)
			case "bullet_list", "ordered_list":
				for _, item := range n.Children {
					indent := prefix + "  "
					if n.Type == "ordered_list" {
						indent = prefix + "    "
					}
					r.enterItem(item, indent, false, false, false)
					_, task := attrsOf[ListItemAttrs](item.Attrs.Core).Checked.Get()
					if decision, found := decide(item.Children, indent, task); found {
						return decision, true
					}
					r.leave()
				}
				continue
			default:
				if _, typed := typedBlock(n.Type); !typed {
					continue
				}
				r.enterTyped(n, prefix, typedFence(n, len(prefix)), false)
			}
			if n.Type == "paragraph" {
				continue
			}
			if decision, found := decide(n.Children, r.scope().prefix, false); found {
				return decision, true
			}
			r.leave()
		}
		return false, false
	}
	decision, found := decide(written.Children, "", false)
	if !found {
		t.Fatalf("no paragraph holding an html node alone in %v", doc)
	}
	return decision
}
