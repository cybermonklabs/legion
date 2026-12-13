package pmdoc

import (
	"fmt"
	"testing"
)

// Both of Dispatch's Markdown writers keep a hard break that stands right before inline HTML: Go's
// Render and the live Proof editor's writer (`createProofEditor`, gen.ts's `serialize`, the one a
// person's browser runs) each write the text `x`, a hard break and inline HTML so that Go and the
// browser editor's engine both read it back as that tree, the break kept. Each tree is the reading
// of the text, a hard break and the complete tag `<i>a</i>`, at the top level, in a bullet list
// item and in a quote, and that reading with its paragraph's first html node holding a comment or
// a `<div>` instead and no node after it, or a `meta` tag (`<meta>` and, at the top level, `<META>`
// and `<meta name="a">`), or a self-closing tag of a raw name (`<script/>`, `<pre/>`, `<style/>`,
// `<textarea/>` and, at the top level, `<SCRIPT/>`). A complete tag of an inline name opens a block
// of HTML of kind 7, which interrupts no paragraph, so both writers write it at the start of the
// line after the break. A comment or a `<div>` there opens a block of HTML of kind 2 or 6, which
// does interrupt one, and so do a `meta` tag and a self-closing raw tag to Go's reader, which keeps
// goldmark's block parser: its list of block-level names holds `meta` where the engine's does not,
// and it opens a block of kind 1 on a raw name `/>` ends (parser/html_block.go,
// htmlBlockType1OpenRegexp), which the engine reads as a complete tag. Both writers write such
// HTML four columns past the paragraph's content, where no block opens, so the line stays the
// paragraph's.
//
// The same trees with the text `x\` before the break, and the reading of `x\`, a hard break and the
// text `y`, stand at the top level too. There the text's backslash is written escaped, and a
// backslash for the break after it makes `x\\\` and a line ending, which the engine reads back
// with the break but Go reads as text and no break: so both writers write the break there as two
// spaces and a line ending, before HTML and before plain text alike.
func TestBothWritersKeepAHardBreakBeforeInlineHTML(t *testing.T) {
	t.Parallel()
	// markdown is read and html, where it is set, replaces the value of the first html node of the
	// paragraph it reads as; goWrites and editorWrites are what Go and the Proof editor write.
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
		// A counter of the row's own stamps its blocks, so the JSON the editor is asked about is
		// the same in every run.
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
		// The paragraph holds the text x, or x and a backslash, a hard break, and then inline
		// HTML, or the text y where no html replaces it.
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
	// The engine reads the bytes each row pins for each writer, so a writer that writes other
	// bytes fails on them below, with Go's reading of them, rather than on an engine question
	// testdata/engine-answers.json does not hold.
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
					// The engine read the pinned bytes, not these, which failed above.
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

// hardBreakRowTree is the reading of the container's text, a hard break and `<i>a</i>`
// (hardBreakGridContainers), its paragraph holding children instead.
func hardBreakRowTree(t *testing.T, before string, children ...*Node) *Node {
	t.Helper()
	tree, err := ParseWithBlockIDs(before+"<i>a</i>\n", counterBlockIDs())
	if err != nil {
		t.Fatalf("ParseWithBlockIDs(%q): %v", before+"<i>a</i>\n", err)
	}
	firstNodeOfType(tree, "paragraph").Children = children
	return tree
}

// Inline HTML holding a line feed on a line no hard break node opens is written as it is, each
// later line as the value holds it: Go judges the later lines of HTML on the line a hard break
// opens alone (htmlOnBreakLines). Each markdown reads as a paragraph of the text `x ` and such
// HTML, a later line of which ends in a space or a tab, at the top level, in a bullet list item and
// in a quote, and Go writes it back as it is. Then the text `x`, a soft line break or a line feed
// in text, and HTML whose later line opens with two spaces stand in each container: Go writes the
// soft break as a space and the line feed as a backslash break, and the HTML as it is. So does the
// text `x`, a hard break, and inline code holding a line feed, which ends the break's line, before
// HTML whose later line is `-- `.
func TestInlineHTMLOnALineNoHardBreakOpensIsWrittenAsItIs(t *testing.T) {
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
		"at the top level":      {"x <span a=\"\n  foo\n\">\n", "x\\\n<span a=\"\n  foo\n\">\n", "x\\\n`a\nb`<span a=\"\n-- \n\">\n"},
		"in a bullet list item": {"- x <span a=\"\n  foo\n\">\n", "- x\\\n  <span a=\"\n  foo\n\">\n", "- x\\\n  `a\nb`<span a=\"\n-- \n\">\n"},
		"in a quote":            {"> x <span a=\"\n  foo\n\">\n", "> x\\\n> <span a=\"\n  foo\n\">\n", "> x\\\n> `a\nb`<span a=\"\n-- \n\">\n"},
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

func TestInlineHTMLAfterAHardBreakKeepsDollarLinesInTheRenderGrammar(t *testing.T) {
	t.Parallel()
	for _, math := range []bool{false, true} {
		first := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Control."}}}
		head, dollars := "Control.\n\n", "$$"
		if math {
			first.Children = []*Node{{Type: "math_inline", Children: mathText("x")}}
			head, dollars = "$x$\n\n", pastAnyBlock+"$$"
		}
		tree := &Node{Type: "doc", Children: []*Node{first, {Type: "paragraph", Children: []*Node{
			{Type: "text", Text: "a"},
			{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}},
			{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some("<!--\n$$\n-->")}}},
		}}}}
		want := head + "a\\\n    <!--\n" + dollars + "\n-->\n"
		written, writtenMath, err := RenderWritingMath(tree)
		if err != nil || writtenMath != math || written != want {
			t.Fatalf("math %t renders %q in math %t (%v), want %q", math, written, writtenMath, err, want)
		}
		if back, err := ParseRendered(written, writtenMath); err != nil || !back.Equal(tree) {
			t.Fatalf("math %t: the HTML comment did not read back from %q: %v", math, written, err)
		}
		if err := RefuseMisreadDocument(tree); err != nil {
			t.Fatalf("math %t: the document's own HTML comment is refused: %v", math, err)
		}
	}
}

// In a heading of level 1 or 2 that holds a hard break before another inline node, which both
// writers write setext, its lines as a paragraph's, each writer writes a hard break before inline
// HTML as in a paragraph (htmlOnBreakLines): a backslash and a line ending, then the HTML, four
// columns in where Go's reader would refuse its line at the line's start, and each later line of
// the HTML judged by the paragraph's rule. Each tree holds the text `x`, a hard break and `<div>`,
// on which both readers open a block of HTML at a line's start; HTML whose second line, `- y`,
// opens a list there, so both writers write that line four columns in and the line after it bare;
// or `<meta\ta="b">`, on which goldmark opens one where nothing follows the tag on its line, as the
// underline on the next line does not. Go writes the underline `===` or `---`, the browser editor
// as long as the heading's last line. Go reads both writings back as the tree, each later line of
// the HTML without its leading spaces. tests/hard-break-before-html.test.ts in
// packages/proof-editor pins the same bytes for the browser editor's writers and has its engine
// read both writings back.
func TestBothWritersKeepAHardBreakBeforeInlineHTMLInASetextHeadingAsInAParagraph(t *testing.T) {
	t.Parallel()
	// markdown reads as the heading, whose text the row's nodes replace; goWrites and editorWrites
	// are what Go and the Proof editor write.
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
		// A counter of the row's own stamps its blocks, so the JSON the editor is asked about is
		// the same in every run.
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
// level 3 at the top level and in a quote, and in a table's body cell.
// tests/hard-break-before-html.test.ts in packages/proof-editor holds the browser editor's writers
// to the same rule.
func TestInlineHTMLAfterAHardBreakInAnATXHeadingOrATableCellIsWrittenAsItIs(t *testing.T) {
	t.Parallel()
	values := [2]string{"<div>", "<span a=\"\n- y\n\">"}
	// markdown reads as the block, whose text (a table cell's paragraph) the row's nodes replace;
	// writes is Go's writing of each value there.
	for _, row := range []struct {
		name, markdown, block string
		writes                [2]string
	}{
		{"a heading of level 3", "### h\n", "heading", [2]string{"### x <div>\n", "### x <span a=\"\n- y\n\">\n"}},
		{"a heading of level 3 in a quote", "> ### h\n", "heading", [2]string{"> ### x <div>\n", "> ### x <span a=\"\n- y\n\">\n"}},
		{"a table cell", "| a |\n| --- |\n| b |\n", "table_cell", [2]string{"| a |\n| --- |\n| x <div> |\n", "| a |\n| --- |\n| x <span a=\"\n- y\n\"> |\n"}},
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

// After a hard break, text and marks can stand before inline HTML on the line the break opens: Go
// judges a delimiter row on the HTML's second line after that line as written. After text under
// emphasis, strong, strikethrough, a link or inline code with a pipe after it, the line holds two
// cells, as the delimiter row does, so at the top level Go writes the row four columns in; with no
// pipe it holds one, and Go writes the row bare. In a bullet list item and in a quote Go writes it
// and the line after it bare, which continues the paragraph lazily, where no delimiter row stands.
// Go reads its own writing back as the tree, the delimiter row's leading spaces off, and so the
// browser editor's writing, which writes each later line behind its container's prefix and which
// tests/hard-break-before-html.test.ts in packages/proof-editor pins: the same bytes but for a
// bullet list's `*`. That test has the engine read both writings.
func TestADelimiterRowInHTMLOnAHardBreaksLineIsJudgedAfterTheMarkedTextAsWritten(t *testing.T) {
	t.Parallel()
	const value = "<span a=\"b\n|-|-|\nc\">"
	for _, a := range []string{"*a*", "**a**", "~~a~~", "[a](u)", "`a`"} {
		// The mark is as Go reads it, with the attributes its reader gives it.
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
