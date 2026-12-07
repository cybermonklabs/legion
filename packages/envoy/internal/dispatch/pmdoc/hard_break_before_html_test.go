package pmdoc

import "testing"

// Both of Dispatch's Markdown writers keep a hard break that stands right before inline HTML: Go's
// Render and the live Proof editor's writer (`createProofEditor`, gen.ts's `serialize`, the one a
// person's browser runs) each write the text `x`, a hard break and inline HTML so that Go and the
// browser editor's engine both read it back as that tree, the break kept. Each tree is the reading
// of the text, a hard break and the complete tag `<i>a</i>`, at the top level, in a bullet list
// item and in a quote, and that reading with its paragraph's first html node holding a comment or
// a `<div>` instead and no node after it, or a `meta` tag (`<meta>` and, at the top level, `<META>`
// and `<meta name="a">`). A complete tag of an inline name opens a block of HTML of kind 7, which
// interrupts no paragraph, so both writers write it at the start of the line after the break. A
// comment or a `<div>` there opens a block of HTML of kind 2 or 6, which does interrupt one, and
// so does a `meta` tag to Go's reader, which keeps goldmark's block parser, whose list of
// block-level names holds `meta` where the engine's does not. Both writers write such HTML four
// columns past the paragraph's content, where no block opens, so the line stays the paragraph's.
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
		// A self-closing tag of a raw name (`script`, `pre`, `style`, `textarea`) is a complete tag of
		// kind 7 to the engine, but goldmark's block parser, which Go's reader keeps, opens a block of
		// kind 1 on it (parser/html_block.go, htmlBlockType1OpenRegexp's `/>` alternative), which Go's
		// reader refuses: so both writers hold it four columns past the paragraph's content too.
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
			paragraph.Children[2].Attrs["value"] = row.html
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
	editorWritings := proofEditorWritings(t, docs)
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
