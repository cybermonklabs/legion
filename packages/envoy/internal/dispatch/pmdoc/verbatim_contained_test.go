package pmdoc

import (
	"slices"
	"testing"
)

type narrowedProbe struct {
	name  string
	block *Node
	marks bool
}

func narrowedProbes() []narrowedProbe {
	inline := func(node *Node) *Node {
		return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Before "}, node, {Type: "text", Text: " after."}}}
	}
	code := func(value string) *Node {
		return inline(&Node{Type: "text", Text: value, Marks: []Mark{{Type: "inlineCode"}}})
	}
	link := func(value string) *Node {
		return inline(&Node{Type: "text", Text: "link", Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com"), Title: Some(value)}}}}})
	}
	language := func(value string) *Node {
		return &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some(value)}}, Children: []*Node{{Type: "text", Text: "x := 1"}}}
	}
	return []narrowedProbe{
		{"mid-line open tag", inline(spliceHTML("<span>")), false},
		{"mid-line closing tag", inline(spliceHTML("</span>")), false},
		{"mid-line self-closing tag", inline(spliceHTML("<br/>")), false},
		{"mid-line closed comment", inline(spliceHTML("<!-- c -->")), false},
		{"multiline HTML attribute", inline(spliceHTML("<span title=\"a\nb\">")), false},
		{"code span across lines", code("a\nb"), false},
		{"link title across lines", link("a\nb"), false},
		{"link title fence character", link("~note"), false},
		{"code language fence character", language("~x"), false},
		{"code language contained later fence", language("`\n~~~"), false},
		{"unclosed inline comment", inline(spliceHTML("<!--")), true},
		{"HTML blank line", inline(spliceHTML("<span\n\ntitle>")), true},
		{"HTML plain word", inline(spliceHTML("word")), true},
		{"HTML fence opener", inline(spliceHTML("~~~")), true},
		{"HTML only paragraph", &Node{Type: "paragraph", Children: []*Node{spliceHTML("<span>")}}, true},
		{"code language absorbed fence", language("~`"), true},
		{"code span fence opener", code("a\n~~~\nb"), true},
		{"code span bullet", code("a\n- one"), true},
		{"code span blank line", code("a\n\nb"), true},
		{"link title fence opener", link("a\n~~~\nb"), true},
	}
}

func TestNarrowedVerbatimBlocksMarksWhatDoesNotReadBack(t *testing.T) {
	t.Parallel()
	for _, row := range narrowedProbes() {
		t.Run(row.name, func(t *testing.T) {
			doc := blocksAlone([]*Node{paragraph("intro"), row.block, paragraph("last")})
			if VerbatimTextCause(row.block, false) == "" {
				t.Fatal("probe holds no writer")
			}
			blocks, folded, err := NarrowedVerbatimBlocks(doc)
			var want []int
			if row.marks {
				want = []int{1}
			}
			if err != nil || folded || !slices.Equal(blocks, want) {
				t.Fatalf("marked %v, folded %t, error %v; want %v", blocks, folded, err, want)
			}
			markdown, offsets, layout, err := RenderWithLayout(doc)
			if err != nil {
				t.Fatal(err)
			}
			next := replaceBlocks(doc, map[int]*Node{2: paragraph("last edited")})
			got, positions, held, ok, cause, _ := layout.AgentSplice(markdown, offsets, changedRuns(3, []int{2}), func(index int) (*Node, error) { return next.Children[index], nil })
			if ok == row.marks || row.marks && cause != verbatimTextCause {
				t.Fatalf("spliced %t (%s), marked %t", ok, cause, row.marks)
			}
			if ok {
				assertSpliceAnswer(t, next, got, positions, held)
			}
		})
	}
	for _, opener := range []string{"<pre>", "<script>", "<style>", "<textarea>", "<!--", "<?php", "<!DOCTYPE html", "<!a", "<![CDATA[x"} {
		for _, last := range []bool{false, true} {
			blocks := []*Node{paragraph("intro"), {Type: "paragraph", Children: []*Node{spliceHTML(opener), {Type: "text", Text: " after."}}}}
			if !last {
				blocks = append(blocks, paragraph("follower"))
			}
			got, _, err := NarrowedVerbatimBlocks(blocksAlone(blocks))
			if err != nil || !slices.Equal(got, []int{1}) {
				t.Errorf("%q last %t: marked %v (%v), want [1]", opener, last, got, err)
			}
		}
	}
}

func assertSpliceAnswer(t *testing.T, next *Node, got string, positions []BlockOffset, held *Layout) {
	t.Helper()
	want, offsets, layout, err := RenderWithLayout(next)
	if err != nil || got != want || !sameSpliceStructure(held, layout) || !equalBlockOffsets(positions, offsets) {
		t.Fatalf("splice differs from whole: error %v\nsplice %q\nwhole %q", err, got, want)
	}
}

func equalBlockOffsets(a, b []BlockOffset) bool {
	return slices.EqualFunc(a, b, func(a, b BlockOffset) bool {
		return a.ID == b.ID && a.Type == b.Type && a.From == b.From && a.To == b.To && slices.Equal(a.Attributes, b.Attributes)
	})
}

func TestSpliceDeclinesUnclosedFirstFrontMatterAndFoldedSourceLabels(t *testing.T) {
	t.Parallel()
	front := func(value string) *Node {
		return &Node{Type: "frontmatter", Children: []*Node{{Type: "text", Text: value}}}
	}
	for _, value := range []string{"---\nx", "- one", "---\nx\n---\nmore"} {
		doc := blocksAlone([]*Node{front(value), paragraph("last")})
		markdown, offsets, layout, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatal(err)
		}
		if layout.incremental {
			t.Errorf("unclosed first front matter %q is incremental", value)
		}
		if _, _, _, ok := layout.Splice(markdown, offsets, changedRuns(2, []int{1}), func(index int) (*Node, error) { return doc.Children[index], nil }); ok {
			t.Errorf("unclosed first front matter %q spliced", value)
		}
	}
	for _, labels := range [][]string{{"&sect;", "&ſect;"}, {"&ſect;", "&sect;"}} {
		definition := func(label string) *Node {
			return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "[^"}, {Type: "text", Text: label, Marks: []Mark{{Type: "inlineCode"}}}, {Type: "text", Text: "]: note"}}}
		}
		doc := blocksAlone([]*Node{{Type: "blockquote", Children: []*Node{definition(labels[0]), definition(labels[1])}}, paragraph("last")})
		markdown, offsets, layout, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatal(err)
		}
		if !layout.folded || layout.incremental {
			t.Fatalf("folded source labels recorded folded %t, incremental %t: %v", layout.folded, layout.incremental, layout.SourceLabels())
		}
		if _, _, _, ok, cause, _ := layout.AgentSplice(markdown, offsets, changedRuns(2, []int{1}), func(index int) (*Node, error) { return doc.Children[index], nil }); ok || cause != causeLabelChanged {
			t.Errorf("folded source labels spliced %t (%q)", ok, cause)
		}
	}
}

func TestSourceLabelsKeepTheRenderedSpelling(t *testing.T) {
	t.Parallel()
	doc := blocksAlone([]*Node{footnoteDefinition("ä", paragraph("note")), paragraph("last")})
	markdown, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(layout.FootnoteLabels(), []string{"ä"}) {
		t.Fatalf("node labels %v", layout.FootnoteLabels())
	}
	want := sourceLabelsAt(markdown, true)
	if !slices.Equal(layout.SourceLabels(), want) || len(want) != 1 {
		t.Fatalf("source labels %v; whole %v", layout.SourceLabels(), want)
	}
	for _, label := range []string{"&auml;", "`&sect;`", "a\\]b"} {
		if got := blockStandIns("See [^"+label+"]", keyFootnoteSources([]string{label})); got != "\n\n[^"+label+"]: x" {
			t.Errorf("source label %q re-escaped: %q", label, got)
		}
	}
}
