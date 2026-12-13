package pmdoc

import (
	"errors"
	"fmt"
	"strings"
	"testing"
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

	callouts := func(depth int) *Node {
		block := `{"type":"paragraph","content":[{"type":"text","text":"nested"}]}`
		for i := range depth {
			block = fmt.Sprintf(`{"type":"callout","attrs":{"blockId":"callout-%d"},"content":[%s]}`, i, block)
		}
		doc, err := FromJSON([]byte(`{"type":"doc","content":[` + block + `]}`))
		if err != nil {
			t.Fatalf("decode %d callouts: %v", depth, err)
		}
		return doc
	}
	written, err = RenderBuiltTree(callouts(maxTypedNesting))
	if err != nil {
		t.Fatalf("%d typed blocks: %v, want them written", maxTypedNesting, err)
	}
	if _, err := Parse(written); err != nil {
		t.Fatalf("%d typed blocks do not read back: %v", maxTypedNesting, err)
	}
	if _, err := RenderBuiltTree(callouts(maxTypedNesting + 1)); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), typedBlockBound) {
		t.Fatalf("%d typed blocks: %v, want ErrSchema naming the typed-block bound", maxTypedNesting+1, err)
	}
}

// A built tree whose markdown fits MaxDocumentBytes is written as Render writes it; one line more
// is ErrRenderTooLarge. Render, which is unbounded, measures both. The separate child-process cost
// test holds the construction of a much larger tree to an isolated allocation bound.
func TestRenderBuiltTreeStopsAtTheDocumentBound(t *testing.T) {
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
	if _, err := RenderBuiltTree(quotedCode(under + 1)); !errors.Is(err, ErrRenderTooLarge) || errors.Is(err, ErrSchema) || errors.Is(err, ErrPanic) {
		t.Fatalf("a tree whose markdown passes the bound by one line: %v, want ErrRenderTooLarge", err)
	}

}

// A rendering whose markdown fits MaxDocumentBytes is never refused by the stop, though the
// renderer writes trial spellings of a run longer than the one it keeps. The test finds a
// paragraph a writing of whose search, read back, is longer than its whole rendering, and puts it
// after a filler paragraph so the whole markdown is exactly MaxDocumentBytes: RenderBuiltTree
// writes that tree as Render does.
func TestRenderBuiltTreeWritesATreeWhoseTrialSpellingPassesTheBound(t *testing.T) {
	// Not parallel: it reads the search's writings through readBackObserver.
	pieces := []string{"", "a", "?b?", " b", "b ", "*", "_", "~", "`", "<", "[", "]", "!", "#", "\\", "&", "a*b", "1."}
	marks := []string{"strong", "emphasis", "strike_through", "inlineCode"}
	var longest int
	readBackObserver = func(markdown string, _ inlineReader) { longest = max(longest, len(markdown)) }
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
					longest = 0
					final, err := Render(&Node{Type: "doc", Children: []*Node{paragraph}})
					if err == nil && longest > len(final) {
						overshoots = paragraph
						break search
					}
				}
			}
		}
	}
	readBackObserver = nil
	if overshoots == nil {
		t.Fatal("no paragraph searched writes a trial spelling longer than the one it keeps")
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
	written, err := RenderBuiltTree(doc)
	if err != nil || written != want {
		t.Fatalf("RenderBuiltTree of a tree whose markdown is exactly %d bytes = %d bytes, %v; want Render's markdown", MaxDocumentBytes, len(written), err)
	}
}

// An empty code block in a typed block in a spread list item is written with a line between its
// fences, except in a document holding a shape only the browser editor's reading decides, which
// render writes again with the fences alone (bareEmptyCode). A tree whose first rendering passes
// MaxDocumentBytes only by that line, and whose second rendering is exactly MaxDocumentBytes, is
// written as Render writes it.
func TestRenderBuiltTreeWritesATreeWhoseBareRenderingFits(t *testing.T) {
	t.Parallel()
	shape, err := Parse("- a\n\n  :::callout{#t1 kind=\"note\" title=\"T\"}\n  ```\n  \n  ```\n  :::\n-\n")
	if err != nil {
		t.Fatal(err)
	}
	padded := func(filler int) *Node {
		return &Node{Type: "doc", Children: append([]*Node{
			{Type: "paragraph", Children: []*Node{{Type: "text", Text: strings.Repeat("a", filler)}}},
		}, shape.Children...)}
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
	written, ends := asWrittenWithRunEnds(doc)
	first := renderBlocks(written, definedFootnoteLabels(doc), nil, ends, false, maxSpanCells, false, 0)
	if !first.wroteBlankEmptyCode || first.b.Len() <= MaxDocumentBytes || !holdsBrowserOnlyShape(first.b.Bytes()) {
		t.Fatalf("the first rendering wrote %d bytes, a blank empty code block %t: want one past %d that render writes again", first.b.Len(), first.wroteBlankEmptyCode, MaxDocumentBytes)
	}
	built, err := RenderBuiltTree(doc)
	if err != nil || built != want {
		t.Fatalf("RenderBuiltTree of a tree whose second rendering is exactly %d bytes = %d bytes, %v; want Render's markdown", MaxDocumentBytes, len(built), err)
	}
}
