package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestRenderEscapesBlockMarkerLinesInsideParagraphs(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"---",
		"***",
		"___",
		"-  -  -",
		":::callout{kind=\"warning\"}",
		":::ask{#a1}",
		":::",
		"::foo",
		"::::x{a=\"b\"}",
		"~~~",
		"~~~~ swallowed",
		"<div",
		"<!-- note",
		":smile{x}",
		"::1",
	} {
		t.Run(text, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{
				Type: "text",
				Text: text,
			}}}}}
			markdown, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if !back.Equal(doc) {
				t.Fatalf("Parse(Render()) of %q = %q, want the paragraph back", text, mustRender(t, back))
			}
		})
	}
}

func TestRenderKeepsTheBlocksAfterALineThatWouldOpenAFenceOrCloseATypedBlock(t *testing.T) {
	t.Parallel()
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	hardBreak := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
	paragraph := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	callout := func(children ...*Node) *Node {
		return &Node{Type: "callout", Attrs: Attrs{BlockID: Some("c1"), Block: BlockValues{"kind": "note", "title": "T"}}, Children: children}
	}
	after := paragraph(text("After."))
	for name, doc := range map[string]*Node{
		"a paragraph of tildes":                       {Type: "doc", Children: []*Node{paragraph(text("~~~")), after}},
		"tildes with an info string":                  {Type: "doc", Children: []*Node{paragraph(text("~~~ go")), after}},
		"tildes after a hard break":                   {Type: "doc", Children: []*Node{paragraph(text("a"), hardBreak, text("~~~")), after}},
		"tildes in a list item":                       {Type: "doc", Children: []*Node{{Type: "bullet_list", Children: []*Node{{Type: "list_item", Children: []*Node{paragraph(text("~~~"))}}}}, after}},
		"tildes in a blockquote":                      {Type: "doc", Children: []*Node{{Type: "blockquote", Children: []*Node{paragraph(text("~~~"))}}, after}},
		"tildes in a typed block":                     {Type: "doc", Children: []*Node{callout(paragraph(text("~~~"))), after}},
		"::: after a hard break in it":                {Type: "doc", Children: []*Node{callout(paragraph(text("a"), hardBreak, text(":::")), paragraph(text("Inside."))), after}},
		"::: after a hard break in a list item in it": {Type: "doc", Children: []*Node{callout(&Node{Type: "bullet_list", Children: []*Node{{Type: "list_item", Children: []*Node{paragraph(text("a"), hardBreak, text(":::"))}}}}, paragraph(text("Inside."))), after}},
	} {
		t.Run(name, func(t *testing.T) {
			markdown := mustRender(t, doc)
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if len(back.Children) != len(doc.Children) || len(back.Children[0].Children) != len(doc.Children[0].Children) {
				t.Fatalf("Parse(%q) = %q, want every block back", markdown, mustRender(t, back))
			}
			for index, block := range doc.Children {
				if back.Children[index].Type != block.Type {
					t.Fatalf("Parse(%q) block %d is a %s, want a %s", markdown, index, back.Children[index].Type, block.Type)
				}
			}
			if again := mustRender(t, back); again != markdown {
				t.Fatalf("Render(Parse(%q)) = %q", markdown, again)
			}
		})
	}
}

func TestRenderWritesALeadingRuleAsAsterisksOnlyWhereDashesAreMisread(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ after, opener string }{
		"alone":                     {"", "---"},
		"a paragraph":               {"a\n", "---"},
		"two paragraphs":            {"a\n\nb\n", "---"},
		"a heading":                 {"# a\n", "---"},
		"code":                      {"```\nc\n```\n", "---"},
		"an image":                  {"![a](https://x.test/i.png)\n", "---"},
		"a callout":                 {":::callout{#c1 kind=\"note\" title=\"T\"}\nx\n:::\n", "***"},
		"a heading, then text":      {"## title: x\n\nBody.\n", "---"},
		"a second rule":             {"x\n\n***\n\ny\n", "***"},
		"a code line ---":           {"x\n\n```\n---\n```\n", "***"},
		"a code line --- and space": {"x\n\n```\n--- \n```\n", "***"},
		"a list":                    {"- a\n", "***"},
		"a quote":                   {"> q\n", "***"},
		"a footnote definition":     {"x[^1]\n\n[^1]: n\n", "***"},
	} {
		t.Run(name, func(t *testing.T) {
			source := "***\n"
			if test.after != "" {
				source += "\n" + test.after
			}
			doc, err := Parse(source)
			if err != nil {
				t.Fatal(err)
			}
			markdown := mustRender(t, doc)
			if !strings.HasPrefix(markdown, test.opener+"\n") {
				t.Fatalf("Render() = %q, want the leading rule written %s", markdown, test.opener)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if !back.Equal(doc) {
				t.Fatalf("Parse(%q) = %q, want every block back", markdown, mustRender(t, back))
			}
		})
	}
}

func TestRenderEscapesBlockFormsInAListNestedInABlockquote(t *testing.T) {
	t.Parallel()
	for _, marker := range []string{"<div", "~~~"} {
		t.Run(marker, func(t *testing.T) {
			tree, err := Parse("> - a\n>   - b\n>\n>     x\n\nAfter.\n")
			if err != nil {
				t.Fatal(err)
			}
			item := tree.Children[0].Children[0].Children[0].Children[1].Children[0]
			item.Children[1].Children[0].Text = marker
			markdown := mustRender(t, tree)
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if len(back.Children) != 2 || back.Children[1].Type != "paragraph" {
				t.Fatalf("Parse(%q) = %q, want the blockquote and the paragraph after it", markdown, mustRender(t, back))
			}
			if again := mustRender(t, back); again != markdown {
				t.Fatalf("Render(Parse(%q)) = %q", markdown, again)
			}
		})
	}
}

func TestRenderKeepsTildesAsTheyWereWritten(t *testing.T) {
	t.Parallel()
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	struck := Mark{Type: "strike_through"}
	paragraph := func(children ...*Node) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
	}
	for name, doc := range map[string]*Node{
		"a single-tilde pair":       paragraph(text("~a~")),
		"a pair across words":       paragraph(text("keep ~this~ as typed")),
		"struck text ending in ~":   paragraph(text("x~", struck), text(" tail")),
		"struck text starting in ~": paragraph(text("x "), text("~a", struck)),
		"a struck tilde alone":      paragraph(text("a "), text("~", struck), text(" b")),
	} {
		t.Run(name, func(t *testing.T) {
			markdown := mustRender(t, doc)
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if !back.Equal(doc) {
				t.Fatalf("Parse(%q) = %q, want the text and its marks back", markdown, mustRender(t, back))
			}
		})
	}
	for _, test := range []struct {
		doc  *Node
		want string
	}{
		{paragraph(text("about ~200ms")), "about ~200ms\n"},
		{paragraph(text("done", struck), text(" tail")), "~~done~~ tail\n"},
		{paragraph(text("a ~b~~ c")), "a &#126;b&#126;&#126; c\n"},
		{paragraph(text("Plain ~a~~ text.")), "Plain &#126;a&#126;&#126; text.\n"},
		{paragraph(text("Plain "), text("~", struck), text(" end.")), "Plain ~~&#126;~~ end.\n"},
		{paragraph(text("approx ~5", struck)), "~~approx &#126;5~~\n"},
		{paragraph(text("~~~x~~")), "&#126;&#126;&#126;x&#126;&#126;\n"},
	} {
		if got := mustRender(t, test.doc); got != test.want {
			t.Errorf("Render() = %q, want %q", got, test.want)
		}
	}
}

func TestRenderKeepsHeadingAndTaskTextThatReadsAsSyntax(t *testing.T) {
	t.Parallel()
	text := func(value string) *Node { return &Node{Type: "text", Text: value} }
	heading := func(value string) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(2.0)}}, Children: []*Node{text(value)}}}}
	}
	item := func(value string) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "bullet_list", Children: []*Node{{Type: "list_item", Children: []*Node{
			{Type: "paragraph", Children: []*Node{text(value)}},
		}}}}}}
	}
	for name, doc := range map[string]*Node{
		"a heading ending in #":   heading("a #"),
		"a heading ending in ###": heading("Step 3 ###"),
		"a heading of # alone":    heading("# #"),
		"an item beginning [ ]":   item("[ ]"),
		"an item beginning [x]":   item("[x] done"),
	} {
		t.Run(name, func(t *testing.T) {
			markdown := mustRender(t, doc)
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if got, want := mustRender(t, back), markdown; got != want || flatText(back) != flatText(doc) {
				t.Fatalf("Parse(%q) = %q, want the text back", markdown, got)
			}
		})
	}
	for _, test := range []struct {
		doc  *Node
		want string
	}{
		{heading("C#"), "## C#\n"},
		{heading("a # b"), "## a # b\n"},
		{&Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{text("[ ] later")}}}}, "[ ] later\n"},
	} {
		if got := mustRender(t, test.doc); got != test.want {
			t.Fatalf("Render() = %q, want the bytes the writer before sjawhar/legion#1429 writes, %q", got, test.want)
		}
	}
}

func flatText(node *Node) string {
	if node.Type == "text" {
		return node.Text
	}
	var out strings.Builder
	for _, child := range node.Children {
		out.WriteString(flatText(child))
	}
	return out.String()
}

func TestRenderKeepsWhitespaceAtATextblocksEdges(t *testing.T) {
	t.Parallel()
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	hardBreak := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
	doc := func(block *Node) *Node { return &Node{Type: "doc", Children: []*Node{block}} }
	paragraph := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	cell := func(kind, value string) *Node { return &Node{Type: kind, Children: []*Node{paragraph(text(value))}} }
	for name, tree := range map[string]*Node{
		"a paragraph's leading space":   doc(paragraph(text(" x"))),
		"three leading spaces":          doc(paragraph(text("   x"))),
		"a paragraph's trailing spaces": doc(paragraph(text("x  "))),
		"a leading tab":                 doc(paragraph(text("\tx"))),
		"a backslash before the last":   doc(paragraph(text("a\\ "))),
		"after a hard break":            doc(paragraph(text("a"), hardBreak, text(" b"))),
		"a heading's edges":             doc(&Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(2.0)}}, Children: []*Node{text(" x ")}}),
		"a table cell's edges": doc(&Node{Type: "table", Children: []*Node{
			{Type: "table_header_row", Children: []*Node{cell("table_header", "h")}},
			{Type: "table_row", Children: []*Node{cell("table_cell", " x ")}},
		}}),
	} {
		t.Run(name, func(t *testing.T) {
			markdown := mustRender(t, tree)
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if flatText(back) != flatText(tree) {
				t.Fatalf("Parse(%q) has text %q, want %q", markdown, flatText(back), flatText(tree))
			}
			if again := mustRender(t, back); again != markdown {
				t.Fatalf("Render(Parse(%q)) = %q", markdown, again)
			}
		})
	}
	link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://x.test")}}}
	for _, test := range []struct {
		tree *Node
		want string
	}{
		{doc(paragraph(text(" x", link))), "[ x](https://x.test)\n"},
		{doc(paragraph(text("a  b"))), "a  b\n"},
	} {
		if got := mustRender(t, test.tree); got != test.want {
			t.Fatalf("Render() = %q, want the bytes the writer before sjawhar/legion#1429 writes, %q", got, test.want)
		}
	}
}

func TestRenderKeepsABackslashBeforeACarriageReturn(t *testing.T) {
	t.Parallel()
	tree := &Node{Type: "doc", Children: []*Node{paragraph("a\\\rb")}}
	markdown := mustRender(t, tree)
	if want := "a\\\\&#13;b\n"; markdown != want {
		t.Fatalf("Render() = %q, want %q", markdown, want)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatalf("Parse(%q) = %v", markdown, err)
	}
	if !back.Equal(tree) {
		t.Fatalf("Parse(%q) has text %q, want %q", markdown, flatText(back), flatText(tree))
	}
	inline, err := ParseInline(markdown, NewWriteBudget())
	if err != nil {
		t.Fatalf("ParseInline(%q) = %v", markdown, err)
	}
	if got, want := inlineSignature(inline), inlineSignature(tree.Children[0].Children); !slices.Equal(got, want) {
		t.Fatalf("ParseInline(%q) = %q, want %q", markdown, got, want)
	}
	if again := mustRender(t, back); again != markdown {
		t.Fatalf("Render(Parse(%q)) = %q", markdown, again)
	}
}

func TestRenderKeepsWhitespaceAtAMarksEdges(t *testing.T) {
	t.Parallel()
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	strong, emphasis, strike := Mark{Type: "strong"}, Mark{Type: "emphasis"}, Mark{Type: "strike_through"}
	link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://x.test")}}}
	paragraph := func(children ...*Node) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
	}
	for name, tree := range map[string]*Node{
		"bold text opening with a space":    paragraph(text(" x", strong), text(" tail")),
		"italic text closing with a space":  paragraph(text("a "), text("x ", emphasis), text(" b")),
		"struck text with both":             paragraph(text(" x ", strike), text(" tail")),
		"after a hard break":                paragraph(text("a"), &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}, text(" x", strong)),
		"nested marks":                      paragraph(text("a "), text(" x", strong, emphasis), text(" b")),
		"asterisks beside bold's delimiter": paragraph(text("***", strong), text(" tail")),
		"a backslash and an asterisk":       paragraph(text("a\\*", emphasis), text(" tail")),
		"bold inside a link":                paragraph(text("a "), text(" x", strong, link), text(" b")),
	} {
		t.Run(name, func(t *testing.T) {
			markdown := mustRender(t, tree)
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if got, want := inlineSignature(back.Children[0].Children), inlineSignature(tree.Children[0].Children); !slices.Equal(got, want) {
				t.Fatalf("Parse(%q) = %q, want %q", markdown, got, want)
			}
		})
	}
	for _, test := range []struct {
		tree *Node
		want string
	}{
		{paragraph(text("a "), text(" x ", link), text(" b")), "a [ x ](https://x.test) b\n"},
		{paragraph(text("a "), text("x y", strong), text(" b")), "a **x y** b\n"},
		{paragraph(text("*.", strike), text(" b")), "~~*.~~ b\n"},
	} {
		if got := mustRender(t, test.tree); got != test.want {
			t.Fatalf("Render() = %q, want the bytes the writer before sjawhar/legion#1429 writes, %q", got, test.want)
		}
	}
}

func TestRenderKeepsAsterisksAndUnderscoresThatWouldPair(t *testing.T) {
	t.Parallel()
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	hardBreak := &Node{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}}
	link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://x.test")}}}
	paragraph := func(children ...*Node) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
	}
	for name, tree := range map[string]*Node{
		"underscores across a hard break": paragraph(text(" _"), hardBreak, text(" _")),
		"asterisks across a hard break":   paragraph(text("-*\\"), hardBreak, text("-*\\")),
		"inside italic text":              paragraph(text(":*\\", Mark{Type: "emphasis"}), text(" after")),
		"inside a link label":             paragraph(text("*[*", link), text(" after")),
	} {
		t.Run(name, func(t *testing.T) {
			markdown := mustRender(t, tree)
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if got, want := inlineSignature(back.Children[0].Children), inlineSignature(tree.Children[0].Children); !slices.Equal(got, want) {
				t.Fatalf("Parse(%q) = %q, want %q", markdown, got, want)
			}
		})
	}
	for _, test := range []struct {
		tree *Node
		want string
	}{
		{paragraph(text("user_id and 2 * 3")), "user_id and 2 * 3\n"},
		{paragraph(text("a * b"), hardBreak, text("c * d")), "a * b\\\nc * d\n"},
	} {
		if got := mustRender(t, test.tree); got != test.want {
			t.Fatalf("Render() = %q, want the bytes the writer before sjawhar/legion#1429 writes, %q", got, test.want)
		}
	}
}

// The read back a run's writing is held to (readsBackUnder, inlineSignature) holds a linked
// image's link and link title: a writing that drops the link, drops its
// title, moves the title onto the image or names another address reads back as another run, under
// no reader, so the writer keeps none of them; the run's own writing reads back under every reader.
func TestTheReadBackFailsARenderingThatLosesALinkedImagesLink(t *testing.T) {
	t.Parallel()
	nodes := []*Node{
		{Type: "text", Text: "see "},
		{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("i.png"), Alt: Some("x"), Title: Null[string](), Link: Some("https://u.com"), LinkTitle: Some("lt")}}},
	}
	signature := inlineSignature(nodes)
	readers := func(written string) int {
		return readsBackUnder([]byte(written), "", nil, signature)
	}
	const kept = `see [![x](i.png)](https://u.com "lt")`
	if got := readers(kept); got != readBackReaderCount {
		t.Fatalf("%q reads back under %d readers, want all %d", kept, got, readBackReaderCount)
	}
	for name, written := range map[string]string{
		"the link removed":                    "see ![x](i.png)",
		"the link title removed":              "see [![x](i.png)](https://u.com)",
		"the link title moved onto the image": `see [![x](i.png "lt")](https://u.com)`,
		"another address":                     `see [![x](i.png)](https://v.com "lt")`,
	} {
		if got := readers(written); got != 0 {
			t.Errorf("%s: %q reads back under %d readers, want none", name, written, got)
		}
	}
}

func TestRenderKeepsImageAltText(t *testing.T) {
	t.Parallel()
	image := func(alt string) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
			{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("https://x.test/i.png"), Alt: Some(alt), Title: Null[string]()}}},
			{Type: "text", Text: " after"},
		}}}}
	}
	for _, alt := range []string{"a[b", "[a]", "a\\", "a\\[b", "*a*", "`a`", "a&amp;b", "<b>", "a[b](u)", `a&amp;b [x]\y  z.png`} {
		t.Run(alt, func(t *testing.T) {
			markdown := mustRender(t, image(alt))
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			first := back.Children[0].Children[0]
			if got := attrsOf[ImageAttrs](first.Attrs.Core).Alt.Value(); first.Type != "image" || got != alt {
				t.Fatalf("Parse(%q) = %s with alt %q, want an image with alt %q", markdown, first.Type, got, alt)
			}
		})
	}
	img := func(alt string) *Node {
		return &Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("u"), Alt: Some(alt), Title: Null[string]()}}}
	}
	for _, test := range []struct {
		name, alt string
		block     func(*Node) *Node
	}{
		{"a list line after a line feed", "a\n- b", func(n *Node) *Node { return &Node{Type: "paragraph", Children: []*Node{n}} }},
		{"a line feed in a heading", "a\nb", func(n *Node) *Node {
			return &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(2.0)}}, Children: []*Node{n}}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: []*Node{test.block(img(test.alt))}}
			markdown := mustRender(t, doc)
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			var alts []string
			Walk(back, func(n *Node) bool {
				if n.Type == "image" {
					alt := attrsOf[ImageAttrs](n.Attrs.Core).Alt.Value()
					alts = append(alts, alt)
				}
				return true
			})
			if len(back.Children) != 1 || len(alts) != 1 || alts[0] != test.alt {
				t.Fatalf("Render() = %q, read back as %d blocks with alts %q, want one block with alt %q", markdown, len(back.Children), alts, test.alt)
			}
		})
	}
	for alt, want := range map[string]string{
		"a]b":                       "![a\\]b](https://x.test/i.png) after\n",
		"a*b":                       "![a*b](https://x.test/i.png) after\n",
		"Screenshot 2024-01-01.png": "![Screenshot 2024-01-01.png](https://x.test/i.png) after\n",
		"~b~~":                      "![\\~b\\~\\~](https://x.test/i.png) after\n",
		"**a*_":                     "![**a*_](https://x.test/i.png) after\n",
		"*a**_":                     "![*a**_](https://x.test/i.png) after\n",
		"_**a*":                     "![_**a*](https://x.test/i.png) after\n",
		"_*a**":                     "![_*a**](https://x.test/i.png) after\n",
	} {
		if got := mustRender(t, image(alt)); got != want {
			t.Fatalf("Render(alt %q) = %q, want the bytes an earlier writer stored, %q", alt, got, want)
		}
	}
}

func TestRenderKeepsCRLFImageAltTextWithoutLoneCR(t *testing.T) {
	t.Parallel()
	const alt = "a\r\nb"
	for _, row := range []struct{ name, markdown string }{
		{"paragraph", "![seed](u)\n"},
		{"heading", "# ![seed](u)\n"},
		{"table", "| image |\n| - |\n| ![seed](u) |\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc, err := Parse(row.markdown)
			if err != nil {
				t.Fatal(err)
			}
			Walk(doc, func(node *Node) bool {
				if node.Type == "image" {
					image := attrsOf[ImageAttrs](node.Attrs.Core)
					image.Alt = Some(alt)
					node.Attrs.Core = image
				}
				return true
			})
			markdown := mustRender(t, doc)
			if strings.Contains(strings.ReplaceAll(markdown, "\r\n", ""), "\r") {
				t.Errorf("Render() stores a raw lone CR: %q", markdown)
			}
			back, err := ParseRendering(markdown)
			if err != nil {
				t.Fatalf("ParseRendering(%q): %v", markdown, err)
			}
			var alts []string
			Walk(back, func(node *Node) bool {
				if node.Type == "image" {
					alts = append(alts, attrsOf[ImageAttrs](node.Attrs.Core).Alt.Value())
				}
				return true
			})
			if len(back.Children) != 1 || back.Children[0].Type != doc.Children[0].Type || len(alts) != 1 || alts[0] != alt {
				t.Errorf("Render() = %q, read back as %d blocks with alts %q, want one %s with alt %q",
					markdown, len(back.Children), alts, doc.Children[0].Type, alt)
			}
		})
	}
}

func TestRenderEscapesSetextUnderlinesInsideParagraphs(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		text        string
		first, next string
	}{
		{text: "Title\n===", first: "Title", next: "==="},
		{text: "Title\n--", first: "Title", next: "--"},
		{text: "a | b\n--- | ---", first: "a | b", next: "--- | ---"},
		{text: "Title\n:--", first: "Title", next: ":--"},
		{text: "Title\n-:", first: "Title", next: "-:"},
	} {
		t.Run(test.text, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{
				Type: "text",
				Text: test.text,
			}}}}}
			markdown, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			want := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
				{Type: "text", Text: test.first},
				{Type: "hardbreak", Attrs: Attrs{Core: HardbreakAttrs{IsInline: Some(false)}}},
				{Type: "text", Text: test.next},
			}}}}
			if !back.Equal(want) {
				t.Fatalf("Parse(Render()) of %q = %q, want %q then %q on its own line", test.text, mustRender(t, back), test.first, test.next)
			}
		})
	}
}

func TestRenderLeavesABlockFinalBackslashAlone(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		doc  *Node
		want string
	}{
		{
			name: "paragraph",
			doc:  &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: `C:\`}}}}},
			want: "C:\\\n",
		},
		{
			name: "heading",
			doc: &Node{Type: "doc", Children: []*Node{{
				Type:     "heading",
				Attrs:    Attrs{Core: HeadingAttrs{Level: Some(2.0)}},
				Children: []*Node{{Type: "text", Text: `C:\`}},
			}}},
			want: "## C:\\\n",
		},
		{
			name: "list item",
			doc: &Node{Type: "doc", Children: []*Node{{
				Type:  "bullet_list",
				Attrs: Attrs{carried: carriedAttrs{"marker": "-"}},
				Children: []*Node{{
					Type:     "list_item",
					Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: `C:\`}}}},
				}},
			}}},
			want: "- C:\\\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			markdown, err := Render(test.doc)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("Render() = %q, want %q", markdown, test.want)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if again := mustRender(t, back); again != markdown {
				t.Fatalf("Render(Parse()) = %q, want %q", again, markdown)
			}
		})
	}
}

// A `]` inside link text closes the link's label early: `[a]b](url)` reads back as plain text
// with the link gone, and text like `[x]: /u` makes the line a link reference definition that
// Parse refuses and the write parse drops. The image case already escapes `]` in alt text for the
// same reason.
func TestRenderEscapesBracketsInLinkText(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		`a]b`, `a]`, `]x`, `a](b)`, `[x]: /u`, `[^1]: n`,
	} {
		t.Run(text, func(t *testing.T) {
			link := []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://x.test")}}}}
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
				{Type: "text", Text: text, Marks: link},
			}}}}
			markdown, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			first := back.Children[0].Children[0]
			if first.Text != text || len(first.Marks) != 1 || first.Marks[0].Type != "link" {
				t.Fatalf("Parse(%q) = %#v, want %q under a link", markdown, first, text)
			}
		})
	}
}

func TestRenderLeavesPairedBracketsInLinkTextAlone(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		text string
		want string
	}{
		{text: `Issue [#42]`, want: "[Issue [#42]](https://x.test)\n"},
		{text: `[1]`, want: "[[1]](https://x.test)\n"},
		{text: `see [docs] here`, want: "[see [docs] here](https://x.test)\n"},
		{text: `a[b[c]d]e`, want: "[a[b[c]d]e](https://x.test)\n"},
	} {
		t.Run(test.text, func(t *testing.T) {
			link := []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://x.test")}}}}
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
				{Type: "text", Text: test.text, Marks: link},
			}}}}
			markdown, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("Render() = %q, want %q", markdown, test.want)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			first := back.Children[0].Children[0]
			if first.Text != test.text || len(first.Marks) != 1 || first.Marks[0].Type != "link" {
				t.Fatalf("Parse(%q) = %#v, want %q under a link", markdown, first, test.text)
			}
		})
	}
}

func TestRenderKeepsBracketsInABareURL(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ url, want string }{
		{"https://x.test/p?q=[1]&r", "https://x.test/p?q=[1]&r\n"},
		{"https://x.test/[a]/b", "https://x.test/[a]/b\n"},
		{"https://x.test/a]b", "https://x.test/a]b\n"},
		{"https://x.test/p?q=[1]", "[https://x.test/p?q=[1]](https://x.test/p?q=[1])\n"},
	} {
		url := test.url
		t.Run(url, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
				{Type: "text", Text: url, Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(url)}}}}},
			}}}}
			markdown, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			if markdown != test.want {
				t.Fatalf("Render() = %q, want %q", markdown, test.want)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			first := back.Children[0].Children[0]
			href := attrsOf[LinkAttrs](first.Marks[0].Attrs.Core).Href.Value()
			if first.Text != url || href != url {
				t.Fatalf("Parse(%q) = %q linking %q, want the whole address", markdown, first.Text, href)
			}
		})
	}
}

func TestRenderKeepsMarksAroundTextEndingInABackslash(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		marks []Mark
	}{
		{name: "strong", marks: []Mark{{Type: "strong"}}},
		{name: "emphasis", marks: []Mark{{Type: "emphasis"}}},
		{name: "inlineCode", marks: []Mark{{Type: "inlineCode"}}},
		{name: "link", marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://x.test")}}}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
				{Type: "text", Text: `a\`, Marks: test.marks},
				{Type: "text", Text: " tail"},
			}}}}
			markdown, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			first := back.Children[0].Children[0]
			if first.Text != `a\` || len(first.Marks) != 1 || first.Marks[0].Type != test.name {
				t.Fatalf("Parse(%q) = %#v, want %q under a %s mark", markdown, first, `a\`, test.name)
			}
			if again := mustRender(t, back); again != markdown {
				t.Fatalf("Render(Parse(%q)) = %q", markdown, again)
			}
		})
	}
}

func TestRenderKeepsAHardBreakAfterATrailingBackslash(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: "Ends in a backslash \\"},
		{Type: "hardbreak"},
		{Type: "text", Text: "next line"},
	}}}}
	markdown, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatalf("Parse(%q) = %v", markdown, err)
	}
	var kinds []string
	for _, child := range back.Children[0].Children {
		kinds = append(kinds, child.Type)
	}
	if strings.Join(kinds, ",") != "text,hardbreak,text" {
		t.Fatalf("Parse(Render()) inline = %v, rendered %q", kinds, markdown)
	}
	if again := mustRender(t, back); again != markdown {
		t.Fatalf("Render(Parse(Render())) = %q, want %q", again, markdown)
	}
}

func TestRenderKeepsLeadingWhitespaceOnAParagraph(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		text string
		want string
	}{
		{text: "    indented code", want: "&#32;   indented code\n"},
		{text: "\tindented tab", want: "&#9;indented tab\n"},
	} {
		t.Run(test.text, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{
				Type: "text",
				Text: test.text,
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
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if !back.Equal(doc) {
				t.Fatalf("Parse(Render()) = %q, want the paragraph back", mustRender(t, back))
			}
		})
	}
}

func TestRenderEscapesASetextUnderlineAfterAHardBreak(t *testing.T) {
	t.Parallel()
	paragraph := func() *Node {
		return &Node{Type: "paragraph", Children: []*Node{
			{Type: "text", Text: "Title"},
			{Type: "hardbreak"},
			{Type: "text", Text: "=="},
		}}
	}
	quote := func(child *Node) *Node { return &Node{Type: "blockquote", Children: []*Node{child}} }
	item := func(child *Node) *Node {
		children := []*Node{child}
		if child.Type != "paragraph" {
			children = []*Node{{Type: "paragraph"}, child}
		}
		return &Node{Type: "bullet_list", Children: []*Node{{Type: "list_item", Children: children}}}
	}
	reference := &Node{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: "x"},
		{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("n")}}},
	}}
	definition := func(child *Node) *Node {
		return &Node{Type: "footnote_definition", Attrs: Attrs{Core: FootnoteAttrs{Label: Some("n")}}, Children: []*Node{child}}
	}
	for _, test := range []struct {
		name   string
		blocks []*Node
		want   string
	}{
		{name: "a paragraph", blocks: []*Node{paragraph()}, want: "Title\\\n\\==\n"},
		{name: "a quote", blocks: []*Node{quote(paragraph())}, want: "> Title\\\n> \\==\n"},
		{name: "a list item", blocks: []*Node{item(paragraph())}, want: "- Title\\\n  \\==\n"},
		{name: "a quote in a list item", blocks: []*Node{item(quote(paragraph()))}, want: "- > Title\\\n  > \\==\n"},
		{name: "a list item in a quote", blocks: []*Node{quote(item(paragraph()))}, want: "> - Title\\\n>   \\==\n"},
		{name: "a footnote definition", blocks: []*Node{reference, definition(paragraph())}, want: "x[^n]\n\n[^n]: Title\\\n    \\==\n"},
		{name: "a quote in a footnote definition", blocks: []*Node{reference, definition(quote(paragraph()))}, want: "x[^n]\n\n[^n]: > Title\\\n    > \\==\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: test.blocks}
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
			if shape, want := blockKindsOf(back), blockKindsOf(doc); shape != want {
				t.Fatalf("Parse(Render()) blocks = %s, want %s", shape, want)
			}
			if again := mustRender(t, back); again != markdown {
				t.Fatalf("Render(Parse(Render())) = %q, want %q", again, markdown)
			}
		})
	}
}

func blockKindsOf(doc *Node) string {
	var kinds []string
	var walk func(*Node)
	walk = func(n *Node) {
		if isInlineNodeType(n.Type) {
			return
		}
		kinds = append(kinds, n.Type)
		for _, child := range n.Children {
			walk(child)
		}
	}
	walk(doc)
	return strings.Join(kinds, ",")
}

func TestRenderKeepsStoredMarkdownThatReadsBack(t *testing.T) {
	t.Parallel()
	for _, markdown := range []string{
		"See [`pmdoc.Parse` [source]](https://x.test) for details.\n",
		"See [**RFC** [7231]](https://x.test) for details.\n",
		"As shown [[1]](https://a.test)[[2]](https://b.test).\n",
		"See [Issue [#42]](https://x.test) for details.\n",
		"[::1](https://x.test) is the loopback.\n",
		"**::1**\n",
		"*___*\n",
		"~~---~~\n",
		"## ~~~ tildes\n",
		"Plain &#126;a&#126;&#126; text.\n",
		"~~approx &#126;5~~\n",
		"![\\~b\\~\\~](u)\n",
		"*[~~**é~~*\n",
		`x ~~\_\_\*\*é\_b~~**\ y [~~\_\_\*\*é\_b~~**]\(u) z` + "\n",
		"| a | b |\n| :--- | :--- |\n| ::1 | --- |\n",
		"<br is an element.\n",
		"<span class is not closed.\n",
		"a | b | c\\\n--- | ---\n",
		":::\n",
		":: a note\n",
		"The path is C:\\\n",
		"---\\\nnext\n",
		"***\\\nnext\n",
		"___\\\nnext\n",
		"<div\\\nnext\n",
		"- Step one\n\n  ---\n- --dry-run skips the push\n",
		"1. Step one\n\n   ---\n2. -1 means unlimited\n",
		"> - a\n>\n>   ---\n> - -b\n",
		"- a\\\n  <br>\n- <- x\n",
		":::callout{#c1 kind=\"note\" title=\"T\"}\n> :::\n:::\n",
		"::::callout{#c1 kind=\"note\" title=\"T\"}\n- a\\\n  :::\n\n```\n:::\n```\n::::\n",
		"::::callout{#c1 kind=\"note\" title=\"T\"}\n1. a\\\n   :::\n\n```\n:::\n```\n::::\n",
		":::callout{#c1 kind=\"note\" title=\"T\"}\n- :::\n:::\n",
		":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- first\n- :::\n:::\n",
		":::callout{#c1 kind=\"note\" title=\"T\"}\n1. :::\n:::\n",
		":::callout{#c kind=\"note\" title=\"T\"}\n\u00a0:::\n:::\n",
		"- [ ] ::1 answers on port 80\n",
		"- [x] ---\n",
		"- [ ] ~~~ tildes\n",
		"[    x](https://x.test)\n",
		"- > :::callout{#e kind=\"note\" title=\"T\"}\n  > \n  > :::\n",
		":::callout{#t1 kind=\"note\" title=\"T\"}\n- ```\n  \n  ```\n:::\n",
		"x[^f1]\n\n[^f1]: > ```\n    > \n    > ```\n",
		"x[^f2]\n\n[^f2]: > - a\n    >\n    >   ```\n    >   \n    >   ```\n",
		"- :::callout{#t1 kind=\"note\" title=\"T\"}\n  > ```\n  > \n  > ```\n  :::\n",
		"- a\n\n  :::callout{#t1 kind=\"note\" title=\"T\"}\n  ```\n  \n  ```\n  :::\n",
		"1. a\n\n   :::callout{#t1 kind=\"note\" title=\"T\"}\n   ```\n   \n   ```\n   :::\n2. b\n",
		"> - a\n>   - b\n>\n>   - c\n> - z\n",
		"ref[^n] here.\n\n[^n]: :::callout{#c kind=\"note\" title=\"\"}\n    - a\n\n      > q\n\n    > q\n    :::\n\n    tail\n",
		"Ref[^i] and \\[^İ] text.\n\n[^i]: Def.\n",
		"Write to [a@b.test](a@b.test).\n",
		"Write to [a@b.test](mailto:a@b.test).\n",
	} {
		t.Run(markdown, func(t *testing.T) {
			tree, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if got := mustRender(t, tree); got != markdown {
				t.Fatalf("Render(Parse(%q)) = %q, want the stored bytes", markdown, got)
			}
		})
	}
}

func TestRenderEscapesBlockFormsWhereTheyOpenABlock(t *testing.T) {
	t.Parallel()
	callout := &Node{Type: "callout", Attrs: Attrs{
		BlockID: Some("callout-1"), Block: BlockValues{"kind": "note", "title": "Read this"},
	}, Children: []*Node{
		{Type: "paragraph", Children: []*Node{{Type: "text", Text: "inside"}}},
		{Type: "paragraph", Children: []*Node{{Type: "text", Text: ":::"}}},
	}}
	table := &Node{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: "a | b"},
		{Type: "hardbreak"},
		{Type: "text", Text: "--- | ---"},
	}}
	list, err := Parse("- x\n")
	if err != nil {
		t.Fatal(err)
	}
	list.Children[0].Children[0].Children[0].Children[0].Text = "--"
	afterFence := func(text string) *Node {
		tree, err := Parse("- a\n  ```\n  x\n  ```\n- x\n")
		if err != nil {
			t.Fatal(err)
		}
		tree.Children[0].Children[1].Children[0].Children[0].Text = text
		return tree
	}
	footnote := func(text string) *Node {
		tree, err := Parse("x[^1]\n\n[^1]: x\n")
		if err != nil {
			t.Fatal(err)
		}
		tree.Children[1].Children[0].Children[0].Text = text
		return tree
	}
	deepAfterBreak := func(text string) *Node {
		tree, err := Parse("- a\n  - b\n    - c\\\n      x\n")
		if err != nil {
			t.Fatal(err)
		}
		paragraph := tree.Children[0].Children[0].Children[1].Children[0].Children[1].Children[0].Children[0]
		paragraph.Children[len(paragraph.Children)-1].Text = text
		return tree
	}
	directive := &Node{Type: "paragraph", Children: []*Node{
		{Type: "text", Text: ":::"},
		{Type: "hardbreak"},
		{Type: "text", Text: "next"},
	}}
	for name, doc := range map[string]*Node{
		"a lone ::: in a typed block":           {Type: "doc", Children: []*Node{callout}},
		"a delimiter row that fits":             {Type: "doc", Children: []*Node{table}},
		"a rule its list marker would complete": list,
		"::: before a hard break":               {Type: "doc", Children: []*Node{directive}},
		"a rule after a code fence":             afterFence("--"),
		"an HTML block after a code fence":      afterFence("<div"),
		"a rule opening a footnote":             footnote("---"),
		"an HTML block deep in a list":          deepAfterBreak("<div"),
	} {
		t.Run(name, func(t *testing.T) {
			markdown, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			back, err := Parse(markdown)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", markdown, err)
			}
			if len(back.Children) != len(doc.Children) || back.Children[0].Type != doc.Children[0].Type {
				t.Fatalf("Parse(%q) = %v blocks, want the %s back", markdown, len(back.Children), doc.Children[0].Type)
			}
			if again := mustRender(t, back); again != markdown {
				t.Fatalf("Render(Parse()) = %q, want %q", again, markdown)
			}
		})
	}
}

func TestRenderKeepsStruckTextBeginningWithATilde(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{
		{Type: "paragraph", Children: []*Node{
			{Type: "text", Text: "~200ms", Marks: []Mark{{Type: "strike_through"}}},
			{Type: "text", Text: " at p99"},
		}},
		{Type: "paragraph", Children: []*Node{{Type: "text", Text: "After."}}},
	}}
	markdown := mustRender(t, doc)
	back, err := Parse(markdown)
	if err != nil {
		t.Fatalf("Parse(%q) = %v", markdown, err)
	}
	if len(back.Children) != 2 || back.Children[0].Type != "paragraph" {
		t.Fatalf("Parse(%q) = %d blocks, want both paragraphs", markdown, len(back.Children))
	}
	first := back.Children[0].Children
	if len(first) != 2 || first[0].Text != "~200ms" || !HasMark(first[0], "strike_through") || first[1].Text != " at p99" {
		t.Fatalf("Parse(%q) lost the struck text", markdown)
	}
	if again := mustRender(t, back); again != markdown {
		t.Fatalf("Render(Parse()) = %q, want %q", again, markdown)
	}
}

func mustRender(t *testing.T, tree *Node) string {
	t.Helper()
	markdown, err := Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	return markdown
}

func BenchmarkRenderEscapedLineStarts(b *testing.B) {
	doc := &Node{Type: "doc"}
	for index := 0; index < 16000; index++ {
		doc.Children = append(doc.Children, &Node{Type: "paragraph", Children: []*Node{
			{Type: "text", Text: fmt.Sprintf("<div %d", index)},
		}})
	}
	b.ResetTimer()
	for iteration := 0; iteration < b.N; iteration++ {
		if _, err := Render(doc); err != nil {
			b.Fatal(err)
		}
	}
}
