package pmdoc

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// hardBreakGridPath is the golden grid: main's writers' bytes for each row and the readings the
// engine reads them back as, which this package's tests and
// packages/proof-editor/tests/hard-break-before-html.test.ts read.
var hardBreakGridPath = filepath.Join("testdata", "hard-break-before-html-grid.json")

// gridBlockTags is the block-level tag names the grid's rows are made from, beyond the engine's
// own lists: `meta` among them, which one reader of the past opened a block of HTML on.
var gridBlockTags = []string{
	"address", "article", "aside", "base", "basefont", "blockquote", "body", "caption", "center",
	"col", "colgroup", "dd", "details", "dialog", "dir", "div", "dl", "dt", "fieldset", "figcaption",
	"figure", "footer", "form", "frame", "frameset", "h1", "h2", "h3", "h4", "h5", "h6", "head",
	"header", "hr", "html", "iframe", "legend", "li", "link", "main", "menu", "menuitem", "meta",
	"nav", "noframes", "ol", "optgroup", "option", "p", "param", "search", "section", "summary",
	"table", "tbody", "td", "tfoot", "th", "thead", "title", "tr", "track", "ul",
}

// hardBreakGridContainers are where the grid's paragraph stands: its name, what the writer writes
// before the HTML's line and on it before the HTML, which is also the markdown that with
// `<i>a</i>` after it reads as the paragraph and its containers, and the prefix the writer writes
// each later line of the paragraph behind.
var hardBreakGridContainers = []struct{ name, before, prefix string }{
	{"at the top level", "x\\\n", ""},
	{"in a bullet list item", "* x\\\n  ", "  "},
	{"in a quote", "> x\\\n> ", "> "},
}

// hardBreakGridEnding is what follows a grid value's HTML in its paragraph.
type hardBreakGridEnding int

const (
	// endsParagraph: nothing.
	endsParagraph hardBreakGridEnding = iota
	// beforeTail: the text `tail`.
	beforeTail
	// beforeHardBreak: a hard break and the text `y`.
	beforeHardBreak
	// beforeSoftBreak: a soft line break and the text `y`. The browser editor holds a soft break
	// as a hard break with isInline, which it draws as a space.
	beforeSoftBreak
	// beforeLineFeed: the text "\ny", whose line feed the browser editor draws as a line break.
	beforeLineFeed
	// beforeSetextEquals: a hard break and the text `===`, which after a line of the paragraph is
	// a setext heading's underline.
	beforeSetextEquals
	// beforeSetextEqual: a hard break and the text `=`, an underline too.
	beforeSetextEqual
	// beforeSetextDashes: a hard break and the text `--`, a level-2 heading's underline.
	beforeSetextDashes
	// beforeDelimiterRow: a hard break and the text `|-|`, which makes the line above it a table's
	// head row where a head row can start.
	beforeDelimiterRow
	// beforeHTMLAndSetext: a hard break, the same HTML again, a hard break and the text `===`.
	beforeHTMLAndSetext
	// hardBreakGridEndings is how many endings there are.
	hardBreakGridEndings
)

// String names the ending in the golden and in a failure.
func (e hardBreakGridEnding) String() string {
	return [...]string{
		endsParagraph:       "",
		beforeTail:          "before the text tail",
		beforeHardBreak:     "before a hard break and y",
		beforeSoftBreak:     "before a soft line break and y",
		beforeLineFeed:      `before the text "\ny"`,
		beforeSetextEquals:  "before a hard break and ===",
		beforeSetextEqual:   "before a hard break and =",
		beforeSetextDashes:  "before a hard break and --",
		beforeDelimiterRow:  "before a hard break and |-|",
		beforeHTMLAndSetext: "before a hard break, the same HTML, a hard break and ===",
	}[e]
}

// underline is the text an ending writes on a line of its own after its last hard break, which a
// reader can read as a setext heading's underline or a table's delimiter row under the line above
// it; or empty, for an ending that writes none.
func (e hardBreakGridEnding) underline() string {
	switch e {
	case beforeSetextEquals, beforeHTMLAndSetext:
		return "==="
	case beforeSetextEqual:
		return "="
	case beforeSetextDashes:
		return "--"
	case beforeDelimiterRow:
		return "|-|"
	}
	return ""
}

// hardBreakGridValue is an html node's value and what follows it in the paragraph. asHeld marks a
// value one of whose later lines no text holds as the paragraph's in every container, and
// heldUnquoted one whose line no text holds where no quote's marker opens it, at the top level and
// in a bullet list item: each writer writes that line, and every one after it, as the value holds
// it, and no reader reads the value back as it is.
type hardBreakGridValue struct {
	html                 string
	ending               hardBreakGridEnding
	asHeld, heldUnquoted bool
}

// held reports whether a later line of the value's HTML no text holds as the paragraph's where its
// lines are written behind prefix, which opens with a quote's marker in a quote.
func (v hardBreakGridValue) held(prefix string) bool {
	return v.asHeld || v.heldUnquoted && !strings.HasPrefix(prefix, ">")
}

// fixedPoint reports whether each writer's second writing of what its reader reads back must be its
// first, where no later line of the value is held: the value holds a line feed, and it ends before
// neither a soft break nor a line feed in text, whose spellings differ for reasons unrelated to the
// HTML.
func (v hardBreakGridValue) fixedPoint() bool {
	return strings.Contains(v.html, "\n") && v.ending != beforeSoftBreak && v.ending != beforeLineFeed
}

// laterLinesBare is html with the leading spaces and tabs of each line after its first taken off,
// as the reader reads a later line of a paragraph written with fewer than four columns before it.
func laterLinesBare(html string) string {
	lines := strings.Split(html, "\n")
	for index := 1; index < len(lines); index++ {
		lines[index] = strings.TrimLeft(lines[index], " \t")
	}
	return strings.Join(lines, "\n")
}

// nodes is the paragraph's nodes after its hard break: an html node holding the value's HTML, as
// html is, and what follows it, a hard break being as hardBreak is and the same HTML again as that
// node.
func (v hardBreakGridValue) nodes(html, hardBreak *Node) []*Node {
	node := cloneNode(html)
	node.Attrs.Core = HTMLAttrs{Value: Some(v.html)}
	nodes := []*Node{node}
	switch v.ending {
	case beforeTail:
		nodes = append(nodes, &Node{Type: "text", Text: "tail"})
	case beforeHardBreak:
		nodes = append(nodes, cloneNode(hardBreak), &Node{Type: "text", Text: "y"})
	case beforeSoftBreak:
		softBreak := cloneNode(hardBreak)
		softBreak.Attrs.Core = HardbreakAttrs{IsInline: Some(true)}
		nodes = append(nodes, softBreak, &Node{Type: "text", Text: "y"})
	case beforeLineFeed:
		nodes = append(nodes, &Node{Type: "text", Text: "\ny"})
	case beforeSetextEquals, beforeSetextEqual, beforeSetextDashes, beforeDelimiterRow:
		nodes = append(nodes, cloneNode(hardBreak), &Node{Type: "text", Text: v.ending.underline()})
	case beforeHTMLAndSetext:
		nodes = append(nodes, cloneNode(hardBreak), cloneNode(node), cloneNode(hardBreak), &Node{Type: "text", Text: v.ending.underline()})
	}
	return nodes
}

// readAs is the tree a writing of the value in base must read back as, its HTML read as reading.
// It is the tree itself, but where the value ends before a soft break or a line feed in text, which
// markdown has no form of its own for. main's server writer wrote those as asWritten does, a soft
// break as a space and a line feed as a hard break, and its writing reads back as asWritten gives
// the tree. The browser editor's writers, and the one writer (editor), write both as a line ending,
// which the reader reads as a soft break, a space: their writing of a line feed reads back as
// asWritten gives a soft break there.
func (v hardBreakGridValue) readAs(base, html, hardBreak *Node, editor bool, reading string) *Node {
	v.html = reading
	if editor && v.ending == beforeLineFeed {
		v.ending = beforeSoftBreak
	}
	tree := hardBreakGridTree(base, v.nodes(html, hardBreak))
	if v.ending == beforeSoftBreak || v.ending == beforeLineFeed {
		return asWritten(tree)
	}
	return tree
}

// String names the value in a failure.
func (v hardBreakGridValue) String() string {
	return strings.TrimSpace(fmt.Sprintf("%q %s", v.html, v.ending))
}

// hardBreakGridValues is every value of the grid: each name of gridBlockTags, of the raw names and
// of the engine's block-level list, and `span` and `custom-el`, which are in none of them, in each
// of the forms below, its name in lower and in upper case; and a comment, a processing
// instruction, a declaration in either case, and a CDATA section, each alone and before the text
// `tail`. A tag whose attribute follows a space, a tab, or a tab with a tab before its `>`, stands
// alone, before `tail`, before a hard break, which writes its backslash on the tag's line, and
// before a soft line break and before a text that opens with a line feed, after either of which
// the browser editor's writers end the line right after the tag. A tag also breaks its line after
// its name and after an attribute, alone and before `tail`. A line the writer indents reads on its
// own as indented code, and after the paragraph's line above it as a line of that paragraph, which
// an underline after it makes a heading. So the tag `<n>` and the tag `<n\ta="b">` of each name,
// and the comment, the processing instruction, the declarations and the CDATA section, stand
// before each ending that writes an underline (hardBreakGridEnding.underline).
//
// Multi-line values of span, div, meta and script stand before every ending too. A line feed inside
// an attribute value precedes plain text, a start that changes no paragraph on a line that ends the
// tag (2), ===, --- or |-|), or one that ends the paragraph: 1., -, >, #, a fence or <div>, each
// after no whitespace and after one, two and four spaces. main's writers wrote such a line four
// columns past the paragraph's content, of which the engine keeps one space, since it takes at
// most three off as the line's prefix: the golden holds the HTML the engine reads those bytes back
// as (engineHTML). Plain text and an attribute name after a space and after a tab are written
// without them. A table's delimiter row stands between a first line ending `|b|` or `|b|c|` inside an
// attribute value and the tag's end, under a first line whose cells it matches, which makes a
// table of the lines above, after no whitespace and after one, two and four spaces, and under one
// whose cells it does not match: the first line decides, as written, since no head row stands four
// columns in. A line of whitespace alone ends the paragraph, and the strict read refuses a line
// opening a typed directive however it is indented, so no text holds a value with either as inline
// HTML: those values are asHeld, and each writer writes the line as the value holds it. A line feed
// between attributes precedes c="d", after nothing, a space or a tab, never a block start such as
// 2): an attribute name cannot start with those characters, so the reader produces no HTML node
// holding such a value.
//
// A later line of its own inside an attribute value, the tag's end on the line after it, also
// ends in a space or in a tab: --, - y, # y, > y, ===, a fence and 1. y each before a space and
// before a tab. It opens a footnote definition, which ends the paragraph: [^a]: b after no space
// and after one, [^a]: and [^1]: x. Or it opens with colons that the strict read refuses as a
// directive wherever the line's own start reads so, however it is indented: ::x after no space and
// after one, ::x{}, :x{a=b}, ::::, :::x and ::::x. A quote's marker opens such a line in a quote,
// where the strict read refuses it only written unindented, so it stands four columns in there,
// and those values are heldUnquoted. And `<n`, a line feed, `  a="b" `, a line feed and `c>` is one
// tag of each name, which each writer writes so that its second save gives its first.
func hardBreakGridValues() []hardBreakGridValue {
	names := slices.Concat(gridBlockTags, htmlRawNames, htmlBlockNames, []string{"span", "custom-el"})
	slices.Sort(names)
	names = slices.Compact(names)
	forms := []hardBreakGridValue{
		{html: "<%s>"}, {html: "</%s>"}, {html: "<%s/>"}, {html: "<%s >"}, {html: "<%s\t>"},
		{html: "<%s\t/>"}, {html: "</%s\t>"}, {html: `<%s a="b">`}, {html: "<%s\ta=\"b\">"},
		{html: `<%s a="b">`, ending: beforeTail}, {html: "<%s\ta=\"b\">", ending: beforeTail},
		{html: "<%s\ta=\"b\">", ending: beforeHardBreak}, {html: "<%s\ta=\"b\"/>"},
		{html: "<%s\ta=\"b\"\t>"}, {html: "<%s\ta=\"b\"\t>", ending: beforeTail},
		{html: "<%s\na=\"b\">"}, {html: "<%s\na=\"b\">", ending: beforeTail},
		{html: "<%s\ta=\"b\"\nc=\"d\">"}, {html: "<%s\ta=\"b\"\nc=\"d\">", ending: beforeTail},
		{html: `<%s a="b">`, ending: beforeHardBreak}, {html: `<%s a="b">`, ending: beforeSoftBreak},
		{html: `<%s a="b">`, ending: beforeLineFeed},
		{html: "<%s\ta=\"b\">", ending: beforeSoftBreak}, {html: "<%s\ta=\"b\">", ending: beforeLineFeed},
		{html: "<%s\ta=\"b\"\t>", ending: beforeHardBreak}, {html: "<%s\ta=\"b\"\t>", ending: beforeSoftBreak},
		{html: "<%s\ta=\"b\"\t>", ending: beforeLineFeed},
	}
	var underlined []hardBreakGridEnding
	for ending := range hardBreakGridEndings {
		if ending.underline() != "" {
			underlined = append(underlined, ending)
		}
	}
	for _, html := range []string{"<%s>", "<%s\ta=\"b\">"} {
		for _, ending := range underlined {
			forms = append(forms, hardBreakGridValue{html: html, ending: ending})
		}
	}
	var values []hardBreakGridValue
	for _, name := range names {
		for _, cased := range []string{name, strings.ToUpper(name)} {
			for _, form := range forms {
				form.html = fmt.Sprintf(form.html, cased)
				values = append(values, form)
			}
		}
	}
	for _, html := range []string{"<!-- c -->", "<?x?>", "<!DOCTYPE html>", "<!doctype html>", "<![CDATA[x]]>"} {
		values = append(values, hardBreakGridValue{html: html}, hardBreakGridValue{html: html, ending: beforeTail})
		for _, ending := range underlined {
			values = append(values, hardBreakGridValue{html: html, ending: ending})
		}
	}
	endsParagraphLines := []string{"1. y", "- y", "> y", "# h", "``` y", "<div> y"}
	for _, name := range []string{"span", "div", "meta", "script"} {
		for _, line := range slices.Concat([]string{"2) y", "===", "---", "|-|", "y"}, endsParagraphLines) {
			var spaces []string
			switch {
			case slices.Contains(endsParagraphLines, line):
				spaces = []string{" ", "  ", "    "}
			case line == "y":
				spaces = []string{" ", "\t"}
			}
			for ending := range hardBreakGridEndings {
				values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s a=\"\n%s\">", name, line), ending: ending})
				for _, space := range spaces {
					values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s a=\"\n%s%s\">", name, space, line), ending: ending})
				}
			}
		}
		for ending := range hardBreakGridEndings {
			for _, space := range []string{"", " ", "\t"} {
				values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s a=\"b\"\n%sc=\"d\">", name, space), ending: ending})
			}
		}
		for _, table := range [][2]string{
			{"|b|", "|-|-|"}, {"|b|", " |-|-|"}, {"|b|", "  |-|-|"}, {"|b|", "    |-|-|"}, {"|b|", "|-|"},
			{"|b|c|", "|-|-|-|"}, {"|b|c|", "|-|-|"},
		} {
			for ending := range hardBreakGridEndings {
				values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s a=\"%s\n%s\nc\">", name, table[0], table[1]), ending: ending})
			}
		}
		for _, line := range []string{" ", "    ", ":::requirement{#r}"} {
			for ending := range hardBreakGridEndings {
				values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s a=\"\n%s\nb\">", name, line), ending: ending, asHeld: true})
			}
		}
		var lines []string
		for _, line := range []string{"--", "- y", "# y", "> y", "===", "```", "1. y"} {
			lines = append(lines, line+" ", line+"\t")
		}
		for _, line := range append(lines, "[^a]: b", " [^a]: b", "[^a]:", "[^1]: x") {
			for ending := range hardBreakGridEndings {
				values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s a=\"\n%s\n\">", name, line), ending: ending})
			}
		}
		for _, line := range []string{"::x", " ::x", "::x{}", ":x{a=b}", "::::", ":::x", "::::x"} {
			for ending := range hardBreakGridEndings {
				values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s a=\"\n%s\n\">", name, line), ending: ending, heldUnquoted: true})
			}
		}
		for ending := range hardBreakGridEndings {
			values = append(values, hardBreakGridValue{html: fmt.Sprintf("<%s\n  a=\"b\" \nc>", name), ending: ending})
		}
	}
	return values
}

// hardBreakGridGolden is the part of the golden this package reads: each value's HTML and ending,
// in the order of hardBreakGridValues; the bytes main's server writer wrote the value's row in each
// container (Markdown), and its browser writers where they wrote otherwise (Editor); and the HTML
// value the engine reads main's server bytes back as where that is not the value's own
// (EngineHTML), and main's browser bytes where those read otherwise again (EditorEngineHTML), each
// once where every container holds the same, else in each container.
type hardBreakGridGolden struct {
	Values []struct {
		HTML             string              `json:"html"`
		Ending           hardBreakGridEnding `json:"ending"`
		Markdown         []string            `json:"markdown"`
		Editor           []string            `json:"editor"`
		EngineHTML       any                 `json:"engineHTML"`
		EditorEngineHTML any                 `json:"editorEngineHTML"`
	} `json:"values"`
}

// hardBreakGridHTMLIn is a golden HTML value (EngineHTML, EditorEngineHTML) in container index, or
// otherwise where the golden records none.
func hardBreakGridHTMLIn(recorded any, index int, otherwise string) string {
	switch value := recorded.(type) {
	case string:
		return value
	case []any:
		if html, ok := value[index].(string); ok {
			return html
		}
	}
	return otherwise
}

// The server reads the bytes main's writers stored for every row of the golden grid
// (hardBreakGridPath) as the golden records, and Render, the one writer, writes each row so that
// Parse reads it back as the row's own tree. The rows are each value of hardBreakGridValues in a
// paragraph of the text `x`, a hard break, the html node and what the value puts after it, at the
// top level, in a bullet list item and in a quote, each tree the reading of the text, a hard break
// and `<i>a</i>` there with the value in place of `<i>a</i>`. A soft break and a line feed in text,
// which markdown has no form for, read back as each writer writes them (readAs). A row where a later
// line of the value no text holds as the paragraph's (held) is not read back. For a value holding a
// line feed that ends before neither a soft break nor a line feed in text (fixedPoint), Render's
// second writing of what Parse reads back is its first.
// packages/proof-editor/tests/hard-break-before-html.test.ts holds the browser editor's writers and
// the engine to the same rows.
func TestTheServerReadsAndWritesEveryRowOfTheHardBreakGrid(t *testing.T) {
	t.Parallel()
	committed, err := os.ReadFile(hardBreakGridPath)
	if err != nil {
		t.Fatalf("read %s: %v", hardBreakGridPath, err)
	}
	var golden hardBreakGridGolden
	if err := json.Unmarshal(committed, &golden); err != nil {
		t.Fatalf("decode %s: %v", hardBreakGridPath, err)
	}
	values := hardBreakGridValues()
	if len(values) != len(golden.Values) {
		t.Fatalf("the grid makes %d values, and %s holds %d", len(values), hardBreakGridPath, len(golden.Values))
	}
	for index, value := range values {
		if entry := golden.Values[index]; entry.HTML != value.html || entry.Ending != value.ending {
			t.Fatalf("value %d is %s, and %s holds %q %s", index, value, hardBreakGridPath, entry.HTML, entry.Ending)
		}
	}
	for index, container := range hardBreakGridContainers {
		t.Run(container.name, func(t *testing.T) {
			t.Parallel()
			markdown := container.before + "<i>a</i>\n"
			base, err := ParseWithBlockIDs(markdown, counterBlockIDs())
			if err != nil {
				t.Fatalf("ParseWithBlockIDs(%q): %v", markdown, err)
			}
			paragraph := firstNodeOfType(base, "paragraph")
			if got := inlineShape(paragraph); got != "text x, hardbreak, html <i>, text a, html </i>" {
				t.Fatalf("%q reads as a paragraph of %s, want the text x, a hard break and <i>a</i>", markdown, got)
			}
			hardBreak, html := paragraph.Children[1], paragraph.Children[2]
			paragraph.Children = paragraph.Children[:2]
			failed := 0
			fail := func(format string, args ...any) {
				if failed++; failed <= 20 {
					t.Errorf(format, args...)
				}
			}
			readsAs := func(name, markdown string, want *Node) {
				back, err := Parse(markdown)
				if err != nil {
					fail("%s %q, which Parse refuses: %v", name, markdown, err)
				} else if !back.Equal(want) {
					got, _ := back.JSON()
					fail("%s %q, which Parse reads back as %s", name, markdown, got)
				}
			}
			for valueIndex, value := range values {
				if value.held(container.prefix) {
					continue
				}
				entry := golden.Values[valueIndex]
				name := fmt.Sprintf("%s %s", value, container.name)
				stored := hardBreakGridHTMLIn(entry.EngineHTML, index, value.html)
				readsAs(name+": main's server bytes", entry.Markdown[index], value.readAs(base, html, hardBreak, false, stored))
				if entry.Editor != nil && entry.Editor[index] != entry.Markdown[index] {
					editorStored := hardBreakGridHTMLIn(entry.EditorEngineHTML, index, stored)
					readsAs(name+": main's browser bytes", entry.Editor[index], value.readAs(base, html, hardBreak, true, editorStored))
				}
				written, err := Render(hardBreakGridTree(base, value.nodes(html, hardBreak)))
				if err != nil {
					fail("%s: Render: %v", name, err)
					continue
				}
				readsAs(name+": Render writes", written, value.readAs(base, html, hardBreak, true, value.html))
				if value.fixedPoint() {
					back, err := Parse(written)
					if err != nil {
						continue
					}
					if again, err := Render(back); err != nil || again != written {
						fail("%s: second Render output %q (%v), first %q", name, again, err, written)
					}
				}
			}
			if failed > 20 {
				t.Errorf("%d failures in all", failed)
			}
		})
	}
}

// hardBreakGridReadsBack holds Parse to reading markdown, the writing of the row name names, back
// as tree.
func hardBreakGridReadsBack(t *testing.T, name, markdown string, tree *Node) {
	t.Helper()
	back, err := Parse(markdown)
	if err != nil {
		t.Errorf("%s %q, which Go does not read: %v", name, markdown, err)
		return
	}
	if !back.Equal(tree) {
		got, _ := back.JSON()
		want, _ := tree.JSON()
		t.Errorf("%s %q, which Go reads back as\n\t%s\nwant\n\t%s", name, markdown, got, want)
	}
}

// inlineShape is paragraph's inline nodes, each as its type and its text or HTML value.
func inlineShape(paragraph *Node) string {
	if paragraph == nil {
		return "nothing"
	}
	parts := make([]string, 0, len(paragraph.Children))
	for _, child := range paragraph.Children {
		value := attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value()
		parts = append(parts, strings.TrimSpace(child.Type+" "+child.Text+value))
	}
	return strings.Join(parts, ", ")
}

// hardBreakGridTree is base, whose first paragraph holds the text x and a hard break, with after
// following them: the browser editor's half of the test builds a row's tree from the golden so.
func hardBreakGridTree(base *Node, after []*Node) *Node {
	tree := cloneNode(base)
	paragraph := firstNodeOfType(tree, "paragraph")
	for _, node := range after {
		paragraph.Children = append(paragraph.Children, cloneNode(node))
	}
	return tree
}
