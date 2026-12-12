package pmdoc

import (
	"strings"
	"testing"
)

// A paragraph whose two halves pmdoc's own writer could spell in no one whole-run spelling:
// flanking references after a paired backslash, and an italic `x~` before the noncharacter
// U+1FFFE. An edit beside it or inside it must leave every other block's bytes as they were.
const noOneSpelling = "p &#126;\\\\&#97;*&#126;* *x\\~*\U0001FFFE\n"

func TestAnEditBesideARunWrittenBySegmentsKeepsEveryOtherBlocksBytes(t *testing.T) {
	t.Parallel()
	const before, after = "Words before it.\n\n", "\nWords after it.\n"
	doc, err := Parse(before + noOneSpelling + after)
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := Render(doc); err != nil || again != markdown {
		t.Fatalf("second Render = %q, %v, want %q", again, err, markdown)
	}
	if reading, refused, err := storedMisread(doc, markdown); reading.misread().reason != "" || refused != nil || err != nil {
		t.Fatalf("%q reads back otherwise: %q, %v, %v", markdown, reading.misread().reason, refused, err)
	}
	for _, edit := range []struct {
		name, markdown string
		block          int
	}{
		{"beside the run", "Words before it, edited.\n\n" + noOneSpelling + after, 0},
		{"inside the run", before + "p &#126;\\\\&#97;*&#126;* and *x\\~*\U0001FFFE\n" + after, 1},
	} {
		parsed, err := Parse(edit.markdown)
		if err != nil {
			t.Fatal(err)
		}
		// The blocks the edit keeps are doc's own, as Splice's caller guarantees: a fresh parse
		// would give them other block ids, which the block offsets Splice answers carry.
		next := replaceBlocks(doc, map[int]*Node{edit.block: parsed.Children[edit.block]})
		spliced, _, _, ok := layout.Splice(markdown, offsets, changedRuns(len(doc.Children), []int{edit.block}), func(index int) (*Node, error) { return next.Children[index], nil })
		if !ok {
			t.Fatalf("%s: Splice did not answer", edit.name)
		}
		assertSpliceIsWhole(t, edit.name, markdown, offsets, layout, next, changedRuns(len(doc.Children), []int{edit.block}))
		for index := range len(layout.ends) {
			if index == edit.block {
				continue
			}
			if edit.block < index {
				if !strings.HasSuffix(spliced, markdown[layout.start(index):]) {
					t.Errorf("%s: block %d and those after it changed bytes: %q", edit.name, index, spliced)
				}
			} else if !strings.HasPrefix(spliced, markdown[:int(layout.ends[index])]) {
				t.Errorf("%s: block %d and those before it changed bytes: %q", edit.name, index, spliced)
			}
		}
		if reading, refused, err := storedMisread(next, spliced); reading.misread().reason != "" || refused != nil || err != nil {
			t.Errorf("%s: %q reads back otherwise: %q, %v, %v", edit.name, spliced, reading.misread().reason, refused, err)
		}
	}
}
