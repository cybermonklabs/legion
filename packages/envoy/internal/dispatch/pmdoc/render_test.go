package pmdoc

import (
	"fmt"
	"html"
	"reflect"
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
			if plain(got) != plain(fx.RenderedByMilkdown) {
				t.Fatalf("text content differs\n got: %q\nwant: %q\nplain got: %q\nplain want: %q", got, fx.RenderedByMilkdown, plain(got), plain(fx.RenderedByMilkdown))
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

// typedFenceRun is a typed block's fence, whose length is syntax: the engine writes three colons
// around a callout whose code holds a `:::` line, which its own parser then reads as the callout's
// end, where the renderer writes the longer fence both parsers read.
var typedFenceRun = regexp.MustCompile(`(?m)^(\s*):{3,}`)

func plain(markdown string) string {
	markdown = typedFenceRun.ReplaceAllString(markdown, "$1:::")
	// An attribute holding the empty string reads the same written bare, as the engine writes
	// it (`title`), or quoted, as the renderer does (`title=""`).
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
			// The browser editor's parser decodes the label's escaped pipe, in the cell and out.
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
// after it. In a quote the browser editor's parser reads a list an item ends in, or an item ending
// in a footnote definition, spread only after two blank lines, so two are written where they
// spread it and none where nothing needs them; none are written after an empty item either, where
// goldmark would end the item around the list at a blank line. Each rendering reads back in Go and
// in the browser editor's engine as the tree it was rendered from, every list and item with the
// spread it had, and a write of it is not refused.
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
		// Goldmark ends the item around the list at a blank line after an empty item, so none is
		// written there, and one after another item spreads the list.
		{name: "after an empty item in a nested list", markdown: "- x\n  - a\n\n  - \n  - b\n\n  - c\n", want: "- x\n  - a\n\n  - \n  - b\n\n  - c\n",
			lists: []bool{false, true}, items: []bool{false, false, false, false, false}},
		{name: "after an empty item in a nested list in a quote", markdown: "> - x\n>   - a\n>\n>   - \n>   - b\n>\n>   - c\n", want: "> - x\n>   - a\n>\n>   - \n>   - b\n>\n>   - c\n",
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
	if got := mustRender(t, undefined); !strings.HasPrefix(got, "[^2] stays") {
		t.Fatalf("Render() = %q, want text naming an undefined label written as the writer before sjawhar/legion#1429 writes it", got)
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
	if got, want := mustRender(t, quoted), "> ```\n> a\n> \n> b\n> ```\n"; got != want {
		t.Fatalf("Render() = %q, want the bytes the writer before sjawhar/legion#1429 writes, %q", got, want)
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

// A task item whose first paragraph is empty and that holds a block other than a paragraph right
// after it - the item Tab, Backspace over a task's words or a paste leaves in the browser editor - is
// written as the plain item, checked or not: the same list with the emptied item's box removed. Its
// empty paragraph is written as nothing and the next block on its marker's line, which both readers
// read as an item holding an empty paragraph first, and a box on that line would read back as that
// block's text. Its blocks and its sibling keep their text and their own boxes when the markdown is
// read back. Before a paragraph, empty or not, the empty paragraph is written as an empty link,
// which a box can stand before, so that task keeps its box. The rule changes no other shape: a task
// with words keeps its box over any block, an empty task with nothing after it is written as an
// empty item, and a plain or a mixed list writes no box on an item that has none.
func TestRenderWritesATaskEmptiedBeforeABlockOtherThanAParagraphAsAPlainItem(t *testing.T) {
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
	// Each row's read is the tree its markdown reads back as, written out: the emptied item plain,
	// holding its empty paragraph and the block after it.
	for _, test := range []struct {
		name   string
		blocks func() []*Node
		want   string
		read   *Node
	}{
		{"a sublist", func() []*Node { return []*Node{sublist()} }, "- - [x] C\n  - [ ] D\n- [ ] S\n",
			&Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false, paragraph(""), sublist()), taskItem(false, paragraph("S")))}}},
		{"a code block", func() []*Node { return []*Node{code()} }, "- ```\n  x = 1\n  ```\n- [ ] S\n",
			&Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false, paragraph(""), code()), taskItem(false, paragraph("S")))}}},
		{"a quote", func() []*Node { return []*Node{quote()} }, "- > Q\n- [ ] S\n",
			&Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false, paragraph(""), quote()), taskItem(false, paragraph("S")))}}},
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
				if got, want := itemTreeOf(back), itemTreeOf(test.read); !reflect.DeepEqual(got, want) {
					t.Errorf("%q reads back as\n\t%s\nwant\n\t%s", markdown, got, want)
				}
				if spread := listSpread(back.Children[0].Children[0]).Value(); spread {
					t.Errorf("%q reads back with the emptied item spread", markdown)
				}
			})
		}
	}
	// A task with words keeps its box over any block, a task emptied before a paragraph keeps its box
	// before the empty link, an empty task with nothing after it is written as an empty item, and a
	// plain or a mixed list writes no box on an item that has none.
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
		{"an emptied task over a paragraph", list(false, "", []*Node{paragraph("more")}, false), "- [ ] []()\n\n  more\n- [ ] S\n"},
		{"an emptied checked task over a paragraph", list(true, "", []*Node{paragraph("more")}, false), "- [x] []()\n\n  more\n- [ ] S\n"},
		{"an emptied checked task over two blocks", list(true, "", []*Node{paragraph("more"), sublist()}, false), "- [x] []()\n\n  more\n\n  - [x] C\n  - [ ] D\n- [ ] S\n"},
		{"an emptied task's two empty paragraphs over a code block", list(false, "", []*Node{paragraph(""), code()}, false), "- [ ] []()\n\n  []()\n\n  ```\n  x = 1\n  ```\n- [ ] S\n"},
		{"an empty task with no block after it", list(false, "", nil, false), "- \n- [ ] S\n"},
		{"an empty checked task with no block after it", list(true, "", nil, false), "- \n- [ ] S\n"},
		{"a plain list over a sublist", list(nil, "", []*Node{sublist()}, nil), "- - [x] C\n  - [ ] D\n- S\n"},
		{"a plain list over a code block", list(nil, "", []*Node{code()}, nil), "- ```\n  x = 1\n  ```\n- S\n"},
		{"a plain list over a quote", list(nil, "", []*Node{quote()}, nil), "- > Q\n- S\n"},
		{"a plain list over two blocks", list(nil, "", []*Node{paragraph("more"), sublist()}, nil), "- []()\n\n  more\n\n  - [x] C\n  - [ ] D\n- S\n"},
		{"a mixed list over a sublist", list(nil, "", []*Node{sublist()}, false), "- - [x] C\n  - [ ] D\n- [ ] S\n"},
		{"a mixed list over a paragraph", list(nil, "", []*Node{paragraph("more")}, false), "- []()\n\n  more\n- [ ] S\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if markdown := mustRender(t, test.doc); markdown != test.want {
				t.Fatalf("Render() = %q, want %q", markdown, test.want)
			}
		})
	}
}

// An item whose first paragraph is written as nothing - empty, or holding hard breaks alone - and
// whose second block is a paragraph, empty or not, writes each paragraph of its leading run of such
// paragraphs as an empty link of its own and the block after the run, of any kind, after a blank
// line. Both readers read `- After` and `*\n  After` as an item holding the paragraph alone, and
// read the empty link as an empty paragraph, so the item reads back holding every one of them,
// spread. The item is written spread whatever its tree holds, blank lines before each block after
// the run and between a typed block's own blocks too, so its reading is written to the same bytes
// again and a whole-document write of a tight one is stored. A task of that shape keeps its box,
// checked or not, before the first empty link, which both readers read back with it. Each row is
// built as the editor made it: a seed, then the edit. Every other shape keeps its bytes: a typed
// block that opens with a paragraph, words before a paragraph, a task with words before a
// paragraph, an item holding only an empty paragraph, an empty paragraph right before code, a
// quote, a table or a list, a task emptied right before one of those, and the exchange.
func TestAnItemsEmptyFirstParagraphBeforeAParagraphIsWritten(t *testing.T) {
	t.Parallel()
	const calloutOpening = `:::callout{#c1 kind="note" title="T"}`
	docOf := func(blocks ...*Node) *Node { return &Node{Type: "doc", Children: blocks} }
	emptiedItem := func() *Node { return listItem(true, paragraph(""), paragraph("After")) }
	// emptiedTask is emptiedItem with its checked state: nil for a plain item.
	emptiedTask := func(checked any) *Node { return taskItem(checked, paragraph(""), paragraph("After")) }
	type classRow struct {
		name, seed, want string
		edits            []treeEdit
		read             *Node
	}
	var rows []classRow
	kinds := []struct {
		name, box string
		checked   any
	}{{"a plain item", "", nil}, {"an unchecked task", "[ ] ", false}, {"a checked task", "[x] ", true}}
	for _, item := range kinds {
		seed := "- " + item.box + "X\n\n  After\n"
		rows = append(rows,
			classRow{item.name + ", spread", seed, "- " + item.box + "[]()\n\n  After\n", []treeEdit{deleting("X")}, docOf(bulletList(false, emptiedTask(item.checked)))},
			classRow{item.name + ", tight", seed, "- " + item.box + "[]()\n\n  After\n", []treeEdit{deleting("X"), tightening}, docOf(bulletList(false, emptiedTask(item.checked)))},
			classRow{item.name + " in a quote", quoted(seed), "> - " + item.box + "[]()\n>\n>   After\n", []treeEdit{deleting("X")},
				docOf(&Node{Type: "blockquote", Children: []*Node{bulletList(false, emptiedTask(item.checked))}})},
			classRow{item.name + " under `1.`", "1. " + item.box + "X\n\n   After\n", "1. " + item.box + "[]()\n\n   After\n", []treeEdit{deleting("X")},
				docOf(&Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(float64(1)), Spread: Some(false)}}, Children: []*Node{emptiedTask(item.checked)}})},
		)
	}
	// Every paragraph of the leading run, empty or holding hard breaks alone, is written as its own
	// empty link, so the item reads back holding each one before After.
	for _, item := range kinds {
		for _, run := range []struct {
			name   string
			count  int
			breaks bool
		}{{"two empty paragraphs", 2, false}, {"three empty paragraphs", 3, false}, {"a paragraph of one hard break and one of two", 2, true}} {
			words := []string{"X", "Y", "Z"}[:run.count]
			var edits []treeEdit
			children := make([]*Node, 0, run.count+1)
			for index, word := range words {
				if run.breaks {
					edits = append(edits, insertingBreaks(word, index+1, true, noSoftBreak))
				} else {
					edits = append(edits, deleting(word))
				}
				children = append(children, paragraph(""))
			}
			read := func() *Node { return taskItem(item.checked, append(slices.Clone(children), paragraph("After"))...) }
			top := "- " + item.box + strings.Join(words, "\n\n  ") + "\n\n  After\n"
			name := item.name + ", " + run.name
			rows = append(rows,
				classRow{name + ", top level", top, "- " + item.box + strings.Repeat("[]()\n\n  ", run.count) + "After\n", edits, docOf(bulletList(false, read()))},
				classRow{name + ", in a quote", quoted(top), "> - " + item.box + strings.Repeat("[]()\n>\n>   ", run.count) + "After\n", edits,
					docOf(&Node{Type: "blockquote", Children: []*Node{bulletList(false, read())}})},
				classRow{name + ", under `1.`", "1. " + item.box + strings.Join(words, "\n\n   ") + "\n\n   After\n", "1. " + item.box + strings.Repeat("[]()\n\n   ", run.count) + "After\n", edits,
					docOf(&Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(float64(1)), Spread: Some(false)}}, Children: []*Node{read()}})},
			)
		}
	}
	// An empty paragraph is a paragraph (R1), so an item whose empty first paragraph is followed by
	// another empty one is of the class whatever follows the run, and so is an item holding only
	// the two.
	code := func() *Node {
		return &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}, Children: []*Node{{Type: "text", Text: "c"}}}
	}
	blockquote := func() *Node { return &Node{Type: "blockquote", Children: []*Node{paragraph("q")}} }
	table := func() *Node {
		return &Node{Type: "table", Children: []*Node{
			{Type: "table_header_row", Children: []*Node{{Type: "table_header", Children: []*Node{paragraph("a")}}}},
			{Type: "table_row", Children: []*Node{{Type: "table_cell", Children: []*Node{paragraph("b")}}}},
		}}
	}
	sublist := func() *Node { return bulletList(false, listItem(false, paragraph("c"))) }
	// itemLines is an item's lines after its marker at width: two paragraphs, then block.
	itemLines := func(first, second, block string, width int) string {
		lines := first + "\n\n" + strings.Repeat(" ", width) + second + "\n"
		if block != "" {
			lines += "\n" + indented(block, width)
		}
		return lines
	}
	for _, item := range kinds {
		for _, after := range []struct {
			name, seed, written string
			block               func() *Node
		}{
			{"nothing", "", "", nil},
			{"a code block", "```\nc\n```\n", "```\nc\n```\n", code},
			{"a quote", "> q\n", "> q\n", blockquote},
			{"a table", "| a |\n| - |\n| b |\n", "| a |\n| --- |\n| b |\n", table},
			{"a list", "- c\n", "- c\n", sublist},
		} {
			read := func() *Node {
				children := []*Node{paragraph(""), paragraph("")}
				if after.block != nil {
					children = append(children, after.block())
				}
				return taskItem(item.checked, children...)
			}
			edits := []treeEdit{deleting("X"), deleting("Y")}
			top := "- " + item.box + itemLines("X", "Y", after.seed, 2)
			written := "- " + item.box + itemLines("[]()", "[]()", after.written, 2)
			name := item.name + ", two empty paragraphs then " + after.name
			rows = append(rows,
				classRow{name + ", top level, spread", top, written, edits, docOf(bulletList(false, read()))},
				classRow{name + ", top level, tight", top, written, append(slices.Clone(edits), tightening), docOf(bulletList(false, read()))},
				classRow{name + ", in a quote", quoted(top), quoted(written), edits, docOf(&Node{Type: "blockquote", Children: []*Node{bulletList(false, read())}})},
				classRow{name + ", under `1.`", "1. " + item.box + itemLines("X", "Y", after.seed, 3), "1. " + item.box + itemLines("[]()", "[]()", after.written, 3), edits,
					docOf(&Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(float64(1)), Spread: Some(false)}}, Children: []*Node{read()}})},
			)
		}
		rows = append(rows, classRow{item.name + ", two empty paragraphs under the other bullet", "- A\n* " + item.box + "X\n\n  Y\n", "- A\n\n* " + item.box + "[]()\n\n  []()\n",
			[]treeEdit{deleting("X"), deleting("Y")}, docOf(bulletList(false, listItem(false, paragraph("A"))), bulletList(false, taskItem(item.checked, paragraph(""), paragraph(""))))})
	}
	ordered := func() *Node {
		return &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(float64(1)), Spread: Some(false)}}, Children: []*Node{emptiedItem()}}
	}
	quote := func() *Node { return &Node{Type: "blockquote", Children: []*Node{bulletList(false, emptiedItem())}} }
	rows = append(rows, []classRow{
		{"under the other bullet", "- A\n* X\n\n  After\n", "- A\n\n* []()\n\n  After\n", []treeEdit{deleting("X")},
			docOf(bulletList(false, listItem(false, paragraph("A"))), bulletList(false, emptiedItem()))},
		{"ordered, spread", "1. X\n\n   After\n", "1. []()\n\n   After\n", []treeEdit{deleting("X")}, docOf(ordered())},
		{"ordered, tight", "1. X\n\n   After\n", "1. []()\n\n   After\n", []treeEdit{deleting("X"), tightening}, docOf(ordered())},
		{"in a quote, spread", "> - X\n>\n>   After\n", "> - []()\n>\n>   After\n", []treeEdit{deleting("X")}, docOf(quote())},
		{"in a quote, tight", "> - X\n>\n>   After\n", "> - []()\n>\n>   After\n", []treeEdit{deleting("X"), tightening}, docOf(quote())},
		{"a sub-item under words", "- P\n  - X\n\n    After\n", "- P\n  - []()\n\n    After\n", []treeEdit{deleting("X")},
			docOf(bulletList(false, listItem(false, paragraph("P"), bulletList(false, emptiedItem()))))},
		{"the first item of a sublist right after a table's last row in a tight item",
			"- P\n\n  | a |\n  | - |\n  | b |\n\n  - X\n\n    After\n", "- P\n  | a |\n  | --- |\n  | b |\n  - []()\n\n    After\n", []treeEdit{deleting("X"), tightening},
			docOf(bulletList(false, listItem(false, paragraph("P"), &Node{Type: "table", Children: []*Node{
				{Type: "table_header_row", Children: []*Node{{Type: "table_header", Children: []*Node{paragraph("a")}}}},
				{Type: "table_row", Children: []*Node{{Type: "table_cell", Children: []*Node{paragraph("b")}}}},
			}}, bulletList(false, emptiedItem()))))},
		{"the first item of a sublist under an empty item", "- X\n  - Y\n\n    After\n", "- - []()\n\n    After\n", []treeEdit{deleting("X"), deleting("Y")},
			docOf(bulletList(false, listItem(false, paragraph(""), bulletList(false, emptiedItem()))))},
		// A paragraph of hard breaks alone is written as the empty paragraph it reads back as.
		{"a first paragraph of one hard break", "- X\n\n  After\n", "- []()\n\n  After\n", []treeEdit{insertingBreaks("X", 1, true, noSoftBreak)}, docOf(bulletList(false, emptiedItem()))},
		{"a first paragraph of two hard breaks", "- X\n\n  After\n", "- []()\n\n  After\n", []treeEdit{insertingBreaks("X", 2, true, noSoftBreak)}, docOf(bulletList(false, emptiedItem()))},
		{"a first paragraph of one soft break", "- X\n\n  After\n", "- []()\n\n  After\n", []treeEdit{insertingBreaks("X", 1, true, softFirst)}, docOf(bulletList(false, emptiedItem()))},
		{"a first paragraph of a hard and a soft break", "- X\n\n  After\n", "- []()\n\n  After\n", []treeEdit{insertingBreaks("X", 2, true, softLast)}, docOf(bulletList(false, emptiedItem()))},
		// A class item is written spread whatever its tree holds, so a tight one writes a blank line
		// before every block after After as well, and so does a typed block it holds between its
		// own blocks: written tight, those lines would differ from what its spread reading writes.
		{"a tight item holding a sublist after After", "- X\n\n  After\n\n  - c\n", "- []()\n\n  After\n\n  - c\n", []treeEdit{deleting("X"), tightening},
			docOf(bulletList(false, listItem(true, paragraph(""), paragraph("After"), bulletList(false, listItem(false, paragraph("c"))))))},
		{"a tight item holding code after After", "- X\n\n  After\n\n  ```\n  x\n  ```\n", "- []()\n\n  After\n\n  ```\n  x\n  ```\n", []treeEdit{deleting("X"), tightening},
			docOf(bulletList(false, listItem(true, paragraph(""), paragraph("After"), &Node{Type: "code_block", Children: []*Node{{Type: "text", Text: "x"}}})))},
		{"a tight item holding a typed block of a paragraph and a list after After",
			"- X\n\n  After\n\n  " + calloutOpening + "\n  x\n\n  - y\n  :::\n", "- []()\n\n  After\n\n  " + calloutOpening + "\n  x\n\n  - y\n  :::\n", []treeEdit{deleting("X"), tightening},
			docOf(bulletList(false, listItem(true, paragraph(""), paragraph("After"), &Node{Type: "callout", Children: []*Node{paragraph("x"), bulletList(false, listItem(false, paragraph("y")))}})))},
		// A block after the run that cannot open on the line after a paragraph - a list starting
		// past one, a list whose first item is empty, a heading written setext - takes the blank
		// line every block after the run takes, so none is read as a lazy line or a setext
		// underline of `[]()`; and with that line before a table no text stands before the table
		// in the paragraph goldmark reads (textBeforeTable), so an empty item after it opens there.
		{"a tight item's two empty paragraphs then a list starting at 2", "- X\n\n  Y\n\n  2. c\n", "- []()\n\n  []()\n\n  2. c\n", []treeEdit{deleting("X"), deleting("Y"), tightening},
			docOf(bulletList(false, listItem(false, paragraph(""), paragraph(""), &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(float64(2)), Spread: Some(false)}}, Children: []*Node{listItem(false, paragraph("c"))}})))},
		{"a tight item's two empty paragraphs then a list whose first item is empty", "- X\n\n  Y\n\n  - Z\n  - c\n", "- []()\n\n  []()\n\n  - \n  - c\n", []treeEdit{deleting("X"), deleting("Y"), deleting("Z"), tightening},
			docOf(bulletList(false, listItem(false, paragraph(""), paragraph(""), bulletList(false, listItem(false, paragraph("")), listItem(false, paragraph("c"))))))},
		{"a tight item's two empty paragraphs then a level-1 heading holding a hard break between two words", "- X\n\n  Y\n\n  One\\\n  two\n  ===\n", "- []()\n\n  []()\n\n  One\\\n  two\n  ===\n", []treeEdit{deleting("X"), deleting("Y"), tightening},
			docOf(bulletList(false, listItem(false, paragraph(""), paragraph(""), &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(1.0)}}, Children: []*Node{
				{Type: "text", Text: "One"}, {Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}, {Type: "text", Text: "two"},
			}})))},
		{"a tight item's two empty paragraphs, a table, then a list whose first item is empty", "- X\n\n  Y\n\n  | a |\n  | - |\n  | b |\n\n  - Z\n  - c\n", "- []()\n\n  []()\n\n  | a |\n  | --- |\n  | b |\n\n  - \n  - c\n",
			[]treeEdit{deleting("X"), deleting("Y"), deleting("Z"), tightening},
			docOf(bulletList(false, listItem(false, paragraph(""), paragraph(""), table(), bulletList(false, listItem(false, paragraph("")), listItem(false, paragraph("c"))))))},
		// A paragraph after a sublist whose last item ends in the run would be a lazy line of its
		// last `[]()` on the next line, so it is written after a blank line, which spreads the item
		// holding both in both readers: that item is written spread whatever its tree holds.
		{"words, then a sublist whose last item holds only two empty paragraphs, then a paragraph, tight", "- W\n  - X\n\n    Y\n\n  After\n", "- W\n\n  - []()\n\n    []()\n\n  After\n",
			[]treeEdit{deleting("X"), deleting("Y"), tightening},
			docOf(bulletList(false, listItem(false, paragraph("W"), bulletList(false, listItem(false, paragraph(""), paragraph(""))), paragraph("After"))))},
		{"words, then a sublist ending in a sub-item whose last item holds only two empty paragraphs, then a paragraph, tight", "- W\n  - P\n    - X\n\n      Y\n\n  After\n", "- W\n\n  - P\n    - []()\n\n      []()\n\n  After\n",
			[]treeEdit{deleting("X"), deleting("Y"), tightening},
			docOf(bulletList(false, listItem(false, paragraph("W"), bulletList(false, listItem(false, paragraph("P"), bulletList(false, listItem(false, paragraph(""), paragraph(""))))), paragraph("After"))))},
	}...)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc, err := ParseWithBlockIDs(row.seed, counterBlockIDs())
			if err != nil {
				t.Fatalf("ParseWithBlockIDs(%q): %v", row.seed, err)
			}
			for _, edit := range row.edits {
				edit(t, doc)
			}
			checkEmptyFirstParagraphWriting(t, doc, row.want, row.read)
		})
	}
	t.Run("controls", func(t *testing.T) {
		// Each row with a read is an empty paragraph right before a block that is not a paragraph:
		// written as nothing, the item read back plain, holding the empty paragraph and the block,
		// and stored by a whole-document write.
		for _, row := range []struct {
			name string
			doc  *Node
			want string
			read *Node
		}{
			{"a typed block opening with a paragraph", docOf(&Node{Type: "requirement", Attrs: Attrs{BlockID: Some("r")}, Children: []*Node{paragraph(""), paragraph("After")}}), ":::requirement{#r}\nAfter\n:::\n", nil},
			{"words before a paragraph", docOf(bulletList(false, listItem(true, paragraph("P"), paragraph("After")))), "- P\n\n  After\n", nil},
			{"only an empty paragraph", docOf(bulletList(false, listItem(false, paragraph("")))), "- \n", nil},
			{"before code", docOf(bulletList(false, listItem(false, paragraph(""), code()))), "- ```\n  c\n  ```\n", docOf(bulletList(false, listItem(false, paragraph(""), code())))},
			{"before a quote", docOf(bulletList(false, listItem(false, paragraph(""), blockquote()))), "- > q\n", docOf(bulletList(false, listItem(false, paragraph(""), blockquote())))},
			{"a task with words before a paragraph", docOf(bulletList(false, taskItem(true, paragraph("P"), paragraph("After")))), "- [x] P\n\n  After\n", nil},
			{"an emptied task before code", docOf(bulletList(false, taskItem(true, paragraph(""), code()))), "- ```\n  c\n  ```\n", docOf(bulletList(false, listItem(false, paragraph(""), code())))},
			{"an emptied task before a quote", docOf(bulletList(false, taskItem(false, paragraph(""), blockquote()))), "- > q\n", docOf(bulletList(false, listItem(false, paragraph(""), blockquote())))},
			{"an emptied task before a table", docOf(bulletList(false, taskItem(true, paragraph(""), table()))), "- | a |\n  | --- |\n  | b |\n", docOf(bulletList(false, listItem(false, paragraph(""), table())))},
			{"an emptied task before a list", docOf(bulletList(false, taskItem(false, paragraph(""), sublist()))), "- - c\n", docOf(bulletList(false, listItem(false, paragraph(""), sublist())))},
			{"an emptied task alone", docOf(bulletList(false, taskItem(true, paragraph("")))), "- \n", nil},
		} {
			t.Run(row.name, func(t *testing.T) {
				got := mustRender(t, row.doc)
				if got != row.want {
					t.Errorf("Render = %q, want %q", got, row.want)
				}
				if row.read == nil {
					return
				}
				back, err := ParseForWrite(got, nil)
				if err != nil {
					t.Fatalf("ParseForWrite(%q): %v", got, err)
				}
				treeWriting{writer: "Go", markdown: got}.check(t, "Go", back, row.read)
			})
		}
	})
	t.Run("ParseForWrite stores each measured writing of an empty run", func(t *testing.T) {
		two := func(checked any, blocks ...*Node) *Node {
			return taskItem(checked, append([]*Node{paragraph(""), paragraph("")}, blocks...)...)
		}
		orderedOf := func(item *Node) *Node {
			return &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(float64(1)), Spread: Some(false)}}, Children: []*Node{item}}
		}
		for _, row := range []struct {
			markdown string
			read     *Node
		}{
			{"- []()\n\n  []()\n", docOf(bulletList(false, two(nil)))},
			{"- [ ] []()\n\n  []()\n", docOf(bulletList(false, two(false)))},
			{"- [x] []()\n\n  []()\n", docOf(bulletList(false, two(true)))},
			{"* [x] []()\n\n  []()\n", docOf(bulletList(false, two(true)))},
			{"1. []()\n\n   []()\n", docOf(orderedOf(two(nil)))},
			{"> - [x] []()\n>\n>   []()\n", docOf(&Node{Type: "blockquote", Children: []*Node{bulletList(false, two(true))}})},
			{"- []()\n\n  []()\n\n  []()\n", docOf(bulletList(false, listItem(false, paragraph(""), paragraph(""), paragraph(""))))},
			{"- []()\n\n  []()\n\n  ```\n  c\n  ```\n", docOf(bulletList(false, two(nil, code())))},
			{"- [x] []()\n\n  []()\n\n  ```\n  c\n  ```\n", docOf(bulletList(false, two(true, code())))},
			{"- [x] []()\n\n  []()\n\n  > q\n", docOf(bulletList(false, two(true, blockquote())))},
			{"- [x] []()\n\n  []()\n\n  - c\n", docOf(bulletList(false, two(true, sublist())))},
			{"- [x] []()\n\n  []()\n\n  | a |\n  | - |\n  | b |\n", docOf(bulletList(false, two(true, table())))},
			{"- [x] []()\n\n  []()\n- B\n", docOf(bulletList(false, two(true), listItem(false, paragraph("B"))))},
			{"- []()\n\n  []()\n- B\n", docOf(bulletList(false, two(nil), listItem(false, paragraph("B"))))},
		} {
			read, err := ParseForWrite(row.markdown, nil)
			if err != nil {
				t.Errorf("ParseForWrite(%q): %v", row.markdown, err)
				continue
			}
			treeWriting{writer: "the measured writing", markdown: row.markdown}.check(t, "Go", read, row.read)
		}
	})
	t.Run("the readers' control: no reader fills an empty paragraph in before a paragraph", func(t *testing.T) {
		want := docOf(bulletList(false, listItem(false, paragraph("After"))))
		for _, markdown := range []string{"- After\n", "*\n  After\n"} {
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q): %v", markdown, err)
			}
			treeWriting{writer: "the control", markdown: markdown}.check(t, "Go", back, want)
		}
	})
	t.Run("a whole-document write of a tight class item is stored", func(t *testing.T) {
		for _, doc := range []*Node{
			docOf(bulletList(false, listItem(false, paragraph(""), paragraph("After")))),
			docOf(bulletList(false, listItem(false, paragraph(""), paragraph("After"), bulletList(false, listItem(false, paragraph("c")))))),
			docOf(bulletList(false, taskItem(false, paragraph(""), paragraph("After")))),
			docOf(bulletList(false, taskItem(true, paragraph(""), paragraph("After")))),
			docOf(bulletList(false, taskItem(true, paragraph(""), paragraph("")))),
			docOf(bulletList(false, taskItem(false, paragraph(""), paragraph(""), code()))),
			docOf(bulletList(false, listItem(false, paragraph("W"), bulletList(false, listItem(false, paragraph(""), paragraph(""))), paragraph("After")))),
		} {
			if err := RefuseMisreadDocument(doc); err != nil {
				t.Errorf("RefuseMisreadDocument of %s = %v, want it stored: its item is written spread and reads back spread", itemTreeOf(doc), err)
			}
		}
	})
	t.Run("the exchange of the plain class item", func(t *testing.T) {
		doc := docOf(bulletList(false, listItem(true, paragraph(""), paragraph("After"))))
		list := doc.Children[0]
		item := list.Children[0]
		list.SetID("l")
		item.SetID("i")
		item.Children[0].SetID("p1")
		item.Children[1].SetID("p2")
		want := joinExchangeLines([]string{
			`dispatch-exchange-v1 {"base":"tx-41","document":"CORE-1/spec"}`,
			`::::dispatch-node {"attrs":{"spread":false},"id":"l","kind":"node","revision":"r:l","type":"bullet_list"}`,
			``,
			`::::dispatch-children`,
			`:::::dispatch-node {"attrs":{"checked":null,"label":"•","listType":"bullet","spread":true},"id":"i","kind":"node","revision":"r:i","type":"list_item"}`,
			``,
			`:::::dispatch-children`,
			`::::::dispatch-node {"attrs":{},"id":"p1","kind":"node","revision":"r:p1","type":"paragraph"}`,
			``,
			`::::::dispatch-children`,
			`::::::`,
			`::::::dispatch-node {"attrs":{},"id":"p2","kind":"node","revision":"r:p2","type":"paragraph"}`,
			`After`,
			`::::::dispatch-children`,
			`::::::`,
			`:::::`,
			`::::`,
		})
		if got := renderExchangeForTest(t, doc); got != want {
			t.Errorf("RenderExchange = %q, want %q", got, want)
		}
	})
}

func TestClassDescendantsDeriveAncestorSpread(t *testing.T) {
	t.Parallel()
	for _, row := range ancestorSpreadRows(t) {
		t.Run(row.name, func(t *testing.T) {
			if row.bytesOnly {
				if got := mustRender(t, row.doc); got != row.goWrites {
					t.Errorf("Render = %q, want %q", got, row.goWrites)
				}
				return
			}
			checkEmptyFirstParagraphWriting(t, row.doc, row.goWrites, row.read)
			if err := RefuseMisreadDocument(row.doc); err != nil {
				t.Errorf("RefuseMisreadDocument: %v", err)
			}
			back, err := ParseForWrite(row.goWrites, nil)
			if err != nil {
				t.Fatal(err)
			}
			treeWriting{writer: "Go", markdown: row.goWrites}.check(t, "ParseForWrite", back, row.read)
			if again := mustRender(t, back); again != row.goWrites {
				t.Errorf("Render(ParseForWrite(%q)) = %q", row.goWrites, again)
			}
		})
	}
}

// checkEmptyFirstParagraphWriting asserts that Render writes doc as want, which Go reads back as
// read, ParseForWrite stores, and Render writes again as itself.
func checkEmptyFirstParagraphWriting(t *testing.T, doc *Node, want string, read *Node) {
	t.Helper()
	got := mustRender(t, doc)
	if got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}
	back, err := Parse(got)
	if err != nil {
		t.Fatalf("Parse(%q): %v", got, err)
	}
	treeWriting{writer: "Go", markdown: got}.check(t, "Go", back, read)
	if _, err := ParseForWrite(got, nil); err != nil {
		t.Errorf("ParseForWrite(%q): %v", got, err)
	}
	if again := mustRender(t, back); again != got {
		t.Errorf("Render(Parse(%q)) = %q", got, again)
	}
}

// A code span's later line is written without its containers' prefix wherever those containers
// would eat the line's own indentation (takesCodeLineIndent), which keeps the code's text as it
// is. A line holding one complete HTML tag and nothing else cannot be written so: without the
// prefix it is a lazy continuation line, and a CommonMark reader opens a block of HTML of kind 7
// on it, ending the paragraph, the quote, item or definition around it and the code with them.
// Written behind the prefix the line continues the paragraph, which that kind of block
// interrupts nowhere, and the containers take the prefix off the code's text again
// (codeLineOpensHTML).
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

// An email link is one the writer can write as its address (isBareEmailLink) only where the
// transform's email matcher (findEmails) links its text whole, so the two cannot disagree: an
// address with no local part (`@b.test`), whose `@` the matcher never starts at, is not one, nor is
// one ending in a digit or one whose href or title differs.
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

// A whole text's reader drops the U+FEFF it starts with as a byte order mark
// (text.WithoutLeadingMark), so a paragraph whose text starts with U+FEFF where the rendering
// starts has that character written as the reference `&#xFEFF;`, which reads back as the
// character: a U+FEFF written `&#65279;` or `&#xFEFF;`, the second of two marks the whole text
// behind them keeps, and one before a tilde the run is written again for, whose every spelling
// writes the reference. The rendering reads back as the paragraph, and a write of the markdown
// stores that rendering rather than refusing it as a misread. A U+FEFF after the first character
// is written as it is.
func TestRenderWritesALeadingByteOrderMarkOfTheTextAsAReference(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown string
		// text is the paragraph's text the markdown reads as, and want its rendering.
		text, want string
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

// Go's writing of the footnote-definition rows of writerTreeRows reads back with each block in its
// place, without the engine's answers: inside a quote and in each control, Go keeps main's bytes.
func TestRenderKeepsAParagraphAfterAnItemsDefinition(t *testing.T) {
	t.Parallel()
	for _, row := range writerTreeRows(t) {
		if !strings.HasPrefix(row.name, "a definition after ") && !strings.HasPrefix(row.name, "a sublist ending in a definition") && !strings.HasPrefix(row.name, "control: ") {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			markdown, err := Render(row.doc)
			if err != nil {
				t.Fatal(err)
			}
			if row.goWrites != "" && markdown != row.goWrites {
				t.Errorf("Render = %q, want main's %q", markdown, row.goWrites)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q): %v", markdown, err)
			}
			treeWriting{writer: "Go", markdown: markdown, spread: row.goSpread}.check(t, "Go", back, asMarkdownHoldsIt(row.doc))
		})
	}
}
