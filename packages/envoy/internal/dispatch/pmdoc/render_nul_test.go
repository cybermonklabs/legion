package pmdoc

import (
	"strings"
	"testing"
)

// A U+0000 a browser edit leaves in a live document is written as U+FFFD, which is what CommonMark
// reads one as, wherever the rendering writes the character as it is: a node's text, a link's href
// and title, an image's source, alt and title, a code block's language, a typed block's id. The
// markdown a version stores then holds none, which PostgreSQL's text cannot store. A typed block's
// other attributes are written quoted, U+0000 as the escape \x00, and read back as U+0000.
func TestRenderWritesNoNul(t *testing.T) {
	t.Parallel()
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	paragraph := func(children ...*Node) *Node { return &Node{Type: "paragraph", Children: children} }
	for name, block := range map[string]*Node{
		"text":        paragraph(text("a\x00b")),
		"heading":     {Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(2.0)}}, Children: []*Node{text("a\x00b")}},
		"inline code": paragraph(text("a\x00b", Mark{Type: "inlineCode"})),
		"code block":  {Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some("g\x00o")}}, Children: []*Node{text("a\x00b")}},
		"link":        paragraph(text("label", Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com/a\x00b"), Title: Some("t\x00t")}}})),
		"image":       paragraph(&Node{Type: "image", Attrs: Attrs{Core: ImageAttrs{Src: Some("https://example.com/a\x00b"), Alt: Some("a\x00b"), Title: Some("t\x00t")}}}),
		"typed id":    {Type: "callout", Attrs: Attrs{BlockID: Some("c\x00d"), Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{paragraph(text("inside"))}},
	} {
		t.Run(name, func(t *testing.T) {
			markdown := mustRender(t, &Node{Type: "doc", Children: []*Node{block}})
			if strings.IndexByte(markdown, 0) >= 0 || !strings.Contains(markdown, "\uFFFD") {
				t.Fatalf("Render() = %q, want each U+0000 written as U+FFFD", markdown)
			}
		})
	}

	callout := &Node{Type: "doc", Children: []*Node{{
		Type:     "callout",
		Attrs:    Attrs{BlockID: Some("c1"), Block: BlockValues{"kind": "note", "title": "t\x00t"}},
		Children: []*Node{paragraph(text("inside"))},
	}}}
	markdown := mustRender(t, callout)
	if strings.IndexByte(markdown, 0) >= 0 || !strings.Contains(markdown, "title=\"t\uFFFDt\"") {
		t.Fatalf("Render() = %q, want the callout's title written with U+FFFD", markdown)
	}
	back, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if title := back.Children[0].Attrs.Block["title"]; title != "t\uFFFDt" {
		t.Fatalf("%q reads back with title %q, want %q", markdown, title, "t\uFFFDt")
	}
}

// mathNulFormulaRows are an inline and a display formula whose source holds U+0000, which both
// writers write as U+FFFD, what CommonMark reads the character as: each writing reads back as the
// source with U+FFFD in that place and nothing else changed.
func mathNulFormulaRows() []mathWrittenTreeRow {
	inline := func(source string) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "math_inline", Children: mathText(source)}}}}}
	}
	display := func(source string) *Node {
		return &Node{Type: "doc", Children: []*Node{{Type: "math_block", Children: mathText(source)}}}
	}
	return []mathWrittenTreeRow{
		{name: "inline formula", tree: inline("a\x00b"), written: "$a\uFFFDb$\n", reads: inline("a\uFFFDb")},
		{name: "display formula", tree: display("a\x00b"), written: "$$\na\uFFFDb\n$$\n", reads: display("a\uFFFDb")},
	}
}

// A formula's U+0000, in an inline and in a display source, is written as U+FFFD once the formula's
// canonical form is fixed, and that is the source's one change: the writing reads back as the source
// with U+FFFD in that place, as the same text holding U+0000 there reads, and a second write is the
// first. The browser editor holds its reader and writer to the same rows
// (testdata/math-canonical-source.json).
func TestRenderWritesAFormulasNulAsTheReplacementCharacterAndReadsItBack(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	for _, row := range mathNulFormulaRows() {
		raw := strings.ReplaceAll(row.written, "\uFFFD", "\x00")
		back, err := ParseRendering(raw)
		if err != nil {
			t.Errorf("%s: %q: %v", row.name, raw, err)
			continue
		}
		if !back.Equal(row.reads) {
			t.Errorf("%s: %q reads as %s, want %s", row.name, raw, inlineJSON(back.Children), inlineJSON(row.reads.Children))
		}
		requireWrittenTreeReadsBack(t, row)
	}
}
