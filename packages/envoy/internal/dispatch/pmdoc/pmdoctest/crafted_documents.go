package pmdoctest

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The crafted documents of the work bound and the hold bound (pmdoc.WorkBound, pmdoc.HeldSpelling),
// with no production text, which pmdoc's tests and docs' and api's rows write alike: the paragraph
// of 300 nodes whose spellings conflict, a document near the byte bound holding as many of them as
// it takes for its work to reach the bound, the largest document of copies of it that fits the
// element bound, and a document dominated by parsing. Beside them, the titled paragraph that the
// tests of the renderer's callers send through each caller (TitledParagraph).

// craftedSource is splitmix64, the seeded source pmdoc's generator draws its trees from.
type craftedSource struct{ state uint64 }

func (s *craftedSource) intn(n int) int {
	s.state += 0x9e3779b97f4a7c15
	z := s.state
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return int((z ^ z>>31) % uint64(n))
}

func (s *craftedSource) pick(choices []string) string { return choices[s.intn(len(choices))] }

func text(value string) *pmdoc.Node { return &pmdoc.Node{Type: "text", Text: value} }

func paragraph(children ...*pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: children}
}

// titledLink is the text x linking to https://u.test under title.
func titledLink(title string) *pmdoc.Node {
	link := pmdoc.Mark{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some(title)}}}
	return &pmdoc.Node{Type: "text", Text: "x", Marks: []pmdoc.Mark{link}}
}

// CraftedParagraph is the paragraph of 300 nodes whose spellings conflict, drawn from seed 11 as
// pmdoc's crafted rows are: each after a text, a link whose title misreads at its first choice, a
// code span or an HTML value whose lines open what the next one's close, and " end" after the
// last. Its first choice is refused by the reader, and its spelling unstopped works several times
// past its work bound.
func CraftedParagraph() *pmdoc.Node {
	source := craftedSource{state: 11}
	titles := []string{"a\n<span>\n+ b", "a\n# b", "a\n10. b", "a\n```\nb", "a\n|-|-|\nb", "a\n- b"}
	codes := []string{"&\n``", "a\n```\nb", "x\n|-|-|\ny", "a``b", "a\n~~~", "```", "x\n|-|\ny\nz", "a | b\n|-|-|\nc"}
	htmls := []string{"<span>", "<b>\n</b>", "<pre title=\"a\n```\">", "<x\n# b>", "<a\n|-|-|\nb=\"c\">", "#\n", "<br>", "~~~"}
	texts := []string{" w ", " a | b ", " ", "x", " \\` ", "!", " *a* "}
	var nodes []*pmdoc.Node
	for range 300 {
		nodes = append(nodes, text(source.pick(texts)))
		switch source.intn(3) {
		case 0:
			nodes = append(nodes, titledLink(source.pick(titles)))
		case 1:
			nodes = append(nodes, &pmdoc.Node{Type: "text", Text: source.pick(codes), Marks: []pmdoc.Mark{{Type: "inlineCode"}}})
		default:
			nodes = append(nodes, &pmdoc.Node{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some(source.pick(htmls))}}})
		}
	}
	return paragraph(append(nodes, text(" end"))...)
}

// CraftedDocument is CraftedParagraph and a paragraph after it, its block ids stamped: 6,532 bytes
// at its first choice.
func CraftedDocument() *pmdoc.Node {
	return stamped(CraftedParagraph(), paragraph(text("after")))
}

// PlainParagraph is a paragraph of filler text, which holds no candidate.
func PlainParagraph() *pmdoc.Node {
	return paragraph(text(strings.TrimSpace(strings.Repeat("filler text ", 30))))
}

// BlankEmptyCode is a blank empty code block: an empty code block in a typed block in a spread
// list item, which the renderer writes with a line between its fences, and whose form a document
// decides once on its rendering (the empty-code decision).
func BlankEmptyCode() *pmdoc.Node {
	code := &pmdoc.Node{Type: "code_block", Attrs: pmdoc.Attrs{Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Null[string]()}}}
	callout := &pmdoc.Node{Type: "callout", Attrs: pmdoc.Attrs{Block: pmdoc.BlockValues{"kind": "note", "title": ""}}, Children: []*pmdoc.Node{code}}
	item := &pmdoc.Node{Type: "list_item", Attrs: pmdoc.Attrs{Core: pmdoc.ListItemAttrs{Checked: pmdoc.Null[bool](), Label: pmdoc.Some("•"), ListType: pmdoc.Some("bullet"), Spread: pmdoc.Some(true)}},
		Children: []*pmdoc.Node{paragraph(text("item")), callout}}
	return &pmdoc.Node{Type: "bullet_list", Attrs: pmdoc.Attrs{Core: pmdoc.BulletListAttrs{Spread: pmdoc.Some(false)}}, Children: []*pmdoc.Node{item}}
}

// nearBoundMargin is how far under pmdoc.MaxDocumentBytes the near-bound documents' first choice
// stands.
const nearBoundMargin = 6 * 1024

// NearBoundDocument is a blank empty code block, then crafted crafted paragraphs, each after plain
// paragraphs, as many in all as bring the document's first choice within nearBoundMargin and one
// plain paragraph under pmdoc.MaxDocumentBytes, its block ids stamped: the slowest write the work
// bound allows, whose budget follows the whole document. The Job rows write it with 25 and 40.
func NearBoundDocument(t testing.TB, crafted int) *pmdoc.Node {
	t.Helper()
	return craftedWithin(t, crafted, pmdoc.MaxDocumentBytes-nearBoundMargin)
}

// PastBoundDocument is NearBoundDocument whose plain paragraphs bring its first choice within one
// of them under past bytes beyond pmdoc.MaxDocumentBytes: a write within that bound spells it with
// the fit's fallbacks, and the work bound stops its search and its fit together.
func PastBoundDocument(t testing.TB, crafted, past int) *pmdoc.Node {
	t.Helper()
	return craftedWithin(t, crafted, pmdoc.MaxDocumentBytes+past)
}

// craftedWithin is a blank empty code block, then crafted crafted paragraphs, each after plain
// paragraphs, as many in all as bring the document's first choice within one plain paragraph under
// size bytes, its block ids stamped.
func craftedWithin(t testing.TB, crafted, size int) *pmdoc.Node {
	t.Helper()
	blank, one, plain := blockFirstChoice(t, BlankEmptyCode()), blockFirstChoice(t, CraftedParagraph()), blockFirstChoice(t, PlainParagraph())
	// The first choice writes each block, a blank line between two, and a line feed after the last.
	plains := (size - blank - 1 - crafted*(one+2)) / (plain + 2)
	blocks := []*pmdoc.Node{BlankEmptyCode()}
	for index := range crafted {
		for range plains / crafted {
			blocks = append(blocks, PlainParagraph())
		}
		if index < plains%crafted {
			blocks = append(blocks, PlainParagraph())
		}
		blocks = append(blocks, CraftedParagraph())
	}
	return stamped(blocks...)
}

// CopiesDocument is copies crafted paragraphs alone, its block ids stamped: 47 of them, a first
// choice of 306,721 bytes, is the largest such document within the element bound.
func CopiesDocument(copies int) *pmdoc.Node {
	blocks := make([]*pmdoc.Node, copies)
	for index := range blocks {
		blocks[index] = CraftedParagraph()
	}
	return stamped(blocks...)
}

// TitledLinksDocument is one paragraph of 1,000 links whose titles misread at their first choice,
// each after a text, among plain paragraphs that bring the document's first choice within
// nearBoundMargin under pmdoc.MaxDocumentBytes, its block ids stamped: a document dominated by
// parsing, with no production text.
func TitledLinksDocument(t testing.TB) *pmdoc.Node {
	t.Helper()
	var inline []*pmdoc.Node
	for range 1000 {
		inline = append(inline, text(" a "), titledLink("a\n<span>\n+ b"))
	}
	links := paragraph(inline...)
	plains := (pmdoc.MaxDocumentBytes - nearBoundMargin - blockFirstChoice(t, links) - 1) / (blockFirstChoice(t, PlainParagraph()) + 2)
	blocks := []*pmdoc.Node{links}
	for range plains {
		blocks = append(blocks, PlainParagraph())
	}
	return stamped(blocks...)
}

// FirstChoice is doc's first-choice rendering (pmdoc.ValidDocument.FirstChoice), the base of its
// work bound.
func FirstChoice(t testing.TB, doc *pmdoc.Node) string {
	t.Helper()
	valid, err := pmdoc.ValidateDocument(doc, "FirstChoice")
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := valid.FirstChoice()
	if err != nil {
		t.Fatal(err)
	}
	return markdown
}

// blockFirstChoice is the bytes block writes at its first choice, standing alone.
func blockFirstChoice(t testing.TB, block *pmdoc.Node) int {
	t.Helper()
	return len(FirstChoice(t, stamped(block))) - len("\n")
}

func stamped(blocks ...*pmdoc.Node) *pmdoc.Node {
	doc := &pmdoc.Node{Type: "doc", Children: blocks}
	pmdoc.EnsureBlockIDs(doc)
	return doc
}

// TitledParagraph is a paragraph holding a link whose title holds a blank line, as a write stores
// it, at a rung its writer lists: markdown spells that title only with character references. A
// render of its parse at the title's first choice, or as the release before wrote it
// (pmdoc.BaseBytes), writes the title's line feeds raw, and the blank line then ends the
// paragraph, so the text reads back as another tree. RespelledTitledParagraph is the same
// paragraph at another rung of the title's ladder.
const (
	TitledParagraph          = "see [x](https://u.test \"a&#10;&#10;b\")"
	RespelledTitledParagraph = "see [x](https://u.test \"a\n&#10;b\")"
)

// TitledParagraphTree is the paragraph TitledParagraph and RespelledTitledParagraph are written
// from.
func TitledParagraphTree() *pmdoc.Node {
	return paragraph(text("see "), titledLink("a\n\nb"))
}

// RequireReadsBackAs fails t unless markdown, what read answered, reads back as stored text
// (pmdoc.ParseRendering) as the document of blocks.
func RequireReadsBackAs(t testing.TB, read, markdown string, blocks ...*pmdoc.Node) {
	t.Helper()
	back, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("the %s answers %q, which does not parse: %v", read, markdown, err)
	}
	if want := (&pmdoc.Node{Type: "doc", Children: blocks}); !back.Equal(want) {
		got, _ := back.JSON()
		written, _ := want.JSON()
		t.Fatalf("the %s answers %q, which reads back as %s, want the tree written, %s", read, markdown, got, written)
	}
}

// RequireReadsBackHolding fails t unless markdown, what read answered, reads back as stored text
// (pmdoc.ParseRendering) as a document holding block.
func RequireReadsBackHolding(t testing.TB, read, markdown string, block *pmdoc.Node) {
	t.Helper()
	back, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("the %s answers %q, which does not parse: %v", read, markdown, err)
	}
	held := false
	pmdoc.Walk(back, func(node *pmdoc.Node) bool {
		held = held || node.Equal(block)
		return !held
	})
	if !held {
		got, _ := back.JSON()
		t.Fatalf("the %s answers %q, which reads back as %s, holding no such block", read, markdown, got)
	}
}
