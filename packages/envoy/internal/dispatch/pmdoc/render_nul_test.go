package pmdoc

import (
	"strings"
	"testing"
)

func TestEachStringAttributeIsSearchedForNul(t *testing.T) {
	t.Parallel()
	searched := 0
	check := func(typ, name string, core any, held bool) {
		if found := coreAttrsHoldNul(core); found != held {
			t.Errorf("coreAttrsHoldNul(%s with a NUL in %s) = %t, want %t", typ, name, found, held)
		}
		if held {
			searched++
		}
	}
	for typ, codec := range nodeAttrCodecs {
		for name := range codec.byName {
			core, _ := codec.decode(map[string]any{name: "a\x00b"}, false, true, true)
			_, held := codec.mapStrings(core, nulAsReplacement)
			check(typ, name, core, held)
		}
	}
	for typ, codec := range markAttrCodecs {
		for name := range codec.byName {
			core, _ := codec.decode(map[string]any{name: "a\x00b"}, false, true, false)
			_, held := codec.mapStrings(core, nulAsReplacement)
			check(typ, name, core, held)
		}
	}
	if searched < 30 {
		t.Fatalf("%d attributes hold a NUL, want at least 30", searched)
	}
}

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
