package pmdoc

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// A document the browser editor holds is stored as its rendering, so the rendering must read back,
// in Go and in the browser editor's engine alike, as what the editor shows - where markdown has a
// form for it. Each row is a tree the editor can hold whose rendering the reader before
// sjawhar/legion#1563 misreads, and the markdown whose reading both parsers must give the
// rendering back as.
func TestRenderReadsBackInBothParsersAsTheEditorShowsIt(t *testing.T) {
	t.Parallel()
	parsed := func(markdown string) *Node {
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatalf("Parse(%q): %v", markdown, err)
		}
		return doc
	}
	all := func(doc *Node, kind string) []*Node {
		var found []*Node
		Walk(doc, func(node *Node) bool {
			if node.Type == kind {
				found = append(found, node)
			}
			return true
		})
		return found
	}
	// texts is markdown's reading with its text nodes' text replaced in order.
	texts := func(markdown string, replaced ...string) *Node {
		doc := parsed(markdown)
		for index, node := range all(doc, "text") {
			node.Text = replaced[index]
		}
		return doc
	}
	// soft is doc with each hard break one the editor draws inline, as a paste of plain text used
	// to leave it.
	soft := func(doc *Node) *Node {
		for _, node := range all(doc, "hardbreak") {
			node.Attrs.Core = HardbreakAttrs{IsInline: Some(true)}
		}
		return doc
	}
	tight := func(markdown string) *Node {
		doc := parsed(markdown)
		for _, node := range append(all(doc, "bullet_list"), all(doc, "list_item")...) {
			setListSpread(node, Some(false))
		}
		return doc
	}
	// cells is markdown's first table with each listed cell's inline content replaced by the
	// reading of its markdown and its attributes set, and the cells a span covers removed.
	type cellChange struct {
		row, cell int
		inline    string
		attrs     TableCellAttrs
		remove    bool
	}
	cells := func(markdown string, changes ...cellChange) *Node {
		doc := parsed(markdown)
		table := all(doc, "table")[0]
		for _, change := range changes {
			cell := table.Children[change.row].Children[change.cell]
			if change.inline != "" {
				cell.Children[0].Children = parsed(change.inline).Children[0].Children
			}
			core := attrsOf[TableCellAttrs](cell.Attrs.Core)
			if change.attrs.Colspan.Present() {
				core.Colspan = change.attrs.Colspan
			}
			if change.attrs.Rowspan.Present() {
				core.Rowspan = change.attrs.Rowspan
			}
			cell.Attrs.Core = core
		}
		for index := len(changes) - 1; index >= 0; index-- {
			if change := changes[index]; change.remove {
				row := table.Children[change.row]
				row.Children = append(row.Children[:change.cell], row.Children[change.cell+1:]...)
			}
		}
		return doc
	}
	level := func(doc *Node, heading int) *Node {
		node := all(doc, "heading")[0]
		core := attrsOf[HeadingAttrs](node.Attrs.Core)
		core.Level = Some(float64(heading))
		node.Attrs.Core = core
		return doc
	}
	cellText := func(markdown, text string) *Node {
		doc := parsed(markdown)
		all(doc, "table_cell")[0].Children[0].Children = []*Node{{Type: "text", Text: text}}
		return doc
	}
	bareURL := func(url string) *Node {
		doc := texts("https://x.com/a b\n", url, " b")
		mark := &all(doc, "text")[0].Marks[0]
		core := attrsOf[LinkAttrs](mark.Attrs.Core)
		core.Href = Some(url)
		mark.Attrs.Core = core
		return doc
	}
	const table = "| h |\n| --- |\n| c |\n"
	const table2 = "| h1 | h2 |\n| --- | --- |\n| c1 | c2 |\n"
	const table3 = "| h1 | h2 | h3 |\n| --- | --- | --- |\n| c1 | c2 | c3 |\n| d1 | d2 | d3 |\n"
	rows := []struct {
		name string
		tree *Node
		want string
	}{
		// 1. A soft line break the editor draws as a space is written as one.
		{"soft break in a paragraph", soft(parsed("a\\\nb\n")), "a b\n"},
		{"soft break between marked text", soft(parsed("*a*\\\n*b*\n")), "*a* *b*\n"},
		{"soft break in a list item", soft(parsed("- a\\\n  b\n")), "- a b\n"},
		{"soft break in a heading", soft(parsed("a\\\nb\n===\n")), "# a b\n"},
		{"soft break in a table cell", soft(cells(table, cellChange{row: 1, inline: "a\\\nb\n"})), "| h |\n| --- |\n| a b |\n"},
		// 2. A block whose first line would be a row of a table before it is written after a blank
		// line, which spreads a tight item, as two paragraphs in one do; every other block keeps it
		// tight.
		{"paragraph after a table in a tight item", tight("- x\n\n  " + strings.ReplaceAll(table, "\n", "\n  ") + "\n  after\n- y\n"), "- x\n\n  | h |\n  | --- |\n  | c |\n\n  after\n- y\n"},
		{"paragraph after a table in a tight nested item", tight("- a\n  - x\n\n    " + strings.ReplaceAll(table, "\n", "\n    ") + "\n    after\n"), "- a\n  - x\n\n    | h |\n    | --- |\n    | c |\n\n    after\n"},
		{"table after a table in a tight item", tight("- x\n\n  | h |\n  | --- |\n  | c |\n\n  | h2 |\n  | --- |\n  | c2 |\n"), "- x\n\n  | h |\n  | --- |\n  | c |\n\n  | h2 |\n  | --- |\n  | c2 |\n"},
		{"ordered list not at one after a table in a tight item", tight("- x\n\n  | h |\n  | --- |\n  | c |\n\n  2. o\n"), "- x\n\n  | h |\n  | --- |\n  | c |\n\n  2. o\n"},
		{"heading after a table keeps a tight item tight", tight("- x\n\n  | h |\n  | --- |\n  | c |\n\n  # h\n"), "- x\n  | h |\n  | --- |\n  | c |\n  # h\n"},
		{"setext heading after a table in a tight item", tight("- x\n\n  | h |\n  | --- |\n  | c |\n\n  a\\\n  b\n  ===\n"), "- x\n\n  | h |\n  | --- |\n  | c |\n\n  a\\\n  b\n  ===\n"},
		{"empty list item after a table keeps a tight item tight", tight("- | h |\n  | --- |\n  | c |\n  -\n"), "- | h |\n  | --- |\n  | c |\n  -\n"},
		// 3. A delimiter run beside punctuation inside it and a letter or digit outside it opens or
		// closes nothing as written, so that character is written as a character reference.
		{"bold ending in punctuation before a letter", texts("**Which here?** Careful.\n", "Which here?", "Careful."), "**Which here?**&#67;areful.\n"},
		{"italic ending in punctuation before a letter", texts("*Which here?* Careful.\n", "Which here?", "Careful."), "*Which here?*&#67;areful.\n"},
		{"strikethrough ending in punctuation before a letter", texts("~~Which here?~~ Careful.\n", "Which here?", "Careful."), "~~Which here?~~&#67;areful.\n"},
		{"bold and italic ending in punctuation before a letter", texts("***Which here?*** Careful.\n", "Which here?", "Careful."), "***Which here?***&#67;areful.\n"},
		{"bold ending in punctuation before a digit", texts("**Note:** 1\n", "Note:", "1"), "**Note:**&#49;\n"},
		{"bold opening on punctuation after a letter", texts("Careful **x**\n", "Careful", "?Which"), "Carefu&#108;**?Which**\n"},
		{"italic opening on punctuation after a letter", texts("Careful *x*\n", "Careful", "?Which"), "Carefu&#108;*?Which*\n"},
		{"bold with punctuation at both ends between letters", texts("a **x** c\n", "a", "?b?", "c"), "&#97;**?b?**&#99;\n"},
		{"bold opening on a space after a letter", texts("a **x**\n", "a", " b"), "&#97;**&#32;b**\n"},
		// 4. A hard break in a table cell, which would end the row, is written as a space, as the
		// editor writes it.
		{"hard break in a body cell", cells(table, cellChange{row: 1, inline: "b1\\\nb2\n"}), "| h |\n| --- |\n| b1 b2 |\n"},
		{"hard break in a header cell", cells(table, cellChange{row: 0, inline: "h1\\\nh2\n"}), "| h1 h2 |\n| --- |\n| c |\n"},
		{"hard break between marked text in a cell", cells(table, cellChange{row: 1, inline: "*b1*\\\n*b2*\n"}), "| h |\n| --- |\n| *b1* *b2* |\n"},
		// 5. A spanning cell is written as the cells it covers, empty past its first, and a header
		// narrower than the table is written as wide, so no cell's text is lost.
		{"header cell spanning two columns", cells(table2, cellChange{row: 0, cell: 0, attrs: TableCellAttrs{Colspan: Some(2.0)}}, cellChange{row: 0, cell: 1, remove: true}), "| h1 |  |\n| --- | --- |\n| c1 | c2 |\n"},
		{"body cell spanning two columns", cells(table2, cellChange{row: 1, cell: 0, attrs: TableCellAttrs{Colspan: Some(2.0)}}, cellChange{row: 1, cell: 1, remove: true}), "| h1 | h2 |\n| --- | --- |\n| c1 |  |\n"},
		{"body cell spanning two rows", cells(table2+"| d1 | d2 |\n", cellChange{row: 1, cell: 0, attrs: TableCellAttrs{Rowspan: Some(2.0)}}, cellChange{row: 2, cell: 0, remove: true}), "| h1 | h2 |\n| --- | --- |\n| c1 | c2 |\n|  | d2 |\n"},
		{"body cell spanning two columns and two rows", cells(table3, cellChange{row: 1, cell: 0, attrs: TableCellAttrs{Colspan: Some(2.0), Rowspan: Some(2.0)}}, cellChange{row: 1, cell: 1, remove: true}, cellChange{row: 2, cell: 0, remove: true}, cellChange{row: 2, cell: 1, remove: true}), "| h1 | h2 | h3 |\n| --- | --- | --- |\n| c1 |  | c3 |\n|  |  | d3 |\n"},
		{"header narrower than a body row", cells(table2, cellChange{row: 0, cell: 1, remove: true}), "| h1 |  |\n| --- | --- |\n| c1 | c2 |\n"},
		// 6. A line feed in text, which the editor draws as a line break, is written as a hard break.
		{"line feed in a paragraph", texts("Before after.\n", "Beforeline1\nline2 after."), "Beforeline1\\\nline2 after.\n"},
		{"line feed in marked text", texts("*Before after.*\n", "Beforeline1\nline2 after."), "*Beforeline1*\\\n*line2 after.*\n"},
		{"line feed in a list item", texts("- Listed item.\n- Second.\n", "Listedline1\nline2 item.", "Second."), "- Listedline1\\\n  line2 item.\n- Second.\n"},
		{"line feed in a level-two heading", texts("## a\n", "a\nb"), "a\\\nb\n---\n"},
		{"line feed in a level-three heading", level(texts("## a\n", "a\nb"), 3), "### a b\n"},
		{"line feed in a table cell", cellText(table, "a\nb"), "| h |\n| --- |\n| a b |\n"},
		{"line feed ending a paragraph", texts("abc\n", "abc\n"), "abc\n"},
		// 9. A bare URL holding a backtick, which the writer escapes and linkify stops at, is written
		// as an autolink, whose text neither parser unescapes.
		{"bare URL holding a backtick", bareURL("https://x.com/a`b"), "<https://x.com/a`b> b\n"},
		{"bare URL holding a backtick and a reference", bareURL("https://x.com/a&amp;`b"), "<https://x.com/a&amp;`b> b\n"},
		// 10. A link destination is written so that both parsers, which decode its backslash
		// escapes, read back its href: `<` and `>` escaped between angle brackets, and a backslash
		// escaped before ASCII punctuation or at its end.
		{"link destination holding a parenthesis and `>`", bareURL("https://x.com/(a)>"), "[https://x.com/(a)>](<https://x.com/(a)\\>>) b\n"},
		{"link destination ending in a backslash", bareURL("https://x.com/a>b\\"), "[https://x.com/a>b\\\\](https://x.com/a>b\\\\) b\n"},
		{"link destination holding a backslash before punctuation", bareURL("https://x.com/a\\@b>"), "[https://x.com/a\\\\@b>](https://x.com/a\\\\@b>) b\n"},
		{"link destinations holding escapes", parsed("[a](<x\\>y\\\\>) [b](x\\_y) [c](<\\<z>)\n"), "[a](x>y\\\\) [b](x_y) [c](\\<z)\n"},
		// A control character a destination's reference decodes to is written as that reference
		// again: raw, a tab or line feed ends the destination and a form feed is no destination
		// character to the engine.
		{"link destination holding a decoded line feed", parsed("[x](https://a.b/?q=a&#10;b)\n"), "[x](https://a.b/?q=a&#10;b)\n"},
		{"link destination holding a decoded tab", parsed("[x](a&#9;b)\n"), "[x](a&#9;b)\n"},
		{"link destination holding a decoded form feed", parsed("[x](a&#12;b)\n"), "[x](a&#12;b)\n"},
		{"image address holding a decoded tab", parsed("![a](u&#9;v)\n"), "![a](u&#9;v)\n"},
		{"cell link destination holding a decoded line feed", parsed("| h |\n| --- |\n| [x](a&#10;b) |\n"), "| h |\n| --- |\n| [x](a&#10;b) |\n"},
		// 11. Plain text whose www domain an underscore in its last two parts spoils reads as text,
		// but the backslash the writer escapes that underscore with ends the domain before it,
		// which then reads as a www URL; the dot after `www` is escaped as well, so neither reads one.
		{"heading text with a www domain spoiled by underscores", texts("# a\n", "_www.1.2.3.4__;b"), "# \\_www.1.2.3.4__;b\n"},
		{"paragraph text with a www domain spoiled by a trailing underscore", texts("a\n", "www.a.b_;x"), "www.a.b_;x\n"},
		{"cell text with a www domain spoiled by an underscore before its last dot", cellText(table, "www.a_.b"), "| h |\n| --- |\n| www.a_.b |\n"},
		// 12. A `|` in a cell's code after an odd run of backslashes has no spelling in a cell, where
		// `\\|` ends the cell, so it is written as text after the code: the cell keeps every
		// character, that one no longer code.
		{"code holding a backslash before a pipe in a body cell", cells(table, cellChange{row: 1, inline: "`a\\|b`\n"}), "| h |\n| --- |\n| `a\\`\\|`b` |\n"},
		{"code holding a backslash before a pipe in a header cell", cells(table, cellChange{row: 0, inline: "`a\\|b`\n"}), "| `a\\`\\|`b` |\n| --- |\n| c |\n"},
		{"bold code holding a backslash before a pipe", cells(table, cellChange{row: 1, inline: "**`a\\|b`**\n"}), "| h |\n| --- |\n| **`a\\`\\|`b`** |\n"},
		{"a grep alternation's code", cells(table2, cellChange{row: 1, cell: 1, inline: "`grep -n 'one\\|two' notes.txt`\n"}), "| h1 | h2 |\n| --- | --- |\n| c1 | `grep -n 'one\\`\\|`two' notes.txt` |\n"},
	}
	rendered := make([]string, len(rows))
	for index, row := range rows {
		markdown, err := Render(row.tree)
		if err != nil {
			t.Fatalf("%s: Render: %v", row.name, err)
		}
		rendered[index] = markdown
	}
	readings := engineReadings(t, rendered)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			want := parsed(row.want)
			if back, err := Parse(rendered[index]); err != nil || !back.Equal(want) {
				got, _ := back.JSON()
				t.Errorf("Go reads the rendering %q back as %s (%v), want what %q reads as", rendered[index], got, err, row.want)
			}
			if engine := readings[index]; engine == nil || !engine.Equal(want) {
				got, _ := engine.JSON()
				t.Errorf("the engine reads the rendering %q back as %s, want what %q reads as", rendered[index], got, row.want)
			}
		})
	}
}

// An agent edits a table row by reading its markdown and writing it back, so the markdown a write
// takes must come back from the next read as it went in. Each cell here holds a bare URL next to
// punctuation, the first from a production row, read in a table cell and in a paragraph: Go must
// read it as the browser editor's engine does - GFM leaves trailing punctuation before an end out
// of a URL, so only the URL is linked, a URL after a quote is linked as one after a space, and a
// scheme or `www` reads in any case - and every write must render it as written.
func TestBareURLMarkdownComesBackFromAWriteAsWritten(t *testing.T) {
	t.Parallel()
	type form struct{ name, before, after string }
	forms := []form{{"paragraph", "", "\n"}, {"table cell", "| a | b |\n| --- | --- |\n| x | ", " |\n"}}
	tests := []struct{ name, cell string }{
		{"bare URL before a parenthesis and a quote", `"HTTP 401: Bad credentials (https://api.github.com/graphql)" while`},
		{"bare URLs in quotes and before a bracket", `see "https://x.test/a"; and 'https://x.test/b'! or https://x.test/c]`},
		{"bare URLs with an uppercase scheme and www", `see HTTPS://X.TEST/Y and Www.x.test/z; or (www.a.test) and *www.b.test*`},
	}
	var markdowns []string
	for _, test := range tests {
		for _, f := range forms {
			markdowns = append(markdowns, f.before+test.cell+f.after)
		}
	}
	readings := engineReadings(t, markdowns)
	index := 0
	for _, test := range tests {
		for _, f := range forms {
			markdown, engine := markdowns[index], readings[index]
			index++
			t.Run(test.name+" in a "+f.name, func(t *testing.T) {
				doc, err := Parse(markdown)
				if err != nil {
					t.Fatalf("Parse(%q) = %v", markdown, err)
				}
				if engine == nil || !doc.Equal(engine) {
					got, _ := doc.JSON()
					reading, _ := engine.JSON()
					t.Errorf("Go reads %q as %s, the engine as %s", markdown, got, reading)
				}
				for write := 1; write <= 3; write++ {
					rendered, err := Render(doc)
					if err != nil {
						t.Fatalf("Render, write %d: %v", write, err)
					}
					if rendered != markdown {
						t.Fatalf("write %d renders %q, want %q", write, rendered, markdown)
					}
					if doc, err = Parse(rendered); err != nil {
						t.Fatalf("Parse(%q) = %v", rendered, err)
					}
				}
			})
		}
	}
}

// A www link is written as its bare text wherever the browser editor's engine and Go both read it
// back from that text: after a line's head, whitespace, punctuation or a symbol
// (renderer.wwwMayFollow) - a quote, a code span's fence and inline HTML among them - where its
// text opens no email and the text written after it does not run on into it. It is written as an
// explicit link, which both read back as the tree, after a letter or a digit, where neither reads a
// www URL; where its text opens with an email, which the tokenizer tries first (isBareWWWLink); and
// in a run whose bare writing does not read back as written, because what follows it continues it -
// a letter outside ASCII, a backslash, another www link's label - where the run is written again
// with every www link explicit (runSpelling.angleURLs). Where what follows it is plain text opening
// with an address only the tokenizer reads (`http://localhost`), the run is written again with
// every bare URL explicit and that address's colon escaped, a scheme's URL as an autolink.
func TestAWWWLinkTheBareTextWouldLoseIsWrittenAsALink(t *testing.T) {
	t.Parallel()
	link := func(text string) *Node {
		return &Node{Type: "text", Text: text, Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("http://" + text), Title: Null[string]()}}}}}
	}
	urlLink := func(url string) *Node {
		return &Node{Type: "text", Text: url, Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(url), Title: Null[string]()}}}}}
	}
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	code := func(value string) *Node { return &Node{Type: "text", Text: value, Marks: []Mark{{Type: "inlineCode"}}} }
	html := func(value string) *Node {
		return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
	}
	tests := []struct {
		name   string
		inline []*Node
		want   string
	}{
		{"after a quote and after a space, both bare", []*Node{text(`see "`), link("www.a.test"), text(`" and `), link("Www.b.test"), text(".")},
			"see \"www.a.test\" and Www.b.test.\n"},
		{"after a letter", []*Node{text("ab"), link("www.a.test"), text(" c")},
			"ab[www.a.test](http://www.a.test) c\n"},
		{"text opening with an email", []*Node{text("see "), link("www.x@y.com"), text(" b")},
			"see [www.x@y.com](http://www.x@y.com) b\n"},
		{"after inline HTML, before a letter outside ASCII it runs on into", []*Node{html("<b>"), link("www.a.test"), text("é")},
			"<b>[www.a.test](http://www.a.test)é\n"},
		{"after a code span, before a backslash it runs on into", []*Node{code("c"), link("www.a.test"), text(`\b`)},
			"`c`[www.a.test](http://www.a.test)\\b\n"},
		{"before another www link's label it runs on into", []*Node{link("www.a.test"), link("www.b.test"), text("|x")},
			"[www.a.test](http://www.a.test)[www.b.test](http://www.b.test)|x\n"},
		{"before plain text opening with a URL only the tokenizer reads", []*Node{link("www.a.test"), text("http://localhost x")},
			"[www.a.test](http://www.a.test)http\\://localhost x\n"},
		{"a scheme's URL before plain text opening with a URL only the tokenizer reads", []*Node{urlLink("https://a.test"), text("http://localhost x")},
			"<https://a.test>http\\://localhost x\n"},
	}
	rendered := make([]string, len(tests))
	docs := make([]*Node, len(tests))
	for index, test := range tests {
		docs[index] = &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: test.inline}}}
		markdown, err := Render(docs[index])
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		rendered[index] = markdown
	}
	readings := engineReadings(t, rendered)
	for index, test := range tests {
		if rendered[index] != test.want {
			t.Errorf("%s: Render = %q, want %q", test.name, rendered[index], test.want)
		}
		back, err := Parse(rendered[index])
		if err != nil || !back.Equal(StripAnchorMarks(docs[index])) || readings[index] == nil || !readings[index].Equal(back) {
			got, _ := back.JSON()
			engine, _ := readings[index].JSON()
			t.Errorf("%s: %q reads back in Go as %s (%v), in the engine as %s", test.name, rendered[index], got, err, engine)
		}
	}
}

// Go reads every bare web address as the browser editor's engine reads it: remark-gfm's tokenizer
// where the tokenizer starts an address in the markdown, and its transform over the decoded text
// it leaves - after an escape or a character reference, after any punctuation, a letter outside
// ASCII or a digit, at a line or a table cell opening with punctuation. Each row is markdown both
// must read alike, the rows where the two engine readers end an address differently among them;
// a row marked writtenAsIs is also written back exactly as it is, with no backslash before a
// scheme's colon. The plain texts a person types in the browser editor, which has no autolink
// input rule, are written and read back alike by both too.
func TestURLReadingsAgreeWithTheEngine(t *testing.T) {
	t.Parallel()
	tests := []struct {
		markdown    string
		writtenAsIs bool
	}{
		{"see www\\.x.test b\n", false},
		{"see HTTP\\://x.test b\n", false},
		{"see http\\://x.test b\n", false},
		{"x;https://x.test b\n", true},
		{"x#https://x.test b\n", false},
		{"x&https://x.test b\n", false},
		{"\\*https://x.test b\n", false},
		{"\\(www.x.test b\n", false},
		{"\"www.a.test/?u=https://b.test\"\n", false},
		{"\"https://x.test\" b\n", false},
		{"see \"https://x.test\" and 'https://y.test'.\n", true},
		{"see www.x.test b\n", true},
		{"see HTTP://x.test b\n", true},
		// The tokenizer and the transform end these addresses differently.
		{"x;https://x.test/a_ b\n", false},
		{"x;https://x.test/a<b c\n", false},
		{"x;https://a.test/*b* c\n", false},
		{"see http\\://x.test/a_ b\n", false},
		{"see http\\://x.test/a<b c\n", false},
		// Each position the engine starts an address at.
		{"éhttps://x.test b\n", false},
		{"x—https://x.test b\n", false},
		{"x;www.x.test b\n", false},
		{"x]https://x.test b\n", false},
		{"x|https://x.test b\n", false},
		{"x!https://x.test b\n", false},
		{"&amp;https://x.test b\n", false},
		{"x\"https://x.test\" b\n", false},
		{"[https://x.test b\n", false},
		{"x1https://x.test b\n", false},
		{"| a | b |\n| --- | --- |\n| x | \"https://x.test\" b |\n", false},
		{"`c`;https://x.test b\n", false},
		{"foo;\nhttps://x.test b\n", false},
		// INFRA-172's wider comparison.
		{"See <http://e.test/a\\\\b now.\n", false},
		{"www.e.test*b*\n", false},
		{"`www.e.test_\n", false},
		// A www address inside a link label that never forms a link (INFRA-534's corpus).
		{"y [.a www.a.com/x]\\(u) z\n", false},
		// An explicit link's destination, its escapes and character references decoded.
		{"[a](<x\\>y\\\\>) [b](x\\_y) [c](<\\<z>) d\n", false},
		{"[x](https://x.test/one&amp;amp;two) [y](u&copy;v) [z](u\\&amp;v)\n", false},
		// A www address in a link label that does not close where the label first seems to.
		{"[[www.a.com/~x[\\![ *.](u)\n", false},
		{"[_~www.a.com/~x\\![**www.a.com/~x](u)\n", false},
		// A name that is a character reference only with its `;` (`&copy`, `&amp`) is text to the
		// engine, inside an address the transform reads as anywhere else (INFRA-531 testing).
		{"see http\\://x.test/?a=1&copy=2 b\n", false},
		{"x;www.x.test/?a=1&amp=2 b\n", false},
	}
	plain := func(text string) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: text}}}}}
	}
	typed := []string{"see www.x.test b", "see HTTP://x.test b", "see http://x.test b"}
	markdowns := make([]string, 0, len(tests)+len(typed))
	for _, test := range tests {
		markdowns = append(markdowns, test.markdown)
	}
	for _, text := range typed {
		markdown, err := Render(plain(text))
		if err != nil {
			t.Fatal(err)
		}
		markdowns = append(markdowns, markdown)
	}
	readings := engineReadings(t, markdowns)
	for index, markdown := range markdowns {
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatalf("Parse(%q) = %v", markdown, err)
		}
		if readings[index] == nil || !doc.Equal(readings[index]) {
			t.Errorf("%q: Go reads %s, the engine %s", markdown, readingSummary(doc), readingSummary(readings[index]))
		}
		if index < len(tests) && tests[index].writtenAsIs {
			if rendered, err := Render(doc); err != nil || rendered != markdown {
				t.Errorf("%q is written back as %q (%v), want it as it is", markdown, rendered, err)
			}
		}
	}
}

// A link Go reads from a bare address at a position the engine starts one is written back as Go
// read it and the engine reads that writing alike, so a document holding it is stored rather than
// refused (INFRA-531 testing): an address holding `>` after a closing parenthesis, one ending in a
// backslash before an escaped character, and one between a text `<` and a later `>`. A text `<`
// a task item's text opens with is escaped only where the engine opens an HTML block at it, and
// those rows are also written back exactly as they are.
func TestALinkReadFromABareAddressAfterPunctuationIsWrittenBack(t *testing.T) {
	t.Parallel()
	markdowns := []string{
		"x;https://x.test/(a)> b\n",
		"\\(http://x.test/a>b\\_\n",
		// A text `<` whose `>` comes after an address in a later text node is escaped, so the two
		// never form one autolink around the address's link.
		"&lt;mailto:x;a@b.cc>\n",
		"&lt;javascript:alert(1);'a@b.cc'>\n",
		"&lt;javascript:void(0);www.a.b>\n",
		"&lt;javascript:void(a@b.cc)>\n",
		// So is one whose later markdown closes it into inline raw HTML: an open tag, a comment
		// or a processing instruction around an address's link.
		"Set \\<input value=me@x.cc> in the form.\n",
		"Use \\<a href=https://x.cc/> here.\n",
		"x &lt;!-- see x;https://a.bc/ --> y\n",
		"x &lt;?php x;a@b.cc ?> y\n",
		"x &lt;!-- a@b.cc --> y\n",
		// So is one that only CommonMark and the engine close into raw HTML, not goldmark: a
		// declaration after a lowercase letter, and a tag whose unquoted value holds a control
		// character.
		"Set \\<!doctype x;a@b.cc> now\n",
		"Set \\<!x;a@b.cc> now\n",
		"\\<!x;a@b.cc>\n",
		"\\<a b=\x01;a@b.cc>\n",
		// At a block's first character the engine also opens an HTML block (micromark's html-flow),
		// whose start conditions accept more than inline raw HTML: a complete tag alone on its line
		// whose unquoted value ends at `=` and reads another one, and a declaration, a comment, a
		// processing instruction, a CDATA section, a raw or a block tag name with no closer at all.
		"\\<span title=a=b;a@b.cc>\n",
		"\\<a href=x?a=1&b=me@x.cc>\n",
		"\\<a b=x=*y*>\n",
		"\\<script x;a@b.cc\n",
		"\\<!-- x;a@b.cc\n",
		"\\<?x x;a@b.cc\n",
		"\\<!x x;a@b.cc\n",
		"\\<![CDATA[ x;a@b.cc\n",
		"\\<div x;a@b.cc\n",
		"> \\<span title=a=b;a@b.cc>\n",
		"- \\<span title=a=b;a@b.cc>\n",
	}
	asIs := []string{
		// A continuation line of a task item, and a later paragraph of one, start a block, where
		// the engine opens an HTML block as at any other.
		"- [ ] a\\\n  \\<!-- todo later\n",
		"- [ ] a\n\n  \\<div class=x\n",
		// Text written right after a task item's checkbox is read inside the item's paragraph,
		// where no HTML block opens: its `<` is written as it is.
		"- [ ] <!-- todo later\n",
		"- [ ] <div class=x\n",
		"- [x] <!doctype html\n",
		"1. [ ] <script x\n",
		"> - [ ] </div\n",
	}
	markdowns = append(markdowns, asIs...)
	docs := make([]*Node, len(markdowns))
	rendered := make([]string, len(markdowns))
	for index, markdown := range markdowns {
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatalf("Parse(%q) = %v", markdown, err)
		}
		docs[index] = doc
		if rendered[index], err = Render(doc); err != nil {
			t.Fatalf("Render(Parse(%q)) = %v", markdown, err)
		}
	}
	readings := engineReadings(t, rendered)
	for index, markdown := range markdowns {
		back, err := Parse(rendered[index])
		if err != nil || !back.Equal(docs[index]) || readings[index] == nil || !readings[index].Equal(back) {
			t.Errorf("%q reads in Go as %s, is written as %q, which reads back in Go as %s (%v) and in the engine as %s",
				markdown, readingSummary(docs[index]), rendered[index], readingSummary(back), err, readingSummary(readings[index]))
		}
		if index >= len(markdowns)-len(asIs) && rendered[index] != markdown {
			t.Errorf("%q is written back as %q, want it as it is", markdown, rendered[index])
		}
	}
}

// referenceRows are escapes and character references at the edges of what CommonMark decodes: an
// escaped `&` and an escaped backslash before a reference, a reference missing its `;`, the most
// digits a numeric one takes and one past them, code points the parser replaces (NUL, controls,
// surrogates, noncharacters, past U+10FFFF) beside their neighbours it keeps, a line feed in each
// spelling, named ones HTML decodes without a `;` (`&notit;`), in other cases or not at all, ones
// Go's HTML table lacks (`&nGt;`, `&nLt;`), and empty ones.
var referenceRows = []string{
	`Plain \&amp; end.`, `x\&#65; y`, `AT&T &copy 2024`, `x &amp y`, `x &#38 y`, `&#00000065;`,
	`&#x0000041;`, `&#128;`, `&#127;`, `&#xFFFF;`, `&notit;`, `\\&amp;`, `&#0000065;`, `&#x10FFFF;`,
	`&#x;`, `&#;`, `&;`, `&#1;`, `&#13;`, `&#159;`, `&#160;`, `&#xFDD0;`, `&#x1FFFE;`, `&semi;`,
	`&Abreve;`, `&AMP;`, `&Amp;`, `&ngE;`, `&foo;`, `&#0;`, `&#xD800;`, `&#x110000;`, `&#9;`,
	`&#10;`, `&#xA;`, `&NewLine;`, `a&#10;b`, `&nGt;`, `&nLt;`,
}

// parseAsTheEngine reads each markdown with Parse and with the engine (engineReadings) and reports
// each that Parse fails on, with the engine's tree, or reads otherwise, with both trees. It returns
// Go's trees, nil where Go's reading failed or parted from the engine's.
func parseAsTheEngine(t *testing.T, markdowns []string) []*Node {
	t.Helper()
	readings := engineReadings(t, markdowns)
	trees := make([]*Node, len(markdowns))
	for index, markdown := range markdowns {
		doc, err := Parse(markdown)
		if err != nil {
			engine, _ := readings[index].JSON()
			t.Errorf("Parse(%q) = %v; the engine reads %s", markdown, err, engine)
			continue
		}
		if readings[index] == nil || !doc.Equal(readings[index]) {
			got, _ := doc.JSON()
			engine, _ := readings[index].JSON()
			t.Errorf("%q:\nGo reads %s\nthe engine reads %s", markdown, got, engine)
			continue
		}
		trees[index] = doc
	}
	return trees
}

// rendersBackInBothParsers renders each tree and reads each rendering back with Parse and with the
// engine (engineReadings), and reports, under the tree's name, each that does not read back as the
// tree in either, with the rendering and both trees.
func rendersBackInBothParsers(t *testing.T, names []string, trees []*Node) {
	t.Helper()
	rendered := renderings(t, names, trees)
	readsBackInBothParsers(t, "the rendering", names, rendered, engineReadings(t, rendered), trees)
}

// renderings is each tree's Render, failing the test, under the tree's name, where one fails.
func renderings(t *testing.T, names []string, trees []*Node) []string {
	t.Helper()
	rendered := make([]string, len(trees))
	for index, doc := range trees {
		markdown, err := Render(doc)
		if err != nil {
			t.Fatalf("%s: Render: %v", names[index], err)
		}
		rendered[index] = markdown
	}
	return rendered
}

// readsBackInBothParsers reads each writing of a tree back with Parse, and takes the engine's
// readings of them (engineReadings), and reports, under the tree's name, each that does not read
// back as the tree in either, with the writing, named by what, and both trees.
func readsBackInBothParsers(t *testing.T, what string, names, writings []string, readings, trees []*Node) {
	t.Helper()
	for index, doc := range trees {
		if back, err := Parse(writings[index]); err != nil || !back.Equal(doc) {
			got, _ := back.JSON()
			want, _ := doc.JSON()
			t.Errorf("%s: Go reads %s %q back as %s (%v), want %s", names[index], what, writings[index], got, err, want)
		}
		if engine := readings[index]; engine == nil || !engine.Equal(doc) {
			got, _ := engine.JSON()
			want, _ := doc.JSON()
			t.Errorf("%s: the engine reads %s %q back as %s, want %s", names[index], what, writings[index], got, want)
		}
	}
}

// An agent reads a document as Go reads its markdown, and the user sees it as the browser editor's
// engine reads it, so where Go decodes an escape or a character reference otherwise the agent
// quotes and writes back text the user never wrote: Go read `Plain \&amp; end.` as `Plain & end.`
// where the editor shows `Plain &amp; end.`. Each row is read at every place markdown decodes one
// - paragraph text, a link's and an image's title, an image's address and alt text, a footnote
// label and a table cell - and Go must read it as the engine does.
func TestEveryEscapeAndReferenceReadsAsTheEngineReadsIt(t *testing.T) {
	t.Parallel()
	sites := []struct {
		name  string
		place func(row string) (string, bool)
	}{
		{"paragraph", func(row string) (string, bool) { return row + "\n", true }},
		{"link title", func(row string) (string, bool) { return `[a](u "` + row + "\")\n", true }},
		{"image title", func(row string) (string, bool) { return `![a](u "` + row + "\")\n", true }},
		{"image address", func(row string) (string, bool) {
			if strings.Contains(row, " ") {
				return "![a](<u " + row + " v>)\n", true
			}
			return "![a](u" + row + "v)\n", true
		}},
		{"image alt", func(row string) (string, bool) { return "![" + row + "](u)\n", true }},
		// A footnote label ends at a space or a `]`, so a row holding one makes no footnote.
		{"footnote label", func(row string) (string, bool) {
			return "x[^" + row + "]\n\n[^" + row + "]: d\n", !strings.ContainsAny(row, " ]")
		}},
		{"table cell", func(row string) (string, bool) { return "| h |\n| - |\n| " + row + " |\n", true }},
	}
	var markdowns []string
	for _, row := range referenceRows {
		for _, site := range sites {
			if markdown, ok := site.place(row); ok {
				markdowns = append(markdowns, markdown)
			}
		}
	}
	trees := parseAsTheEngine(t, markdowns)
	const plain = "Plain \\&amp; end.\n"
	index := slices.Index(markdowns, plain)
	if index < 0 {
		t.Fatalf("no row places the paragraph %q", plain)
	}
	if doc := trees[index]; doc != nil {
		if text := doc.Children[0].Children; len(text) != 1 || text[0].Text != "Plain &amp; end." {
			t.Errorf("Go reads %q as %s, want the text %q", plain, inlineSummary(doc.Children[0]), "Plain &amp; end.")
		}
	}
	t.Logf("%d rows at %d sites: %d markdowns", len(referenceRows), len(sites), len(markdowns))
}

// The browser editor's import reads every line feed in text as a space, a decoded `&#10;` as much
// as a soft break, but keeps one in code and in an image's alt text, which it reads as written.
// Go read `a&#10;b` as `a\nb` where the editor shows `a b`, and took a decoded line feed, or two
// decoded spaces, before a break for the line's own ending. Each row places a reference to a line
// feed beside a break, at a paragraph's end, in marked, linked, heading and table text, in code and
// in an alt text, and Go must read it as the engine does.
func TestALineFeedAReferenceNamesReadsAsTheEngineReadsIt(t *testing.T) {
	t.Parallel()
	markdowns := []string{
		"a&#10;b\n",
		"a&#10;\nb\n",
		"a&#10;  \nb\n",
		"a&#10;\\\nb\n",
		"a&#10;&#32;&#32;\\\nb\n",
		"a&#32;&#32;\\\nb\n",
		"a&#10;\n",
		"*a&#10;b*\n",
		"*a&#10;*\nb\n",
		"[a&#10;b](u)\n",
		"# a&#10;b\n",
		"| h |\n| - |\n| a&#10;b |\n",
		"`a&#10;b`\n",
		"![a&#10;b](u)\n",
		"![a&#10;\nb](u)\n",
		"a&#xA;b &NewLine;c\n",
	}
	parseAsTheEngine(t, markdowns)
}

// The rows above are the cases someone thought of; a reading that parts from the engine's on a
// sequence nobody listed shows the same wrong text to an agent. Each generated paragraph strings
// together backslashes, `&`, `&#`, `&#x`, `;`, digits, entity names the engine knows, ones it does
// not and ones HTML decodes without their `;`, and words and punctuation that open no link and no
// block, and Go must read it as the engine does. The seeds are fixed, so a failure reproduces.
func TestGeneratedEscapesAndReferencesReadAsTheEngineReadsThem(t *testing.T) {
	t.Parallel()
	words := []string{"a", "x", "Plain", "end", "AT", "T", "2024", " ", " "}
	pieces := [][]string{
		{`\`, `\\`, "&", "&#", "&#x", "&#X", ";"},
		{`\`, "&", "&#", "&#x", ";", ";"},
		{"0", "1", "6", "9", "00000", "65", "128", "1114111"},
		{"a", "f", "A", "F", "41", "FFFF", "10FFFF", "D800", "110000"},
		{"amp", "copy", "not", "Abreve", "semi", "AMP", "ngE", "foo", "ampx", "notit", "copyx"},
		words,
		{",", ".", "!", "?", "'", `"`, "(", ")", "/", "-", "+", "%"},
	}
	random := rand.New(rand.NewPCG(20261027, 536))
	markdowns := make([]string, 2000)
	for index := range markdowns {
		var paragraph strings.Builder
		// A paragraph opens on a word, so no list, heading or other block opens on its first line.
		paragraph.WriteString(words[random.IntN(4)])
		for range 2 + random.IntN(18) {
			group := pieces[random.IntN(len(pieces))]
			paragraph.WriteString(group[random.IntN(len(group))])
		}
		paragraph.WriteString("\n")
		markdowns[index] = paragraph.String()
	}
	parseAsTheEngine(t, markdowns)
	t.Logf("%d generated paragraphs", len(markdowns))
}

// Go decodes a named reference from HTML's table and the engine from the `character-entities`
// package, so a name one knows and the other does not would read in the agent's copy as written
// and in the editor as its character. gen/engine.ts's entityNames supplies the names through
// testdata/engine-answers.json. Go must read each name in its own paragraph as the engine does.
func TestEveryNameTheEngineKnowsReadsAsTheEngineReadsIt(t *testing.T) {
	t.Parallel()
	names := engineEntityNames(t)
	if len(names) <= 2000 {
		t.Fatalf("engine answers list %d names, want the more than 2,000 of character-entities", len(names))
	}
	markdowns := make([]string, len(names))
	for index, name := range names {
		markdowns[index] = "&" + name + ";\n"
	}
	for index, doc := range parseAsTheEngine(t, markdowns) {
		if doc == nil {
			continue
		}
		markdown := markdowns[index]
		if text := doc.Children[0].Children; len(text) == 1 && text[0].Text == strings.TrimSuffix(markdown, "\n") {
			t.Errorf("%q reads as written in both, where the engine knows the name", markdown)
		}
	}
	t.Logf("%d names", len(names))
}

// A value holding `&` or a backslash must be written so that it reads back as itself: a title or
// an image's address written as it stands would read back decoded, `&amp;` as `&`, in the editor
// and in Go alike, and each write would decode it again. Each value is held in paragraph text, a
// link's and an image's title, an image's address and alt text and a footnote label, outside a
// table and in a cell; its rendering must read back as the tree in both parsers. Markdown whose
// title and address hold an escaped reference must likewise render to markdown that reads back as
// its own reading.
func TestReferencesInEveryValueRenderAndReadBackInBothParsers(t *testing.T) {
	t.Parallel()
	values := []string{"&amp;", "&copy x", "&#38 y", "&#128;", `a\&amp;b`, "&#00000065;", "&foo;"}
	parsed := func(markdown string) *Node {
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatalf("Parse(%q): %v", markdown, err)
		}
		return doc
	}
	// inline is the paragraph holding a template's content: its table's body cell's, or its first.
	inline := func(doc *Node) *Node {
		if cell := firstNodeOfType(doc, "table_row"); cell != nil {
			return cell.Children[0].Children[0]
		}
		return doc.Children[0]
	}
	holders := []struct {
		name, content, after string
		set                  func(doc *Node, value string)
	}{
		{"paragraph text", "a", "", func(doc *Node, value string) { inline(doc).Children[0].Text = value }},
		{"link title", `[a](u "t")`, "", func(doc *Node, value string) {
			mark := &inline(doc).Children[0].Marks[0]
			core := attrsOf[LinkAttrs](mark.Attrs.Core)
			core.Title = Some(value)
			mark.Attrs.Core = core
		}},
		{"image title", `![a](u "t")`, "", func(doc *Node, value string) {
			node := inline(doc).Children[0]
			core := attrsOf[ImageAttrs](node.Attrs.Core)
			core.Title = Some(value)
			node.Attrs.Core = core
		}},
		{"image address", "![a](u)", "", func(doc *Node, value string) {
			node := inline(doc).Children[0]
			core := attrsOf[ImageAttrs](node.Attrs.Core)
			core.Src = Some(value)
			node.Attrs.Core = core
		}},
		{"image alt", "![a](u)", "", func(doc *Node, value string) {
			node := inline(doc).Children[0]
			core := attrsOf[ImageAttrs](node.Attrs.Core)
			core.Alt = Some(value)
			node.Attrs.Core = core
		}},
		{"footnote label", "x[^l]", "\n[^l]: d\n", func(doc *Node, value string) {
			firstNodeOfType(inline(doc), "footnote_reference").Attrs.Core = FootnoteAttrs{Label: Some(value)}
			doc.Children[len(doc.Children)-1].Attrs.Core = FootnoteAttrs{Label: Some(value)}
		}},
	}
	var names []string
	var trees []*Node
	for _, holder := range holders {
		for _, value := range values {
			// A footnote label ends at a space, so markdown has no label holding one.
			if holder.name == "footnote label" && strings.Contains(value, " ") {
				continue
			}
			for _, form := range []struct{ name, before, after string }{{"", "", "\n"}, {" in a table cell", "| h |\n| --- |\n| ", " |\n"}} {
				doc := parsed(form.before + holder.content + form.after + holder.after)
				holder.set(doc, value)
				names = append(names, holder.name+form.name+" holding "+value)
				trees = append(trees, doc)
			}
		}
	}
	addressWithASpace := parsed("![a](u)\n")
	image := addressWithASpace.Children[0].Children[0]
	core := attrsOf[ImageAttrs](image.Attrs.Core)
	core.Src = Some("u &amp; v")
	image.Attrs.Core = core
	names = append(names, "image address holding a space and &amp;")
	trees = append(trees, addressWithASpace)
	for _, markdown := range []string{"[a](u \"\\&amp;\")\n", "![a](u\\&amp;v)\n"} {
		names = append(names, "the reading of "+markdown)
		trees = append(trees, parsed(markdown))
	}
	rendersBackInBothParsers(t, names, trees)
	t.Logf("%d trees rendered and read back", len(trees))
}

// A stored document whose markdown already reads back as its tree must render to the same bytes,
// so a write that changes nothing changes no byte: a name the engine does not know in a title and
// an address, an `&` opening no reference in a title, and text whose `&amp;` spells `&amp;` keep
// their spelling.
func TestReferenceSpellingsThatReadBackRenderUnchanged(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{"[a](u \"&foo;\")\n", "![a](u&foo;)\n", "[a](u \"AT&T\")\n", "Plain &amp;amp; end.\n"} {
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatalf("Parse(%q): %v", markdown, err)
		}
		if rendered, err := Render(doc); err != nil || rendered != markdown {
			t.Errorf("Render(Parse(%q)) = %q (%v), want it unchanged", markdown, rendered, err)
		}
	}
}

// An image's address that ends in a backslash is written with that backslash doubled, so it does
// not escape the `)` or `>` that closes the address. Each markdown holds such an address, outside a
// table and in a cell, in the plain and the angle form; Go must read it as the engine does, a write
// of it must be accepted, and its rendering must read back as its reading in both parsers.
func TestAnImageAddressEndingInABackslashRendersAndReadsBack(t *testing.T) {
	t.Parallel()
	markdowns := []string{
		"![a](u\\\\)\n",
		"![a](u\\\\\\\\)\n",
		"![a](u\\\\ \"t\")\n",
		"![a](<u v\\\\>)\n",
		"| h |\n| --- |\n| ![a](u\\\\) |\n",
		"| h |\n| --- |\n| ![a](<u v\\\\>) |\n",
	}
	trees := parseAsTheEngine(t, markdowns)
	var names []string
	var read []*Node
	for index, doc := range trees {
		if doc == nil {
			continue
		}
		if err := RefuseMisreadDocument(doc); err != nil {
			t.Errorf("a write of %q is refused: %v", markdowns[index], err)
		}
		names = append(names, "the reading of "+markdowns[index])
		read = append(read, doc)
	}
	rendersBackInBothParsers(t, names, read)
}

// inlineUnicodeBoundariesPath is the inventory the Proof editor's tests share
// (packages/proof-editor/tests/inline-unicode-boundaries.test.ts).
const inlineUnicodeBoundariesPath = "../../../../proof-editor/tests/fixtures/inline-unicode-boundaries.json"

// inlineWriterTreesPath is the paragraphs the Proof editor's tests share as the trees the editor
// holds, each with the reading both readers must give back
// (packages/proof-editor/tests/inline-unicode-boundaries.test.ts).
const inlineWriterTreesPath = "../../../../proof-editor/tests/fixtures/inline-writer-trees.json"

// inlineTouchingEdgesPath is the paragraphs of touching and nested marks the Proof editor's tests
// share as the trees the editor holds, each with the reading its browser writers give back
// (packages/proof-editor/tests/inline-unicode-boundaries.test.ts).
const inlineTouchingEdgesPath = "../../../../proof-editor/tests/fixtures/inline-touching-edges.json"

// A word under strong, emphasis or strikethrough that starts or ends with Unicode whitespace other
// than a space - a tab (U+0009), U+00A0, U+3000 or U+FEFF - puts its delimiter run beside that
// whitespace, where CommonMark's flanking rules open or close no run: written as it is, the run
// reads back as literal delimiters and the mark is lost. Each fixture of the shared inventory is
// one paragraph of plain text, a marked text and plain text, whose marked text holds such a
// character at its start, its end or both, or is that character alone, in one of four contexts:
// beside letters, at the paragraph's edges, right after a hard break, or beside a symbol outside
// the Basic Multilingual Plane (U+1F600). Its text counts the hard break as one line feed. Its
// seed, every character written as a numeric character reference and the hard break as a
// backslash before a line feed, must first read in Go and in the engine as the fixture's tree, so
// the inventory is one both readers can hold. Then each of this repository's three writers - Go's
// Render, the live Proof editor (the engine's `serialize` answer) and its headless writer
// (`serialize-headless`) - must write the tree as Markdown both read back as it: the same text,
// every whitespace character in place and inside the mark.
func TestRenderInlineUnicodeBoundaryFixtures(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(inlineUnicodeBoundariesPath)
	if err != nil {
		t.Fatalf("read the inventory: %v", err)
	}
	var inventory struct {
		Fixtures []struct {
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
			Seed  string          `json:"seed"`
		} `json:"fixtures"`
	}
	if err := json.Unmarshal(raw, &inventory); err != nil {
		t.Fatalf("decode the inventory: %v", err)
	}
	names := make([]string, len(inventory.Fixtures))
	seeds := make([]string, len(inventory.Fixtures))
	trees := make([]*Node, len(inventory.Fixtures))
	for index, fixture := range inventory.Fixtures {
		doc, err := FromJSON(fixture.Input)
		if err != nil {
			t.Fatalf("%s: the input tree: %v", fixture.Name, err)
		}
		names[index], seeds[index], trees[index] = fixture.Name, fixture.Seed, doc
	}
	everyWriterReadsBack(t, names, seeds, trees)
}

// everyWriterReadsBack reads each source, the markdown its tree was read from, with Parse and with
// the engine, and stops where one does not read as its tree (readsBackInBothParsers). Then it writes
// each tree with each of this repository's three writers - Go's Render, the live Proof editor (the
// engine's `serialize` answer) and its headless writer (`serialize-headless`) - and reads each
// writing back with Parse and with the engine. The engine's readings come in one batch, the
// sources' first, so one round of gen/engine-answers.sh asks them all.
func everyWriterReadsBack(t *testing.T, names, sources []string, trees []*Node) {
	t.Helper()
	docs := make([]string, len(trees))
	for index, doc := range trees {
		encoded, err := doc.JSON()
		if err != nil {
			t.Fatalf("%s: the tree's JSON: %v", names[index], err)
		}
		docs[index] = string(encoded)
	}
	live, headless := liveProofWritings(t, docs), headlessProofWritings(t, docs)
	writers := []struct {
		what     string
		writings []string
	}{
		{"the rendering", renderings(t, names, trees)},
		{"the live Proof editor's writing", live},
		{"the headless Proof writer's writing", headless},
	}
	asked := slices.Clone(sources)
	for _, writer := range writers {
		asked = append(asked, writer.writings...)
	}
	readings := engineReadings(t, asked)
	readsBackInBothParsers(t, "the source", names, sources, readings[:len(trees)], trees)
	if t.Failed() {
		t.Fatal("a source does not read as its tree, so no writer is held to it")
	}
	for index, writer := range writers {
		from := (index + 1) * len(trees)
		readsBackInBothParsers(t, writer.what, names, writer.writings, readings[from:from+len(trees)], trees)
	}
}

// CommonMark's flanking rules read a symbol outside the Basic Multilingual Plane, such as U+1F600
// or U+1D11E, as punctuation, so Go reads a delimiter run between such a symbol and a letter as
// literal delimiters, where the browser editor's engine reads the mark: a run written as it is
// there loses its mark for one reader. Each row is one paragraph whose strong, emphasis or
// strikethrough run has such a symbol at an edge beside a letter: plain `see a`, the mark over the
// symbol and `Zed`, plain ` here`; or plain `see `, the mark over `Zed` and the symbol, plain
// `a here`. Its seed, the paragraph of the corpus entry astral-symbol-run-edges in the row's place,
// every character of the plain and marked text written as a numeric character reference and each
// delimiter as it is, must first read in Go and in the engine as the row's tree. Then each of this
// repository's three writers must write the tree as Markdown both read back as it
// (everyWriterReadsBack).
func TestRenderAstralSymbolRunEdges(t *testing.T) {
	t.Parallel()
	marks := []struct {
		name string
		mark treeMark
	}{
		{"strong", treeMark{Type: "strong", Marker: "*"}},
		{"emphasis", treeMark{Type: "emphasis", Marker: "*"}},
		{"strikethrough", treeMark{Type: "strike_through"}},
	}
	var names []string
	var trees []*Node
	for _, mark := range marks {
		for _, symbol := range []rune{0x1F600, 0x1D11E} {
			edges := []struct{ name, before, marked, after string }{
				{"leading", "see a", string(symbol) + "Zed", " here"},
				{"trailing", "see ", "Zed" + string(symbol), "a here"},
			}
			for _, edge := range edges {
				name := fmt.Sprintf("%s U+%X %s", mark.name, symbol, edge.name)
				runs := []treeRun{{Text: edge.before}, {Text: edge.marked, Marks: []treeMark{mark.mark}}, {Text: edge.after}}
				names, trees = append(names, name), append(trees, runsParagraph(t, name, runs, ""))
			}
		}
	}
	everyWriterReadsBack(t, names, corpusSeeds(t, "astral-symbol-run-edges", len(trees)), trees)
}

// corpusSeeds is the paragraphs of the corpus entry name, a seed for each of rows rows in order,
// failing the test where the entry holds another number of paragraphs.
func corpusSeeds(t *testing.T, name string, rows int) []string {
	t.Helper()
	corpus, err := os.ReadFile("testdata/corpus/" + name + ".md")
	if err != nil {
		t.Fatal(err)
	}
	seeds := strings.Split(strings.TrimSuffix(string(corpus), "\n"), "\n\n")
	if len(seeds) != rows {
		t.Fatalf("the corpus entry %s holds %d paragraphs, want one for each of the %d rows", name, len(seeds), rows)
	}
	return seeds
}

// treeRun is a run of a paragraph as the editor holds it, as the shared trees
// (inlineWriterTreesPath) write it: its text and the marks over it.
type treeRun struct {
	Text  string     `json:"text"`
	Marks []treeMark `json:"marks"`
}

// treeMark is a mark of a treeRun: its schema type, the marker a strong or emphasis mark is held
// with, `*` or `_`, and the address a link mark points to.
type treeMark struct {
	Type   string `json:"type"`
	Marker string `json:"marker"`
	Href   string `json:"href"`
}

// treeRow is a row of the shared trees: its name, the block its paragraph stands in
// (paragraphBlocks), the paragraph's runs and its declared reading. readsBack, where present,
// differs only by lost marks whose delimiter run stands right beside U+000B or U+0085.
type treeRow struct {
	Name      string            `json:"name"`
	Block     string            `json:"block"`
	Runs      []treeRun         `json:"runs"`
	Reading   *paragraphReading `json:"reading"`
	ReadsBack *paragraphReading `json:"readsBack"`
}

// paragraphBlocks is the blocks, outermost first, that a paragraph of the shared trees stands in,
// by the block its row names: none, a bullet list's one list item (`list_item`) or a quote
// (`blockquote`).
var paragraphBlocks = map[string][]string{"": nil, "list_item": {"bullet_list", "list_item"}, "blockquote": {"blockquote"}}

// runsParagraph is a document of one paragraph whose text nodes are runs, in order, standing in
// the blocks block names (paragraphBlocks), as the shared trees mark such a row.
func runsParagraph(t *testing.T, name string, runs []treeRun, block string) *Node {
	t.Helper()
	content := make([]*jsonNode, len(runs))
	for index, run := range runs {
		content[index] = &jsonNode{Type: "text", Text: run.Text}
		for _, mark := range run.Marks {
			encoded := jsonMark{Type: mark.Type}
			switch {
			case mark.Marker != "":
				encoded.Attrs = map[string]any{"marker": mark.Marker}
			case mark.Href != "":
				encoded.Attrs = map[string]any{"href": mark.Href, "title": nil}
			}
			content[index].Marks = append(content[index].Marks, encoded)
		}
	}
	blocks, known := paragraphBlocks[block]
	if !known {
		t.Fatalf("%s: the block %q is not one a paragraph of the shared trees stands in", name, block)
	}
	top := &jsonNode{Type: "paragraph", Content: content}
	for index := len(blocks) - 1; index >= 0; index-- {
		top = &jsonNode{Type: blocks[index], Content: []*jsonNode{top}}
	}
	encoded, err := json.Marshal(&jsonNode{Type: "doc", Content: []*jsonNode{top}})
	if err != nil {
		t.Fatalf("%s: the input tree's JSON: %v", name, err)
	}
	doc, err := FromJSON(encoded)
	if err != nil {
		t.Fatalf("%s: the input tree: %v", name, err)
	}
	return doc
}

// Two strong, emphasis or strikethrough marks that touch, or one nested in the other at an edge,
// write their delimiter runs side by side, and the readers read two runs of `*` that touch as one,
// which must close the first mark and open the second: by the flanking rules it does both only
// between two letters or two punctuation characters, and goldmark takes a symbol outside the Basic
// Multilingual Plane, such as U+1F600, for punctuation where the browser editor's engine takes it
// for a letter. Each row of the shared trees (inlineTouchingEdgesPath) is a paragraph built as the
// tree the editor holds, standing in a bullet list's one list item or in a quote where the row says
// so: two marks of different kinds from strong and emphasis held with `*` or `_` and
// strikethrough, touching in either order or one nested in the other, with an edge character
// (none, `!`, U+00A0, a tab, U+1F600 or U+3000) at a mark's edge; a mark whose only text is `*`,
// `_`, `~`, `**`, a backslash or a backtick, touching another mark, alone between letters, or a
// list item's only text; strong and emphasis marks that differ only in the marker they hold, one
// of them over a tab or a space as well as words, which the writer writes alike; chains of three
// and four touching marks; a literal backslash before a letter at a junction or right before a
// run; a symbol outside the BMP alone between two marks; a mark nested in another at a junction,
// its only character beside the joined run; a byte-order mark at a junction; or `chain5 430`,
// whose first strong closes after a literal tilde before U+0085, past an emphasis the rule drops,
// before another strong. Its rendering must read back, with Parse and in the engine, as the tree's
// own reading: its text, and each mark's type over its exact range (paragraphReadingOf), so a
// marker the tree holds may read back as `*`. Go keeps a space at a mark's edge inside the mark,
// where Milkdown's writer moves it out, so Go is held to the tree's own reading, not to the row's
// `reading`, which is the browser writers' and holds such a space outside its mark in some rows.
// `readsBack`, where present, holds every writer to the same reading with only marks whose
// delimiter run stands right beside U+000B or U+0085 lost.
func TestRenderTouchingEdges(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(inlineTouchingEdgesPath)
	if err != nil {
		t.Fatalf("read the trees: %v", err)
	}
	var rows []treeRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("decode the trees: %v", err)
	}
	names := make([]string, len(rows))
	blocks := make([]string, len(rows))
	trees := make([]*Node, len(rows))
	wants := make([]paragraphReading, len(rows))
	for index, row := range rows {
		names[index], blocks[index], trees[index] = row.Name, row.Block, runsParagraph(t, row.Name, row.Runs, row.Block)
		wants[index], _ = paragraphReadingOf(trees[index], row.Block)
		if row.ReadsBack != nil {
			if row.Reading == nil || !wants[index].equal(*row.Reading) {
				t.Fatalf("%s: readsBack is set, but the row's reading is not its tree's %s", row.Name, wants[index])
			}
			wants[index] = *row.ReadsBack
		}
	}
	rendersBackAsReadings(t, names, blocks, trees, wants)
}

// No reference both readers decode stands for U+000B or U+0085, so the writer writes each as it
// is: goldmark takes both for whitespace, and the browser editor's engine U+000B for whitespace and
// U+0085 for a letter. A delimiter run opens right before whitespace in neither reader, nor closes
// right after it. So a strong, emphasis or strikethrough mark is written as no mark where (1) its
// first or (2) its last character is U+000B or U+0085 (withoutRunsBesideAsIs), which Parse then
// never reads: written, its delimiters would read as text or pair with another mark's run. Each
// row's rendering must read back, with Parse and in the engine, as the tree's text with each mark
// the rule keeps at its type and exact range and no mark the rule drops. The rows are plain `x`, a
// mark and plain `y` for each condition with each character it holds for; marks that are kept
// with U+000B outside the run, or with U+0085 outside it beside a letter; and trees the
// touching-marks probe (packages/proof-editor/scripts/touching-marks-probe) generates, under their
// names: a mark nested in another at the start, the middle or the end, with U+000B or U+0085 at an
// edge of one of them.
func TestAMarkWhoseRunCannotOpenOrCloseBesideU000BOrU0085IsWrittenAsNoMark(t *testing.T) {
	t.Parallel()
	strongStar, strongUnder := treeMark{Type: "strong", Marker: "*"}, treeMark{Type: "strong", Marker: "_"}
	emphasisStar, emphasisUnder := treeMark{Type: "emphasis", Marker: "*"}, treeMark{Type: "emphasis", Marker: "_"}
	strike := treeMark{Type: "strike_through"}
	marked := func(text string, marks ...treeMark) treeRun { return treeRun{Text: text, Marks: marks} }
	rows := []struct {
		name  string
		runs  []treeRun
		drops []string
	}{
		{"(1) a strong opening on U+000B", []treeRun{{Text: "x"}, marked("\vZed", strongStar), {Text: "y"}}, []string{"strong"}},
		{"(1) an emphasis opening on U+0085", []treeRun{{Text: "x"}, marked("\u0085Zed", emphasisStar), {Text: "y"}}, []string{"emphasis"}},
		{"(2) a strikethrough closing on U+000B", []treeRun{{Text: "x"}, marked("Zed\v", strike), {Text: "y"}}, []string{"strike_through"}},
		{"(2) a strong closing on U+0085", []treeRun{{Text: "x"}, marked("Zed\u0085", strongStar), {Text: "y"}}, []string{"strong"}},
		{"kept (1): U+000B before a strong opening on `!`", []treeRun{{Text: "x\v"}, marked("!Zed", strongStar), {Text: "y"}}, nil},
		{"kept (2): U+000B after a strikethrough closing on `!`", []treeRun{{Text: "x"}, marked("Zed!", strike), {Text: "\vy"}}, nil},
		{"kept (3): U+0085 before an emphasis opening on a letter", []treeRun{{Text: "x\u0085"}, marked("Zed", emphasisStar), {Text: "y"}}, nil},
		{"kept (4): U+0085 after a strong closing on a letter", []treeRun{{Text: "x"}, marked("Zed", strongStar), {Text: "\u0085y"}}, nil},
		{"C end S_>E_ ['U+0021', 'none', 'U+000B', 'U+002A']", []treeRun{
			{Text: "x"}, marked("!Zed", strongUnder), marked("\vMid*", emphasisUnder, strongUnder), {Text: "y"},
		}, []string{"emphasis"}},
		{"C mid E_>S* ['U+1F469U+200DU+1F4BB', 'U+00A0', 'U+000B', 'U+2003']", []treeRun{
			{Text: "x"}, marked("\U0001F469\u200D\U0001F4BBa", emphasisUnder), marked("\u00a0b\v", emphasisUnder, strongStar),
			marked("c\u2003", emphasisUnder), {Text: "y"},
		}, []string{"strong"}},
		{"C mid E_>S* ['U+1F469U+200DU+1F4BB', 'U+007E', 'U+0037', 'U+000B']", []treeRun{
			{Text: "x"}, marked("\U0001F469\u200D\U0001F4BBa", emphasisUnder), marked("~b7", emphasisUnder, strongStar),
			marked("c\v", emphasisUnder), {Text: "y"},
		}, []string{"emphasis"}},
		{"C start S*>E_ ['U+1F600', 'U+0085', 'U+0085', 'U+2003']", []treeRun{
			{Text: "x"}, marked("\U0001F600Zed\u0085", emphasisUnder, strongStar), marked("\u0085Mid\u2003", strongStar), {Text: "y"},
		}, []string{"emphasis"}},
	}
	names := make([]string, len(rows))
	trees := make([]*Node, len(rows))
	wants := make([]*Node, len(rows))
	for index, row := range rows {
		kept := make([]treeRun, len(row.runs))
		for at, run := range row.runs {
			kept[at].Text = run.Text
			for _, mark := range run.Marks {
				if !slices.Contains(row.drops, mark.Type) {
					kept[at].Marks = append(kept[at].Marks, mark)
				}
			}
		}
		names[index], trees[index], wants[index] = row.name, runsParagraph(t, row.name, row.runs, ""), runsParagraph(t, row.name, kept, "")
	}
	rendersBackAsItsReading(t, names, make([]string, len(rows)), trees, wants)
}

// No reference both readers decode stands for U+000B or U+0085, so the writer writes each as it
// is, and a strong, emphasis or strikethrough mark the rule keeps beside one
// (withoutRunsBesideAsIs) must read back in both readers. So a mark that goes on across either
// character at the joint of two texts is written whole: no spelling closes it and opens it again
// there (keptAcrossAsIs), since goldmark, which takes both for whitespace, reads the runs written
// beside it as text. And a final resort that writes every letter beside a run as a reference
// writes the character of a text that holds one alone, which stands beside a run on each side, as
// it is where either run has U+0085 beyond it (asIsBeyondRuns): its reference, punctuation to both
// readers, would cost the browser editor's engine, which takes U+0085 for a letter, that run. The
// rows are plain `p q`, then a strikethrough over an emphasis over `q` and over U+0085 and `x`, or
// U+0085, a backslash and `x`, which only a final resort writes so that it reads back, the second
// only in one that writes the backslash `\\`; plain `p q`, then a
// strikethrough over an emphasis over U+1F600 and over U+0085, a backslash and `x`, where a run
// between U+1F600 and U+0085 closes in both readers, so the rule keeps the emphasis; and trees the
// touching-marks probe (packages/proof-editor/scripts/touching-marks-probe) generates, under its
// names, each with a strikethrough the rule keeps across U+0085 and an emphasis opening on U+0085
// it drops: `F 3573`, a paragraph whose strikethrough goes on over U+0085 past a strong that ends
// right before it on the one character `q`, and `F 5762`, in a quote, whose strikethrough goes on
// over U+0085 alone between two strong marks. Link rows vary both characters and all five
// mark/marker forms: a mark closing inside a continuing link, closing at a link's end, starting
// before a link and ending inside it, starting at a link's start and continuing outside it,
// closing across another mark's start, or closing inside a link and another mark. The crossing
// mark is always a different kind. Splitting links inside the delimiter marks must keep every
// mark and the complete link range. A tilde before a closing `*` run and U+0085 is written `\~`
// rather than as a reference (tildeBeforeAsIs). Last come touching strong and emphasis marks over
// `d` and U+1F600 before U+0085: Parse must read each as its tree, and the engine may lose only a
// mark whose run stands right beside U+0085, the emoji's, with its delimiters read as text where
// its runs stand (losesOnlyBesideAsIs, the readers' check), never the mark over `d`, which no
// U+0085 stands beside. Each rendering is checked through Render, Parse and the actual engine
// reader, including the older rows' declared emphasis drops.
func TestAMarkKeptBesideU000BOrU0085ReadsBackInBothReaders(t *testing.T) {
	t.Parallel()
	strongStar, strongUnder := treeMark{Type: "strong", Marker: "*"}, treeMark{Type: "strong", Marker: "_"}
	emphasisStar, emphasisUnder := treeMark{Type: "emphasis", Marker: "*"}, treeMark{Type: "emphasis", Marker: "_"}
	strike := treeMark{Type: "strike_through"}
	marked := func(text string, marks ...treeMark) treeRun { return treeRun{Text: text, Marks: marks} }
	type keptRow struct {
		name, block string
		runs        []treeRun
		// drops is the mark types the rule takes off each run, by the run's index.
		drops map[int][]string
	}
	rows := []keptRow{
		{"plain p q, a strikethrough over an emphasis over q and over U+0085 and x", "", []treeRun{
			{Text: "p q"}, marked("q", strike, emphasisStar), marked("\u0085x", strike),
		}, nil},
		{"plain p q, a strikethrough over an emphasis over q and over U+0085, a backslash and x", "", []treeRun{
			{Text: "p q"}, marked("q", strike, emphasisStar), marked("\u0085\\x", strike),
		}, nil},
		{"plain p q, a strikethrough over an emphasis over U+1F600 and over U+0085, a backslash and x", "", []treeRun{
			{Text: "p q"}, marked("\U0001F600", strike, emphasisStar), marked("\u0085\\x", strike),
		}, nil},
		{"F 3573", "", []treeRun{
			{Text: "x"}, marked("\uFEFF\U0001F469\u200D\U0001F4BBa", strongStar), marked("Z\ta", emphasisUnder, strongStar),
			marked("q", strongStar, strike), marked("\u0085~b", emphasisStar, strike), marked("q", emphasisUnder),
		}, map[int][]string{4: {"emphasis"}, 5: {"emphasis"}}},
		{"F 5762", "blockquote", []treeRun{
			marked("bZ", emphasisStar, strongStar), marked("\U0001D11E", strongUnder), marked("b!_", strongUnder, strike),
			marked("\u0085", emphasisUnder, strike), marked("\U0001F469\u200D\U0001F4BB\U0001D11Eq", strongUnder, strike), {Text: "?"},
		}, map[int][]string{3: {"emphasis"}}},
		{"tilde strong before U+0085, later strong", "", []treeRun{
			{Text: "x"}, marked("~a~", strongStar), {Text: "\u0085b"}, marked("d", strongStar), {Text: "y"},
		}, nil},
	}
	link := treeMark{Type: "link", Href: "https://e.x"}
	for _, char := range []rune{'\v', '\u0085'} {
		for _, mark := range []treeMark{strongStar, strongUnder, emphasisStar, emphasisUnder, strike} {
			rows = append(rows, keptRow{
				name: fmt.Sprintf("%s closing on U+%04X inside a continuing link", strings.TrimSpace(mark.Type+" "+mark.Marker), char),
				runs: []treeRun{{Text: "x"}, marked("A", link), marked("Zed"+string(char), link, mark), marked("B", link), {Text: "y"}},
			})
			outer := emphasisStar
			if mark.Type == "emphasis" {
				outer = strongStar
			}
			label := fmt.Sprintf("%s U+%04X", strings.TrimSpace(mark.Type+" "+mark.Marker), char)
			rows = append(rows,
				keptRow{name: label + " closing at a link's end", runs: []treeRun{
					{Text: "x"}, marked("A", link), marked("Zed"+string(char), link, mark), {Text: "y"},
				}},
				keptRow{name: label + " opening before a link and closing inside it", runs: []treeRun{
					{Text: "x"}, marked("p", mark), marked("Zed"+string(char), link, mark), marked("B", link), {Text: "y"},
				}},
				keptRow{name: label + " opening at a link's start and continuing outside it", runs: []treeRun{
					{Text: "x"}, marked(string(char)+"Zed", link, mark), marked("q", mark), {Text: "y"},
				}},
				keptRow{name: label + " closing across another mark's start in a link", runs: []treeRun{
					{Text: "x"}, marked("A", link), marked("Zed"+string(char), link, outer, mark), marked("B", link, outer), {Text: "y"},
				}},
				keptRow{name: label + " closing inside a link and another mark", runs: []treeRun{
					{Text: "x"}, marked("A", link, outer), marked("Zed"+string(char), link, outer, mark), marked("B", link, outer), {Text: "y"},
				}},
			)
		}
	}
	// The rows of touching marks over `d` and U+1F600 before U+0085, which Parse must read as their
	// trees (rendersBackLosingOnlyBesideAsIs).
	var lossNames, lossBlocks []string
	var lossTrees []*Node
	for _, first := range []treeMark{strongStar, strongUnder, emphasisStar, emphasisUnder} {
		for _, second := range []treeMark{strongStar, strongUnder, emphasisStar, emphasisUnder} {
			if first.Type == second.Type {
				continue
			}
			name := fmt.Sprintf("%s %s then %s %s over U+1F600 before U+0085", first.Type, first.Marker, second.Type, second.Marker)
			lossNames, lossBlocks = append(lossNames, name), append(lossBlocks, "")
			lossTrees = append(lossTrees, runsParagraph(t, name, []treeRun{{Text: "x"}, marked("d", first), marked("\U0001F600", second), {Text: "\u0085y"}}, ""))
		}
	}
	names := make([]string, len(rows))
	blocks := make([]string, len(rows))
	trees := make([]*Node, len(rows))
	wants := make([]*Node, len(rows))
	for index, row := range rows {
		kept := make([]treeRun, len(row.runs))
		for at, run := range row.runs {
			kept[at].Text = run.Text
			for _, mark := range run.Marks {
				if !slices.Contains(row.drops[at], mark.Type) {
					kept[at].Marks = append(kept[at].Marks, mark)
				}
			}
		}
		names[index], blocks[index] = row.name, row.block
		trees[index], wants[index] = runsParagraph(t, row.name, row.runs, row.block), runsParagraph(t, row.name, kept, row.block)
	}
	rendersBackAsItsReading(t, names, blocks, trees, wants)
	rendersBackLosingOnlyBesideAsIs(t, lossNames, lossBlocks, lossTrees)
}

// rendersBackLosingOnlyBesideAsIs renders each tree, whose paragraph stands in the blocks its block
// names (paragraphBlocks), and holds its rendering to the tree's own reading in Parse, and in the
// engine (engineReadings) to the tree less only marks whose delimiter run stands right beside
// U+000B or U+0085, each with its delimiters read as text where its runs stand
// (losesOnlyBesideAsIs): the readers' check for such text
// (packages/proof-editor/docs/touching-marks-probe.md, "The check").
func rendersBackLosingOnlyBesideAsIs(t *testing.T, names, blocks []string, trees []*Node) {
	t.Helper()
	writings := renderings(t, names, trees)
	readings := engineReadings(t, writings)
	for index, name := range names {
		want, _ := paragraphReadingOf(trees[index], blocks[index])
		goRead, err := Parse(writings[index])
		if err != nil {
			t.Errorf("%s: Parse(%q): %v", name, writings[index], err)
			continue
		}
		goReading, goHolds := paragraphReadingOf(goRead, blocks[index])
		engineReading, engineHolds := paragraphReadingOf(readings[index], blocks[index])
		if !goHolds || !engineHolds || !goReading.equal(want) ||
			!losesOnlyBesideAsIs(paragraphOf(readings[index], blocks[index]), paragraphOf(trees[index], blocks[index])) {
			t.Errorf("%s: the rendering %q reads back in Parse otherwise than the tree %s, or in the engine with a change the readers' check does not excuse\nGo reads %s\nthe engine reads %s",
				name, writings[index], want, goReading, engineReading)
		}
	}
}

// paragraphOf is the inline nodes of doc's one paragraph, standing in the blocks block names
// (paragraphBlocks), or nil where doc holds anything else.
func paragraphOf(doc *Node, block string) []*Node {
	for _, nodeType := range append(slices.Clip(paragraphBlocks[block]), "paragraph") {
		if doc == nil || len(doc.Children) != 1 || doc.Children[0].Type != nodeType {
			return nil
		}
		doc = doc.Children[0]
	}
	return doc.Children
}

// Goldmark takes a symbol outside the Basic Multilingual Plane, such as U+1F600 or U+1D11E, for
// punctuation, and the browser editor's engine takes it for a letter, so the one run of `*` that a
// strong and an emphasis touching each other write can close the first mark and open the second
// for one reader alone. Between the symbol and `!` it does so for goldmark, whose classes the
// writer reads a run back under, and for the engine only once the symbol is a reference,
// punctuation to both, so the writer writes the symbol there as one in every spelling, its first
// writing among them (flanksJoinedRun). Between the symbol and a letter it does so for the engine,
// and for goldmark only once both are references, which the writer writes in every spelling too.
// Each row is plain `x`, then a strong or an emphasis over `Zed` and a character, then the other
// mark over a character and `Mid`, then plain `y`, with the symbol on one side of the junction and
// `!` or the letter `q` on the other; or plain `x `, a link over a strong over `Zed` and U+1F600
// and over an emphasis over a byte-order mark and `Mid`, then plain ` y`, where the byte-order
// mark right inside the run is written as a reference, punctuation to both readers; or plain `x`,
// an emphasis over `Zed` and U+1F600, over a strong `b` nested at its edge and over `Mid`, then
// plain `y`, where the run before `b` closes the emphasis and opens it again. Its seed, the
// paragraph of the corpus entry joined-run-beside-a-symbol-outside-the-bmp in the row's place,
// every character of the plain and marked text written as a numeric character reference and each
// delimiter as it is, must first read in Go and in the engine as the row's tree. Then each of this
// repository's three writers must write the tree as Markdown both read back as it
// (everyWriterReadsBack).
func TestAJoinedRunBesideASymbolOutsideTheBMPKeepsBothMarks(t *testing.T) {
	t.Parallel()
	strong, emphasis := treeMark{Type: "strong", Marker: "*"}, treeMark{Type: "emphasis", Marker: "*"}
	orders := []struct {
		name          string
		first, second treeMark
	}{
		{"strong then emphasis", strong, emphasis},
		{"emphasis then strong", emphasis, strong},
	}
	junctions := []struct{ name, ends, leads string }{
		{"U+1F600 then !", "\U0001F600", "!"},
		{"! then U+1F600", "!", "\U0001F600"},
		{"U+1D11E then !", "\U0001D11E", "!"},
		{"! then U+1D11E", "!", "\U0001D11E"},
		{"U+1D11E then q", "\U0001D11E", "q"},
	}
	var names []string
	var trees []*Node
	add := func(name string, runs []treeRun) {
		names, trees = append(names, name), append(trees, runsParagraph(t, name, runs, ""))
	}
	for _, order := range orders {
		for _, junction := range junctions {
			add(order.name+", "+junction.name, []treeRun{
				{Text: "x"},
				{Text: "Zed" + junction.ends, Marks: []treeMark{order.first}},
				{Text: junction.leads + "Mid", Marks: []treeMark{order.second}},
				{Text: "y"},
			})
		}
	}
	link := treeMark{Type: "link", Href: "https://e.x"}
	add("a link over strong then emphasis, U+1F600 then U+FEFF", []treeRun{
		{Text: "x "},
		{Text: "Zed\U0001F600", Marks: []treeMark{link, strong}},
		{Text: "\uFEFFMid", Marks: []treeMark{link, emphasis}},
		{Text: " y"},
	})
	add("emphasis ending U+1F600 over a strong b nested at its edge", []treeRun{
		{Text: "x"},
		{Text: "Zed\U0001F600", Marks: []treeMark{emphasis}},
		{Text: "b", Marks: []treeMark{emphasis, strong}},
		{Text: "Mid", Marks: []treeMark{emphasis}},
		{Text: "y"},
	})
	everyWriterReadsBack(t, names, corpusSeeds(t, "joined-run-beside-a-symbol-outside-the-bmp", len(trees)), trees)
}

// rendersBackAsItsReading renders each tree, whose paragraph stands in the blocks its block names
// (paragraphBlocks), reads each rendering back with Parse and in the engine (engineReadings, one
// batch), and reports, under the tree's name, each that does not read back as the reading of its
// want (paragraphReadingOf), the tree itself where the writer writes every mark it holds, with the
// rendering and both readings.
func rendersBackAsItsReading(t *testing.T, names, blocks []string, trees, wants []*Node) {
	t.Helper()
	wanted := make([]paragraphReading, len(wants))
	for index, doc := range wants {
		wanted[index], _ = paragraphReadingOf(doc, blocks[index])
	}
	rendersBackAsReadings(t, names, blocks, trees, wanted)
}

// rendersBackAsReadings holds each tree's rendering to its expected paragraph reading in both
// readers, with the tree's name, rendering and both readings on a failure.
func rendersBackAsReadings(t *testing.T, names, blocks []string, trees []*Node, wants []paragraphReading) {
	t.Helper()
	writings := renderings(t, names, trees)
	readings := engineReadings(t, writings)
	for index, name := range names {
		want := wants[index]
		goRead, err := Parse(writings[index])
		if err != nil {
			t.Errorf("%s: Parse(%q): %v", name, writings[index], err)
			continue
		}
		goReading, goHolds := paragraphReadingOf(goRead, blocks[index])
		engineReading, engineHolds := paragraphReadingOf(readings[index], blocks[index])
		if !goHolds || !engineHolds || !goReading.equal(want) || !engineReading.equal(want) {
			t.Errorf("%s: the rendering %q reads back otherwise than the tree %s\nGo reads %s\nthe engine reads %s",
				name, writings[index], want, goReading, engineReading)
		}
	}
}

// paragraphReading is a paragraph as a reader reads it, as the shared trees write a row's
// reading: its text, a hard break as a line feed, and each mark's type over each run of
// consecutive inline nodes that hold it, in code points, ordered by start and then by type. A
// document that holds anything else reads as its JSON (blocks).
type paragraphReading struct {
	text   string
	marks  []readingMark
	blocks string
}

// UnmarshalJSON reads a shared tree's paragraph reading, whose marks are triples of type, start
// and end, each range counted in code points.
func (reading *paragraphReading) UnmarshalJSON(raw []byte) error {
	var row struct {
		Text  string            `json:"text"`
		Marks []json.RawMessage `json:"marks"`
	}
	if err := json.Unmarshal(raw, &row); err != nil {
		return err
	}
	reading.text = row.Text
	reading.marks = make([]readingMark, len(row.Marks))
	for index, fields := range row.Marks {
		mark := &reading.marks[index]
		if err := json.Unmarshal(fields, &[3]any{&mark.markType, &mark.from, &mark.to}); err != nil {
			return err
		}
	}
	return nil
}

// readingMark is a mark of a paragraphReading: its type and its range [from, to).
type readingMark struct {
	markType string
	from, to int
}

// paragraphReadingOf is the reading of doc's one paragraph, standing in the blocks block names
// (paragraphBlocks), and whether doc holds just that.
func paragraphReadingOf(doc *Node, block string) (paragraphReading, bool) {
	path := append(slices.Clip(paragraphBlocks[block]), "paragraph")
	node := doc
	for _, nodeType := range path {
		if node == nil || len(node.Children) != 1 || node.Children[0].Type != nodeType {
			encoded, _ := doc.JSON()
			return paragraphReading{blocks: string(encoded)}, false
		}
		node = node.Children[0]
	}
	var reading paragraphReading
	var text strings.Builder
	length := 0
	for _, child := range node.Children {
		value := child.Text
		if child.Type == "hardbreak" {
			value = "\n"
		}
		from, to := length, length+utf8.RuneCountInString(value)
		for _, mark := range child.Marks {
			open := slices.IndexFunc(reading.marks, func(held readingMark) bool { return held.markType == mark.Type && held.to == from })
			if open >= 0 {
				reading.marks[open].to = to
			} else {
				reading.marks = append(reading.marks, readingMark{markType: mark.Type, from: from, to: to})
			}
		}
		text.WriteString(value)
		length = to
	}
	reading.text = text.String()
	slices.SortStableFunc(reading.marks, func(one, other readingMark) int {
		return cmp.Or(cmp.Compare(one.from, other.from), strings.Compare(one.markType, other.markType))
	})
	return reading, true
}

func (r paragraphReading) equal(other paragraphReading) bool {
	return r.text == other.text && slices.Equal(r.marks, other.marks) && r.blocks == other.blocks
}

func (r paragraphReading) String() string {
	if r.blocks != "" {
		return r.blocks
	}
	marks := make([]string, len(r.marks))
	for index, mark := range r.marks {
		marks[index] = fmt.Sprintf("%s [%d, %d)", mark.markType, mark.from, mark.to)
	}
	return fmt.Sprintf("%q with %s", r.text, strings.Join(marks, ", "))
}

// A run whose words start or end with Unicode whitespace has the letter outside it written as a
// character reference, and a letter outside the Basic Multilingual Plane, such as U+10400, is two
// UTF-16 units to the browser editor's writers, which must write the whole letter as one
// reference: a reference to one unit beside the other unit alone reads in both readers as U+FFFD
// beside a lone half (packages/proof-editor/src/whole-character-references.ts). Each markdown is
// such a letter right before or right after a strong, emphasis or strikethrough run whose words
// open or close with U+00A0, U+3000 or U+FEFF; both parsers read it alike, and each writer's
// writing of its reading must read back as it.
func TestALetterOutsideTheBMPBesideAWhitespaceEdgedRunReadsBackFromEveryWriter(t *testing.T) {
	t.Parallel()
	var markdowns []string
	for _, delimiter := range []string{"**", "*", "~~"} {
		for _, space := range []string{"&#xA0;", "&#x3000;", "&#xFEFF;"} {
			markdowns = append(markdowns,
				"A&#x10400;"+delimiter+space+"text"+delimiter+"Z\n",
				"A"+delimiter+"text"+space+delimiter+"&#x10400;Z\n")
		}
	}
	// Each tree takes block ids from a counter, so the questions the writers are asked are the same
	// on every run (gen/engine-answers.sh).
	names := make([]string, len(markdowns))
	trees := make([]*Node, len(markdowns))
	for index, markdown := range markdowns {
		doc, err := ParseWithBlockIDs(markdown, counterBlockIDs())
		if err != nil {
			t.Fatalf("ParseWithBlockIDs(%q): %v", markdown, err)
		}
		names[index], trees[index] = "the reading of "+markdown, doc
	}
	everyWriterReadsBack(t, names, markdowns, trees)
}

// Outside a delimiter run the writer writes a byte-order mark as it is, which goldmark reads as a
// letter and the browser editor's engine as whitespace, so a run that opens on punctuation right
// after one, or closes on punctuation right before one, opens or closes for the engine alone. The
// writer writes the mark there as a reference, punctuation to both, as it writes a letter; inside
// the run it is whitespace to the writer, which writes it as a reference too
// (TestRenderInlineUnicodeBoundaryFixtures). Each markdown reads in both parsers as a byte-order
// mark beside strong or strikethrough on punctuation, and its rendering must read back as it.
func TestAByteOrderMarkOutsideADelimiterRunReadsBackInBothParsers(t *testing.T) {
	t.Parallel()
	markdowns := []string{
		"a&#xFEFF;**.b**\n",
		"**b.**&#xFEFF;c\n",
		"a&#xFEFF;~~.b~~\n",
		"~~b.~~&#xFEFF;c\n",
	}
	trees := parseAsTheEngine(t, markdowns)
	var names []string
	var read []*Node
	for index, doc := range trees {
		if doc != nil {
			names = append(names, "the reading of "+markdowns[index])
			read = append(read, doc)
		}
	}
	rendersBackInBothParsers(t, names, read)
}

// Both readers decode a numeric character reference to a control character other than a tab, a
// line feed, a form feed and a carriage return, to a surrogate, to a noncharacter or to a code
// past U+10FFFF as U+FFFD, so the writer writes such a character as it is, even right beside a
// delimiter run that a reference, punctuation to the flanking rules, would open or close
// (flanksAsReference). Both readers take U+000B for whitespace; goldmark takes U+0085 for
// whitespace where the browser editor's engine takes it for a letter; both take the noncharacter
// U+1FFFE for a letter. Each row is a paragraph of the `replaced` set of the shared trees
// (inlineWriterTreesPath), built as its tree: plain `Alpha`, then a strong, emphasis or
// strikethrough mark over U+000B or U+0085 and `text`, or over the mark's word (`Bold`, `em`,
// `del`) and that character, then plain `Omega`; U+000B, U+0085 or U+1FFFE right before a strong
// run over `!Zed` or `!x`, or right after one over `Zed!` or `x!`; the noncharacter U+10FFFF
// right before a strong run over U+00A0 and `text`, where a letter would be written as a
// reference beside the no-break space's; or U+1D11E or U+1F600 alone between a strong over `a!`
// and a strong over `!b`, which a writer that writes each half of its UTF-16 pair as a reference
// spoils. Its rendering must hold no numeric reference that both readers decode as U+FFFD, and
// each reader must read it back as one paragraph whose text holds the row's character once and no
// U+FFFD. The mark may be lost.
func TestRenderWritesNoReplacementReference(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(inlineWriterTreesPath)
	if err != nil {
		t.Fatalf("read the trees: %v", err)
	}
	var shared struct {
		Replaced []struct {
			treeRow
			Character string `json:"character"`
		} `json:"replaced"`
	}
	if err := json.Unmarshal(raw, &shared); err != nil {
		t.Fatalf("decode the trees: %v", err)
	}
	rows := shared.Replaced
	names := make([]string, len(rows))
	characters := make([]rune, len(rows))
	trees := make([]*Node, len(rows))
	for index, row := range rows {
		character := []rune(row.Character)
		if len(character) != 1 {
			t.Fatalf("%s: the character %+q is not one code point", row.Name, row.Character)
		}
		names[index], characters[index], trees[index] = row.Name, character[0], runsParagraph(t, row.Name, row.Runs, "")
	}
	writings := renderings(t, names, trees)
	readings := engineReadings(t, writings)
	for index, name := range names {
		var faults []string
		if references := replacementReferences(writings[index]); len(references) > 0 {
			faults = append(faults, fmt.Sprintf("the writing holds %s, which both readers decode as U+FFFD", strings.Join(references, ", ")))
		}
		goRead, err := Parse(writings[index])
		if err != nil {
			faults = append(faults, fmt.Sprintf("Parse: %v", err))
		}
		goText, goFault := keptCharacterText(goRead, characters[index])
		engineText, engineFault := keptCharacterText(readings[index], characters[index])
		if goFault != "" {
			faults = append(faults, "Go reads "+goFault)
		}
		if engineFault != "" {
			faults = append(faults, "the engine reads "+engineFault)
		}
		if len(faults) > 0 {
			t.Errorf("%s: %s\nwriting %+q\nGo reads %s\nthe engine reads %s", name, strings.Join(faults, "; "),
				writings[index], codePoints(goText), codePoints(engineText))
		}
	}
}

// replacementReferences is each numeric character reference in markdown that both readers decode
// as U+FFFD (characterReferenceAt).
func replacementReferences(markdown string) []string {
	var found []string
	for at := range len(markdown) {
		if markdown[at] != '&' {
			continue
		}
		length, characters, ok := characterReferenceAt(markdown, at)
		if ok && markdown[at+1] == '#' && characters == string(utf8.RuneError) {
			found = append(found, markdown[at:at+length])
		}
	}
	return found
}

// keptCharacterText is the text of doc, and what is wrong with it where doc is not one paragraph
// whose text holds character once and no U+FFFD.
func keptCharacterText(doc *Node, character rune) (text, fault string) {
	if doc == nil {
		return "", "no document"
	}
	text = TextContent(doc)
	if len(doc.Children) != 1 || doc.Children[0].Type != "paragraph" {
		encoded, _ := doc.JSON()
		return text, fmt.Sprintf("%s, not one paragraph", encoded)
	}
	var faults []string
	if count := strings.Count(text, string(character)); count != 1 {
		faults = append(faults, fmt.Sprintf("%U %d times", character, count))
	}
	if strings.ContainsRune(text, utf8.RuneError) {
		faults = append(faults, "U+FFFD")
	}
	return text, strings.Join(faults, " and ")
}

// codePoints is text as its code points, `U+0078 U+0085`.
func codePoints(text string) string {
	points := make([]string, 0, utf8.RuneCountInString(text))
	for _, char := range text {
		points = append(points, fmt.Sprintf("%U", char))
	}
	return strings.Join(points, " ")
}
