package pmdoc

import (
	"strings"
	"testing"
)

// The two halves need incompatible whole-run spellings: flanking references after a paired
// backslash, and an italic `x~` whose tilde is written `\~`, after which its closing `*` closes
// before the noncharacter U+1FFFE, a letter no reference stands for, where after `&#126;` it does not.
const noOneSpelling = "p &#126;\\\\&#97;*&#126;* *x\\~*\U0001FFFE\n"

// deepestWholeSpelling is how many readers, from the first, the writing of nodes, a paragraph's
// inline nodes, that reads back under the most of them does: its first writing and each spelling
// inlineWithEscapes writes a run in, each written whole, finalResorts' only where final says so.
func deepestWholeSpelling(nodes []*Node, final bool) int {
	r := &renderer{}
	context := inlineContext{startsLine: true}
	fused := r.writeInlineRun(nodes, "", context, runSpelling{})
	needs := runNeedsOf(nodes, context, fused, r.misflanked(0))
	labels, signature := referencedLabels(nodes), inlineSignature(nodes)
	deepest := readsBackUnder(r.b.Bytes(), "", labels, signature)
	spellings := runSpellings(needs)
	every := append(spellings, lastResorts(needs, spellings)...)
	if final {
		every = append(every, finalResorts(needs, nestsMarks(nodes))...)
	}
	for _, spelling := range every {
		r.b.Reset()
		if r.writeInlineRun(nodes, "", context, spelling) && spelling.discardsFused() {
			continue
		}
		deepest = max(deepest, readsBackUnder(r.b.Bytes(), "", labels, signature))
	}
	return deepest
}

func TestARunNoOneSpellingReadsBackIsWrittenInOneForEachSegment(t *testing.T) {
	t.Parallel()
	doc, err := Parse(noOneSpelling)
	if err != nil {
		t.Fatal(err)
	}
	if deepest := deepestWholeSpelling(asWritten(doc).Children[0].Children, true); deepest != 0 {
		t.Fatalf("a whole spelling reads back under %d readers, want none: the run proves nothing", deepest)
	}
	rendered, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, misread, refused, err := documentMisread(doc); misread.reason != "" || refused != nil || err != nil {
		t.Fatalf("%q reads back otherwise: %q, %v, %v", rendered, misread.reason, refused, err)
	}
	if _, err := ParseForWrite(rendered, nil); err != nil {
		t.Fatalf("an upload of %q is refused: %v", rendered, err)
	}
	const want = "p &#126;\\\\&#97;*&#126;* *x\\~*\U0001FFFE\n"
	if rendered != want {
		t.Errorf("Render = %q, want %q", rendered, want)
	}
}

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

func TestALargeRunNoOneSpellingReadsBackIsReadBackAFewTimesItsLength(t *testing.T) {
	// Not parallel: it replaces the process-wide inline readBackObserver.
	markdown := "p &#126;\\\\&#97;*&#126;* mail a@b.cc or see www.example.com " + strings.Repeat("plain words ", 25000) + "a*a*~*~*~\n"
	doc, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	readBackObserver = func(markdown string, _ inlineReader) { read += len(markdown) }
	defer func() { readBackObserver = nil }()
	rendered, err := Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("a run of %d bytes rendered, reading back %d bytes", len(rendered), read)
	if limit := 6 * len(rendered); read > limit {
		t.Errorf("rendering %d bytes read back %d bytes, want at most %d", len(rendered), read, limit)
	}
	if reading, refused, err := storedMisread(doc, rendered); reading.misread().reason != "" || refused != nil || err != nil {
		t.Errorf("the rendering reads back otherwise: %q, %v, %v", reading.misread().reason, refused, err)
	}
}
