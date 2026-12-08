package pmdoc

import "testing"

// A code span's line ending before a line that one of the browser editor's writer's `atBreak`
// patterns matches - a heading's marker or a number sign before text, a list item's marker, a
// quote's, a fence's, an HTML tag, the span's closing fence after a last line of spaces and tabs -
// is written as a space, a CRLF as one space, and the span reads back in its paragraph and its
// containers with that space in its text. The browser editor's writer writes each row of
// roundTrips as the same bytes (packages/proof-editor/tests/code-span-lines.test.ts). That writer
// writes a code span's later line in a container behind the container's prefix, and this one as a
// lazy continuation line, so the rows that keep a line ending in a container are this writer's
// alone. Each row's bytes, and the tree they read as, are given as they are, not derived from
// either writer.
func TestCodeSpanUnsafeLinesRoundTrip(t *testing.T) {
	t.Parallel()
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	code := func(value string) *Node {
		return &Node{Type: "text", Text: value, Marks: []Mark{{Type: "inlineCode"}}}
	}
	paragraph := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	doc := func(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }
	quote := func(blocks ...*Node) *Node { return &Node{Type: "blockquote", Children: blocks} }
	// item is a tight list item as both readers read one, under a bullet or a number.
	item := func(blocks ...*Node) *Node {
		return &Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Label: Some("•"), ListType: Some("bullet"), Checked: Null[bool](), Spread: Some(false)}}, Children: blocks}
	}

	// A spanPlace holds the paragraph `a ` and a code span, and writes that paragraph's line, line,
	// where it stands.
	type spanPlace struct {
		name    string
		holding func(paragraph *Node) *Node
		written func(line string) string
	}
	topLevel := spanPlace{"at the top level", func(p *Node) *Node { return doc(p) }, func(line string) string { return line + "\n" }}
	quoted := spanPlace{"in a quote", func(p *Node) *Node { return doc(quote(p)) }, func(line string) string { return "> " + line + "\n" }}
	places := []spanPlace{
		topLevel,
		quoted,
		{
			"in an ordered list item",
			func(p *Node) *Node {
				return doc(&Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}}, Children: []*Node{item(p)}})
			},
			func(line string) string { return "1. " + line + "\n" },
		},
		{
			"in a footnote definition",
			func(p *Node) *Node {
				return doc(
					paragraph(text("x"), &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("1")}}}),
					&Node{Type: "footnote_definition", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("1")}}, Children: []*Node{p}},
				)
			},
			func(line string) string { return "x[^1]\n\n[^1]: " + line + "\n" },
		},
	}

	// A spanRow is a code span's text, value, the paragraph's line it is written as, and the code's
	// text that line reads back as.
	type spanRow struct{ name, value, line, reads string }
	everywhere := []spanRow{
		{"a heading's marker", "b\n# c", "a `b # c`", "b # c"},
		{"a list item's marker", "b\n- c", "a `b - c`", "b - c"},
		// The closing fence of three backticks, after the padding space, is the line after the last
		// line ending, and would open a fenced code block there.
		{"a backtick and two backticks before a last line ending", "`a``\n", "a ``` `a``  ```", "`a`` "},
		{"a backtick and two backticks before a last CRLF", "`a``\r\n", "a ``` `a``  ```", "`a`` "},
	}
	type placedSpan struct {
		place spanPlace
		row   spanRow
	}
	var roundTrips []placedSpan
	for _, place := range places {
		for _, row := range everywhere {
			roundTrips = append(roundTrips, placedSpan{place, row})
		}
	}
	// A tab is content, not a space: both writers add one padding space at each end, and both
	// readers remove it after the line endings become spaces.
	for _, row := range []spanRow{
		{"a line ending, a tab and a space", "\n\t ", "a `  \t  `", " \t "},
		{"a CRLF, a tab and a space", "\r\n\t ", "a `  \t  `", " \t "},
		{"a space, a tab and a line ending", " \t\n", "a `  \t  `", " \t "},
		{"a space, a tab and a carriage return", " \t\r", "a `  \t  `", " \t "},
		{"a space, a tab and a CRLF", " \t\r\n", "a `  \t  `", " \t "},
		{"a space, a tab and a space", " \t ", "a `  \t  `", " \t "},
	} {
		roundTrips = append(roundTrips, placedSpan{topLevel, row}, placedSpan{quoted, row})
	}
	for _, row := range []spanRow{
		// The line ending after `-` is the character after the first `-`, and each line is joined.
		{"a marker's own line ending before another marker", "a\n-\n- c", "a `a - - c`", "a - - c"},
		// The CRLF before `#` is one space, and the line after it is joined too.
		{"a CRLF before two markers", "a\r\n#\n# c", "a `a # # c`", "a # # c"},
	} {
		roundTrips = append(roundTrips, placedSpan{quoted, row})
	}
	for _, row := range []spanRow{
		{"a number sign before text", "b\n#not-a-heading", "a `b #not-a-heading`", "b #not-a-heading"},
		{"a marker after spaces and a tab", "b\n \t# c", "a `b  \t# c`", "b  \t# c"},
		{"a marker after a CRLF", "b\r\n# c", "a `b # c`", "b # c"},
		{"an asterisk whose line ending follows it", "b\n*\n* c", "a `b * * c`", "b * * c"},
		{"a pipe whose own line ending is joined", "b\n|\n| c", "a `b | | c`", "b | | c"},
		{"a number and a parenthesis", "b\n10) c", "a `b 10) c`", "b 10) c"},
		{"a number and a dot ending the code", "b\n1.", "a `b 1.`", "b 1."},
		// The closing fence of one backtick is the line after the last line ending.
		{"a last line ending", "a\n", "a `a `", "a "},
		{"a tag", "b\n<i>\nc", "a `b <i>\nc`", "b <i>\nc"},
		// The space written inside the padded fence is the character after the last `-`.
		{"a dash ending padded code", "`b\n-", "a `` `b - ``", "`b -"},
		// Lines no pattern matches keep their line endings.
		{"a line of text", "b\nc", "a `b\nc`", "b\nc"},
		{"a dash before a letter", "b\n-c", "a `b\n-c`", "b\n-c"},
		{"a number and a dot before a letter", "b\n1.c", "a `b\n1.c`", "b\n1.c"},
	} {
		roundTrips = append(roundTrips, placedSpan{topLevel, row})
	}

	empty := doc(paragraph())
	// roundTrip renders tree, wants markdown, reads that back as reads, and wants NewMisread to find
	// that the write reads back as written.
	roundTrip := func(t *testing.T, tree *Node, markdown string, reads *Node) *Node {
		t.Helper()
		written, err := Render(tree)
		if err != nil {
			t.Fatalf("Render() = %v", err)
		}
		if written != markdown {
			t.Fatalf("Render() = %q, want %q", written, markdown)
		}
		back, err := Parse(written)
		if err != nil {
			t.Fatalf("Parse(%q) = %v", written, err)
		}
		if !back.Equal(reads) {
			got, _ := back.JSON()
			want, _ := reads.JSON()
			t.Fatalf("%q reads back otherwise\n got: %s\nwant: %s", written, got, want)
		}
		if misread, err := NewMisread(empty, tree); err != nil || misread != "" {
			t.Fatalf("NewMisread() = %q, %v, want the write to read back as written", misread, err)
		}
		return back
	}
	for _, test := range roundTrips {
		t.Run(test.place.name+": "+test.row.name, func(t *testing.T) {
			t.Parallel()
			reads := test.place.holding(paragraph(text("a "), code(test.row.reads)))
			back := roundTrip(t,
				test.place.holding(paragraph(text("a "), code(test.row.value))),
				test.place.written(test.row.line),
				reads,
			)
			if test.row.value == " \t " {
				// Saving the read-back again must not grow the padding.
				roundTrip(t, back, test.place.written(test.row.line), reads)
			}
		})
	}

	// A line holding one HTML tag is joined in a container as anywhere; a later line no pattern
	// matches is written as a lazy continuation line.
	tagged := func(container func(...*Node) *Node, words, value, after string) *Node {
		return doc(container(paragraph(text(words), code(value), text(after))))
	}
	bullets := func(blocks ...*Node) *Node {
		return &Node{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{item(blocks...)}}
	}
	for _, test := range []struct {
		name     string
		tree     *Node
		markdown string
		reads    *Node
	}{
		{
			"a quote",
			tagged(quote, "A quote with ", "code\n<b>\nacross", " lines."),
			"> A quote with `code <b>\nacross` lines.\n",
			tagged(quote, "A quote with ", "code <b>\nacross", " lines."),
		},
		{
			"a list item",
			tagged(bullets, "An item with ", "code\n</b>\nacross", " lines."),
			"- An item with `code </b>\nacross` lines.\n",
			tagged(bullets, "An item with ", "code </b>\nacross", " lines."),
		},
		{
			"text beside the tag",
			tagged(quote, "A quote with ", "code\n<b> and more\nacross", " lines."),
			"> A quote with `code <b> and more\nacross` lines.\n",
			tagged(quote, "A quote with ", "code <b> and more\nacross", " lines."),
		},
	} {
		t.Run("a tag line in "+test.name, func(t *testing.T) {
			t.Parallel()
			roundTrip(t, test.tree, test.markdown, test.reads)
		})
	}

	// Code holding a blank line is written as it was: no line ending of it is joined, and a line
	// holding one HTML tag is written behind the quote's prefix. These bytes are this writer's; the
	// browser editor's writer keeps its own.
	for _, test := range []struct{ name, value, markdown string }{
		{"text", "b\n\nc", "> a `b\n\nc`\n"},
		{"a heading's marker", "b\n\n# c", "> a `b\n\n# c`\n"},
		{"a tag", "b\n\n<b>\nc", "> a `b\n\n> <b>\nc`\n"},
	} {
		t.Run("a blank line before "+test.name, func(t *testing.T) {
			t.Parallel()
			markdown, err := Render(quoted.holding(paragraph(text("a "), code(test.value))))
			if err != nil {
				t.Fatalf("Render() = %v", err)
			}
			if markdown != test.markdown {
				t.Fatalf("Render() = %q, want %q", markdown, test.markdown)
			}
		})
	}
}
