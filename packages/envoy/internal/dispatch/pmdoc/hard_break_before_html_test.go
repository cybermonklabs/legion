package pmdoc

import (
	"fmt"
	"testing"
)

func TestBothWritersKeepAHardBreakBeforeInlineHTML(t *testing.T) {
	t.Parallel()
	rows := []struct{ name, markdown, html, goWrites, editorWrites string }{
		{"a complete tag at the top level", "x\\\n<i>a</i>\n", "", "x\\\n<i>a</i>\n", "x\\\n<i>a</i>\n"},
		{"a comment at the top level", "x\\\n<i>a</i>\n", "<!-- c -->", "x\\\n    <!-- c -->\n", "x\\\n    <!-- c -->\n"},
		{"a block-level tag at the top level", "x\\\n<i>a</i>\n", "<div>", "x\\\n    <div>\n", "x\\\n    <div>\n"},
		{"a meta tag at the top level", "x\\\n<i>a</i>\n", "<meta>", "x\\\n    <meta>\n", "x\\\n    <meta>\n"},
		{"an upper-case meta tag at the top level", "x\\\n<i>a</i>\n", "<META>", "x\\\n    <META>\n", "x\\\n    <META>\n"},
		{"a meta tag with an attribute at the top level", "x\\\n<i>a</i>\n", "<meta name=\"a\">", "x\\\n    <meta name=\"a\">\n", "x\\\n    <meta name=\"a\">\n"},
		{"a complete tag in a bullet list item", "- x\\\n  <i>a</i>\n", "", "- x\\\n  <i>a</i>\n", "* x\\\n  <i>a</i>\n"},
		{"a comment in a bullet list item", "- x\\\n  <i>a</i>\n", "<!-- c -->", "- x\\\n      <!-- c -->\n", "* x\\\n      <!-- c -->\n"},
		{"a block-level tag in a bullet list item", "- x\\\n  <i>a</i>\n", "<div>", "- x\\\n      <div>\n", "* x\\\n      <div>\n"},
		{"a meta tag in a bullet list item", "- x\\\n  <i>a</i>\n", "<meta>", "- x\\\n      <meta>\n", "* x\\\n      <meta>\n"},
		{"a complete tag in a quote", "> x\\\n> <i>a</i>\n", "", "> x\\\n> <i>a</i>\n", "> x\\\n> <i>a</i>\n"},
		{"a comment in a quote", "> x\\\n> <i>a</i>\n", "<!-- c -->", "> x\\\n>     <!-- c -->\n", "> x\\\n>     <!-- c -->\n"},
		{"a block-level tag in a quote", "> x\\\n> <i>a</i>\n", "<div>", "> x\\\n>     <div>\n", "> x\\\n>     <div>\n"},
		{"a meta tag in a quote", "> x\\\n> <i>a</i>\n", "<meta>", "> x\\\n>     <meta>\n", "> x\\\n>     <meta>\n"},
		{"a complete tag after a backslash at the top level", "x\\  \n<i>a</i>\n", "", "x\\\\  \n<i>a</i>\n", "x\\\\  \n<i>a</i>\n"},
		{"a comment after a backslash at the top level", "x\\  \n<i>a</i>\n", "<!-- c -->", "x\\\\  \n    <!-- c -->\n", "x\\\\  \n    <!-- c -->\n"},
		{"a block-level tag after a backslash at the top level", "x\\  \n<i>a</i>\n", "<div>", "x\\\\  \n    <div>\n", "x\\\\  \n    <div>\n"},
		{"plain text after a backslash at the top level", "x\\  \ny\n", "", "x\\\\  \ny\n", "x\\\\  \ny\n"},
		{"a self-closing script tag at the top level", "x\\\n<i>a</i>\n", "<script/>", "x\\\n    <script/>\n", "x\\\n    <script/>\n"},
		{"a self-closing pre tag at the top level", "x\\\n<i>a</i>\n", "<pre/>", "x\\\n    <pre/>\n", "x\\\n    <pre/>\n"},
		{"a self-closing style tag at the top level", "x\\\n<i>a</i>\n", "<style/>", "x\\\n    <style/>\n", "x\\\n    <style/>\n"},
		{"a self-closing textarea tag at the top level", "x\\\n<i>a</i>\n", "<textarea/>", "x\\\n    <textarea/>\n", "x\\\n    <textarea/>\n"},
		{"an upper-case self-closing script tag at the top level", "x\\\n<i>a</i>\n", "<SCRIPT/>", "x\\\n    <SCRIPT/>\n", "x\\\n    <SCRIPT/>\n"},
		{"a self-closing script tag in a bullet list item", "- x\\\n  <i>a</i>\n", "<script/>", "- x\\\n      <script/>\n", "* x\\\n      <script/>\n"},
		{"a self-closing pre tag in a bullet list item", "- x\\\n  <i>a</i>\n", "<pre/>", "- x\\\n      <pre/>\n", "* x\\\n      <pre/>\n"},
		{"a self-closing style tag in a bullet list item", "- x\\\n  <i>a</i>\n", "<style/>", "- x\\\n      <style/>\n", "* x\\\n      <style/>\n"},
		{"a self-closing textarea tag in a bullet list item", "- x\\\n  <i>a</i>\n", "<textarea/>", "- x\\\n      <textarea/>\n", "* x\\\n      <textarea/>\n"},
		{"a self-closing script tag in a quote", "> x\\\n> <i>a</i>\n", "<script/>", "> x\\\n>     <script/>\n", "> x\\\n>     <script/>\n"},
		{"a self-closing pre tag in a quote", "> x\\\n> <i>a</i>\n", "<pre/>", "> x\\\n>     <pre/>\n", "> x\\\n>     <pre/>\n"},
		{"a self-closing style tag in a quote", "> x\\\n> <i>a</i>\n", "<style/>", "> x\\\n>     <style/>\n", "> x\\\n>     <style/>\n"},
		{"a self-closing textarea tag in a quote", "> x\\\n> <i>a</i>\n", "<textarea/>", "> x\\\n>     <textarea/>\n", "> x\\\n>     <textarea/>\n"},
	}
	trees := make([]*Node, len(rows))
	docs := make([]string, len(rows))
	goWritings := make([]string, len(rows))
	for index, row := range rows {
		tree, err := ParseWithBlockIDs(row.markdown, counterBlockIDs())
		if err != nil {
			t.Fatalf("%s: ParseWithBlockIDs(%q): %v", row.name, row.markdown, err)
		}
		var paragraph *Node
		Walk(tree, func(node *Node) bool {
			if node.Type == "paragraph" {
				paragraph = node
			}
			return paragraph == nil
		})
		if paragraph == nil || len(paragraph.Children) < 3 ||
			(paragraph.Children[0].Text != "x" && paragraph.Children[0].Text != "x\\") ||
			paragraph.Children[1].Type != "hardbreak" ||
			(paragraph.Children[2].Type != "html" && (row.html != "" || paragraph.Children[2].Text != "y")) {
			t.Fatalf("%s: %q does not read as a paragraph holding the text x or x\\, a hard break, and inline HTML or the text y", row.name, row.markdown)
		}
		if row.html != "" {
			paragraph.Children[2].Attrs.Core = HTMLAttrs{Value: Some(row.html)}
			paragraph.Children = paragraph.Children[:3]
		}
		encoded, err := tree.JSON()
		if err != nil {
			t.Fatalf("%s: the JSON of the tree: %v", row.name, err)
		}
		rendered, err := Render(tree)
		if err != nil {
			t.Fatalf("%s: Render: %v", row.name, err)
		}
		trees[index], docs[index], goWritings[index] = tree, string(encoded), rendered
	}
	editorWritings := liveProofWritings(t, docs)
	pinned := make([]string, 0, 2*len(rows))
	for _, row := range rows {
		pinned = append(pinned, row.goWrites, row.editorWrites)
	}
	readings := engineReadings(t, pinned)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			tree := trees[index]
			want := docs[index]
			for writer, writing := range []struct{ name, markdown, pinned string }{
				{"Go", goWritings[index], row.goWrites},
				{"the Proof editor", editorWritings[index], row.editorWrites},
			} {
				if writing.markdown != writing.pinned {
					t.Errorf("%s writes the tree as %q, want %q", writing.name, writing.markdown, writing.pinned)
				}
				if back, err := Parse(writing.markdown); err != nil {
					t.Errorf("%s writes the tree as %q, which Go does not read: %v", writing.name, writing.markdown, err)
				} else if !back.Equal(tree) {
					got, _ := back.JSON()
					t.Errorf("%s writes the tree as %q, which Go reads back as\n\t%s\nwant\n\t%s", writing.name, writing.markdown, got, want)
				}
				if writing.markdown != writing.pinned {
					continue
				}
				if engine := readings[2*index+writer]; engine == nil {
					t.Errorf("%s writes the tree as %q, which the engine does not read", writing.name, writing.markdown)
				} else if !engine.Equal(tree) {
					got, _ := engine.JSON()
					t.Errorf("%s writes the tree as %q, which the engine reads back as\n\t%s\nwant\n\t%s", writing.name, writing.markdown, got, want)
				}
			}
		})
	}
}

func hardBreakRowTree(t *testing.T, before string, children ...*Node) *Node {
	t.Helper()
	tree, err := ParseWithBlockIDs(before+"<i>a</i>\n", counterBlockIDs())
	if err != nil {
		t.Fatalf("ParseWithBlockIDs(%q): %v", before+"<i>a</i>\n", err)
	}
	firstNodeOfType(tree, "paragraph").Children = children
	return tree
}

// Inline HTML holding a line feed on a line no hard break node opens is written as it is where a
// reader reads it back, each later line as the value holds it, and in its nearest spelling where
// none does: Go judges the later lines of HTML on the line a hard break opens alone
// (htmlOnBreakLines). Each markdown reads as a paragraph of the text `x ` and such HTML, a later
// line of which ends in a space or a tab, at the top level, in a bullet list item and in a quote,
// and Go writes it back as it is. Then the text `x`, a soft line break or a line feed in text, and
// HTML whose later line opens with two spaces stand in each container: Go writes the soft break as
// a space and the line feed as a backslash break, and the HTML in its nearest spelling, that later
// line without the spaces it opens with, which a paragraph's later line drops. The
// text `x`, a hard break, and inline code holding a line feed, which ends the break's line, before
// HTML whose later line is `-- ` are written as they are in a bullet list item and in a quote,
// whose later lines are lazy; at the top level `-- ` would underline a setext heading, so no reader
// reads that HTML back, and Go writes it in its nearest spelling, as text.
func TestInlineHTMLOnALineNoHardBreakOpensIsWrittenAsItIsOrInItsNearestSpelling(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"x <span a=\"\nfoo \n\">\n", "- x <span a=\"\nfoo \n\">\n", "> x <span a=\"\nfoo \n\">\n",
		"x <span a=\"\nfoo\t\n\">\n", "- x <span a=\"\nfoo\t\n\">\n", "> x <span a=\"\nfoo\t\n\">\n",
	} {
		tree, err := Parse(markdown)
		if err != nil {
			t.Errorf("Parse(%q): %v", markdown, err)
			continue
		}
		if written, err := Render(tree); err != nil || written != markdown {
			t.Errorf("Go writes the reading of %q as %q (%v)", markdown, written, err)
		}
	}
	html := &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("<span a=\"\n  foo\n\">")}}}
	softBreak := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(true)}}}
	hardBreak := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
	code := &Node{Type: "text", Text: "a\nb", Marks: []Mark{{Type: "inlineCode"}}}
	dashes := &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("<span a=\"\n-- \n\">")}}}
	writings := map[string][3]string{
		"at the top level":      {"x <span a=\"\nfoo\n\">\n", "x\\\n<span a=\"\nfoo\n\">\n", "x\\\n`a\nb`\\<span a=\"\\\n-- \\\n\">\n"},
		"in a bullet list item": {"- x <span a=\"\nfoo\n\">\n", "- x\\\n  <span a=\"\nfoo\n\">\n", "- x\\\n  `a\nb`<span a=\"\n-- \n\">\n"},
		"in a quote":            {"> x <span a=\"\nfoo\n\">\n", "> x\\\n> <span a=\"\nfoo\n\">\n", "> x\\\n> `a\nb`<span a=\"\n-- \n\">\n"},
	}
	for _, container := range hardBreakGridContainers {
		for form, children := range [][]*Node{
			{{Type: "text", Text: "x"}, softBreak, html},
			{{Type: "text", Text: "x\n"}, html},
			{{Type: "text", Text: "x"}, hardBreak, code, dashes},
		} {
			tree := hardBreakRowTree(t, container.before, children...)
			want := writings[container.name][form]
			if written, err := Render(tree); err != nil || written != want {
				t.Errorf("%s, %s: Go writes %q (%v), want %q", inlineShape(firstNodeOfType(tree, "paragraph")), container.name, written, err, want)
			}
		}
	}
}

func TestBothWritersKeepAHardBreakBeforeInlineHTMLInASetextHeadingAsInAParagraph(t *testing.T) {
	t.Parallel()
	rows := []struct{ name, markdown, html, goWrites, editorWrites string }{
		{"a block-level tag in a heading of level 1", "# h\n", "<div>", "x\\\n    <div>\n===\n", "x\\\n    <div>\n=========\n"},
		{"a list on HTML's second line in a heading of level 1", "# h\n", "<span a=\"\n- y\n\">", "x\\\n<span a=\"\n    - y\n\">\n===\n", "x\\\n<span a=\"\n    - y\n\">\n==\n"},
		{"a meta tag a tab ends in a heading of level 1", "# h\n", "<meta\ta=\"b\">", "x\\\n    <meta\ta=\"b\">\n===\n", "x\\\n    <meta\ta=\"b\">\n================\n"},
		{"a block-level tag in a heading of level 2", "## h\n", "<div>", "x\\\n    <div>\n---\n", "x\\\n    <div>\n---------\n"},
		{"a list on HTML's second line in a heading of level 2", "## h\n", "<span a=\"\n- y\n\">", "x\\\n<span a=\"\n    - y\n\">\n---\n", "x\\\n<span a=\"\n    - y\n\">\n--\n"},
		{"a meta tag a tab ends in a heading of level 2", "## h\n", "<meta\ta=\"b\">", "x\\\n    <meta\ta=\"b\">\n---\n", "x\\\n    <meta\ta=\"b\">\n----------------\n"},
	}
	trees := make([]*Node, len(rows))
	docs := make([]string, len(rows))
	for index, row := range rows {
		tree, err := ParseWithBlockIDs(row.markdown, counterBlockIDs())
		if err != nil {
			t.Fatalf("%s: ParseWithBlockIDs(%q): %v", row.name, row.markdown, err)
		}
		firstNodeOfType(tree, "heading").Children = []*Node{
			{Type: "text", Text: "x"},
			{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}},
			{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(row.html)}}},
		}
		encoded, err := tree.JSON()
		if err != nil {
			t.Fatalf("%s: the JSON of the tree: %v", row.name, err)
		}
		trees[index], docs[index] = tree, string(encoded)
	}
	editorWritings := liveProofWritings(t, docs)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			goWriting, err := Render(trees[index])
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			for _, writing := range []struct{ name, markdown, pinned string }{
				{"Go", goWriting, row.goWrites},
				{"the Proof editor", editorWritings[index], row.editorWrites},
			} {
				if writing.markdown != writing.pinned {
					t.Errorf("%s writes the tree as %q, want %q", writing.name, writing.markdown, writing.pinned)
				}
				hardBreakGridReadsBack(t, writing.name+" writes the tree as", writing.markdown, trees[index])
			}
		})
	}
}

// In a heading of level 3 to 6, which Go writes ATX, on one line, and in a table cell, Go writes a
// hard break before inline HTML as it writes any hard break there, a space, and the HTML as it is:
// neither the line the break opens nor a later line of the HTML is judged (htmlOnBreakLines). Each
// tree holds the text `x`, a hard break and either `<div>`, on which both readers open a block of
// HTML at a line's start, or HTML whose second line, `- y`, opens a list there: in a heading of
// level 3 at the top level and in a quote, and in a table's body cell. HTML holding a line feed has
// no spelling there, since the line feed ends the heading or the row: written as it is it reads
// back as a heading, a list and a paragraph. Go writes its nearest spelling, the value as text with
// each line feed a space, which reads back as one heading or one cell.
// tests/hard-break-before-html.test.ts in packages/proof-editor holds the browser editor's writers
// to the rule for HTML on one line.
func TestInlineHTMLAfterAHardBreakInAnATXHeadingOrATableCellIsWrittenAsItIs(t *testing.T) {
	t.Parallel()
	values := [2]string{"<div>", "<span a=\"\n- y\n\">"}
	for _, row := range []struct {
		name, markdown, block string
		writes                [2]string
	}{
		{"a heading of level 3", "### h\n", "heading", [2]string{"### x <div>\n", "### x \\<span a=\" - y \">\n"}},
		{"a heading of level 3 in a quote", "> ### h\n", "heading", [2]string{"> ### x <div>\n", "> ### x \\<span a=\" - y \">\n"}},
		{"a table cell", "| a |\n| --- |\n| b |\n", "table_cell", [2]string{"| a |\n| --- |\n| x <div> |\n", "| a |\n| --- |\n| x \\<span a=\" - y \"> |\n"}},
	} {
		for index, value := range values {
			tree, err := Parse(row.markdown)
			if err != nil {
				t.Fatalf("Parse(%q): %v", row.markdown, err)
			}
			textblock := firstNodeOfType(tree, row.block)
			if textblock.Type == "table_cell" {
				textblock = textblock.Children[0]
			}
			textblock.Children = []*Node{
				{Type: "text", Text: "x"},
				{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}},
				{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}},
			}
			if written, err := Render(tree); err != nil || written != row.writes[index] {
				t.Errorf("%s, %q: Go writes %q (%v), want %q", row.name, value, written, err, row.writes[index])
			}
		}
	}
}

func TestADelimiterRowInHTMLOnAHardBreaksLineIsJudgedAfterTheMarkedTextAsWritten(t *testing.T) {
	t.Parallel()
	const value = "<span a=\"b\n|-|-|\nc\">"
	for _, a := range []string{"*a*", "**a**", "~~a~~", "[a](u)", "`a`"} {
		marked, err := Parse(a + "\n")
		if err != nil {
			t.Fatalf("Parse(%q): %v", a, err)
		}
		mark := firstNodeOfType(marked, "paragraph").Children[0].Marks
		for _, cells := range []struct{ after, indent string }{{" | b ", pastAnyBlock}, {" b ", ""}} {
			for index, container := range hardBreakGridContainers {
				children := func(value string) []*Node {
					return []*Node{
						{Type: "text", Text: "x"}, {Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}},
						{Type: "text", Text: "a", Marks: mark}, {Type: "text", Text: cells.after},
						{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}},
					}
				}
				tree := hardBreakRowTree(t, container.before, children(value)...)
				read := hardBreakRowTree(t, container.before, children(laterLinesBare(value))...)
				name := fmt.Sprintf("%s%s<span a=\"b %s", a, cells.after, container.name)
				first := container.before + a + cells.after + "<span a=\"b\n"
				want := first + "|-|-|\nc\">\n"
				if index == 0 {
					want = first + cells.indent + "|-|-|\nc\">\n"
				}
				editor := first + container.prefix + cells.indent + "|-|-|\n" + container.prefix + "c\">\n"
				written, err := Render(tree)
				if err != nil || written != want {
					t.Errorf("%s: Go writes %q (%v), want %q", name, written, err, want)
				}
				hardBreakGridReadsBack(t, name+": Go's writing", written, read)
				hardBreakGridReadsBack(t, name+": the browser editor's writing", editor, read)
			}
		}
	}
}
