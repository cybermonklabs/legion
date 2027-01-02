package blockcut_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestALargeBlockIsKnownByItsSum(t *testing.T) {
	t.Parallel()
	first, second := strings.Repeat("A word. ", blockcut.Large/8)+"End.", strings.Repeat("Another one. ", blockcut.Large/13)+"End."
	documentOf := func(blocks ...string) *pmdoc.RenderedDocument {
		t.Helper()
		markdown := strings.Join(blocks, "\n\n") + "\n"
		tree, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Fatal(err)
		}
		written, offsets, layout, err := pmdoc.RenderWithLayout(tree)
		if err != nil || written != markdown {
			t.Fatalf("the text is written otherwise (%v)", err)
		}
		return &pmdoc.RenderedDocument{Tree: tree, Markdown: written, Offsets: offsets, Layout: layout, Schema: pmdoc.ServedSchema()}
	}
	stored := documentOf("Small.", first, second)
	if _, byEditor := blockcut.Sums(stored.Markdown, stored.Layout); len(byEditor) != 0 {
		t.Errorf("%d blocks of a text from elsewhere are known, want none", len(byEditor))
	}
	if blockcut.Unsure(documentOf("Small.", "And small.")) || !blockcut.Unsure(stored) {
		t.Error("a document is unsure where a large block of it is not known, and only there")
	}
	known := blockcut.WithKnown(stored, [][]byte{blockcut.Sum(second), blockcut.Sum("Small.")})
	for index, want := range []bool{false, false, true} {
		if got := known.Layout.Blocks()[index].ByEditor; got != want {
			t.Errorf("block %d is known: %t, want %t", index, got, want)
		}
	}
	if stored.Layout.Blocks()[2].ByEditor {
		t.Error("the document that was given has changed")
	}
	large, byEditor := blockcut.Sums(known.Markdown, known.Layout)
	if len(large) != 2 || string(large[0]) != string(blockcut.Sum(first)) {
		t.Errorf("%d blocks are large, want the two long ones", len(large))
	}
	if len(byEditor) != 1 || string(byEditor[0]) != string(blockcut.Sum(second)) {
		t.Errorf("%d blocks are known, want the last one", len(byEditor))
	}
	if string(blockcut.Sum(first)) == string(blockcut.Sum(first+" ")) {
		t.Error("two texts have one sum")
	}
}
