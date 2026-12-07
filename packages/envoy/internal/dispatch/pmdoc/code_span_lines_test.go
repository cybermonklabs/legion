package pmdoc

import "testing"

// A code span's line ending before a line that would open a block - a heading, a list item, a
// quote, a fence, an HTML tag - is written as a space, a CRLF as one space, and the span reads back
// in its paragraph and its containers with that space in its text. The browser editor's writer
// writes each row of roundTrips as the same bytes (packages/proof-editor/tests/code-span-lines.test.ts).
// That writer writes a code span's later line in a container behind the container's prefix, and
// this one as a lazy continuation line, so the rows that keep a line ending in a container are this
// writer's alone. Each row's bytes, and the tree they read as, are given as they are, not derived
// from either writer.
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
		return &Node{Type: "list_item", Attrs: Attrs{"label": "•", "listType": "bullet", "checked": nil, "spread": false}, Children: blocks}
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
				return doc(&Node{Type: "ordered_list", Attrs: Attrs{"order": float64(1), "spread": false}, Children: []*Node{item(p)}})
			},
			func(line string) string { return "1. " + line + "\n" },
		},
		{
			"in a footnote definition",
			func(p *Node) *Node {
				return doc(
					paragraph(text("x"), &Node{Type: "footnote_reference", Attrs: Attrs{"label": "1"}}),
					&Node{Type: "footnote_definition", Attrs: Attrs{"label": "1"}, Children: []*Node{p}},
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
	for _, test := range roundTrips {
		t.Run(test.place.name+": "+test.row.name, func(t *testing.T) {
			t.Parallel()
			tree := test.place.holding(paragraph(text("a "), code(test.row.value)))
			want := test.place.written(test.row.line)
			markdown, err := Render(tree)
			if err != nil {
				t.Fatalf("Render() = %v", err)
			}
			if markdown != want {
				t.Fatalf("Render() = %q, want %q", markdown, want)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if read := test.place.holding(paragraph(text("a "), code(test.row.reads))); !back.Equal(read) {
				got, _ := back.JSON()
				wantJSON, _ := read.JSON()
				t.Fatalf("%q reads back otherwise\n got: %s\nwant: %s", markdown, got, wantJSON)
			}
			if misread, err := NewMisread(empty, tree); err != nil || misread != "" {
				t.Fatalf("NewMisread() = %q, %v, want the write to read back as written", misread, err)
			}
		})
	}

	// A line holding one HTML tag is joined in a container as anywhere; a later line no pattern
	// matches is written as a lazy continuation line, as before.
	tagged := func(container func(...*Node) *Node, words, value, after string) *Node {
		return doc(container(paragraph(text(words), code(value), text(after))))
	}
	bullets := func(blocks ...*Node) *Node {
		return &Node{Type: "bullet_list", Attrs: Attrs{"spread": false}, Children: []*Node{item(blocks...)}}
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
			markdown, err := Render(test.tree)
			if err != nil {
				t.Fatalf("Render() = %v", err)
			}
			if markdown != test.markdown {
				t.Fatalf("Render() = %q, want %q", markdown, test.markdown)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if !back.Equal(test.reads) {
				got, _ := back.JSON()
				want, _ := test.reads.JSON()
				t.Fatalf("%q reads back otherwise\n got: %s\nwant: %s", markdown, got, want)
			}
			if misread, err := NewMisread(empty, test.tree); err != nil || misread != "" {
				t.Fatalf("NewMisread() = %q, %v, want the write to read back as written", misread, err)
			}
		})
	}

	// Code holding a blank line is written as it was: no line ending of it is joined, and a line
	// holding one HTML tag is still written behind the quote's prefix. These bytes are this
	// writer's; the browser editor's writer keeps its own.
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
