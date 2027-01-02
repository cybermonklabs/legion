package pmdoc

import (
	"encoding/json"
	"fmt"
	"html"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var orderedMarker = regexp.MustCompile(`(?m)^\d+\.\s*`)
var spanTag = regexp.MustCompile(`</?span(?:\s[^>]*)?>`)
var linkWithDestination = regexp.MustCompile(`(\\?\[(?:[^\[\]\\]|\\.)*\])\([^)]*\)`)
var setextEquals = regexp.MustCompile(`(?m)^([ >]*)=+[ \t]*$`)
var emptyAttribute = regexp.MustCompile(`(\s[A-Za-z][\w-]*)=""`)

func TestRenderMatchesMilkdownForFixtures(t *testing.T) {
	t.Parallel()
	for _, fx := range loadFixtures(t) {
		t.Run(fx.Name, func(t *testing.T) {
			doc, err := FromJSON(fx.PMJSON)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			if plain(got) != plain(fx.RenderedByMilkdown) {
				t.Fatalf("text content differs\n got: %q\nwant: %q\nplain got: %q\nplain want: %q", got, fx.RenderedByMilkdown, plain(got), plain(fx.RenderedByMilkdown))
			}
		})
	}
}

func TestRenderKeepsTheListsThatOnlyThePageMakes(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/lists-made-in-the-page.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name   string          `json:"name"`
		PMJSON json.RawMessage `json:"pm_json"`
		Page   string          `json:"page"`
		Server string          `json:"server"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("testdata/lists-made-in-the-page.json holds no document")
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			doc, err := FromJSON(row.PMJSON)
			if err != nil {
				t.Fatal(err)
			}
			if got := mustRender(t, doc); got != row.Server {
				t.Errorf("Render() = %q, want %q", got, row.Server)
			}
			stored := map[string]string{}
			for _, text := range []string{row.Page, row.Server} {
				read, err := ParseForWrite(text, nil)
				if err != nil {
					t.Fatalf("ParseForWrite(%q): %v", text, err)
				}
				if err := RefuseMisreadDocument(read); err != nil {
					t.Errorf("a write of %q is refused: %v", text, err)
				}
				stored[text] = mustRender(t, read)
			}
			if stored[row.Page] != stored[row.Server] {
				t.Errorf("the page's text is stored as %q and the server's as %q", stored[row.Page], stored[row.Server])
			}
		})
	}
}

func TestRenderEmphasisAndEmoji(t *testing.T) {
	t.Parallel()
	doc, err := FromJSON([]byte(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"Some "},{"type":"text","text":"bold","marks":[{"type":"strong"}]},{"type":"text","text":" 😀 end"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	md, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if md != "Some **bold** 😀 end\n" {
		t.Fatalf("md = %q", md)
	}
}

func TestRenderEmptyDocumentPreservesProofParagraph(t *testing.T) {
	t.Parallel()
	want := &Node{Type: "doc", Children: []*Node{{Type: "paragraph"}}}
	parsed, err := Parse("")
	if err != nil {
		t.Fatal(err)
	}
	if !parsed.Equal(want) {
		t.Fatalf("Parse(\"\") = %#v, want %#v", parsed, want)
	}
	markdown, err := Render(parsed)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "" {
		t.Fatalf("Render(Parse(\"\")) = %q, want empty markdown", markdown)
	}
	reparsed, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !reparsed.Equal(want) {
		t.Fatal("Parse(Render(Parse(\"\"))) lost the empty paragraph")
	}
}

func TestRenderHardBreakUsesBackslash(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{
		Type: "paragraph",
		Children: []*Node{
			{Type: "text", Text: "Before"},
			{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}},
			{Type: "text", Text: "after"},
		},
	}}}
	got, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if got != "Before\\\nafter\n" {
		t.Fatalf("Render(hardbreak) = %q", got)
	}
}

func TestALineBreakThatEndsItsTextblockIsLeftOut(t *testing.T) {
	t.Parallel()
	hello, inside := typedText("hello"), []*Node{typedText("a"), typedLineBreak, typedText("b")}
	italic := []*Node{typedText("hello "), typedText("there", typedItalic)}
	storesAndReadsBack(t, []typedRow{
		{"a paragraph", "x\n", []*Node{hello, typedLineBreak}, "hello\n", []*Node{hello}},
		{"a quote", "> x\n", []*Node{hello, typedLineBreak}, "> hello\n", []*Node{hello}},
		{"a list item", "- x\n- next\n", []*Node{hello, typedLineBreak}, "- hello\n- next\n", []*Node{hello}},
		{"a table cell", "| h |\n| --- |\n| x |\n", []*Node{hello, typedLineBreak}, "| h |\n| --- |\n| hello |\n", []*Node{hello}},
		{"two breaks", "x\n", []*Node{hello, typedLineBreak, typedLineBreak}, "hello\n", []*Node{hello}},
		{"last words in italic", "x\n", append(slices.Clone(italic), typedLineBreak), "hello *there*\n", italic},
		{"a break inside too", "x\n", append(slices.Clone(inside), typedLineBreak), "a\\\nb\n", inside},
		{"a level-one heading", "# x\n", []*Node{hello, typedLineBreak}, "# hello\n", []*Node{hello}},
		{"a level-one heading with a break inside too", "# x\n", append(slices.Clone(inside), typedLineBreak), "a\\\nb\n===\n", inside},
		{"a level-two heading", "## x\n", []*Node{hello, typedLineBreak}, "## hello\n", []*Node{hello}},
		{"a level-three heading", "### x\n", []*Node{hello, typedLineBreak}, "### hello\n", []*Node{hello}},
		{"a level-six heading", "###### x\n", []*Node{hello, typedLineBreak}, "###### hello\n", []*Node{hello}},
		{"nothing else in a document", "x\n", []*Node{typedLineBreak}, "", nil},
		{"nothing else in a list item", "- x\n- next\n", []*Node{typedLineBreak, typedLineBreak}, "- \n- next\n", nil},
		{"nothing else in a heading", "# x\n", []*Node{typedLineBreak}, "# \n", nil},
	})
	html := func(value string) *Node {
		return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
	}
	tag := html("<br>")
	for _, row := range []typedRow{
		{"a tag, which alone on its line is block HTML", "x\n", []*Node{tag, typedLineBreak}, "<br>\\\n\n", nil},
		{"a tag alone in a list item, and two breaks", "- x\n- next\n", []*Node{tag, typedLineBreak, typedLineBreak}, "- <br>\\\n  \\\n  \n- next\n", nil},
		{"a tag alone in a heading", "# x\n", []*Node{tag, typedLineBreak}, "# <br>\n", nil},
		{"a tag of two lines in a heading, which no heading of one line holds", "# x\n", []*Node{hello, html("<b\nc>"), typedLineBreak}, "hello<b\nc>\\\n\n===\n", nil},
		{"a tag and a word", "x\n", []*Node{tag, hello, typedLineBreak}, "<br>hello\n", nil},
	} {
		row.stores(t)
	}
}

var (
	typedLineBreak = &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
	typedBold      = Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}
	typedStruck    = Mark{Type: "strike_through"}
	typedItalic    = Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some("*")}}}
)

type typedRow struct {
	name, place string
	typed       []*Node
	stored      string
	reads       []*Node
}

func typedText(value string, marks ...Mark) *Node {
	return &Node{Type: "text", Text: value, Marks: marks}
}

func (row typedRow) holding(t *testing.T, inline []*Node) *Node {
	t.Helper()
	doc, err := Parse(row.place)
	if err != nil {
		t.Fatalf("%s: Parse(%q): %v", row.name, row.place, err)
	}
	Walk(doc, func(node *Node) bool {
		if len(node.Children) == 1 && node.Children[0].Text == "x" {
			node.Children = inline
			return false
		}
		return true
	})
	return doc
}

func (row typedRow) stores(t *testing.T) string {
	t.Helper()
	stored := mustRender(t, row.holding(t, row.typed))
	if stored != row.stored {
		t.Errorf("%s is stored as %q, want %q", row.name, stored, row.stored)
	}
	return stored
}

func storesAndReadsBack(t *testing.T, rows []typedRow) {
	t.Helper()
	stored := make([]string, len(rows))
	for index, row := range rows {
		stored[index] = row.stores(t)
	}
	readings := engineReadings(t, stored)
	for index, row := range rows {
		want := row.holding(t, row.reads)
		document, documentErr := Parse(stored[index])
		upload, uploadErr := ParseForWrite(stored[index], nil)
		for _, reading := range []struct {
			by   string
			tree *Node
			err  error
		}{{"the document reader", document, documentErr}, {"the upload's reader", upload, uploadErr}, {"the browser editor", readings[index], nil}} {
			if reading.tree == nil {
				t.Errorf("%s: %s does not read %q (%v)", row.name, reading.by, stored[index], reading.err)
			} else if err := autolinkReadsBack(want, reading.tree); err != nil {
				t.Errorf("%s: %s reads %q otherwise than it was typed: %v", row.name, reading.by, stored[index], err)
			}
		}
		if document != nil {
			again := mustRender(t, document)
			if back, err := Parse(again); err != nil {
				t.Errorf("%s: what the document reader reads in %q is written as %q, which it does not read: %v", row.name, stored[index], again, err)
			} else if err := autolinkReadsBack(document, back); err != nil {
				t.Errorf("%s: what the document reader reads in %q is written as %q, which reads otherwise: %v", row.name, stored[index], again, err)
			}
		}
	}
}

func TestRenderTableCellEscapesPipes(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{
		Type: "table",
		Children: []*Node{
			{Type: "table_header_row", Children: []*Node{{Type: "table_header", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "head|er"}}}}}}},
			{Type: "table_row", Children: []*Node{{Type: "table_cell", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "cel|l"}}}}}}},
		},
	}}}
	got, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if got != "| head\\|er |\n| --- |\n| cel\\|l |\n" {
		t.Fatalf("Render(table) = %q", got)
	}
}

func TestRenderTableCellParagraph(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{
		Type: "table",
		Children: []*Node{
			{Type: "table_header_row", Children: []*Node{{Type: "table_header", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "header"}}}}}}},
			{Type: "table_row", Children: []*Node{{Type: "table_cell", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "cell"}}}}}}},
		},
	}}}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "| header |\n| --- |\n| cell |\n" {
		t.Fatalf("Render(table) = %q", markdown)
	}
}

var typedFenceRun = regexp.MustCompile(`(?m)^(\s*):{3,}`)

func plain(markdown string) string {
	markdown = typedFenceRun.ReplaceAllString(markdown, "$1:::")
	markdown = emptyAttribute.ReplaceAllString(markdown, "$1")
	markdown = setextEquals.ReplaceAllString(markdown, "$1=")
	markdown = html.UnescapeString(markdown)
	markdown = orderedMarker.ReplaceAllString(markdown, "")
	markdown = spanTag.ReplaceAllString(markdown, "")
	markdown = linkWithDestination.ReplaceAllStringFunc(markdown, func(link string) string {
		if strings.HasPrefix(link, `\`) {
			return link
		}
		return linkWithDestination.ReplaceAllString(link, "$1")
	})
	markdown = strings.NewReplacer("\\", "", "*", "", "_", "", "~", "", "`", "", "#", "", ">", "", "<", "", "-", "", "|", "", "[", "", "]", "", "(", "", ")", "").Replace(markdown)
	return strings.Join(strings.Fields(markdown), " ")
}

func TestRenderTableEscapedPipeMapsToFlattenedText(t *testing.T) {
	t.Parallel()
	doc, err := Parse("| a\\|b |\n| :--- |\n| body |\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "| a\\|b |\n| :--- |\n| body |\n" {
		t.Fatalf("Render(table) = %q", markdown)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Equal(doc) {
		got, _ := back.JSON()
		want, _ := doc.JSON()
		t.Fatalf("Parse(Render(table)) changed escaped-pipe text\n got: %s\nwant: %s", got, want)
	}
	r, err := FindQuote(doc, "a|b", nil)
	if err != nil {
		t.Fatal(err)
	}
	if r != (Range{From: 4, To: 7}) {
		t.Fatalf("FindQuote(a|b) = %v", r)
	}
}

func TestRenderEscapesLiteralMarkdownText(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{
		Type: "text",
		Text: "literal **not bold** and `not code` and [not link](x) < & |",
	}}}}}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	want := "literal \\*\\*not bold\\*\\* and \\`not code\\` and \\[not link]\\(x) < & |\n"
	if markdown != want {
		t.Fatalf("Render() = %q, want %q", markdown, want)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Equal(doc) {
		t.Fatalf("Parse(Render()) = %#v, want %#v", back, doc)
	}
}

func TestRenderEscapesATagThatSeveralTextsSpell(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
		typedText(`see <a title="x `), typedText("y", Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}), typedText(` z">`),
	}}}}
	const want = "see \\<a title=\"x **y** z\">\n"
	markdown, err := Render(doc)
	if err != nil || markdown != want {
		t.Fatalf("Render() = %q (%v), want %q", markdown, err, want)
	}
	if back, err := Parse(markdown); err != nil || !back.Equal(doc) {
		t.Fatalf("Parse(Render()) = %#v (%v), want %#v", back, err, doc)
	}
}

func TestRenderEscapesOrderedListLookingParagraphs(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{
		Type: "text",
		Text: "1. not a list\n2) also not a list",
	}}}}}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "1\\. not a list\\\n2\\) also not a list\n" {
		t.Fatalf("Render() = %q", markdown)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	want := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: "1. not a list"},
		{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}},
		{Type: "text", Text: "2) also not a list"},
	}}}}
	if !back.Equal(want) {
		t.Fatalf("Parse(Render()) = %#v, want %#v", back, want)
	}
}

func TestRenderLeavesOrdinaryProseUnescaped(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{
		Type: "text",
		Text: "It's ordinary: prose - with [brackets], | pipes, and < 2.",
	}}}}}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(markdown, "\\") {
		t.Fatalf("Render() over-escaped ordinary prose: %q", markdown)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Equal(doc) {
		t.Fatalf("Parse(Render()) = %#v, want %#v", back, doc)
	}
}

func TestRenderBareURLLinkAsAutolinkLiteral(t *testing.T) {
	t.Parallel()
	const url = "https://example.com/docs"
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: "see "},
		{Type: "text", Text: url, Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(url), Title: Null[string]()}}}}},
	}}}}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "see https://example.com/docs\n" {
		t.Fatalf("Render() = %q", markdown)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Equal(doc) {
		t.Fatalf("Parse(Render()) = %#v, want %#v", back, doc)
	}
}

func TestAWWWTextIsABareLinkOnlyToItsHTTPAddress(t *testing.T) {
	t.Parallel()
	const text = "www.example.com"
	for href, want := range map[string]bool{"http://" + text: true, text: false, "https://" + text: false} {
		node := typedLink(text, href)
		if got := isBareWWWLink(node, node.Marks, false); got != want {
			t.Errorf("isBareWWWLink(%q to %q) = %t, want %t", text, href, got, want)
		}
	}
}

func TestRenderKeepsNonAutolinkURLAsExplicitLink(t *testing.T) {
	t.Parallel()
	const url = "https://example.com/a b"
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{
		Type: "text", Text: url, Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(url), Title: Null[string]()}}}},
	}}}}}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "[https://example.com/a b](<https://example.com/a b>)\n" {
		t.Fatalf("Render() = %q", markdown)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Equal(doc) {
		t.Fatalf("Parse(Render()) = %#v, want %#v", back, doc)
	}
}

func TestRenderDoesNotEscapeExplicitURLLinkLabel(t *testing.T) {
	t.Parallel()
	const url = "https://example.com/x"
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{
		Type: "text", Text: url, Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(url), Title: Some("title")}}}},
	}}}}}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "[https://example.com/x](https://example.com/x \"title\")\n" {
		t.Fatalf("Render() = %q", markdown)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Equal(doc) {
		t.Fatalf("Parse(Render()) = %#v, want %#v", back, doc)
	}
}

func TestRenderFencesInlineCodeContainingBackticks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "internal", text: "a ` b", want: "``a ` b``\n"},
		{name: "edges", text: "`edge`", want: "`` `edge` ``\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{
				Type: "text", Text: test.text, Marks: []Mark{{Type: "inlineCode"}},
			}}}}}
			markdown, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("Render() = %q, want %q", markdown, test.want)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatal(err)
			}
			if !back.Equal(doc) {
				t.Fatalf("Parse(Render()) = %#v, want %#v", back, doc)
			}
		})
	}
}

func TestRenderPadsInlineCodeSurroundedBySpaces(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{
		Type: "text", Text: " x ", Marks: []Mark{{Type: "inlineCode"}},
	}}}}}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "`  x  `\n" {
		t.Fatalf("Render() = %q", markdown)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Equal(doc) {
		t.Fatalf("Parse(Render()) = %#v, want %#v", back, doc)
	}
}

func TestRenderEscapesLinkDelimiters(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{
		Type: "text",
		Text: "label",
		Marks: []Mark{{
			Type:  "link",
			Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com/a(b)"), Title: Some(`say "hi"`)}},
		}},
	}}}}}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	want := `[label](<https://example.com/a(b)> "say \"hi\"")` + "\n"
	if markdown != want {
		t.Fatalf("Render() = %q, want %q", markdown, want)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Equal(doc) {
		got, _ := back.JSON()
		want, _ := doc.JSON()
		t.Fatalf("Parse(Render())\n got: %s\nwant: %s", got, want)
	}
}

func TestRenderFencesCodeBlockContainingFence(t *testing.T) {
	t.Parallel()
	doc, err := Parse("````markdown\n```\nexample\n```\n````\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "````markdown\n```\nexample\n```\n````\n" {
		t.Fatalf("Render() = %q", markdown)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Equal(doc) {
		t.Fatalf("Parse(Render()) = %#v, want %#v", back, doc)
	}
}

func TestRenderEscapesImageDelimiters(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{
		Type: "image",
		Attrs: Attrs{Core: ImageAttrs{
			Alt:   Some("a]b"),
			Src:   Some("https://example.com/a (b)"),
			Title: Some(`say "hi"`),
		}},
	}}}}}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	want := `![a\]b](<https://example.com/a (b)> "say \"hi\"")` + "\n"
	if markdown != want {
		t.Fatalf("Render() = %q, want %q", markdown, want)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Equal(doc) {
		got, _ := back.JSON()
		want, _ := doc.JSON()
		t.Fatalf("Parse(Render())\n got: %s\nwant: %s", got, want)
	}
}

func TestRenderWritesALinkedImage(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, want string }{
		{"neither title", "[![x](i.png)](https://u.com)\n", "[![x](i.png)](https://u.com)\n"},
		{"the image's title", "[![x](i.png \"image title\")](https://u.com)\n", "[![x](i.png \"image title\")](https://u.com)\n"},
		{"the link's title", "[![x](i.png)](https://u.com \"link title\")\n", "[![x](i.png)](https://u.com \"link title\")\n"},
		{"both titles", "[![x](i.png \"image title\")](https://u.com \"link title\")\n", "[![x](i.png \"image title\")](https://u.com \"link title\")\n"},
		{"an angle destination", "[![x](i.png)](<https://u.com/a b>)\n", "[![x](i.png)](<https://u.com/a b>)\n"},
		{"titles holding a quote, a backslash and an ampersand", "[![x](i.png \"a \\\"q\\\" \\\\ & b\")](https://u.com \"c \\\"q\\\" \\\\ & d\")\n", "[![x](i.png \"a \\\"q\\\" \\\\ & b\")](https://u.com \"c \\\"q\\\" \\\\ & d\")\n"},
		{"a link title holding a character reference's characters", "[![x](i.png)](https://u.com \"a \\&amp; b\")\n", "[![x](i.png)](https://u.com \"a \\&amp; b\")\n"},
		{"a link title holding one line feed", "[![x](i.png)](https://u.com \"a&#10;b\")\n", "[![x](i.png)](https://u.com \"a&#10;b\")\n"},
		{"a link title holding two line feeds in a row", "[![x](i.png)](https://u.com \"a&#10;&#10;b\")\n", "[![x](i.png)](https://u.com \"a&#10;&#10;b\")\n"},
		{"a link title holding a carriage return", "[![x](i.png)](https://u.com \"a&#13;b\")\n", "[![x](i.png)](https://u.com \"a&#13;b\")\n"},
		{"a link title holding a raw line feed", "[![x](i.png)](https://u.com \"a\nb\")\n", "[![x](i.png)](https://u.com \"a&#10;b\")\n"},
		{"an image title holding two line feeds in a row", "[![x](i.png \"a&#10;&#10;b\")](https://u.com)\n", "[![x](i.png \"a&#10;&#10;b\")](https://u.com)\n"},
		{"a heading", "## A heading [![x](i.png \"image title\")](https://u.com \"link&#10;title\")\n", "## A heading [![x](i.png \"image title\")](https://u.com \"link&#10;title\")\n"},
		{"a table cell", "| Linked image | Cell |\n| --- | --- |\n| [![x](i.png \"image \\| title\")](https://u.com/a\\|b \"link \\| title\") | after |\n", "| Linked image | Cell |\n| --- | --- |\n| [![x](i.png \"image \\| title\")](https://u.com/a\\|b \"link \\| title\") | after |\n"},
		{"a list item", "- An item [![x](i.png)](https://u.com \"link title\")\n", "- An item [![x](i.png)](https://u.com \"link title\")\n"},
		{"a quote", "> A quote [![x](i.png)](https://u.com \"link title\")\n", "> A quote [![x](i.png)](https://u.com \"link title\")\n"},
		{"after text ending in !", "Wow\\![![x](i.png)](https://u.com)\n", "Wow\\![![x](i.png)](https://u.com)\n"},
		{"after bold text ending in !", "**Wow!**[![x](i.png)](https://u.com)\n", "**Wow!**[![x](i.png)](https://u.com)\n"},
		{"side by side", "[![a](a.png)](https://a.com)[![b](b.png)](https://b.com)\n", "[![a](a.png)](https://a.com)[![b](b.png)](https://b.com)\n"},
		{"beside a text link to the same address", "[![x](i.png)](https://u.com)[the same address](https://u.com)\n", "[![x](i.png)](https://u.com)[the same address](https://u.com)\n"},
		{"a mark around the link", "**[![x](i.png)](https://u.com)**\n", "[![x](i.png)](https://u.com)\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := ParseForWrite(test.markdown, nil)
			if err != nil {
				t.Fatalf("ParseForWrite(%q) = %v", test.markdown, err)
			}
			markdown, err := Render(doc)
			if err != nil || markdown != test.want {
				t.Fatalf("Render(ParseForWrite(%q)) = %q, %v, want %q", test.markdown, markdown, err, test.want)
			}
			back, err := ParseForWrite(markdown, nil)
			if err != nil || !back.Equal(doc) {
				got, _ := back.JSON()
				want, _ := doc.JSON()
				t.Fatalf("ParseForWrite(%q) = %s, %v, want %s", markdown, got, err, want)
			}
		})
	}
	blocks := []struct{ name, template string }{
		{"paragraph", "X\n"},
		{"heading", "## X\n"},
		{"table cell", "| h |\n| --- |\n| X |\n"},
		{"list item", "- X\n"},
		{"quote", "> X\n"},
	}
	in := func(t *testing.T, template, inline string, set func(*Node)) *Node {
		t.Helper()
		doc, err := Parse(strings.Replace(template, "X", inline, 1))
		if err != nil {
			t.Fatal(err)
		}
		Walk(doc, func(node *Node) bool {
			set(node)
			return true
		})
		return doc
	}
	for _, title := range []struct{ value, written string }{
		{"a\nb", "a&#10;b"},
		{"a\n\nb", "a&#10;&#10;b"},
		{"a\rb", "a&#13;b"},
	} {
		for _, block := range blocks {
			t.Run(block.name+"/"+title.written, func(t *testing.T) {
				linked := in(t, block.template, "[![x](i.png)](https://u.com)", func(node *Node) {
					if node.Type == "image" {
						node.Attrs = attrsWithJSONValue(t, node, "linkTitle", title.value)
					}
				})
				want := strings.Replace(block.template, "X", "[![x](i.png)](https://u.com \""+title.written+"\")", 1)
				markdown, err := Render(linked)
				if err != nil || markdown != want {
					t.Fatalf("the linked image renders %q, %v, want %q", markdown, err, want)
				}
				back, err := ParseForWrite(markdown, nil)
				if err != nil || !back.Equal(linked) {
					got, _ := back.JSON()
					wanted, _ := linked.JSON()
					t.Fatalf("ParseForWrite(%q) = %s, %v, want %s", markdown, got, err, wanted)
				}
				for _, other := range []struct {
					name, inline, want string
					set                func(*Node)
				}{
					{"a text link's title", "[x](https://u.com)", "[x](https://u.com \"" + title.written + "\")", func(node *Node) {
						for index, mark := range node.Marks {
							if mark.Type == "link" {
								node.Marks[index].Attrs = MarkAttrs{Core: LinkAttrs{Href: Some("https://u.com"), Title: Some(title.value)}}
							}
						}
					}},
					{"an image's own title", "![x](i.png)", "![x](i.png \"" + title.written + "\")", func(node *Node) {
						if node.Type == "image" {
							node.Attrs = attrsWithJSONValue(t, node, "title", title.value)
						}
					}},
				} {
					want := strings.Replace(block.template, "X", other.want, 1)
					if markdown, err := Render(in(t, block.template, other.inline, other.set)); err != nil || markdown != want {
						t.Errorf("%s renders %q, %v, want %q", other.name, markdown, err, want)
					}
				}
			})
		}
	}
}

func attrsWithJSONValue(t *testing.T, node *Node, name string, value any) Attrs {
	t.Helper()
	raw, err := node.JSON()
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	attrs, _ := decoded["attrs"].(map[string]any)
	if attrs == nil {
		attrs = map[string]any{}
	}
	attrs[name] = value
	decoded["attrs"] = attrs
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	back, err := FromJSON(encoded)
	if err != nil {
		t.Fatal(err)
	}
	return back.Attrs
}

func TestRenderPrefixesNestedCodeBlockLines(t *testing.T) {
	t.Parallel()
	doc, err := Parse("> - item\n>\n>       code\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Equal(doc) {
		got, _ := back.JSON()
		want, _ := doc.JSON()
		t.Fatalf("Parse(Render()) differs\n got: %s\nwant: %s\nmarkdown:\n%s", got, want, markdown)
	}
}

func TestRenderParseRoundTripPreservesTableCellPipes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		markdown      string
		htmlValue     string
		footnoteLabel string
		linkHref      string
	}{
		{
			name:     "text",
			markdown: "| header |\n| :--- |\n| one\\|two |\n",
		},
		{
			name:     "inline code",
			markdown: "| header |\n| :--- |\n| `one\\|two` |\n",
		},
		{
			name:     "emphasis",
			markdown: "| header |\n| :--- |\n| **one\\|two** |\n",
		},
		{
			name:     "link text",
			markdown: "| header |\n| :--- |\n| [one\\|two](https://example.test) |\n",
		},
		{
			name:     "link destination",
			markdown: "| header |\n| :--- |\n| [label](https://example.test/one\\|two) |\n",
			linkHref: "https://example.test/one|two",
		},
		{
			name:     "link title",
			markdown: "| header |\n| :--- |\n| [label](https://example.test \"one\\|two\") |\n",
		},
		{
			name:     "autolink-shaped link",
			markdown: "| header |\n| :--- |\n| [https://example.test/one\\|two](https://example.test/one\\|two) |\n",
			linkHref: "https://example.test/one|two",
		},
		{
			name:     "image alt",
			markdown: "| header |\n| :--- |\n| ![one\\|two](https://example.test/image.png) |\n",
		},
		{
			name:     "image destination",
			markdown: "| header |\n| :--- |\n| ![image](https://example.test/one\\|two.png) |\n",
		},
		{
			name:     "image title",
			markdown: "| header |\n| :--- |\n| ![image](https://example.test/image.png \"one\\|two\") |\n",
		},
		{
			name:      "raw HTML attribute",
			markdown:  "| header |\n| :--- |\n| <span data-label=\"one&#124;two\">text</span> |\n",
			htmlValue: "<span data-label=\"one&#124;two\">",
		},
		{
			name:          "footnote label",
			markdown:      "| header |\n| :--- |\n| [^one\\|two] |\n\n[^one\\|two]: note\n",
			footnoteLabel: "one|two",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := Parse(tc.markdown)
			if err != nil {
				t.Fatalf("parse table: %v", err)
			}
			if tc.htmlValue != "" {
				if got := tableCellHTMLValue(doc); got != tc.htmlValue {
					t.Fatalf("table HTML value = %q, want %q", got, tc.htmlValue)
				}
			}
			if tc.linkHref != "" {
				if got := tableCellLinkHref(doc); got != tc.linkHref {
					t.Fatalf("table link href = %q, want %q", got, tc.linkHref)
				}
			}
			if tc.footnoteLabel != "" {
				if got := footnoteLabelsInDocument(doc); len(got) != 2 || got[0] != tc.footnoteLabel || got[1] != tc.footnoteLabel {
					t.Fatalf("footnote labels = %q, want two %q labels", got, tc.footnoteLabel)
				}
			}
			rendered, err := Render(doc)
			if err != nil {
				t.Fatalf("render table: %v", err)
			}
			if rendered != tc.markdown {
				t.Fatalf("rendered table = %q, want %q", rendered, tc.markdown)
			}
			reparsed, err := Parse(rendered)
			if err != nil {
				t.Fatalf("reparse rendered table: %v", err)
			}
			if !doc.Equal(reparsed) {
				got, _ := reparsed.JSON()
				want, _ := doc.JSON()
				t.Fatalf("Parse(Render(Parse(table))) changed the tree\n got: %s\nwant: %s", got, want)
			}
		})
	}
}

func tableCellHTMLValue(doc *Node) string {
	return attrsOf[HTMLAttrs](doc.Children[0].Children[1].Children[0].Children[0].Children[0].Attrs.Core).Value.Value()
}

func tableCellLinkHref(doc *Node) string {
	return attrsOf[LinkAttrs](doc.Children[0].Children[1].Children[0].Children[0].Children[0].Marks[0].Attrs.Core).Href.Value()
}

func footnoteLabelsInDocument(doc *Node) []string {
	var labels []string
	walk(doc, func(node *Node, _ []int, _, _ int) bool {
		if node.Type == "footnote_reference" || node.Type == "footnote_definition" {
			labels = append(labels, attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value())
		}
		return true
	})
	return labels
}

func TestRenderParseRoundTripPreservesNonTableEntities(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		markdown string
	}{
		{
			name:     "entity-bearing link destination",
			markdown: "[x](https://example.test/one&amp;amp;two)\n",
		},
		{
			name:     "raw HTML attribute",
			markdown: "<span data-label=\"one&#124;two\">text</span>\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := Parse(tc.markdown)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			rendered, err := Render(doc)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			if rendered != tc.markdown {
				t.Fatalf("rendered = %q, want %q", rendered, tc.markdown)
			}
			reparsed, err := Parse(rendered)
			if err != nil {
				t.Fatalf("reparse: %v", err)
			}
			if !doc.Equal(reparsed) {
				got, _ := reparsed.JSON()
				want, _ := doc.JSON()
				t.Fatalf("Parse(Render(Parse())) changed the tree\n got: %s\nwant: %s", got, want)
			}
		})
	}
}

func TestRenderTableLinkDestinationPreservesLiteralBackslashBeforePipe(t *testing.T) {
	t.Parallel()
	markdown := "| header |\n| :--- |\n| [label](https://example.test/one" + strings.Repeat("\\", 3) + "|two) |\n"
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatalf("parse table: %v", err)
	}
	if got := tableCellLinkHref(doc); got != "https://example.test/one\\|two" {
		t.Fatalf("table link href = %q, want a literal backslash before the pipe", got)
	}
	rendered, err := Render(doc)
	if err != nil {
		t.Fatalf("render table: %v", err)
	}
	if rendered != markdown {
		t.Fatalf("rendered table = %q, want %q", rendered, markdown)
	}
	reparsed, err := Parse(rendered)
	if err != nil {
		t.Fatalf("reparse table: %v", err)
	}
	if !doc.Equal(reparsed) {
		t.Fatal("Parse(Render(Parse(table))) lost the literal backslash")
	}
}

func TestRenderTableHTMLPipeCanonicalizesToEntity(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{
		Type: "table",
		Children: []*Node{
			{Type: "table_header_row", Children: []*Node{{Type: "table_header", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "header"}}}}}}},
			{Type: "table_row", Children: []*Node{{Type: "table_cell", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(`<span data-label="one|two">`)}}}}}}}}},
		},
	}}}
	rendered, err := Render(doc)
	if err != nil {
		t.Fatalf("render table: %v", err)
	}
	const want = "| header |\n| --- |\n| <span data-label=\"one&#124;two\"> |\n"
	if rendered != want {
		t.Fatalf("rendered table = %q, want %q", rendered, want)
	}
	parsed, err := Parse(rendered)
	if err != nil {
		t.Fatalf("parse canonical table: %v", err)
	}
	if got := tableCellHTMLValue(parsed); got != `<span data-label="one&#124;two">` {
		t.Fatalf("canonical HTML value = %q", got)
	}
	rerendered, err := Render(parsed)
	if err != nil {
		t.Fatalf("rerender canonical table: %v", err)
	}
	if rerendered != want {
		t.Fatalf("rerendered table = %q, want %q", rerendered, want)
	}
}

func TestRenderTableAutolinkPreservesHref(t *testing.T) {
	t.Parallel()
	markdown := "| header |\n| :--- |\n| <https://example.test/one\\|two> |\n"
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatalf("parse table: %v", err)
	}
	if got := tableCellLinkHref(doc); got != "https://example.test/one\\|two" {
		t.Fatalf("autolink href = %q, want a literal backslash before the pipe", got)
	}
	want := "| header |\n| :--- |\n| [https://example.test/one" + strings.Repeat("\\", 3) + "|two](https://example.test/one" + strings.Repeat("\\", 3) + "|two) |\n"
	rendered, err := Render(doc)
	if err != nil {
		t.Fatalf("render table: %v", err)
	}
	if rendered != want {
		t.Fatalf("rendered table = %q, want %q", rendered, want)
	}
	reparsed, err := Parse(rendered)
	if err != nil {
		t.Fatalf("reparse table: %v", err)
	}
	if !doc.Equal(reparsed) {
		t.Fatal("Parse(Render(Parse(table))) changed the autolink href")
	}
}

func TestNoUnrenderedSchemaMarkChangesTheMarkdown(t *testing.T) {
	t.Parallel()
	const head, marked, tail = "Use snake_", "case here. see [x]", "(y)"
	whole := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: head + marked + tail},
	}}}}
	want, err := Render(whole)
	if err != nil {
		t.Fatal(err)
	}
	for markType := range active.Load().marks {
		if renderedMarkTypes[markType] {
			continue
		}
		t.Run(markType, func(t *testing.T) {
			marks := []Mark{{Type: markType, Attrs: decodeMarkAttrs(markType, map[string]any{"id": "m1", "by": "user:alice"}, false)}}
			split := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
				{Type: "text", Text: head},
				{Type: "text", Text: marked, Marks: marks},
				{Type: "text", Text: tail},
			}}}}
			markdown, err := Render(split)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != want {
				t.Fatalf("Render() with a %s mark = %q, want the unmarked %q", markType, markdown, want)
			}
		})
	}
}

func TestRenderIsTheSameWhereverAnAnchorMarkSplitsText(t *testing.T) {
	t.Parallel()
	comment := []Mark{{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Some("user:alice")}}}}
	ask := []Mark{{Type: "dispatchAsk", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("a1"), By: Some("user:alice")}}}}
	for _, test := range []struct {
		name string
		runs []*Node
		want string
	}{
		{
			name: "a comment on the end of a word",
			runs: []*Node{{Type: "text", Text: "Use snake_"}, {Type: "text", Text: "case", Marks: comment}, {Type: "text", Text: " here."}},
			want: "Use snake_case here.\n",
		},
		{
			name: "a comment ending between a link's brackets and its target",
			runs: []*Node{{Type: "text", Text: "see [x]", Marks: comment}, {Type: "text", Text: "(y) here."}},
			want: "see \\[x]\\(y) here.\n",
		},
		{
			name: "an ask on the start of a word",
			runs: []*Node{{Type: "text", Text: "Rename the "}, {Type: "text", Text: "user", Marks: ask}, {Type: "text", Text: "_id column."}},
			want: "Rename the user_id column.\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: test.runs}}}
			markdown, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("Render() = %q, want %q", markdown, test.want)
			}
		})
	}
}

func TestTwoTreesRenderAsOneWhereOnlyAnchorMarksTellThemApart(t *testing.T) {
	t.Parallel()
	tree := parsedDoc(t, "# Plan\n\nSay **bold words** and `code words` of [a link](https://u.test/a), then\\\n<b>stop</b> here.\n\n- one item\n- two items\n\n| key | value |\n| --- | --- |\n| snake_case | 2 |\n")
	marked := func(markType string) *Node {
		twin := cloneNode(tree)
		Walk(twin, func(node *Node) bool {
			var runs []*Node
			for _, child := range node.Children {
				if child.Type != "text" || len(child.Text) < 3 {
					runs = append(runs, child)
					continue
				}
				for at, text := range []string{child.Text[:1], child.Text[1 : len(child.Text)-1], child.Text[len(child.Text)-1:]} {
					run := &Node{Type: "text", Attrs: child.Attrs, Text: text, Marks: slices.Clone(child.Marks)}
					if at == 1 {
						AddMarks(run, []Mark{{Type: markType, Attrs: decodeMarkAttrs(markType, map[string]any{"id": "m1", "by": "user:alice"}, false)}})
					}
					runs = append(runs, run)
				}
			}
			node.Children = runs
			return true
		})
		return twin
	}
	changed := func(change func(tree *Node)) *Node {
		twin := cloneNode(tree)
		change(twin)
		return twin
	}
	paragraph := func(tree *Node) []*Node { return tree.Children[1].Children }
	for _, test := range []struct {
		name string
		twin *Node
		one  bool
	}{
		{name: "a comment in each text", twin: marked("proofComment"), one: true},
		{name: "a question in each text", twin: marked("dispatchAsk"), one: true},
		{name: "a suggestion in each text", twin: marked("proofSuggestion"), one: true},
		{name: "another block id", twin: changed(func(tree *Node) { tree.Children[1].SetID("another") })},
		{name: "an id that a page gave a heading", twin: changed(func(tree *Node) { nameHeadings(tree, "plan") })},
		{name: "another word", twin: changed(func(tree *Node) { paragraph(tree)[0].Text = "Write " })},
		{name: "words that are not bold", twin: changed(func(tree *Node) { paragraph(tree)[1].Marks = nil })},
		{name: "a link to another page", twin: changed(func(tree *Node) {
			for _, run := range paragraph(tree) {
				if HasMark(run, "link") {
					run.Marks = []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://u.test/b")}}}}
				}
			}
		})},
		{name: "a loose list", twin: changed(func(tree *Node) { setListSpread(tree.Children[2], Some(true)) })},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if tree.EqualWithBlockIDs(test.twin) {
				t.Fatal("the twin is the tree itself")
			}
			if one, back := tree.RendersAs(test.twin), test.twin.RendersAs(tree); one != test.one || back != test.one {
				t.Fatalf("the tree renders as its twin: %t, and the twin as the tree: %t, want %t", one, back, test.one)
			}
			if !test.one {
				return
			}
			markdown, offsets, layout, err := RenderWithLayout(tree)
			if err != nil {
				t.Fatal(err)
			}
			gotMarkdown, gotOffsets, gotLayout, err := RenderWithLayout(test.twin)
			if err != nil {
				t.Fatal(err)
			}
			if gotMarkdown != markdown || !reflect.DeepEqual(gotOffsets, offsets) || !reflect.DeepEqual(gotLayout, layout) {
				t.Errorf("the twin renders as %q with the offsets %v and the layout %+v, want %q, %v and %+v", gotMarkdown, gotOffsets, gotLayout, markdown, offsets, layout)
			}
		})
	}
}

func TestRenderKeepsTheBlocksOfATightListItem(t *testing.T) {
	t.Parallel()
	paragraph := func(value string) *Node {
		return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: value}}}
	}
	item := func(children ...*Node) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{
			{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Spread: Some(false)}}, Children: children},
			{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Spread: Some(false)}}, Children: []*Node{paragraph("next")}},
		}}}}
	}
	for name, test := range map[string]struct {
		doc  *Node
		want []string
	}{
		"two paragraphs":                              {item(paragraph("a"), paragraph("b")), []string{"paragraph", "paragraph"}},
		"three paragraphs":                            {item(paragraph("a"), paragraph("b"), paragraph("c")), []string{"paragraph", "paragraph", "paragraph"}},
		"a paragraph, a rule":                         {item(paragraph("a"), &Node{Type: "hr"}), []string{"paragraph", "hr"}},
		"a footnote, a paragraph":                     {item(paragraph("a"), footnoteDefinition("f", paragraph("x")), paragraph("b")), []string{"paragraph", "footnote_definition", "paragraph"}},
		"a footnote that ends in a list, a paragraph": {item(paragraph("a"), footnoteDefinition("f", paragraph("x"), bulletList(false, listItem(false, paragraph("y")))), paragraph("b")), []string{"paragraph", "footnote_definition", "paragraph"}},
	} {
		t.Run(name, func(t *testing.T) {
			markdown := mustRender(t, test.doc)
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			list := back.Children[0]
			if len(back.Children) != 1 || list.Type != "bullet_list" || len(list.Children) != 2 {
				t.Fatalf("Render() = %q, which reads back as %q", markdown, mustRender(t, back))
			}
			var got []string
			for _, child := range list.Children[0].Children {
				got = append(got, child.Type)
			}
			if strings.Join(got, ",") != strings.Join(test.want, ",") {
				t.Fatalf("Render() = %q, whose first item reads back holding %v, want %v", markdown, got, test.want)
			}
		})
	}
}

func TestRenderWritesOneBlankLineBetweenTheItemsOfALooseList(t *testing.T) {
	const callout = `:::callout{#c1 kind="note" title="T"}`
	rows := []struct {
		name, markdown, want string
		lists, items         []bool
	}{
		{name: "a bullet list", markdown: "- a\n\n- b\n\n- c\n", want: "- a\n\n- b\n\n- c\n",
			lists: []bool{true}, items: []bool{false, false, false}},
		{name: "a bullet list spread by one blank line", markdown: "- a\n- b\n\n- c\n", want: "- a\n\n- b\n\n- c\n",
			lists: []bool{true}, items: []bool{false, false, false}},
		{name: "an ordered list", markdown: "1. a\n\n2. b\n", want: "1. a\n\n2. b\n",
			lists: []bool{true}, items: []bool{false, false}},
		{name: "a list nested in an item", markdown: "- x\n  - a\n\n  - b\n", want: "- x\n  - a\n\n  - b\n",
			lists: []bool{false, true}, items: []bool{false, false, false}},
		{name: "a list in a typed block", markdown: callout + "\n- a\n\n- b\n:::\n", want: callout + "\n- a\n\n- b\n:::\n",
			lists: []bool{true}, items: []bool{false, false}},
		{name: "a list in a quote", markdown: "> - a\n>\n> - b\n", want: "> - a\n>\n> - b\n",
			lists: []bool{true}, items: []bool{false, false}},
		{name: "a list in a typed block in a quote", markdown: "> " + callout + "\n> - a\n>\n> - b\n> :::\n", want: "> " + callout + "\n> - a\n>\n> - b\n> :::\n",
			lists: []bool{true}, items: []bool{false, false}},
		{name: "a list in a footnote definition", markdown: "Text[^f].\n\n[^f]: - a\n\n    - b\n", want: "Text[^f].\n\n[^f]: - a\n\n    - b\n",
			lists: []bool{false}, items: []bool{true, false}},
		{name: "a list in a footnote definition in a quote", markdown: "> Text[^f].\n>\n> [^f]: - a\n>\n>     - b\n", want: "> Text[^f].\n>\n> [^f]: - a\n>\n>     - b\n",
			lists: []bool{false}, items: []bool{true, false}},
		{name: "in a quote, after an item ending in a list two blank lines spread", markdown: "> - a\n>   - n\n>\n>\n> - b\n", want: "> - a\n>   - n\n>\n>\n> - b\n",
			lists: []bool{false, true}, items: []bool{false, false, false}},
		{name: "in a quote and a footnote definition, after an item ending in a list two blank lines spread", markdown: "> Text[^f].\n>\n> [^f]: - a\n>       - n\n>\n>\n>     - b\n", want: "> Text[^f].\n>\n> [^f]: - a\n>       - n\n>\n>\n>     - b\n",
			lists: []bool{false, true}, items: []bool{false, false, false}},
		{name: "in a quote, after an item ending in a list its own lines spread", markdown: "> - a\n>   - b\n>\n>   - c\n> - z\n", want: "> - a\n>   - b\n>\n>   - c\n> - z\n",
			lists: []bool{false, true}, items: []bool{false, false, false, false}},
		{name: "in a quote, after an item holding only a footnote definition that two blank lines spread", markdown: "> - [^d]: d\n>\n>\n> - b\n", want: "> - [^d]: d\n>\n>\n> - b\n",
			lists: []bool{false}, items: []bool{true, false}},
		{name: "in a quote, after an item ending in a footnote definition that one blank line does not spread", markdown: "> - a\n>   [^d]: d\n>\n> - b\n", want: "> - a\n>   [^d]: d\n> - b\n",
			lists: []bool{false}, items: []bool{false, false}},
		{name: "after an empty item in a nested list", markdown: "- x\n  - a\n\n  - \n  - b\n\n  - c\n", want: "- x\n  - a\n\n  - \n  - b\n\n  - c\n",
			lists: []bool{false, true}, items: []bool{false, false, false, false, false}},
		{name: "after an empty item in a nested list in a quote", markdown: "> - x\n>   - a\n>\n>   - \n>   - b\n>\n>   - c\n", want: "> - x\n>   - a\n>\n>   - \n>   - b\n>\n>   - c\n",
			lists: []bool{false, true}, items: []bool{false, false, false, false, false}},
	}
	emptyItem := regexp.MustCompile(`^[> ]*(?:[-*+]|[0-9]+[.)]) $`)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			doc, err := Parse(row.markdown)
			if err != nil {
				t.Fatalf("Parse(%q): %v", row.markdown, err)
			}
			rendered := mustRender(t, doc)
			if rendered != row.want {
				t.Errorf("Render(Parse(%q)) = %q, want %q", row.markdown, rendered, row.want)
			}
			for number, line := range strings.Split(rendered, "\n") {
				if strings.HasSuffix(line, " ") && !emptyItem.MatchString(line) {
					t.Errorf("line %d of the rendering %q ends in a space: %q", number+1, rendered, line)
				}
			}
			back, err := Parse(row.want)
			if err != nil {
				t.Fatalf("Parse(%q): %v", row.want, err)
			}
			if !back.Equal(doc) {
				got, _ := back.JSON()
				want, _ := doc.JSON()
				t.Errorf("%q reads back as %s, want %s", row.want, got, want)
			}
			if got := readCodeAndSpread(back); !slices.Equal(got.lists, row.lists) || !slices.Equal(got.items, row.items) {
				t.Errorf("%q reads back with lists spread %v and items spread %v, want %v and %v", row.want, got.lists, got.items, row.lists, row.items)
			}
			if err := RefuseMisreadDocument(back); err != nil {
				t.Errorf("a write of %q is refused: %v", row.want, err)
			}
		})
	}
	t.Run("the engine", func(t *testing.T) {
		wants := make([]string, 0, len(rows))
		for _, row := range rows {
			wants = append(wants, row.want)
		}
		readings := engineReadings(t, wants)
		for index, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				doc, err := Parse(row.want)
				if err != nil {
					t.Fatalf("Parse(%q): %v", row.want, err)
				}
				if engine := readings[index]; engine == nil || !engine.Equal(doc) {
					got, _ := engine.JSON()
					want, _ := doc.JSON()
					t.Errorf("the engine reads %q as %s, and Go as %s", row.want, got, want)
				}
			})
		}
	})
}

func TestRenderKeepsTextAroundFootnoteReferences(t *testing.T) {
	t.Parallel()
	definition := func(label string) *Node {
		return &Node{Type: "footnote_definition", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(label)}}, Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "x"}}}}}
	}
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	reference := func(label string) *Node {
		return &Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(label)}}}
	}
	paragraph := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	for name, doc := range map[string]*Node{
		"reference-shaped text":                    {Type: "doc", Children: []*Node{paragraph(text("see [^1] here"), reference("1")), definition("1")}},
		"reference-shaped text, other case":        {Type: "doc", Children: []*Node{paragraph(text("[^Note]"), reference("note")), definition("note")}},
		"reference-shaped text, full case mapping": {Type: "doc", Children: []*Node{paragraph(text("[^ß]"), reference("SS")), definition("SS")}},
		"reference-shaped text in its definition": {Type: "doc", Children: []*Node{paragraph(text("a"), reference("1")),
			{Type: "footnote_definition", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("1")}}, Children: []*Node{paragraph(text("[^1]"))}}}},
		"asterisks before a reference":   {Type: "doc", Children: []*Node{paragraph(text("*-*"), reference("1")), definition("1")}},
		"underscores around a reference": {Type: "doc", Children: []*Node{paragraph(text("_a"), reference("1"), text("b_")), definition("1")}},
	} {
		t.Run(name, func(t *testing.T) {
			markdown := mustRender(t, doc)
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if !back.Equal(doc) {
				t.Fatalf("Render() = %q, which reads back as %q", markdown, mustRender(t, back))
			}
		})
	}
	undefined := &Node{Type: "doc", Children: []*Node{paragraph(text("[^2] stays"), reference("1")), definition("1")}}
	if got := mustRender(t, undefined); !strings.HasPrefix(got, "[^2] stays") {
		t.Fatalf("Render() = %q, want text naming an undefined label written as the writer before sjawhar/legion#1429 writes it", got)
	}
}

func TestRenderKeepsBlankCodeLinesInFootnoteDefinitions(t *testing.T) {
	t.Parallel()
	paragraph := func(value string) *Node {
		return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: value}}}
	}
	code := func(value string) *Node {
		return &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}, Children: []*Node{{Type: "text", Text: value}}}
	}
	for name, block := range map[string]*Node{
		"code":           code("a\n\nb"),
		"a quote's code": {Type: "blockquote", Children: []*Node{code("a\n\nb")}},
	} {
		t.Run(name, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: []*Node{
				{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Ref"}, {Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("1")}}}}},
				{Type: "footnote_definition", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("1")}}, Children: []*Node{paragraph("x"), block}},
			}}
			markdown := mustRender(t, doc)
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if !back.Equal(doc) {
				t.Fatalf("Render() = %q, which reads back as %q", markdown, mustRender(t, back))
			}
		})
	}
	quoted := &Node{Type: "doc", Children: []*Node{{Type: "blockquote", Children: []*Node{code("a\n\nb")}}}}
	if got, want := mustRender(t, quoted), "> ```\n> a\n> \n> b\n> ```\n"; got != want {
		t.Fatalf("Render() = %q, want the bytes the writer before sjawhar/legion#1429 writes, %q", got, want)
	}
}

func TestRenderWritesAnEmptyTaskItemAsAnEmptyItem(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{
		{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Label: Some("•"), ListType: Some("bullet"), Checked: Some(false), Spread: Some(false)}}, Children: []*Node{{Type: "paragraph"}}},
		{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Label: Some("•"), ListType: Some("bullet"), Checked: Some(true), Spread: Some(false)}}, Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "b"}}}}},
	}}}}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "- \n- [x] b\n" {
		t.Fatalf("Render() = %q, want %q", markdown, "- \n- [x] b\n")
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if first := back.Children[0].Children[0]; len(first.Children[0].Children) != 0 {
		t.Fatalf("%q reads back with the first item holding %q", markdown, first.Children[0].Children[0].Text)
	}
}

func TestRenderWritesAnEmptiedTaskHoldingBlocksAsAPlainItem(t *testing.T) {
	t.Parallel()
	sublist := func() *Node {
		return bulletList(false, taskItem(true, paragraph("C")), taskItem(false, paragraph("D")))
	}
	code := func() *Node {
		return &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}, Children: []*Node{{Type: "text", Text: "x = 1"}}}
	}
	quote := func() *Node { return &Node{Type: "blockquote", Children: []*Node{paragraph("Q")}} }
	list := func(checked any, first string, blocks []*Node, sibling any) *Node {
		return &Node{Type: "doc", Children: []*Node{bulletList(false,
			taskItem(checked, append([]*Node{paragraph(first)}, blocks...)...),
			taskItem(sibling, paragraph("S")),
		)}}
	}
	for _, test := range []struct {
		name   string
		blocks func() []*Node
		want   string
	}{
		{"a sublist", func() []*Node { return []*Node{sublist()} }, "- - [x] C\n  - [ ] D\n- [ ] S\n"},
		{"a code block", func() []*Node { return []*Node{code()} }, "- ```\n  x = 1\n  ```\n- [ ] S\n"},
		{"a quote", func() []*Node { return []*Node{quote()} }, "- > Q\n- [ ] S\n"},
		{"a paragraph", func() []*Node { return []*Node{paragraph("more")} }, "- more\n- [ ] S\n"},
		{"two blocks", func() []*Node { return []*Node{paragraph("more"), sublist()} }, "- more\n  - [x] C\n  - [ ] D\n- [ ] S\n"},
	} {
		for _, checked := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, checked %v", test.name, checked), func(t *testing.T) {
				t.Parallel()
				markdown, err := Render(list(checked, "", test.blocks(), false))
				if err != nil {
					t.Fatalf("Render() = %v, want the plain item %q", err, test.want)
				}
				plain := list(nil, "", test.blocks(), false)
				if markdown != test.want || markdown != mustRender(t, plain) {
					t.Fatalf("Render() = %q, want the plain item's bytes %q", markdown, test.want)
				}
				back, err := ParseRendering(markdown)
				if err != nil {
					t.Fatalf("ParseRendering(%q) = %v", markdown, err)
				}
				if difference := readDifference(asWritten(plain), back, skip{}); difference != "" {
					t.Fatalf("%q reads back otherwise than the plain item: %s", markdown, difference)
				}
			})
		}
	}
	for _, test := range []struct {
		name string
		doc  *Node
		want string
	}{
		{"a task with words over a sublist", list(false, "P", []*Node{sublist()}, false), "- [ ] P\n  - [x] C\n  - [ ] D\n- [ ] S\n"},
		{"a checked task with words over a sublist", list(true, "P", []*Node{sublist()}, false), "- [x] P\n  - [x] C\n  - [ ] D\n- [ ] S\n"},
		{"a task with words over a code block", list(false, "P", []*Node{code()}, false), "- [ ] P\n  ```\n  x = 1\n  ```\n- [ ] S\n"},
		{"a checked task with words over a quote", list(true, "P", []*Node{quote()}, false), "- [x] P\n  > Q\n- [ ] S\n"},
		{"a task with words over a paragraph", list(false, "P", []*Node{paragraph("more")}, false), "- [ ] P\n\n  more\n- [ ] S\n"},
		{"a checked task with words over two blocks", list(true, "P", []*Node{paragraph("more"), sublist()}, false), "- [x] P\n\n  more\n  - [x] C\n  - [ ] D\n- [ ] S\n"},
		{"an empty task with no block after it", list(false, "", nil, false), "- \n- [ ] S\n"},
		{"an empty checked task with no block after it", list(true, "", nil, false), "- \n- [ ] S\n"},
		{"a plain list over a sublist", list(nil, "", []*Node{sublist()}, nil), "- - [x] C\n  - [ ] D\n- S\n"},
		{"a plain list over a code block", list(nil, "", []*Node{code()}, nil), "- ```\n  x = 1\n  ```\n- S\n"},
		{"a plain list over a quote", list(nil, "", []*Node{quote()}, nil), "- > Q\n- S\n"},
		{"a plain list over two blocks", list(nil, "", []*Node{paragraph("more"), sublist()}, nil), "- more\n  - [x] C\n  - [ ] D\n- S\n"},
		{"a mixed list over a sublist", list(nil, "", []*Node{sublist()}, false), "- - [x] C\n  - [ ] D\n- [ ] S\n"},
		{"a mixed list over a paragraph", list(nil, "", []*Node{paragraph("more")}, false), "- more\n- [ ] S\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if markdown := mustRender(t, test.doc); markdown != test.want {
				t.Fatalf("Render() = %q, want %q", markdown, test.want)
			}
		})
	}
}

func TestRenderPrefixesACodeSpanLineHoldingOneHTMLTag(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, want string }{
		{
			name:     "a quote",
			markdown: "> A quote with `code\n> <b>\n> across` lines.\n",
			want:     "> A quote with `code\n> <b>\nacross` lines.\n",
		},
		{
			name:     "a list item",
			markdown: "- An item with `code\n  </b>\n  across` lines.\n",
			want:     "- An item with `code\n  </b>\nacross` lines.\n",
		},
		{
			name:     "text beside the tag needs no prefix",
			markdown: "> A quote with `code\n> <b> and more\n> across` lines.\n",
			want:     "> A quote with `code\n<b> and more\nacross` lines.\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", test.markdown, err)
			}
			markdown := mustRender(t, doc)
			if markdown != test.want {
				t.Fatalf("Render() = %q, want %q", markdown, test.want)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if !back.Equal(doc) {
				got, _ := back.JSON()
				want, _ := doc.JSON()
				t.Fatalf("%q reads back otherwise\n got: %s\nwant: %s", markdown, got, want)
			}
		})
	}
}

func TestABareEmailLinkIsWhatTheTransformLinksWhole(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		text, href, title string
		bare              bool
	}{
		{text: "a@b.test", href: emailHref("a@b.test"), bare: true},
		{text: "a.b+c@d-e.f_g.test", href: emailHref("a.b+c@d-e.f_g.test"), bare: true},
		{text: "@b.test", href: emailHref("@b.test")},
		{text: "a@b.test1", href: emailHref("a@b.test1")},
		{text: "a@b", href: emailHref("a@b")},
		{text: "a@b.test x", href: emailHref("a@b.test x")},
		{text: "a@b.test", href: "mailto:c@b.test"},
		{text: "a@b.test", href: emailHref("a@b.test"), title: "t"},
	} {
		node := &Node{Type: "text", Text: test.text}
		marks := []Mark{{Type: "link", Attrs: decodeMarkAttrs("link", map[string]any{"href": test.href, "title": test.title}, false)}}
		if got := isBareEmailLink(node, marks); got != test.bare {
			t.Errorf("isBareEmailLink(%q, href %q, title %q) = %v, want %v", test.text, test.href, test.title, got, test.bare)
		}
	}
}

func TestRenderWritesALeadingByteOrderMarkOfTheTextAsAReference(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown string
		text, want     string
	}{
		{"a decimal reference", "&#65279;x", "\ufeffx", "&#xFEFF;x\n"},
		{"a hexadecimal reference", "&#xFEFF;x", "\ufeffx", "&#xFEFF;x\n"},
		{"two marks", "&#65279;&#65279;x", "\ufeff\ufeffx", "&#xFEFF;\ufeffx\n"},
		{"a heading's line behind two marks", "\ufeff\ufeff# h\n", "\ufeff# h", "&#xFEFF;# h\n"},
		{"a run written again", "&#65279;a &#126;b&#126;&#126; c", "\ufeffa ~b~~ c", "&#xFEFF;a &#126;b&#126;&#126; c\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatalf("Parse(%q): %v", test.markdown, err)
			}
			if len(doc.Children) != 1 || doc.Children[0].Type != "paragraph" || TextContent(doc.Children[0]) != test.text {
				t.Fatalf("Parse(%q) reads %d blocks, the first a %s holding %q, want one paragraph holding %q",
					test.markdown, len(doc.Children), doc.Children[0].Type, TextContent(doc.Children[0]), test.text)
			}
			rendering := mustRender(t, doc)
			if rendering != test.want {
				t.Fatalf("Render() of the paragraph %q = %q, want %q", test.text, rendering, test.want)
			}
			back, err := ParseRendering(rendering)
			if err != nil {
				t.Fatalf("ParseRendering(%q): %v", rendering, err)
			}
			if len(back.Children) != 1 || back.Children[0].Type != "paragraph" || TextContent(back.Children[0]) != test.text {
				t.Fatalf("ParseRendering(%q) reads %d blocks, the first a %s holding %q, want one paragraph holding %q",
					rendering, len(back.Children), back.Children[0].Type, TextContent(back.Children[0]), test.text)
			}
			_, _, read, err := ParseWritten(test.markdown, nil)
			if err != nil {
				t.Fatalf("ParseWritten(%q): %v, want the write accepted", test.markdown, err)
			}
			if read.Markdown != test.want || !read.Tree.Equal(doc) {
				t.Fatalf("ParseWritten(%q) stores %q, read back equal to the paragraph: %v, want %q read back as it",
					test.markdown, read.Markdown, read.Tree.Equal(doc), test.want)
			}
		})
	}
}

func TestRenderWritesAByteOrderMarkPastTheRenderingsStartAsItIs(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, want string }{
		{"inside a paragraph", "a&#65279;b", "a\ufeffb\n"},
		{"a second paragraph", "first\n\n&#65279;x~", "first\n\n\ufeffx~\n"},
		{"a heading", "# &#65279;h", "# \ufeffh\n"},
		{"a list item", "- &#65279;x", "- \ufeffx\n"},
		{"after front matter", "---\ntitle: t\n---\n\n&#65279;x", "---\ntitle: t\n---\n\n\ufeffx\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatalf("Parse(%q): %v", test.markdown, err)
			}
			if rendering := mustRender(t, doc); rendering != test.want || strings.Contains(rendering, "&#xFEFF;") {
				t.Fatalf("Render() of %q = %q, want %q, the U+FEFF written as it is", test.markdown, rendering, test.want)
			}
			_, _, read, err := ParseWritten(test.markdown, nil)
			if err != nil {
				t.Fatalf("ParseWritten(%q): %v, want the write accepted", test.markdown, err)
			}
			if read.Markdown != test.want || !read.Tree.Equal(doc) {
				t.Fatalf("ParseWritten(%q) stores %q, read back equal to the document: %v, want %q read back as it",
					test.markdown, read.Markdown, read.Tree.Equal(doc), test.want)
			}
		})
	}
}
