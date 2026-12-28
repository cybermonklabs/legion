package pmdoc

// The soundness of the narrowed reading of verbatim text (verbatim_contained_test.go): each
// rendering's records are measured with the head's Layout.MeasureBlocks and each splice's layout
// is held to the whole render's with sameLayout (layout_records_test.go). job.sh lists this file
// in copySkipped, so the base tree compiles without it; the pmdoc-head-only command runs its test
// at the head.

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// narrowedSoundness is the probe's primitives TestTheNarrowedVerbatimRuleIsSound holds to the
// whole parse and the whole render, and what it counted.
type narrowedSoundness struct {
	narrowed    func(tree *Node) ([]int, bool, error)
	cause       func(block *Node, first bool) string
	measure     func(markdown string, layout *Layout) (int, int, int, DocumentSize)
	agentSplice func(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int)
	// documents, marked and edits count the documents held, those the narrowed flag marks a
	// block of, and the edits of their blocks made; spliced and declined the agent edits of each
	// answer; detected the whole parses refused that the server takes the whole path for.
	documents, marked, edits, spliced, declined, detected int
}

// sound holds the narrowed rule's answer for tree to the whole document's. Each block is read as
// the server reads it (readTouchedBlock), and wherever the layout's records say a block does not
// read at its place, the server takes the whole path (serverWholePath). Where the flag marks no
// block, no two labels the whole rendering defines fold to one key (wholeLabelsFold) and the whole
// ParseRendering of the rendering succeeds, every other block's read is what that whole parse
// reads from its bytes, each block the writer rule marks reads back at its place as written, and
// the layout's measure is MeasureDocument's. Where the whole parse refuses, the server takes the
// whole path, and where a block's own read refuses, one of them refuses with the whole parse's
// class. For an edit of each block, an agent edit's splice and the room's equal the whole render
// where they splice, and the agent's declines with the cause `verbatim text` where a block is
// marked, and with the footnote-label cause where the labels fold. It answers the marked blocks,
// and false where tree does not render.
func (s *narrowedSoundness) sound(t *testing.T, name string, tree *Node) ([]int, bool) {
	t.Helper()
	r, err := renderingOfTree(tree)
	if err != nil {
		return nil, false
	}
	s.documents++
	marks, _, err := s.narrowed(tree)
	if err != nil {
		t.Errorf("%s: the narrowed flag answered the refusal %v of a document that renders", name, err)
		return nil, false
	}
	if len(marks) > 0 {
		s.marked++
	}
	folded := wholeLabelsFold(r.markdown)
	_, wholeErr := ParseRendering(r.markdown)
	groups, _ := renderingBlocks(r.markdown, r.layout)
	wholePath := headWholePath(r, tree)
	reads := make([][]*Node, len(r.layout.ends))
	stands := make([]bool, len(r.layout.ends))
	refused, sameClass := false, false
	for index := range r.layout.ends {
		var readErr error
		reads[index], stands[index], readErr = readTouchedBlock(r.markdown, r.layout, index)
		if readErr != nil {
			refused = true
			sameClass = sameClass || RefusalClass(readErr) == RefusalClass(wholeErr)
		}
	}
	switch {
	case wholeErr != nil:
		if wholePath == "" {
			t.Errorf("%s: the whole parse refuses with %v, and the server's verdicts decide the document from its blocks", name, wholeErr)
		}
		if refused && !sameClass {
			t.Errorf("%s: the whole parse refuses with %v (%q), and no block's own read refuses with that class", name, wholeErr, RefusalClass(wholeErr))
		}
		s.detected++
	case slices.Contains(stands, false) && wholePath == "":
		t.Errorf("%s: the whole parse reads the rendering, the layout's records say a block does not read at its place (%v), and the server's verdicts decide the document from its blocks", name, stands)
	case len(marks) == 0 && !folded:
		for index := range r.layout.ends {
			if !stands[index] {
				continue
			}
			if difference := active.Load().readDifference(document(groups[index]...), document(reads[index]...), skip{}); difference != "" {
				t.Errorf("%s: block %d read at its place differs from the whole parse (%s) in\n%s", name, index, difference, r.markdown)
			}
		}
		for index, block := range asWritten(tree).Children {
			if s.cause(block, index == 0) == "" || !stands[index] {
				continue
			}
			if difference := active.Load().readDifference(document(block), document(reads[index]...), skip{}); difference != "" {
				t.Errorf("%s: the narrowed rule admits block %d, which does not read back at its place (%s) in\n%s", name, index, difference, r.markdown)
			}
		}
		if _, _, _, size := s.measure(r.markdown, r.layout); size != MeasureDocument(r.markdown) {
			t.Errorf("%s: the layout measures %+v; MeasureDocument %+v", name, size, MeasureDocument(r.markdown))
		}
	}
	writers := len(marks) > 0 || folded
	for index, block := range asWritten(tree).Children {
		writers = writers || s.cause(block, index == 0) != ""
	}
	if !writers {
		// A document holding no writer is the splice's own case, which TestSpliceEqualsTheWholeRender
		// holds edit by edit.
		return marks, true
	}
	for index, block := range tree.Children {
		changed := edited(block)
		if changed == nil {
			continue
		}
		change := newBlockChanger(tree, "changed", fmt.Sprintf("block %d edited", index)).keep(index).replace(changed).done()
		ok, why := s.splice(t, fmt.Sprintf("%s, block %d edited", name, index), r, change)
		switch {
		case len(marks) > 0 && (ok || why != wantVerbatimCause):
			t.Errorf("%s: block %d edited beside the marked blocks %v answered spliced %v (%q); want a decline with the cause %q", name, index, marks, ok, why, wantVerbatimCause)
		case len(marks) == 0 && folded && (ok || why != wantLabelCause):
			t.Errorf("%s: block %d edited where two labels fold to one key answered spliced %v (%q); want a decline with the cause %q", name, index, ok, why, wantLabelCause)
		}
	}
	return marks, true
}

// splice is the agent edit's splice of change to r and the room's, each held to the whole render
// of the new document where it splices, and the agent's answer.
func (s *narrowedSoundness) splice(t *testing.T, name string, r editCostRendering, change blockChange) (bool, string) {
	t.Helper()
	s.edits++
	read := func(index int) (*Node, error) { return change.next.Children[index], nil }
	want, wantOffsets, wantLayout, wantErr := RenderWithLayout(change.next)
	equal := func(who, markdown string, offsets []BlockOffset, layout *Layout) {
		switch {
		case wantErr != nil:
			t.Errorf("%s: %s spliced a document whose whole render refuses it: %v", name, who, wantErr)
		case markdown != want:
			t.Errorf("%s: %s answers %q; the whole render %q", name, who, markdown, want)
		case !sameLayout(t, layout, wantLayout, want, change.next):
			t.Errorf("%s: %s records %+v; the whole render %+v", name, who, layout, wantLayout)
		case !reflect.DeepEqual(offsets, wantOffsets):
			t.Errorf("%s: %s answers the offsets %+v; the whole render %+v", name, who, offsets, wantOffsets)
		}
	}
	markdown, offsets, layout, ok, why, _ := s.agentSplice(r.markdown, r.offsets, r.layout, change.runs, read)
	if ok {
		s.spliced++
		equal("the agent edit's splice", markdown, offsets, layout)
	} else {
		s.declined++
	}
	if markdown, offsets, layout, ok := r.layout.Splice(r.markdown, r.offsets, change.runs, read); ok {
		equal("the room's splice", markdown, offsets, layout)
	}
	return ok, why
}

// wholeLabelsFold reports whether the footnote definitions of markdown, a whole rendering read as
// goldmark reads its source (sourceLabelsAt), define two labels spelled apart that fold to one key
// (FootnoteLabelKey). It reads the whole rendering, never a layout's own record of its labels.
func wholeLabelsFold(markdown string) bool {
	spellings := map[string]string{}
	for _, label := range active.Load().sourceLabelsAt(markdown, true) {
		key := FootnoteLabelKey(label)
		if spelling, seen := spellings[key]; seen && spelling != label {
			return true
		}
		spellings[key] = label
	}
	return false
}

// renderingOfTree is tree's whole render, its layout's records measured, or the render's refusal.
func renderingOfTree(tree *Node) (editCostRendering, error) {
	markdown, offsets, layout, err := RenderWithLayout(tree)
	if err == nil {
		err = layout.MeasureBlocks(markdown, blocksOf(tree))
	}
	return editCostRendering{markdown: markdown, offsets: offsets, layout: layout}, err
}

// TestTheNarrowedVerbatimRuleIsSound holds the narrowed rule of verbatim text to the whole parse
// and the whole render: it never splices where the whole render or the whole read of the document
// differs from the splice. Over every shape of the corpus, and
// over a generated set - each writer, with each probe value, in each place the schema admits it,
// before each next block - each document is held to narrowedSoundness.sound, and each generated
// row's edit to the decision and cause it names before it runs; a pair the schema does not admit
// is listed inapplicable and Validate refuses it. Beside them: the starts of a block of HTML that
// outlive a blank line, each a row of its own, and each in the document's last block; the rows of
// the labels a block's parse defines; the block before an edited, inserted or deleted block,
// whose flag reads its new follower, through the agent's splice and the room's; a marked
// paragraph past the growth guard, which reads back on the read-back budget; and a document whose
// whole parse refuses with no block marked, which the server takes the whole path for though the
// other block reads alone. It posts the documents, the probes that spliced and declined, and the
// pairs that decline only with their follower.
func TestTheNarrowedVerbatimRuleIsSound(t *testing.T) {
	t.Parallel()
	probe := editCostProbe(t)
	s := &narrowedSoundness{
		narrowed:    headPrimitive[func(tree *Node) ([]int, bool, error)](t, probe, "NarrowedVerbatimBlocks"),
		cause:       headPrimitive[func(block *Node, first bool) string](t, probe, "VerbatimTextCause"),
		measure:     headPrimitive[func(markdown string, layout *Layout) (int, int, int, DocumentSize)](t, probe, "LayoutMeasure"),
		agentSplice: headPrimitive[func(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) (string, []BlockOffset, *Layout, bool, string, []int)](t, probe, "AgentSplice"),
	}

	corpus := 0
	for _, named := range corpusTrees(t) {
		if _, rendered := s.sound(t, "corpus "+named.name, named.tree); rendered {
			corpus++
		}
	}

	built, inapplicable, readsBack, leaks := 0, 0, 0, 0
	alone := map[string]bool{}
	pairOnly := 0
	for _, row := range narrowedMatrix() {
		if row.inapplicable {
			if err := row.tree.Validate(); err == nil {
				t.Errorf("%s: listed inapplicable, and Validate accepts the document", row.what)
			}
			inapplicable++
			continue
		}
		marks, rendered := s.sound(t, row.what, row.tree)
		if !rendered {
			t.Errorf("%s: the document does not render\n%s", row.what, narrowedRendering(row.tree))
			continue
		}
		built++
		if !row.follower {
			alone[row.group] = len(marks) > 0
		}
		r := renderingOf(t, row.tree)
		ok, why := s.splice(t, row.what, r, editedAt(t, row.tree, row.edited))
		spliced, cause := row.spliced, row.cause
		if ok != spliced || !ok && cause != "" && why != cause {
			t.Errorf("%s: the agent edit answered spliced %v (%q); want spliced %v (%q), of the rendering\n%s", row.what, ok, why, spliced, cause, r.markdown)
		}
		if row.spliced {
			readsBack++
		} else {
			leaks++
		}
	}
	for _, row := range narrowedMatrix() {
		if row.inapplicable || !row.follower {
			continue
		}
		if marks, _, err := s.narrowed(row.tree); err == nil && len(marks) > 0 && !alone[row.group] {
			pairOnly++
		}
	}

	// Each start of a block of HTML that outlives a blank line: at a paragraph's start, alone
	// and in a list item, closed in the middle of a line, and in the document's last block.
	for _, row := range narrowedHTMLBlockStartRows() {
		s.sound(t, row.what, row.tree)
	}
	for _, start := range htmlBlockStarts() {
		last := document(paragraphOf(textOf("An intro paragraph.")), paragraphOf(narrowedHTML(start.open), textOf(" after.")))
		if marks, _ := s.sound(t, start.open+" in the document's last block", last); !slices.Equal(marks, []int{1}) {
			t.Errorf("%s at the start of the document's last block, read alone: the narrowed flag marks %v; want [1], since the reader refuses a block of HTML", start.open, marks)
		}
	}
	for _, row := range narrowedFrontMatterRows() {
		s.sound(t, row.what, row.tree)
	}

	// The splice decisions of the labels a block's parse defines and of the block before an
	// edited, inserted or deleted block, through the agent's splice and the room's.
	var decisions []spliceDecisionRow
	add := func(name string, doc *Node, change blockChange, spliced bool) *spliceDecisionRow {
		decisions = append(decisions, spliceDecisionRow{name: name, doc: doc, change: change, spliced: spliced})
		return &decisions[len(decisions)-1]
	}
	narrowedLabelRows(t, add)
	narrowedPredecessorRows(t, add)
	htmlBlockStartRows(t, add)
	for _, row := range decisions {
		ok, why := s.splice(t, row.name, renderingOf(t, row.doc), row.change)
		if ok != row.spliced || row.cause != "" && why != row.cause {
			t.Errorf("%s: the agent edit answered spliced %v (%q); want spliced %v (%q)", row.name, ok, why, row.spliced, row.cause)
		}
		s.sound(t, row.name+", after", row.change.next)
	}

	// A marked paragraph past the growth guard reads back on the read-back budget, which holds
	// no element limit, so it is not flagged and the edit beside it splices.
	guard := document(narrowedGuardParagraph(70_000), paragraphOf(textOf("A plain paragraph.")))
	if r, err := renderingOfTree(guard); err != nil {
		t.Errorf("the paragraph past the growth guard does not render: %v", err)
	} else {
		if _, _, _, size := s.measure(r.markdown, r.layout); size.Counted {
			t.Errorf("the paragraph past the growth guard measures %+v; want its measuring parse stopped at the guard, uncounted", size)
		}
		if marks, _, err := s.narrowed(guard); err != nil || len(marks) > 0 {
			t.Errorf("the paragraph past the growth guard: the narrowed flag marks %v (%v); want none, since it reads back on the read-back budget", marks, err)
		}
		if ok, why := s.splice(t, "the edit beside the paragraph past the growth guard", r, editedAt(t, guard, 1)); !ok {
			t.Errorf("the edit beside the paragraph past the growth guard declined (%q); want it spliced", why)
		}
	}

	// An unmarked paragraph that renders `[**x**]: /u`, a link reference definition the whole
	// parse refuses, beside a paragraph whose mid-line `<i>x</i>` reads back: no block is marked,
	// the other paragraph reads alone, and the server takes the whole path for the document.
	reference := document(paragraphOf(textOf("["), textOf("x", Mark{Type: "strong"}), textOf("]: /u")),
		paragraphOf(textOf("Before "), narrowedHTML("<i>"), textOf("x"), narrowedHTML("</i>"), textOf(" after.")))
	if r, err := renderingOfTree(reference); err != nil || !strings.HasPrefix(r.markdown, "[**x**]: /u") {
		t.Errorf("the link reference definition's paragraph renders %q (%v); want it to open with [**x**]: /u", r.markdown, err)
	} else {
		_, wantErr := ParseRendering(r.markdown)
		if wantErr == nil {
			t.Errorf("the whole parse reads %q; want it refused as a link reference definition", r.markdown)
		}
		if _, _, err := readTouchedBlock(r.markdown, r.layout, 1); err != nil {
			t.Errorf("the server's read of the other paragraph refuses with %v; want it read, as it reads alone", err)
		}
		if cause := headWholePath(r, reference); cause == "" {
			t.Errorf("the server's verdicts decide the document from its blocks; the whole parse refuses with %v", wantErr)
		}
		s.sound(t, "a link reference definition beside a marked paragraph", reference)
	}

	t.Logf("corpus documents: %d", corpus)
	t.Logf("generated documents: %d built, %d pairs inapplicable; probes that read back %d, that leak %d", built, inapplicable, readsBack, leaks)
	t.Logf("documents held: %d, of which %d hold a marked block; edits %d: %d spliced, %d declined; whole-parse refusals detected: %d",
		s.documents, s.marked, s.edits, s.spliced, s.declined, s.detected)
	t.Logf("generated pairs the pair read declines where the block read alone does not: %d", pairOnly)
}
