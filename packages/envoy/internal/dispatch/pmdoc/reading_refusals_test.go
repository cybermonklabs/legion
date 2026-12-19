package pmdoc

// The refusals of ParseRendering, classed: Layout.ParseBlocks detects wherever the whole parse of
// a rendering refuses, from the blocks' records and the touched blocks' own reads, and then
// answers the whole parse's own refusal. A refusal at a block's place is seen by that block's
// record or read; one summed over blocks, the padding of their tables, by the records' sum; one
// that reads another block, two labels that fold to one key, by the layout's folded labels.
//
// This file is head only: it names Layout.ParseBlocks and the layout's records, which only the
// head holds, so the edit-cost Job copies it onto no base tree (its copySkipped list).

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// readingRefusal is one refusal of ParseRendering's table: its name, its class, and a
// fixture that reaches it from a tree the renderer writes, a paragraph of text and an inline html
// value holding a blank line and then the refusing markdown, which the renderer writes as it
// stands. is names the refusal the whole parse must give, nil where its message alone is held.
type readingRefusal struct {
	name, class string
	markdown    string
	is          func(error) bool
}

// readingRefusals is the reachable rows of the table, each with its fixture.
func readingRefusals() []readingRefusal {
	nesting := func(err error) bool {
		var refused nestingError
		return errors.As(err, &refused)
	}
	padding := func(err error) bool { return errors.Is(err, ErrTablePadding) }
	blockHTML := func(err error) bool { return errors.Is(err, ErrBlockHTML) }
	schema := func(err error) bool { return errors.Is(err, ErrSchema) }
	// A header of 1,001 cells over 101 one-cell rows: 1,000 padding cells a row, past the
	// read-back budget's 100,000.
	wide := "|" + strings.Repeat(" h |", 1001) + "\n|" + strings.Repeat(" - |", 1001) + "\n" + strings.Repeat("| b |\n", 101)
	return []readingRefusal{
		// One row of the nesting class, nestingError: block nesting, typed nesting and inline
		// marks nested past their bounds are each refused by one check at the block's place.
		{"block nesting past 100", "at its place", strings.Repeat("> ", 101) + "deep", nesting},
		{"table padding past the read-back budget", "summed: padding cells", strings.TrimSuffix(wide, "\n"), padding},
		{"HTML the browser reads as a block, kind 1", "at its place", "<pre>\nx", blockHTML},
		{"HTML the browser reads as a block, kind 4", "at its place", "<!DOCTYPE html\nx", blockHTML},
		{"HTML the browser reads as a block, kind 6", "at its place", "<div>\nx", blockHTML},
		{"a link reference definition", "at its place", "[x]: /u", schema},
		{"a code block language holding an escape", "at its place", "```a\\_b\nx\n```", schema},
		{"an unknown typed block", "at its place", ":::nosuchblock\nx\n:::", schema},
		{"a typed block unclosed at document level", "at its place on a rendering", ":::callout{kind=\"note\" title=\"\"}\nx", schema},
		{"a row wider than its table", "at its place", "| a |\n| - |\n| b | c |", schema},
		{"a footnote reference matching its definition only as written", "at its place, given stand-ins from the source labels", "[^&auml;]: x\n\nSee [^&AUML;] here.", schema},
	}
}

// TestEveryReadingRefusalIsClassed holds each reachable refusal of the table: its fixture's
// rendering is refused by ParseRendering with the named refusal, and wherever ParseRendering
// refuses a document holding it - the fixture between two corpus paragraphs, touched itself or
// as the untouched neighbour of the touched block - Layout.ParseBlocks detects it and answers the
// whole parse's refusal (sameRefusal). The defensive rows are held at their own entry points: a
// tree past 1,000 levels at Validate; the element limit and the node guard stay off on the
// read-back, which reads a paragraph past the growth guard whole.
func TestEveryReadingRefusalIsClassed(t *testing.T) {
	t.Parallel()
	for _, row := range readingRefusals() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			doc := document(paragraphOf(textOf("An intro paragraph.")), readingRefusalFixture(row.markdown), paragraphOf(textOf("A last paragraph.")))
			markdown, _, layout, err := RenderWithLayout(doc)
			if err != nil {
				t.Fatalf("the fixture does not render: %v", err)
			}
			want, err := ParseRendering(markdown)
			if err == nil {
				t.Fatalf("the whole parse reads the fixture's rendering, %d blocks of\n%s\nwant the refusal %s (%s)", len(want.Children), markdown, row.name, row.class)
			}
			if row.is != nil && !row.is(err) {
				t.Fatalf("the whole parse refuses the fixture with %v, which is not the refusal %s", err, row.name)
			}
			for _, touched := range [][]int{{1}, {0}, {2}, {0, 2}} {
				if _, got := layout.ParseBlocks(markdown, touched); !sameRefusal(got, err) {
					t.Errorf("ParseBlocks of the blocks %v answers %v; the whole parse refuses with %v", touched, got, err)
				}
			}
		})
	}

	t.Run("defensive: a node past 1,000 levels at Validate", func(t *testing.T) {
		t.Parallel()
		deep := paragraph("deep")
		for range 1001 {
			deep = &Node{Type: "blockquote", Children: []*Node{deep}}
		}
		if err := document(deep).Validate(); err == nil {
			t.Error("Validate accepts a tree 1,001 levels deep; want it refused before the renderer writes it")
		}
	})
	t.Run("defensive: no element limit on the read-back", func(t *testing.T) {
		t.Parallel()
		markdown, err := Render(document(narrowedGuardParagraph(70_000), paragraph("A plain paragraph.")))
		if err != nil {
			t.Fatalf("the paragraph past the growth guard does not render: %v", err)
		}
		if _, err := ParseRendering(markdown); errors.Is(err, ErrTooManyElements) {
			t.Errorf("the read-back refuses the paragraph past the growth guard with %v; want no element limit there", err)
		}
	})
}

// fuzzDocument decodes data into a document of top-level blocks the fuzz target renders: each
// block a paragraph, a heading, a bullet list, a blockquote, a table, a code block, a footnote
// definition or a typed block, holding text, an inline html value, a code span, a link with a
// title or a code block language, each value taken from the input as it stands, so a value can
// misread; and the ascending indexes of the blocks an edit touches. After the blocks and the first
// touched index, the input draws each block's footnote label (among labels that fold to one key
// and labels that do not), its typed block's id (repeated ids among them), its table's spans, and
// which other blocks the edit touches; an input that ends sooner draws the first of each, which
// is how the seeds decode.
func fuzzDocument(data []byte) (*Node, []int) {
	next := func() byte {
		if len(data) == 0 {
			return 0
		}
		value := data[0]
		data = data[1:]
		return value
	}
	text := func() string {
		size := int(next()) % 64
		size = min(size, len(data))
		value := string(data[:size])
		data = data[size:]
		return value
	}
	type blockSpec struct {
		kind, writer byte
		value        string
	}
	count := 2 + int(next())%4
	specs := make([]blockSpec, count)
	for index := range specs {
		specs[index].kind, specs[index].writer = next()%8, next()%5
		specs[index].value = text()
	}
	first := int(next()) % count
	labels := []string{"fd", "FD", "n", "note-1", "ß", "SS", "a b"}
	ids := []string{"fuzz-callout", "fuzz-other", "fuzz-callout"}
	spans := [][][2]int{{{1, 1}, {1, 1}}, {{2, 1}}, {{1, 2}, {1, 1}}, {{1, 1}, {1, 1}, {1, 1}}}
	blocks := make([]*Node, count)
	for index, spec := range specs {
		label, id, span := labels[int(next())%len(labels)], ids[int(next())%len(ids)], spans[int(next())%len(spans)]
		var inline *Node
		switch spec.writer {
		case 0:
			inline = textOf("text " + spec.value)
		case 1:
			inline = narrowedHTML(spec.value)
		case 2:
			inline = textOf("code "+spec.value, Mark{Type: "inlineCode"})
		default:
			inline = narrowedLink(spec.value)
		}
		holder := paragraphOf(textOf("Before "), inline, textOf(" after."))
		switch spec.kind {
		case 0:
			blocks[index] = holder
		case 1:
			blocks[index] = &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(2.0)}}, Children: holder.Children}
		case 2:
			blocks[index] = bulletList(false, listItem(false, holder))
		case 3:
			blocks[index] = &Node{Type: "blockquote", Children: []*Node{holder}}
		case 4:
			table := spanTable(span, [][2]int{{1, 1}, {1, 1}})
			table.Children[1].Children[0].Children = []*Node{holder}
			blocks[index] = table
		case 5:
			blocks[index] = codeBlockOf(spec.value, "x := 1")
		case 6:
			blocks[index] = footnoteDefinition(label, holder)
		default:
			blocks[index] = &Node{Type: "callout", Attrs: Attrs{BlockID: Some(id), Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{holder}}
		}
	}
	others := next()
	var touched []int
	for index := range count {
		if index == first || others&(1<<index) != 0 {
			touched = append(touched, index)
		}
	}
	return document(blocks...), touched
}

// fuzzSeed encodes a document of a plain paragraph and a paragraph whose inline html value holds
// a blank line and then markdown, touched at touched, as fuzzDocument decodes it: the count byte
// (two blocks), the first block's kind, writer and empty value, the second's kind, the html
// writer and its value, and the touched index; the rest it draws first.
func fuzzSeed(markdown string, touched byte) []byte {
	value := "\n\n" + markdown
	if len(value) > 63 {
		value = value[:63]
	}
	seed := []byte{0, 0, 0, 0}
	seed = append(seed, 0, 1, byte(len(value)))
	seed = append(seed, value...)
	return append(seed, touched)
}

// FuzzParseBlocksDetectsEveryRefusal holds the detection over documents a fuzzer writes, both
// ways: the input decodes into a document (fuzzDocument), which Validate accepts or the input is
// skipped; wherever ParseRendering refuses its rendering, ParseBlocks of the touched blocks
// detects a refusal and answers the whole parse's, and wherever it accepts, ParseBlocks accepts
// too and answers the whole parse's nodes for those blocks. The layout's records are measured
// first, as an agent edit's are (MeasureBlocks): an unmeasured layout parses whole. Its seeds are
// the table's reachable fixtures that fit in one value, each asserted first to give a refusal.
func FuzzParseBlocksDetectsEveryRefusal(f *testing.F) {
	for _, row := range readingRefusals() {
		if len(row.markdown) > 61 {
			continue
		}
		f.Add(fuzzSeed(row.markdown, 1))
		f.Add(fuzzSeed(row.markdown, 0))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		doc, touched := fuzzDocument(data)
		if doc.Validate() != nil {
			t.Skip()
		}
		markdown, _, layout, err := RenderWithLayout(doc)
		if err != nil {
			t.Skip()
		}
		measureLayout(t, markdown, layout, doc)
		touched = slices.DeleteFunc(touched, func(index int) bool { return index >= len(layout.ends) })
		if len(touched) == 0 {
			touched = []int{len(layout.ends) - 1}
		}
		_, want := ParseRendering(markdown)
		got, gotErr := layout.ParseBlocks(markdown, touched)
		if want != nil {
			if !sameRefusal(gotErr, want) {
				t.Fatalf("ParseBlocks of blocks %v answers %v; the whole parse refuses with %v, of the rendering\n%q", touched, gotErr, want, markdown)
			}
			return
		}
		if gotErr != nil {
			t.Fatalf("ParseBlocks of blocks %v refuses with %v; the whole parse accepts the rendering\n%q", touched, gotErr, markdown)
		}
		wantNodes, wholeErr := wholeParseTouchedBlocks(markdown, layout, touched)
		if wholeErr != nil {
			t.Fatalf("the whole parse grouped by block refuses with %v where ParseRendering accepts the rendering\n%q", wholeErr, markdown)
		}
		if !document(got...).Equal(document(wantNodes...)) {
			t.Fatalf("ParseBlocks of blocks %v answers\n%s\nthe whole parse\n%s\nof the rendering\n%q", touched, readerDump(document(got...)), readerDump(document(wantNodes...)), markdown)
		}
	})
}
