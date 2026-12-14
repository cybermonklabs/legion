package pmdoc

import (
	"fmt"
	"html"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var orderedMarker = regexp.MustCompile(`(?m)^\d+\.\s*`)
var spanTag = regexp.MustCompile(`</?span(?:\s[^>]*)?>`)
var linkDestination = regexp.MustCompile(`\]\([^)]*\)`)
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
			if withoutSpelling(got) != withoutSpelling(fx.RenderedByMilkdown) {
				t.Fatalf("text content differs\n got: %q\nwant: %q\nplain got: %q\nplain want: %q", got, fx.RenderedByMilkdown, withoutSpelling(got), withoutSpelling(fx.RenderedByMilkdown))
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
	if got != "| head\\|er |\n| -------- |\n| cel\\|l   |\n" {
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
	if markdown != "| header |\n| ------ |\n| cell   |\n" {
		t.Fatalf("Render(table) = %q", markdown)
	}
}

// typedFenceRun is a typed block's fence, whose length is syntax: the engine writes three colons
// around a callout whose code holds a `:::` line, which its own parser then reads as the callout's
// end, where the renderer writes the longer fence both parsers read.
var typedFenceRun = regexp.MustCompile(`(?m)^(\s*):{3,}`)

func withoutSpelling(markdown string) string {
	markdown = typedFenceRun.ReplaceAllString(markdown, "$1:::")
	// Stored documents can use bare `title` or quoted `title=""`; both encode an empty value.
	markdown = emptyAttribute.ReplaceAllString(markdown, "$1")
	// A setext underline's length is syntax: the engine writes one `=`, the renderer three.
	markdown = setextEquals.ReplaceAllString(markdown, "$1=")
	markdown = html.UnescapeString(markdown)
	markdown = orderedMarker.ReplaceAllString(markdown, "")
	markdown = spanTag.ReplaceAllString(markdown, "")
	markdown = linkDestination.ReplaceAllString(markdown, "]")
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
	r, err := FindQuote(doc, "a|b", nil, nil)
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
	// The line feed inside the text node is written as the hard break the browser editor draws.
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
	if markdown != "It's ordinary: prose - with \\[brackets], | pipes, and < 2.\n" {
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
	if markdown != "see <https://example.com/docs>\n" {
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
	want := `[label](https://example.com/a\(b\) "say \"hi\"")` + "\n"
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
	// rendered is the writer's spelling of markdown where it writes another one; the test reads
	// both back as the same tree.
	cases := []struct {
		name          string
		markdown      string
		rendered      string
		htmlValue     string
		footnoteLabel string
		linkHref      string
	}{
		{
			name:     "text",
			markdown: "| header |\n| :--- |\n| one\\|two |\n",
			rendered: "| header   |\n| :------- |\n| one\\|two |\n",
		},
		{
			name:     "inline code",
			markdown: "| header |\n| :--- |\n| `one\\|two` |\n",
			rendered: "| header     |\n| :--------- |\n| `one\\|two` |\n",
		},
		{
			name:     "emphasis",
			markdown: "| header |\n| :--- |\n| **one\\|two** |\n",
			rendered: "| header       |\n| :----------- |\n| **one\\|two** |\n",
		},
		{
			name:     "link text",
			markdown: "| header |\n| :--- |\n| [one\\|two](https://example.test) |\n",
			rendered: "| header                           |\n| :------------------------------- |\n| [one\\|two](https://example.test) |\n",
		},
		{
			name:     "link destination",
			markdown: "| header |\n| :--- |\n| [label](https://example.test/one\\|two) |\n",
			rendered: "| header                                 |\n| :------------------------------------- |\n| [label](https://example.test/one\\|two) |\n",
			linkHref: "https://example.test/one|two",
		},
		{
			name:     "link title",
			markdown: "| header |\n| :--- |\n| [label](https://example.test \"one\\|two\") |\n",
			rendered: "| header                                   |\n| :--------------------------------------- |\n| [label](https://example.test \"one\\|two\") |\n",
		},
		{
			name:     "autolink-shaped link",
			markdown: "| header |\n| :--- |\n| [https://example.test/one\\|two](https://example.test/one\\|two) |\n",
			rendered: "| header                                                         |\n| :------------------------------------------------------------- |\n| [https://example.test/one\\|two](https://example.test/one\\|two) |\n",
			linkHref: "https://example.test/one|two",
		},
		{
			name:     "image alt",
			markdown: "| header |\n| :--- |\n| ![one\\|two](https://example.test/image.png) |\n",
			rendered: "| header                                      |\n| :------------------------------------------ |\n| ![one\\|two](https://example.test/image.png) |\n",
		},
		{
			name:     "image destination",
			markdown: "| header |\n| :--- |\n| ![image](https://example.test/one\\|two.png) |\n",
			rendered: "| header                                      |\n| :------------------------------------------ |\n| ![image](https://example.test/one\\|two.png) |\n",
		},
		{
			name:     "image title",
			markdown: "| header |\n| :--- |\n| ![image](https://example.test/image.png \"one\\|two\") |\n",
			rendered: "| header                                              |\n| :-------------------------------------------------- |\n| ![image](https://example.test/image.png \"one\\|two\") |\n",
		},
		{
			name:      "raw HTML attribute",
			markdown:  "| header |\n| :--- |\n| <span data-label=\"one&#124;two\">text</span> |\n",
			rendered:  "| header                                      |\n| :------------------------------------------ |\n| <span data-label=\"one&#124;two\">text</span> |\n",
			htmlValue: "<span data-label=\"one&#124;two\">",
		},
		{
			// The browser editor's parser decodes the label's escaped pipe, in the cell and out.
			name:          "footnote label",
			markdown:      "| header |\n| :--- |\n| [^one\\|two] |\n\n[^one\\|two]: note\n",
			rendered:      "| header          |\n| :-------------- |\n| [^one&#124;two] |\n\n[^one&#124;two]: note\n",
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
			want := tc.markdown
			if tc.rendered != "" {
				want = tc.rendered
			}
			if rendered != want {
				t.Fatalf("rendered table = %q, want %q", rendered, want)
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
	// rendered is the writer's spelling of markdown where it writes another one; the test reads
	// both back as the same tree.
	cases := []struct {
		name     string
		markdown string
		rendered string
	}{
		{
			name:     "entity-bearing link destination",
			markdown: "[x](https://example.test/one&amp;amp;two)\n",
			rendered: "[x](https://example.test/one\\&amp;two)\n",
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
			want := tc.markdown
			if tc.rendered != "" {
				want = tc.rendered
			}
			if rendered != want {
				t.Fatalf("rendered = %q, want %q", rendered, want)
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
	want := "| header                                   |\n| :--------------------------------------- |\n| [label](https://example.test/one" + strings.Repeat("\\", 3) + "|two) |\n"
	if rendered != want {
		t.Fatalf("rendered table = %q, want %q", rendered, want)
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
	const want = "| header                           |\n| -------------------------------- |\n| <span data-label=\"one&#124;two\"> |\n"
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
	want := "| header                                                             |\n| :----------------------------------------------------------------- |\n| [https://example.test/one" + strings.Repeat("\\", 3) + "|two](https://example.test/one" + strings.Repeat("\\", 3) + "|two) |\n"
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

// Every mark the schema allows that the rendering does not write is an anchor, and no anchor may
// change the markdown, whichever one a later schema adds: the loop reads active.Load().marks, so a new
// invisible mark is covered here the day it exists.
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

// An anchor mark renders nothing, but one that starts or ends inside a word splits the word's
// text into two runs. The rendering is the same as if the mark were not there: an escape is
// decided over the whole run, so `snake_case` is never written `snake\_case`.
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
			want: "Use snake\\_case here.\n",
		},
		{
			name: "a comment ending between a link's brackets and its target",
			runs: []*Node{{Type: "text", Text: "see [x]", Marks: comment}, {Type: "text", Text: "(y) here."}},
			want: "see \\[x]\\(y) here.\n",
		},
		{
			name: "an ask on the start of a word",
			runs: []*Node{{Type: "text", Text: "Rename the "}, {Type: "text", Text: "user", Marks: ask}, {Type: "text", Text: "_id column."}},
			want: "Rename the user\\_id column.\n",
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

// A tight list item writes its blocks on consecutive lines, but a paragraph followed by another
// paragraph, or by a rule written `---`, would read back as one paragraph or a setext heading. The
// browser editor's writer puts a blank line between two paragraphs, which the item then reads back
// as spread, and writes a rule `***`; so does this renderer, and every block reads back.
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
		"two paragraphs":      {item(paragraph("a"), paragraph("b")), []string{"paragraph", "paragraph"}},
		"three paragraphs":    {item(paragraph("a"), paragraph("b"), paragraph("c")), []string{"paragraph", "paragraph", "paragraph"}},
		"a paragraph, a rule": {item(paragraph("a"), &Node{Type: "hr"}), []string{"paragraph", "hr"}},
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

// A loose list is written with one blank line between two of its items, as Markdown writes it,
// wherever the list stands, and each blank line carries its containers' prefix without the space
// after it. In a footnote definition the reader gives a blank line after an item to that item, and
// in a quote it reads a list an item ends in, or an item ending in a footnote definition, spread
// only after two blank lines, so the writer writes as many as spread what it spreads and none
// where nothing needs them (quoted-list-spacing.ts in packages/proof-editor). Each rendering reads
// back as the tree it was rendered from, every list and item with the spread it had, and a write
// of it is not refused.
func TestRenderWritesOneBlankLineBetweenTheItemsOfALooseList(t *testing.T) {
	const callout = `:::callout{#c1 kind="note" title="T"}`
	rows := []struct {
		name, markdown, want string
		// lists and items are every list's and every list item's spread, in document order, as
		// the rendering reads back (readCodeAndSpread).
		lists, items []bool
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
		// In a footnote definition the blank line spreads the item before it, and the list stays
		// tight, as the browser editor reads it.
		{name: "a list in a footnote definition", markdown: "Text[^f].\n\n[^f]: - a\n\n    - b\n", want: "Text[^f].\n\n[^f]: - a\n\n    - b\n",
			lists: []bool{false}, items: []bool{true, false}},
		{name: "a list in a footnote definition in a quote", markdown: "> Text[^f].\n>\n> [^f]: - a\n>\n>     - b\n", want: "> Text[^f].\n>\n> [^f]: - a\n>\n>     - b\n",
			lists: []bool{false}, items: []bool{true, false}},
		// In a quote the blank lines after an item ending in a list are that list's, and the
		// browser editor's parser reads it spread only after two.
		{name: "in a quote, after an item ending in a list two blank lines spread", markdown: "> - a\n>   - n\n>\n>\n> - b\n", want: "> - a\n>   - n\n>\n>\n> - b\n",
			lists: []bool{false, true}, items: []bool{false, false, false}},
		{name: "in a quote and a footnote definition, after an item ending in a list two blank lines spread", markdown: "> Text[^f].\n>\n> [^f]: - a\n>       - n\n>\n>\n>     - b\n", want: "> Text[^f].\n>\n> [^f]: - a\n>       - n\n>\n>\n>     - b\n",
			lists: []bool{false, true}, items: []bool{false, false, false}},
		// A list its own blank line spreads needs none after the item it ends.
		{name: "in a quote, after an item ending in a list its own lines spread", markdown: "> - a\n>   - b\n>\n>   - c\n> - z\n", want: "> - a\n>   - b\n>\n>   - c\n> - z\n",
			lists: []bool{false, true}, items: []bool{false, false, false, false}},
		// In a quote the blank lines after an item ending in a footnote definition are the
		// definition's: two spread an item none of its own lines spreads, and one spreads nothing
		// and is not written.
		{name: "in a quote, after an item holding only a footnote definition that two blank lines spread", markdown: "> - [^d]: d\n>\n>\n> - b\n", want: "> - [^d]: d\n>\n>\n> - b\n",
			lists: []bool{false}, items: []bool{true, false}},
		{name: "in a quote, after an item ending in a footnote definition that one blank line does not spread", markdown: "> - a\n>   [^d]: d\n>\n> - b\n", want: "> - a\n>   [^d]: d\n> - b\n",
			lists: []bool{false}, items: []bool{false, false}},
		// An empty item in a loose list is written as its marker alone on its line, with a blank
		// line after it as after each other item.
		{name: "after an empty item in a nested list", markdown: "- x\n  - a\n\n  - \n  - b\n\n  - c\n", want: "- x\n  - a\n\n  -\n\n  - b\n\n  - c\n",
			lists: []bool{false, true}, items: []bool{false, false, false, false, false}},
		{name: "after an empty item in a nested list in a quote", markdown: "> - x\n>   - a\n>\n>   - \n>   - b\n>\n>   - c\n", want: "> - x\n>   - a\n>\n>   -\n>\n>   - b\n>\n>   - c\n",
			lists: []bool{false, true}, items: []bool{false, false, false, false, false}},
	}
	// An empty item is written as its marker alone, whose space ends the line.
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

// A footnote reference reads as one only when its label is defined, so text shaped like one - `[^1]`
// where the document defines `1` - is written with its bracket escaped, and a run beside a
// reference is read back with its definition, so delimiters that pair around the reference are
// escaped as they are anywhere else.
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
	if got := mustRender(t, undefined); !strings.HasPrefix(got, "\\[^2] stays") {
		t.Fatalf("Render() = %q, want the undefined label escaped", got)
	}
}

// Both parsers keep the whitespace of a blank line in code inside a footnote definition, whose
// indentation a blank line does not take, so a blank code line there is written without the
// definition's indentation; elsewhere it keeps the prefix it has always been written with.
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
	if got, want := mustRender(t, quoted), "> ```\n> a\n>\n> b\n> ```\n"; got != want {
		t.Fatalf("Render() = %q, want %q", got, want)
	}
}

// An empty task item is written as an empty item, as the browser editor writes it: no form of
// its marker alone reads back as a task, and `- [ ]` reads back as an item holding the text `[ ]`.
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
	if markdown != "-\n- [x] b\n" {
		t.Fatalf("Render() = %q, want %q", markdown, "-\n- [x] b\n")
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if first := back.Children[0].Children[0]; len(first.Children[0].Children) != 0 {
		t.Fatalf("%q reads back with the first item holding %q", markdown, first.Children[0].Children[0].Text)
	}
}

// A task item whose first paragraph is empty and that holds a block after it - the item Tab,
// Backspace over a task's words or a paste leaves in the browser editor - is written as the plain
// item, checked or not: the same list with the emptied item's box removed, its empty paragraph
// written as nothing and the next block on its marker's line, since no markdown reads a box before
// anything but words as a task. Its blocks and its sibling keep their text and their own boxes
// when the markdown is read back. The rule changes no other shape: a task with words keeps its box
// over any block, an empty task with nothing after it is written as an empty item, and a plain or
// a mixed list writes no box on an item that has none.
func TestRenderWritesAnEmptiedTaskHoldingBlocksAsAPlainItem(t *testing.T) {
	t.Parallel()
	sublist := func() *Node {
		return bulletList(false, taskItem(true, paragraph("C")), taskItem(false, paragraph("D")))
	}
	code := func() *Node {
		return &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}, Children: []*Node{{Type: "text", Text: "x = 1"}}}
	}
	quote := func() *Node { return &Node{Type: "blockquote", Children: []*Node{paragraph("Q")}} }
	// list is a list whose first item holds first and blocks, with a sibling S after it.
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
				// The plain item: the same list with the emptied item's box removed.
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
	// A task with words keeps its box over any block, an empty task with nothing after it is written
	// as an empty item, and a plain or a mixed list writes no box on an item that has none.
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
		{"an empty task with no block after it", list(false, "", nil, false), "-\n- [ ] S\n"},
		{"an empty checked task with no block after it", list(true, "", nil, false), "-\n- [ ] S\n"},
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

// A code span's later line is written behind its containers' prefix. A line holding one complete
// HTML tag, alone or before more text, continues the paragraph, so its line ending stays one in
// the code; a reader takes the prefix off each line again.
func TestRenderPrefixesACodeSpanLineHoldingOneHTMLTag(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, want string }{
		{
			name:     "a quote",
			markdown: "> A quote with `code\n> <b>\n> across` lines.\n",
			want:     "> A quote with `code\n> <b>\n> across` lines.\n",
		},
		{
			name:     "a list item",
			markdown: "- An item with `code\n  </b>\n  across` lines.\n",
			want:     "- An item with `code\n  </b>\n  across` lines.\n",
		},
		{
			name:     "text beside the tag needs no prefix",
			markdown: "> A quote with `code\n> <b> and more\n> across` lines.\n",
			want:     "> A quote with `code\n> <b> and more\n> across` lines.\n",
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

// A whole text's reader drops the U+FEFF it starts with as a byte order mark
// (text.WithoutLeadingMark), so a paragraph whose text starts with U+FEFF where the rendering
// starts has that character written as the reference `&#xFEFF;`, which reads back as the
// character: a U+FEFF written `&#65279;` or `&#xFEFF;`, the second of two marks the whole text
// behind them keeps, and one before a tilde the run is written again for, whose every spelling
// writes the reference. The rendering reads back as the paragraph, and a write of the markdown
// stores that rendering rather than refusing it as a misread. A U+FEFF after the first character
// is written as it is. A tilde is written escaped, where main's writer wrote `&#126;` (was): both
// spellings read back as the same literal text.
func TestRenderWritesALeadingByteOrderMarkOfTheTextAsAReference(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown string
		// text is the paragraph's text the markdown reads as, want its rendering, and was main's
		// rendering where it spelled the text otherwise.
		text, want, was string
	}{
		{"a decimal reference", "&#65279;x", "\ufeffx", "&#xFEFF;x\n", ""},
		{"a hexadecimal reference", "&#xFEFF;x", "\ufeffx", "&#xFEFF;x\n", ""},
		{"two marks", "&#65279;&#65279;x", "\ufeff\ufeffx", "&#xFEFF;\ufeffx\n", ""},
		{"a heading's line behind two marks", "\ufeff\ufeff# h\n", "\ufeff# h", "&#xFEFF;# h\n", ""},
		{"a run written again", "&#65279;a &#126;b&#126;&#126; c", "\ufeffa ~b~~ c", "&#xFEFF;a \\~b\\~\\~ c\n", "&#xFEFF;a &#126;b&#126;&#126; c\n"},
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
			if test.was != "" {
				if before, err := ParseRendering(test.was); err != nil || !before.Equal(back) {
					t.Fatalf("ParseRendering(%q) of main's spelling reads %s (%v), want the reading of %q, %s",
						test.was, readingSummary(before), err, rendering, readingSummary(back))
				}
			}
			_, read, err := ParseWritten(test.markdown, nil)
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

// A U+FEFF that is not the rendering's first character is written as it is, which no reader drops:
// one inside a paragraph's text, at the start of a second paragraph's text, whose run is read back
// for its tilde, and at the start of the text of a document's first block where that block opens
// with front matter, a heading's marker or a list's marker. A write of each stores that rendering.
// The tilde is written escaped, where main's writer wrote it as it is (was): both spellings read
// back as the same literal text.
func TestRenderWritesAByteOrderMarkPastTheRenderingsStartAsItIs(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, want, was string }{
		{"inside a paragraph", "a&#65279;b", "a\ufeffb\n", ""},
		{"a second paragraph", "first\n\n&#65279;x~", "first\n\n\ufeffx\\~\n", "first\n\n\ufeffx~\n"},
		{"a heading", "# &#65279;h", "# \ufeffh\n", ""},
		{"a list item", "- &#65279;x", "- \ufeffx\n", ""},
		{"after front matter", "---\ntitle: t\n---\n\n&#65279;x", "---\ntitle: t\n---\n\n\ufeffx\n", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc, err := Parse(test.markdown)
			if err != nil {
				t.Fatalf("Parse(%q): %v", test.markdown, err)
			}
			if rendering := mustRender(t, doc); rendering != test.want || strings.Contains(rendering, "&#xFEFF;") {
				t.Fatalf("Render() of %q = %q, want %q, the U+FEFF written as it is", test.markdown, rendering, test.want)
			}
			if test.was != "" {
				if before, err := Parse(test.was); err != nil || !before.Equal(doc) {
					t.Fatalf("Parse(%q) of main's spelling reads %s (%v), want %s",
						test.was, readingSummary(before), err, readingSummary(doc))
				}
			}
			_, read, err := ParseWritten(test.markdown, nil)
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
