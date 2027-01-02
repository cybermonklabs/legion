package pmdoc

import "testing"

func blockSumOf(t *testing.T, markdown string) string {
	t.Helper()
	read := ReadPiece(markdown, PieceForm{Stored: true})
	if read.Refused != nil || len(read.Blocks) != 1 {
		t.Fatalf("%q reads as %d blocks, refused %v; want one", markdown, len(read.Blocks), read.Refused)
	}
	return BlockSum(read.Blocks[0])
}

func TestABlockHasOneSumInEachSpelling(t *testing.T) {
	t.Parallel()
	for _, spellings := range [][2]string{
		{"**1\\. Every** case\n", "**1. Every** case\n"},
		{"\\[x] word\n", "[x] word\n"},
		{"__bold__ and _soft_\n", "**bold** and *soft*\n"},
		{"Title\n===\n", "# Title\n"},
		{"- one\n- two\n", "* one\n* two\n"},
		{"> - __one__\n", "> * **one**\n"},
		{"~~~go\na\n~~~\n", "```go\na\n```\n"},
		{"| A | B |\n| --- | :-: |\n| a | b |\n", "|A|B|\n|-|:-:|\n|a|b|\n"},
		{":::callout{#c1 kind=\"note\" title=\"T\"}\n__a__\n:::\n", ":::callout{title=\"T\" kind=\"note\" #c1}\n**a**\n:::\n"},
	} {
		if blockSumOf(t, spellings[0]) != blockSumOf(t, spellings[1]) {
			t.Errorf("%q and %q have two sums", spellings[0], spellings[1])
		}
	}
}

func TestBlocksWithOtherTextsHaveOtherSums(t *testing.T) {
	t.Parallel()
	const ask = ":::ask{#ask-1 urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- REST: Old\n- gRPC: New\n:::\n"
	for _, texts := range [][2]string{
		{"one\n", "two\n"},
		{"one\n", "**one**\n"},
		{"one\n", "> one\n"},
		{"one\n", "one  \ntwo\n"},
		{"one\\\ntwo\n", "one\ntwo\n"},
		{"# one\n", "## one\n"},
		{"```go\na\n```\n", "```ts\na\n```\n"},
		{"1. one\n", "2. one\n"},
		{"1. one\n", "- one\n"},
		{"- one\n- two\n", "- one\n\n- two\n"},
		{"- [ ] one\n", "- [x] one\n"},
		{"- [ ] one\n", "- one\n"},
		{"[a](https://a.example)\n", "[a](https://b.example)\n"},
		{"[a](https://a.example)\n", "[a](https://a.example \"t\")\n"},
		{"![a](i.png)\n", "![b](i.png)\n"},
		{"![a](i.png)\n", "[![a](i.png)](https://a.example)\n"},
		{"| A |\n| --- |\n| a |\n", "| A |\n| :-: |\n| a |\n"},
		{":::callout{#c1 kind=\"note\"}\na\n:::\n", ":::callout{#c2 kind=\"note\"}\na\n:::\n"},
		{"> :::callout{#c1 kind=\"note\"}\n> a\n> :::\n", "> :::callout{#c2 kind=\"note\"}\n> a\n> :::\n"},
		{":::callout{#c1 kind=\"note\"}\na\n:::\n", ":::callout{#c1 kind=\"warning\"}\na\n:::\n"},
		{":::callout{#c1 kind=\"note\"}\na\n:::\n", ":::callout{#c1 kind=\"note\" title=\"T\"}\na\n:::\n"},
		{ask, ":::ask{#ask-1 urgency=\"high\" multiple=\"false\" state=\"answered\" answered_by=\"alice\"}\nWhich?\n\n- REST: Old\n- gRPC: New\n:::\n"},
		{ask, ":::ask{#ask-1 urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- REST: Old\n:::\n"},
	} {
		if blockSumOf(t, texts[0]) == blockSumOf(t, texts[1]) {
			t.Errorf("%q and %q have one sum", texts[0], texts[1])
		}
	}
}

func TestABlockSumHoldsEachAttributeThatATextShows(t *testing.T) {
	t.Parallel()
	nodes, marks := readEditorAttributes(t)
	first := func(typ editorAttributes, name string) any {
		for _, document := range typ.Documents {
			if value := document.Attrs[name]; value != nil {
				return value
			}
		}
		t.Errorf("%s: no document of the fixture has a value for %s", typ.Type, name)
		return nil
	}
	check := func(owner, attribute string, with, without *Node, shown bool) {
		if moved := BlockSum(with) != BlockSum(without); moved != shown {
			t.Errorf("%s: %s moves the sum: %t, want %t", owner, attribute, moved, shown)
		}
	}
	for _, typ := range nodes {
		for name := range typ.Documents[0].Attrs {
			value := first(typ, name)
			if name == "alignment" {
				value = "center"
			}
			with := &Node{Type: typ.Type, Attrs: decodeNodeAttrs(typ.Type, map[string]any{name: value}, false, false)}
			check(typ.Type, name, with, &Node{Type: typ.Type}, !unwrittenAttributes[typ.Type][name])
		}
	}
	for _, typ := range marks {
		for name := range typ.Documents[0].Attrs {
			marked := func(attrs map[string]any) *Node {
				return &Node{Type: "text", Text: "a", Marks: []Mark{{Type: typ.Type, Attrs: decodeMarkAttrs(typ.Type, attrs, false)}}}
			}
			check(typ.Type, name, marked(map[string]any{name: first(typ, name)}), marked(nil), renderedMarkTypes[typ.Type] && !unwrittenAttributes[typ.Type][name])
		}
	}
	for _, typ := range []string{"table_header", "table_cell"} {
		with := &Node{Type: typ, Attrs: decodeNodeAttrs(typ, map[string]any{"alignment": "none"}, false, false)}
		check(typ, "the alignment none", with, &Node{Type: typ}, false)
	}
}

func TestABlockSumLeavesOutWhatNoTextShows(t *testing.T) {
	t.Parallel()
	text := func(value string, marks ...Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	comment := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c-1"), By: Some("user:alice")}}}
	plain := &Node{Type: "blockquote", Children: []*Node{{Type: "paragraph", Children: []*Node{text("one two")}}}}
	marked := &Node{Type: "blockquote", Attrs: Attrs{BlockID: Some("b-1")}, Children: []*Node{{
		Type: "paragraph", Attrs: Attrs{BlockID: Some("b-2")}, Children: []*Node{text("one"), text(" t", comment), text("wo")},
	}}}
	if BlockSum(plain) != BlockSum(marked) {
		t.Error("the ids of a quote and its paragraph, and a comment on a part of its text, move the sum")
	}
}
