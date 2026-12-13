package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// quotedTree is a document of depth blockquotes, one inside another, around inner.
func quotedTree(depth int, inner *Node) *Node {
	node := inner
	for range depth {
		node = &Node{Type: "blockquote", Children: []*Node{node}}
	}
	return &Node{Type: "doc", Children: []*Node{node}}
}

// quotedCode is a code block of lines one-letter lines inside maxNesting blockquotes, the deepest
// a built tree may nest: each line is written behind every quote's `> `, so the markdown is about a
// hundred times the code's text.
func quotedCode(lines int) *Node {
	text := strings.Repeat("x\n", lines-1) + "x"
	return quotedTree(maxNesting, &Node{Type: "code_block", Children: []*Node{{Type: "text", Text: text}}})
}

// A built tree is refused before anything is written where its markdown would nest more blocks
// than a reader reads back (maxNesting), and is written as Render writes it at that bound. The
// unbounded Render writes the deeper tree, so the refusal is the bound's.
func TestRenderBuiltTreeRefusesATreeNestedPastTheReadersBound(t *testing.T) {
	t.Parallel()
	paragraph := func() *Node {
		return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "deep"}}}
	}
	atBound := quotedTree(maxNesting, paragraph())
	written, err := RenderBuiltTree(atBound)
	if err != nil {
		t.Fatalf("a tree nesting %d blocks: %v, want it written", maxNesting, err)
	}
	if want, err := Render(atBound); err != nil || written != want {
		t.Fatalf("a tree nesting %d blocks wrote %q, want Render's %q (%v)", maxNesting, written, want, err)
	}
	read, err := Parse(written)
	if err != nil {
		t.Fatalf("the markdown of a tree nesting %d blocks does not read back: %v", maxNesting, err)
	}
	if nesting := blockNesting(read, false); nesting != maxNesting {
		t.Fatalf("the markdown of a tree nesting %d blocks reads back nesting %d", maxNesting, nesting)
	}

	past := quotedTree(maxNesting+1, paragraph())
	if _, err := Render(past); err != nil {
		t.Fatalf("Render of a tree nesting %d blocks: %v, want it written, so the refusal below is the bound's", maxNesting+1, err)
	}
	if _, err := RenderBuiltTree(past); !errors.Is(err, ErrSchema) || errors.Is(err, ErrRenderTooLarge) || !strings.Contains(err.Error(), blockBound) {
		t.Fatalf("a tree nesting %d blocks: %v, want ErrSchema naming the bound", maxNesting+1, err)
	}
}

// A built tree whose markdown fits MaxDocumentBytes is written as Render writes it; one line more
// and it is refused with ErrRenderTooLarge, by the length of its markdown, which the serializer
// wrote whole within builtTreeCeiling. Render, which is unbounded, is the measure of both. A table
// whose padding would pass builtTreeCeiling, and quoted code whose markdown would be about thirty
// times MaxDocumentBytes, are refused by the serializer's stop at builtTreeCeiling before their
// writings are built; mdengine's TestAWriteWithinItsCeilingStopsWithinASmallHeap holds the engine's
// heap during such a stop.
func TestRenderBuiltTreeStopsAtTheDocumentBound(t *testing.T) {
	t.Parallel()
	measure := func(lines int) int {
		t.Helper()
		markdown, err := Render(quotedCode(lines))
		if err != nil {
			t.Fatalf("Render of %d quoted code lines: %v", lines, err)
		}
		return len(markdown)
	}
	perLine := measure(2) - measure(1)
	under := 1 + (MaxDocumentBytes-measure(1))/perLine
	if size := measure(under); size > MaxDocumentBytes || size+perLine <= MaxDocumentBytes {
		t.Fatalf("%d lines write %d bytes, want the most lines whose markdown fits %d bytes", under, size, MaxDocumentBytes)
	}
	if size := measure(under + 1); size <= MaxDocumentBytes {
		t.Fatalf("%d lines write %d bytes, want past %d", under+1, size, MaxDocumentBytes)
	}

	fits := quotedCode(under)
	written, err := RenderBuiltTree(fits)
	if err != nil {
		t.Fatalf("a tree whose markdown fits the bound: %v, want it written", err)
	}
	if want, _ := Render(fits); written != want {
		t.Fatalf("a tree whose markdown fits the bound wrote %d bytes, want Render's %d", len(written), len(want))
	}
	var stopped *mdengine.Refusal
	_, err = RenderBuiltTree(quotedCode(under + 1))
	if !errors.Is(err, ErrRenderTooLarge) || errors.Is(err, ErrSchema) || errors.Is(err, ErrPanic) || errors.As(err, &stopped) {
		t.Fatalf("a tree whose markdown passes the bound by one line: %v, want ErrRenderTooLarge from its markdown's length", err)
	}

	// A table pads every row to its widest cell: 2,000 rows behind one 2,000-letter header write
	// about four million units, though the tree holds about four thousand letters.
	cell := func(kind, text string) *Node {
		cell := spanCell(kind, 1, 1)
		cell.Children = []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: text}}}}
		return cell
	}
	rows := []*Node{{Type: "table_header_row", Children: []*Node{cell("table_header", strings.Repeat("w", 2000))}}}
	for len(rows) < 2000 {
		rows = append(rows, &Node{Type: "table_row", Children: []*Node{cell("table_cell", "a")}})
	}
	stopped = nil
	_, err = RenderBuiltTree(&Node{Type: "doc", Children: []*Node{{Type: "table", Children: rows}}})
	if !errors.Is(err, ErrRenderTooLarge) || !errors.As(err, &stopped) || stopped.Kind != mdengine.RefusalPastCeiling {
		t.Fatalf("a table of 2000 rows padded to a 2000-letter cell: %v, want ErrRenderTooLarge from the serializer's stop", err)
	}
	stopped = nil
	_, err = RenderBuiltTree(quotedCode(30 * under))
	if !errors.Is(err, ErrRenderTooLarge) || !errors.As(err, &stopped) || stopped.Kind != mdengine.RefusalPastCeiling {
		t.Fatalf("a tree whose markdown would be about %d MiB: %v, want ErrRenderTooLarge from the serializer's stop", 30*MaxDocumentBytes>>20, err)
	}
}

// The serializer's writing of a tree can be longer than the markdown it answers: a character
// outside the Basic Multilingual Plane beside a mark's run is written as one half of its pair and
// a reference of the other half, nine units, and joined after into the whole character's reference
// or, for a noncharacter, which that reference reads as U+FFFD, into the character itself, four
// bytes. The test finds a paragraph whose writing a stop at its own markdown's length refuses, and
// puts it after a filler paragraph so the whole markdown is exactly MaxDocumentBytes: a stop at
// MaxDocumentBytes refuses that tree, and RenderBuiltTree writes it as Render does.
func TestRenderBuiltTreeWritesATreeWhoseWritingPassesItsMarkdown(t *testing.T) {
	t.Parallel()
	const noncharacter = "\U0001FFFE"
	pieces := []string{"", "a", "!", "?b?", noncharacter, "a" + noncharacter, noncharacter + "a", "!" + noncharacter, noncharacter + "!"}
	marks := []string{"strong", "emphasis", "strike_through"}
	var overshoots *Node
search:
	for _, mark := range marks {
		for _, before := range pieces {
			for _, marked := range pieces[1:] {
				for _, after := range pieces {
					var children []*Node
					if before != "" {
						children = append(children, &Node{Type: "text", Text: before})
					}
					children = append(children, &Node{Type: "text", Text: marked, Marks: []Mark{{Type: mark}}})
					if after != "" {
						children = append(children, &Node{Type: "text", Text: after})
					}
					paragraph := &Node{Type: "paragraph", Children: children}
					doc := &Node{Type: "doc", Children: []*Node{paragraph}}
					final, err := Render(doc)
					if err != nil {
						continue
					}
					if _, err := renderViaEngine(doc, maxSpanCells, engineWriting{validate: true, ceiling: len(final)}); errors.Is(err, ErrRenderTooLarge) {
						overshoots = paragraph
						break search
					}
				}
			}
		}
	}
	if overshoots == nil {
		t.Fatal("no paragraph searched has a writing longer than the markdown it answers")
	}
	padded := func(filler int) *Node {
		return &Node{Type: "doc", Children: []*Node{
			{Type: "paragraph", Children: []*Node{{Type: "text", Text: strings.Repeat("a", filler)}}},
			overshoots,
		}}
	}
	one, err := Render(padded(1))
	if err != nil {
		t.Fatal(err)
	}
	doc := padded(1 + MaxDocumentBytes - len(one))
	want, err := Render(doc)
	if err != nil || len(want) != MaxDocumentBytes {
		t.Fatalf("the padded tree renders %d bytes (%v), want exactly %d", len(want), err, MaxDocumentBytes)
	}
	if _, err := renderViaEngine(doc, maxSpanCells, engineWriting{validate: true, ceiling: MaxDocumentBytes}); !errors.Is(err, ErrRenderTooLarge) {
		t.Fatalf("a stop at MaxDocumentBytes answered %v, want ErrRenderTooLarge: the tree shows no writing past its markdown", err)
	}
	written, err := RenderBuiltTree(doc)
	if err != nil || written != want {
		t.Fatalf("RenderBuiltTree of a tree whose markdown is exactly %d bytes = %d bytes, %v; want Render's markdown", MaxDocumentBytes, len(written), err)
	}
}

// headerTable is a table of rows rows: a header cell holding header, the JSON of its runs, and a
// cell of `a` in each other row, which the writer pads to the header cell's width.
func headerTable(t *testing.T, header []any, rows int) *Node {
	t.Helper()
	cell := func(kind string, content []any) map[string]any {
		return map[string]any{
			"type":    kind,
			"attrs":   map[string]any{"alignment": nil, "colspan": 1, "colwidth": nil, "rowspan": 1},
			"content": []any{map[string]any{"type": "paragraph", "content": content}},
		}
	}
	children := []any{map[string]any{"type": "table_header_row", "content": []any{cell("table_header", header)}}}
	for len(children) < rows {
		children = append(children, map[string]any{"type": "table_row", "content": []any{
			cell("table_cell", []any{map[string]any{"type": "text", "text": "a"}}),
		}})
	}
	encoded, err := json.Marshal(map[string]any{"type": "doc", "content": []any{map[string]any{"type": "table", "content": children}}})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := FromJSON(encoded)
	if err != nil {
		t.Fatalf("the table of %d rows: %v", rows, err)
	}
	return doc
}

// linkedStrongRuns is the runs of one link to a 2,000-character address whose words are pieces
// runs of a word and a strong word that closes on U+0085, as JSON: a strong mark cannot close on
// U+0085, and every row of a table is padded to the width of a header holding these runs.
func linkedStrongRuns(pieces int) []any {
	link := map[string]any{"type": "link", "attrs": map[string]any{"href": "https://example.test/" + strings.Repeat("u", 2000), "title": nil}}
	strong := map[string]any{"type": "strong", "attrs": map[string]any{"marker": "*"}}
	var runs []any
	for piece := range pieces {
		runs = append(runs,
			map[string]any{"type": "text", "text": fmt.Sprintf("w%d", piece), "marks": []any{link}},
			map[string]any{"type": "text", "text": fmt.Sprintf("s%d\u0085", piece), "marks": []any{link, strong}},
		)
	}
	return runs
}

// rowsWithin is the most rows table(rows) may hold while its markdown fits MaxDocumentBytes, where
// each row past the first adds the same bytes.
func rowsWithin(t *testing.T, table func(rows int) *Node) int {
	t.Helper()
	size := func(rows int) int {
		markdown, err := Render(table(rows))
		if err != nil {
			t.Fatalf("Render of %d rows: %v", rows, err)
		}
		return len(markdown)
	}
	two, twelve := size(2), size(12)
	return 2 + (MaxDocumentBytes-two)/((twelve-two)/10)
}

// A strong mark that opens on U+000B cannot open there in either reader, and the writer's exception
// writes its words without it; beside it stands a strong mark that closes on U+0085. Both are
// written as Render writes them, at the size of a whole document: the writing kept, the one that
// loses a mark included, is refused by its size alone.
func TestRenderBuiltTreeKeepsTheWritingThatLosesAMarkBesideU0085(t *testing.T) {
	t.Parallel()
	strong := func(text string) *Node {
		return &Node{Type: "paragraph", Children: []*Node{
			{Type: "text", Text: "x"},
			{Type: "text", Text: text, Marks: []Mark{{Type: "strong"}}},
			{Type: "text", Text: "y"},
		}}
	}
	filler := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: strings.Repeat("a", MaxDocumentBytes-1000)}}}
	doc := &Node{Type: "doc", Children: []*Node{filler, strong("Zed\u0085"), strong("\vZed")}}
	want, err := Render(doc)
	if err != nil || len(want) > MaxDocumentBytes {
		t.Fatalf("Render = %d bytes, %v; want a document within %d", len(want), err, MaxDocumentBytes)
	}
	read, err := Parse(want)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range read.Children[len(read.Children)-1].Children {
		if len(run.Marks) != 0 {
			t.Fatalf("the strong mark opening on U+000B reads back as %+v, want its words without it", run)
		}
	}
	written, err := RenderBuiltTree(doc)
	if err != nil || written != want {
		t.Fatalf("RenderBuiltTree = %d bytes, %v; want Render's %d bytes", len(written), err, len(want))
	}
}

// A table whose header holds a link to a 2,000-character address, written in many pieces of which
// each strong one closes on U+0085, is a whole document's worth of markdown at a few hundred rows,
// every row padded to the header. Within MaxDocumentBytes it is written as Render writes it; with
// twice the rows its kept writing passes MaxDocumentBytes, and the tree is refused.
// mdengine's TestAWriteWithinItsCeilingSkipsASpellingThatPassesIt holds a writing longer than the
// one kept to the ceiling.
func TestRenderBuiltTreeStoresALinkedTableBesideU0085AndRefusesItPastTheCap(t *testing.T) {
	t.Parallel()
	table := func(rows int) *Node { return headerTable(t, linkedStrongRuns(20), rows) }
	rows := rowsWithin(t, table)
	doc := table(rows)
	want, err := Render(doc)
	if err != nil || len(want) > MaxDocumentBytes {
		t.Fatalf("Render of %d rows = %d bytes, %v; want a document within %d", rows, len(want), err, MaxDocumentBytes)
	}
	written, err := RenderBuiltTree(doc)
	if err != nil || written != want {
		t.Fatalf("RenderBuiltTree of %d rows = %d bytes, %v; want Render's %d bytes", rows, len(written), err, len(want))
	}
	if _, err := RenderBuiltTree(table(2 * rows)); !errors.Is(err, ErrRenderTooLarge) {
		t.Fatalf("RenderBuiltTree of %d rows = %v, want ErrRenderTooLarge", 2*rows, err)
	}
}

// A paragraph of adjacent code texts, two spaces then 38 one-letter texts with strong over every
// other one, then 200,000 backticks: each code span is fenced by the runs in its own text, so the
// long run at the end makes no earlier fence long. The tree is written as Render writes it, within
// MaxDocumentBytes.
func TestRenderBuiltTreeWritesCodeSpansEndingInManyBackticks(t *testing.T) {
	t.Parallel()
	code := map[string]any{"type": "inlineCode"}
	runs := []any{map[string]any{"type": "text", "text": "  ", "marks": []any{code}}}
	for index := range 38 {
		marks := []any{code}
		if index%2 == 1 {
			marks = append(marks, map[string]any{"type": "strong"})
		}
		runs = append(runs, map[string]any{"type": "text", "text": "a", "marks": marks})
	}
	runs = append(runs, map[string]any{"type": "text", "text": strings.Repeat("`", 200_000), "marks": []any{code}})
	encoded, err := json.Marshal(map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": runs}}})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := FromJSON(encoded)
	if err != nil {
		t.Fatal(err)
	}
	want, err := Render(doc)
	if err != nil || len(want) > MaxDocumentBytes {
		t.Fatalf("Render = %d bytes, %v; want a document within %d", len(want), err, MaxDocumentBytes)
	}
	written, err := RenderBuiltTree(doc)
	if err != nil || written != want {
		t.Fatalf("RenderBuiltTree = %d bytes, %v; want Render's %d bytes", len(written), err, len(want))
	}
	t.Logf("the tree writes %d bytes", len(written))
}

// strongNextLines is the JSON of the runs of plain letters, then pairs pairs of `a` and a U+0085
// under strong where strong is set, else unmarked. A strong run cannot open right before U+0085, so
// the writer's first writing writes no strong mark; held as the tree holds them, the marks read
// back, so the writer keeps its second writing, which writes `**` around every U+0085.
func strongNextLines(plain, pairs int, strong bool) []any {
	var runs []any
	if plain > 0 {
		runs = append(runs, map[string]any{"type": "text", "text": strings.Repeat("p", plain)})
	}
	for range pairs {
		marked := map[string]any{"type": "text", "text": "\u0085"}
		if strong {
			marked["marks"] = []any{map[string]any{"type": "strong", "attrs": map[string]any{"marker": "*"}}}
		}
		runs = append(runs, map[string]any{"type": "text", "text": "a"}, marked)
	}
	return runs
}

// paragraphRunsDoc is a document of one paragraph of runs, the JSON of its text nodes.
func paragraphRunsDoc(t *testing.T, runs []any) *Node {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": runs}}})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := FromJSON(encoded)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// utf16Units is how many UTF-16 units s holds, the units the serializer's ceiling counts.
func utf16Units(s string) int {
	units := 0
	for _, r := range s {
		units += utf16.RuneLen(r)
	}
	return units
}

// The writer keeps a second writing more than 9/4 the length of its first: 100 strong marks
// around U+0085, each `**` on both sides, against the first writing's bare characters. No bound
// relative to the first writing stops it; it is within MaxDocumentBytes, and RenderBuiltTree
// answers the bytes Render, the unbounded writer, answers.
func TestRenderBuiltTreeKeepsASecondWritingMoreThanNineQuartersTheFirst(t *testing.T) {
	t.Parallel()
	doc := paragraphRunsDoc(t, strongNextLines(0, 100, true))
	want, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	first, err := Render(paragraphRunsDoc(t, strongNextLines(0, 100, false)))
	if err != nil {
		t.Fatal(err)
	}
	if 4*len(want) <= 9*len(first) {
		t.Fatalf("the kept writing is %d bytes and the first %d, want more than 9/4 of it", len(want), len(first))
	}
	written, err := RenderBuiltTree(doc)
	if err != nil || written != want {
		t.Fatalf("RenderBuiltTree = %q, %v; want Render's %q", written, err, want)
	}
	t.Logf("Render and RenderBuiltTree write %d bytes, %d UTF-16 units, the first writing %d bytes: %q", len(written), utf16Units(written), len(first), written)
}

// A table padded to a header of strong marks around U+0085, whose second writing, the one the
// writer keeps unbounded, passes MaxDocumentBytes while its first fits: the second cannot be kept,
// and RenderBuiltTree answers the first writing's exact bytes, the tree without those marks. With
// 2,500 rows behind 300 letters and 50 marks the second writing is within builtTreeCeiling and
// passes the cap; with 5,000 rows behind 100 marks it passes builtTreeCeiling too. That header at
// 6,000 rows makes even the first writing pass MaxDocumentBytes: each row is padded to the
// header's 200 units, about 205 bytes, so no writing of it fits and it is a refusal, not this case.
func TestRenderBuiltTreeKeepsTheFirstWritingWhereTheSecondPassesTheCap(t *testing.T) {
	t.Parallel()
	for _, shape := range []struct {
		plain, pairs, rows int
		pastCeiling        bool
	}{{300, 50, 2_500, false}, {0, 100, 5_000, true}} {
		marked := headerTable(t, strongNextLines(shape.plain, shape.pairs, true), shape.rows)
		second, err := Render(marked)
		if err != nil {
			t.Fatal(err)
		}
		first, err := Render(headerTable(t, strongNextLines(shape.plain, shape.pairs, false), shape.rows))
		if err != nil {
			t.Fatal(err)
		}
		if len(first) > MaxDocumentBytes || len(second) <= MaxDocumentBytes {
			t.Fatalf("%+v: the first writing is %d bytes and the second %d, want the first within %d and the second past it", shape, len(first), len(second), MaxDocumentBytes)
		}
		if units := utf16Units(second); (units > builtTreeCeiling) != shape.pastCeiling {
			t.Fatalf("%+v: the second writing is %d UTF-16 units, want past builtTreeCeiling (%d) %v", shape, units, builtTreeCeiling, shape.pastCeiling)
		}
		written, err := RenderBuiltTree(marked)
		if err != nil || written != first {
			t.Fatalf("%+v: RenderBuiltTree = %d bytes, %v; want the first writing's %d bytes", shape, len(written), err, len(first))
		}
		input, err := marked.JSON()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%+v: input JSON %d bytes; first writing %d bytes, %d units; second %d bytes, %d units", shape, len(input), len(first), utf16Units(first), len(second), utf16Units(second))
	}
	larger, err := Render(headerTable(t, strongNextLines(0, 100, false), 6_000))
	if err != nil {
		t.Fatal(err)
	}
	if len(larger) <= MaxDocumentBytes {
		t.Fatalf("at 6,000 rows the first writing is %d bytes, want past %d", len(larger), MaxDocumentBytes)
	}
	t.Logf("at 6,000 rows the first writing is %d bytes", len(larger))
}
