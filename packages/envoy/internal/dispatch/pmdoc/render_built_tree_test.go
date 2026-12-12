package pmdoc

import (
	"errors"
	"runtime"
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
}

// A built tree whose markdown fits MaxDocumentBytes is written as Render writes it; one line more
// and the render is refused with ErrRenderTooLarge. Render, which is unbounded, is the measure of
// both. The rendering stops at builtTreeCeiling, so a tree whose markdown would be about thirty
// times MaxDocumentBytes allocates a bounded multiple of that ceiling: the markdown's buffer
// doubles as it grows to the ceiling, and the code's text is copied once. Measured, it allocates
// 33,907,008 bytes, 2.9 times the ceiling; without the stop it allocates 67,473,464, 5.8 times.
// It is held to 3.5 times the ceiling, 19% above the measure. The test is not parallel, so no
// other test allocates beside it.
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

	far := quotedCode(30 * under)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	_, err = RenderBuiltTree(far)
	runtime.ReadMemStats(&after)
	allocated, most := after.TotalAlloc-before.TotalAlloc, uint64(builtTreeCeiling)*7/2
	t.Logf("a tree whose markdown would be about %d MiB allocated %d bytes before the stop (%.1f times the bound)",
		30*MaxDocumentBytes>>20, allocated, float64(allocated)/MaxDocumentBytes)
	if !errors.Is(err, ErrRenderTooLarge) {
		t.Fatalf("a tree whose markdown would be about %d MiB: %v, want ErrRenderTooLarge", 30*MaxDocumentBytes>>20, err)
	}
	if allocated > most {
		t.Fatalf("a tree whose markdown would be about %d MiB allocated %d bytes, want at most %d", 30*MaxDocumentBytes>>20, allocated, most)
	}
}

// A rendering whose markdown fits MaxDocumentBytes is never refused by the stop, though the
// renderer writes trial spellings of a run longer than the one it keeps. The test finds a
// paragraph whose rendering a stop at its own final length refuses, which shows a trial spelling
// passes the kept one, and puts it after a filler paragraph so the whole markdown is exactly
// MaxDocumentBytes: a stop at MaxDocumentBytes refuses that tree, and RenderBuiltTree writes it as
// Render does.
func TestRenderBuiltTreeWritesATreeWhoseTrialSpellingPassesTheBound(t *testing.T) {
	t.Parallel()
	pieces := []string{"", "a", "?b?", " b", "b ", "*", "_", "~", "`", "<", "[", "]", "!", "#", "\\", "&", "a*b", "1."}
	marks := []string{"strong", "emphasis", "strike_through", "inlineCode"}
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
					if _, err := renderDocument(doc, maxSpanCells, true, false, len(final)); errors.Is(err, ErrRenderTooLarge) {
						overshoots = paragraph
						break search
					}
				}
			}
		}
	}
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
	if _, err := renderDocument(doc, maxSpanCells, true, false, MaxDocumentBytes); !errors.Is(err, ErrRenderTooLarge) {
		t.Fatalf("a stop at MaxDocumentBytes answered %v, want ErrRenderTooLarge: the tree shows no trial spelling past the bound", err)
	}
	written, err := RenderBuiltTree(doc)
	if err != nil || written != want {
		t.Fatalf("RenderBuiltTree of a tree whose markdown is exactly %d bytes = %d bytes, %v; want Render's markdown", MaxDocumentBytes, len(written), err)
	}
}
