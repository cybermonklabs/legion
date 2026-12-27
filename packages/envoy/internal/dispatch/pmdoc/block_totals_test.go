package pmdoc

import (
	"errors"
	"reflect"
	"slices"
	"testing"
)

// totalsCopy is an edit's copy of doc's rendering holding totals, the totals of the measured
// layout of the same rendering, with the blocks change replaces or deletes measured into it, as
// the edit that read them measures them (MeasureBlock).
func totalsCopy(t *testing.T, name string, doc *Node, totals DocumentTotals, change blockChange) (editCostRendering, *Layout) {
	t.Helper()
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatalf("%s: render: %v", name, err)
	}
	copy := layout.WithDocumentTotals(totals)
	if layout.BlocksMeasured() {
		// A render that records its blocks' records itself (an empty document) is read as it
		// stands, by every verdict and by the edit.
		return editCostRendering{markdown: markdown, offsets: offsets, layout: copy}, copy
	}
	if !copy.HoldsDocumentTotals() {
		t.Fatalf("%s: a layout of %d blocks takes no totals of %d blocks", name, len(layout.ends), totals.Blocks)
	}
	old := 0
	for _, run := range change.runs {
		switch run.Edit {
		case BlockChanged, BlockDeleted:
			for index := old; index < old+run.Blocks; index++ {
				if err := copy.MeasureBlock(markdown, index, doc.Children[index]); err != nil {
					t.Fatalf("%s: measure block %d: %v", name, index, err)
				}
			}
			old += run.Blocks
		case BlockKept:
			old += run.Blocks
		}
	}
	return editCostRendering{markdown: markdown, offsets: offsets, layout: copy}, copy
}

// An edit's copy of a rendering holding the totals of its blocks' records (WithDocumentTotals),
// with only the blocks a change replaces or deletes measured (MeasureBlock), answers each verdict
// over the whole document that the measured layout of the same rendering answers, over every shape
// of the corpus and every single-block change: the weigh and the task counts before the change, the
// read-backs of the change, and, where the change splices, the totals of the new rendering and the
// stored verdict over the two. The totals of the splice's copy are the totals of the measured new
// layout, so a version stores what a measure of every block would have summed.
func TestATotalsCopyAnswersAsTheMeasuredLayout(t *testing.T) {
	t.Parallel()
	mint := countingMint("totals")
	shapes, changes, spliced, verdicts, bytesSpliced := 0, 0, 0, 0, 0
	for _, shape := range editCostCorpus(t) {
		measured := renderingOf(t, shape.tree)
		totals, ok := measured.layout.DocumentTotals()
		if !ok {
			t.Fatalf("%s: the measured layout answers no totals", shape.name)
		}
		_, whole := totalsCopy(t, shape.name, shape.tree, totals, blockChange{})
		if got, want := fourOf(whole.Measure(measured.markdown)), fourOf(measured.layout.Measure(measured.markdown)); got != want {
			t.Errorf("%s: the copy measures %v; the measured layout %v", shape.name, got, want)
		}
		gotTasks, gotOK := whole.TasksRecorded()
		wantTasks, wantOK := measured.layout.TasksRecorded()
		if gotTasks != wantTasks || gotOK != wantOK {
			t.Errorf("%s: the copy counts tasks %+v, %t; the measured layout %+v, %t", shape.name, gotTasks, gotOK, wantTasks, wantOK)
		}
		for _, change := range editCostChanges(t, shape.tree, mint) {
			name := shape.name + ": " + change.name
			r, copy := totalsCopy(t, name, shape.tree, totals, change)
			if got, want := copy.WriteReadsBackFromBlocks(sparseDocument(shape.tree), sparseDocument(change.next), change.runs), measured.layout.WriteReadsBackFromBlocks(sparseDocument(shape.tree), sparseDocument(change.next), change.runs); got != want {
				t.Errorf("%s: the copy's WriteReadsBackFromBlocks %t; the measured layout's %t", name, got, want)
			}
			gotBack, gotDecided := copy.ReadsBackFromBlocks(shape.tree, change.next, change.runs)
			wantBack, wantDecided := measured.layout.ReadsBackFromBlocks(shape.tree, change.next, change.runs)
			if gotBack != wantBack || gotDecided != wantDecided {
				t.Errorf("%s: the copy's ReadsBackFromBlocks %t, %t; the measured layout's %t, %t", name, gotBack, gotDecided, wantBack, wantDecided)
			}
			changes++
			read := func(index int) (*Node, error) { return change.next.Children[index], nil }
			_, _, copyNext, copyOK, _, _ := r.layout.AgentSplice(r.markdown, r.offsets, change.runs, read)
			_, _, measuredNext, measuredOK, _, _ := measured.layout.AgentSplice(measured.markdown, measured.offsets, change.runs, read)
			if copyOK != measuredOK {
				t.Errorf("%s: the copy splices %t; the measured layout %t", name, copyOK, measuredOK)
				continue
			}
			if !copyOK {
				continue
			}
			spliced++
			gotTotals, gotHeld := copyNext.DocumentTotals()
			wantTotals, _ := measuredNext.DocumentTotals()
			if !gotHeld || !reflect.DeepEqual(gotTotals, wantTotals) {
				t.Errorf("%s: the splice's copy holds totals %+v (%t); the measured new layout's are %+v", name, gotTotals, gotHeld, wantTotals)
			}
			// A room's splice of a browser's commit measured none of the blocks it replaces: it
			// takes their records from their bytes and the flags their render recorded, and holds
			// the measured new layout's totals, whether or not a block holds a stored reading.
			_, _, plain, err := RenderWithLayout(shape.tree)
			if err != nil {
				t.Fatalf("%s: render: %v", name, err)
			}
			bare := plain.WithDocumentTotals(totals)
			replaces := slices.ContainsFunc(change.runs, func(run BlockRun) bool { return run.Edit == BlockChanged || run.Edit == BlockDeleted })
			if _, _, bareNext, bareOK, _, _ := bare.AgentSplice(measured.markdown, measured.offsets, change.runs, read); bareOK && bare.HoldsDocumentTotals() {
				bareTotals, bareHeld := bareNext.DocumentTotals()
				switch {
				case !bareHeld || !reflect.DeepEqual(bareTotals, wantTotals):
					t.Errorf("%s: the splice that measured no replaced block holds totals %+v (%t); the measured new layout's are %+v", name, bareTotals, bareHeld, wantTotals)
				case replaces:
					bytesSpliced++
				}
			}
			gotVerdict, gotCause := copyNext.StoredVerdictFromBlocks(copy, sparseDocument(shape.tree), sparseDocument(change.next))
			wantVerdict, wantCause := measuredNext.StoredVerdictFromBlocks(measured.layout, sparseDocument(shape.tree), sparseDocument(change.next))
			if gotCause == "" {
				verdicts++
				// The totals decide over the blocks the edit measured, so the misreads they excuse
				// are those of the measured verdict's that stand in those blocks: every one of
				// theirs is the measured verdict's, which names the untouched blocks' too.
				left := map[StoredMisread]int{}
				for _, misread := range wantVerdict.Excused {
					left[misread]++
				}
				for _, misread := range gotVerdict.Excused {
					if left[misread] == 0 {
						t.Errorf("%s: the copies' stored verdict excuses %+v, which the measured layouts' does not (%+v, cause %q)", name, misread, wantVerdict, wantCause)
					}
					left[misread]--
				}
				if wantCause != "" {
					t.Errorf("%s: the copies' stored verdict decides %+v; the measured layouts' takes the whole judgment for %q", name, gotVerdict, wantCause)
				}
			}
		}
		shapes++
	}
	t.Logf("shapes %d, changes %d, spliced %d, stored verdicts decided from the totals %d, splices measuring replaced blocks from their bytes %d", shapes, changes, spliced, verdicts, bytesSpliced)
	if spliced == 0 || verdicts == 0 || bytesSpliced == 0 {
		t.Fatalf("the corpus gave %d spliced changes, %d stored verdicts the totals decide and %d splices measuring from bytes: the test compares nothing", spliced, verdicts, bytesSpliced)
	}
}

// TestTheTotalsMeasuresWriteEachBlockOnce holds WithMeasuredTotals and MeasureBlock to the one
// writing of each block that checks its bytes (readsItsBytes), and to no render and no parse: an
// edit's carry reads the carry units its layout holds (carryUnits), so a totals measure reads no
// unit off its writing, which for an ask or a check would write the block again in each of its
// carry variants.
func TestTheTotalsMeasuresWriteEachBlockOnce(t *testing.T) {
	t.Parallel()
	tree := parsedTree(t, "Intro paragraph.\n\n:::ask{#q1}\nWhich day?\n\n- Monday: Start.\n- Friday: Wait.\n:::\n\n"+
		":::check{#k1 subject=\"code\" program=\"worker\"}\nThe worker passes.\n:::\n")
	markdown, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	_, once, _ := RenderActivityForTest(func() {
		if _, err := Render(tree); err != nil {
			t.Error(err)
		}
	})
	read := func(index int) (*Node, error) { return tree.Children[index], nil }
	var measured *Layout
	renders, blocks, parses := RenderActivityForTest(func() {
		measured, err = layout.WithMeasuredTotals(markdown, read)
	})
	if err != nil {
		t.Fatal(err)
	}
	if renders != 0 || parses != 0 || blocks != once {
		t.Errorf("WithMeasuredTotals rendered %d documents, parsed %d and wrote %d blocks; a render writes %d", renders, parses, blocks, once)
	}
	totals, held := measured.DocumentTotals()
	if !held {
		t.Fatal("the measured copy holds no totals")
	}
	copy := layout.WithDocumentTotals(totals)
	written := 0
	for index, block := range tree.Children {
		renders, blocks, parses := RenderActivityForTest(func() {
			err = copy.MeasureBlock(markdown, index, block)
		})
		if err != nil {
			t.Fatal(err)
		}
		if renders != 0 || parses != 0 {
			t.Errorf("MeasureBlock of block %d rendered %d documents and parsed %d", index, renders, parses)
		}
		written += blocks
	}
	if written != once {
		t.Errorf("MeasureBlock of every block wrote %d blocks; a render writes %d", written, once)
	}
}

// fourOf is Layout.Measure's four answers as one comparable value.
func fourOf(weight, nodes, padding int, size DocumentSize) [4]any {
	return [4]any{weight, nodes, padding, size}
}

// A block the edit could not measure - its node writes other bytes than the rendering holds for
// it, which MeasureBlock refuses (docs' sparseBatch.fill then leaves it unmeasured) - sends every
// verdict that needs its record to its whole path: the read-backs decide nothing, and the stored
// verdict, which has no reading of the old block to excuse a new one by, decides only what the
// measured layouts' verdict decides. The splice takes the block's record from its bytes
// (keptTotalsFromBytes) and holds the totals a measure of the new document sums to, whether or
// not a block holds a stored reading.
func TestABlockTheEditCouldNotMeasureSendsItsVerdictsWhole(t *testing.T) {
	t.Parallel()
	other, err := Parse("A paragraph the rendering does not hold.\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	plain, err := Parse("Alpha paragraph opens.\n\nBravo paragraph follows.\n\nCharlie paragraph closes.\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	shapes := []*Node{plain}
	for _, shape := range editCostCorpus(t) {
		if measured := renderingOf(t, shape.tree); len(shape.tree.Children) >= 3 && measured.layout.measuredBlocks {
			if len(measured.layout.recorded().stored) > 0 {
				shapes = append(shapes, shape.tree)
				break
			}
		}
	}
	if len(shapes) != 2 {
		t.Fatal("the corpus holds no shape of three blocks or more holding a stored reading")
	}
	for _, tree := range shapes {
		measured := renderingOf(t, tree)
		totals, _ := measured.layout.DocumentTotals()
		stored := len(measured.layout.recorded().stored)
		markdown, offsets, layout, err := RenderWithLayout(tree)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		var change blockChange
		for _, candidate := range editCostChanges(t, tree, countingMint("unmeasured")) {
			if candidate.name == "block 1 changed" {
				change = candidate
			}
		}
		if change.next == nil {
			t.Fatal("the corpus generator made no change of block 1")
		}
		copy := layout.WithDocumentTotals(totals)
		if err := copy.MeasureBlock(markdown, 1, other.Children[0]); !errors.Is(err, ErrSchema) {
			t.Fatalf("MeasureBlock of a node writing other bytes = %v, want ErrSchema", err)
		}
		if copy.WriteReadsBackFromBlocks(sparseDocument(tree), sparseDocument(change.next), change.runs) {
			t.Errorf("stored %d: WriteReadsBackFromBlocks decided with the replaced block unmeasured", stored)
		}
		if _, decided := copy.ReadsBackFromBlocks(tree, change.next, change.runs); decided {
			t.Errorf("stored %d: ReadsBackFromBlocks decided with the replaced block unmeasured", stored)
		}
		read := func(index int) (*Node, error) { return change.next.Children[index], nil }
		_, _, next, ok, _, _ := copy.AgentSplice(markdown, offsets, change.runs, read)
		_, _, measuredNext, measuredOK, _, _ := measured.layout.AgentSplice(measured.markdown, measured.offsets, change.runs, read)
		if !ok || !measuredOK {
			t.Fatalf("stored %d: the splice declined the change", stored)
		}
		got, held := next.DocumentTotals()
		want, _ := measuredNext.DocumentTotals()
		if !held || !reflect.DeepEqual(got, want) {
			t.Errorf("stored %d: the splice's copy holds totals %+v (%t); a measure of the new document sums to %+v", stored, got, held, want)
		}
		if verdict, cause := next.StoredVerdictFromBlocks(copy, sparseDocument(tree), sparseDocument(change.next)); cause == "" {
			wantVerdict, wantCause := measuredNext.StoredVerdictFromBlocks(measured.layout, sparseDocument(tree), sparseDocument(change.next))
			if wantCause != "" {
				t.Errorf("stored %d: the stored verdict with the replaced block unmeasured decides %+v; the measured layouts' takes the whole judgment for %q", stored, verdict, wantCause)
			}
			for _, misread := range verdict.Excused {
				if !slices.Contains(wantVerdict.Excused, misread) {
					t.Errorf("stored %d: the stored verdict with the replaced block unmeasured excuses %+v, which the measured layouts' does not", stored, misread)
				}
			}
		}
		// Control: with the block measured, the same copy decides the read-back and holds totals.
		decided := layout.WithDocumentTotals(totals)
		if err := decided.MeasureBlock(markdown, 1, tree.Children[1]); err != nil {
			t.Fatalf("MeasureBlock of the block as written: %v", err)
		}
		if _, ok := decided.ReadsBackFromBlocks(tree, change.next, change.runs); !ok {
			t.Errorf("control, stored %d: ReadsBackFromBlocks decides nothing with the replaced block measured", stored)
		}
		if _, _, measuredCopy, spliced, _, _ := decided.AgentSplice(markdown, offsets, change.runs, read); !spliced || !measuredCopy.HoldsDocumentTotals() {
			t.Errorf("control, stored %d: the splice's copy holds no totals with the replaced block measured", stored)
		}
	}
}

// An edit's copy holding the totals a version stored (WithDocumentTotals), as a cold agent edit
// takes them, answers the schema version the whole render of the document its splice writes
// answers (Layout.Since), which the version it writes stores, though a block the edit never read
// holds an element of a later version than every block it read: the totals count the blocks
// needing each version, so no unread block is read for it.
func TestACarriedTotalsCopyAnswersTheWholeRendersSince(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Alpha paragraph opens.\n\n:::plan_task{#t1 owner=\"ops\" merges=\"true\"}\nShip it.\n:::\n\nCharlie paragraph closes.\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	r, _, ok := freshTotals(t, doc)
	if !ok {
		t.Fatal("the document measures no totals")
	}
	change := newBlockChanger(doc, "changed", "block 0 changed").replace(edited(doc.Children[0])).done()
	copy := r.layout.ForEdit()
	if err := copy.MeasureBlock(r.markdown, 0, doc.Children[0]); err != nil {
		t.Fatalf("measure the replaced block: %v", err)
	}
	sparse := &Node{Type: "doc", Attrs: change.next.Attrs, Children: []*Node{change.next.Children[0]}}
	for index := 1; index < len(change.next.Children); index++ {
		sparse.Children = append(sparse.Children, StandIn(index, nodeSize(change.next.Children[index])))
	}
	_, _, next, spliced, cause, _ := copy.AgentSplice(r.markdown, r.offsets, change.runs, func(index int) (*Node, error) { return sparse.Children[index], nil })
	if !spliced || !next.HoldsDocumentTotals() {
		t.Fatalf("the splice declined (%q) or holds no totals", cause)
	}
	whole, err := renderingOf(t, change.next).layout.Since(sparseDocument(change.next))
	if err != nil {
		t.Fatalf("the whole render's since: %v", err)
	}
	if read := DocumentSince(sparse); read >= whole {
		t.Fatalf("the blocks the edit read need version %d and the whole document %d: the fixture's unread block raises nothing", read, whole)
	}
	if got, err := next.Since(sparseDocument(sparse)); err != nil || got != whole {
		t.Errorf("the carried totals' copy answers version %d, %v; the whole render answers %d", got, err, whole)
	}
}

// An agent edit's splice of a copy holding totals declines, as for a block that does not read,
// where it cannot keep those totals exact, so no version is written from a layout holding neither
// records nor totals of a document holding a block no edit read: a replaced block the edit could
// not measure whose bytes do not read alone (keptTotalsFromBytes), and a kept block the change made
// first that the change did not read (carryFirstTotals). AgentSplice reads every such block, or
// declines before either, so each row makes its condition by hand: the first clears the copy's
// measured-blocks flag, the second hands the splicer no moved block. A room's splice goes on and
// holds no totals. The edit renders whole after the decline, and that render answers the whole
// document's since; a layout holding neither records nor totals answers ErrStandIn for a document
// holding a block no edit read, never the since of the blocks it read.
func TestAnAgentSpliceThatCannotKeepItsTotalsDeclines(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Alpha paragraph opens.\n\n:::plan_task{#t1 owner=\"ops\" merges=\"true\"}\nShip it.\n:::\n\nCharlie paragraph closes.\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	r, _, ok := freshTotals(t, doc)
	if !ok {
		t.Fatal("the document measures no totals")
	}
	change := newBlockChanger(doc, "changed", "block 0 changed").replace(edited(doc.Children[0])).done()
	sparse := &Node{Type: "doc", Attrs: change.next.Attrs, Children: []*Node{change.next.Children[0]}}
	for index := 1; index < len(change.next.Children); index++ {
		sparse.Children = append(sparse.Children, StandIn(index, nodeSize(change.next.Children[index])))
	}
	read := func(index int) (*Node, error) { return sparse.Children[index], nil }
	t.Run("a replaced block neither measured nor reading alone", func(t *testing.T) {
		agent := r.layout.ForEdit()
		agent.measuredBlocks = false
		if _, _, _, spliced, cause, _ := agent.AgentSplice(r.markdown, r.offsets, change.runs, read); spliced || cause != causeBlockRefused {
			t.Errorf("the agent splice answers spliced %t, cause %q; want a decline for %q", spliced, cause, causeBlockRefused)
		}
		room := r.layout.ForEdit()
		room.measuredBlocks = false
		if _, _, next, spliced := room.Splice(r.markdown, r.offsets, change.runs, read); !spliced || next.HoldsDocumentTotals() {
			t.Errorf("the room's splice answers spliced %t, holding totals %t; want it spliced holding none", spliced, spliced && next.HoldsDocumentTotals())
		}
	})
	t.Run("a kept block made first that the change did not read", func(t *testing.T) {
		agent := &splicer{agent: true, partial: &partialRecords{}}
		agent.carryFirstTotals(1, 0, "")
		if agent.cause != causeBlockRefused {
			t.Errorf("the agent splice carries the block with cause %q; want a decline for %q", agent.cause, causeBlockRefused)
		}
		room := &splicer{partial: &partialRecords{}}
		room.carryFirstTotals(1, 0, "")
		if room.cause != "" || room.partial != nil {
			t.Errorf("the room's splice answers cause %q, holding totals %t; want it going on holding none", room.cause, room.partial != nil)
		}
	})
	want, err := renderingOf(t, change.next).layout.Since(sparseDocument(change.next))
	if err != nil {
		t.Fatalf("the measured whole render's since: %v", err)
	}
	_, _, whole, err := RenderWithLayout(change.next)
	if err != nil {
		t.Fatalf("render the new document whole: %v", err)
	}
	if whole.BlocksMeasured() || whole.HoldsDocumentTotals() {
		t.Fatal("the whole render holds records or totals: it compares nothing")
	}
	if got, err := whole.Since(sparseDocument(change.next)); err != nil || got != want {
		t.Errorf("the whole render's layout answers version %d, %v for the whole document; want %d", got, err, want)
	}
	if got, err := whole.Since(sparseDocument(sparse)); !errors.Is(err, ErrStandIn) {
		t.Errorf("a layout holding neither records nor totals answers version %d, %v for a document holding unread blocks; want ErrStandIn", got, err)
	}
}

// Totals counting the schema versions of another number of blocks than they count - as totals
// stored without those counts decode - are no rendering's: WithDocumentTotals answers the layout
// as it stands, so the edit measures its totals again rather than answer the since of the blocks it
// read.
func TestTotalsCountingNoBlockVersionsAreNoRenderings(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Alpha paragraph opens.\n\n:::plan_task{#t1 owner=\"ops\"}\nShip it.\n:::\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, totals, ok := freshTotals(t, doc)
	if !ok {
		t.Fatal("the document measures no totals")
	}
	_, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !layout.WithDocumentTotals(totals).HoldsDocumentTotals() {
		t.Fatalf("control: the layout takes no totals %+v of its own rendering", totals)
	}
	totals.Since = nil
	if layout.WithDocumentTotals(totals).HoldsDocumentTotals() {
		t.Errorf("the layout takes totals %+v, which count no block's schema version", totals)
	}
}

// The totals count the blocks holding each element this build reads but cannot create apart from
// every other such element, two that differ by name alone among them - two attributes of one
// typed block - ordered by kind, block, attribute and name, each once: through a measure of every
// block, and through an edit's splice deleting a block that holds one of the two, whose counts are
// then the ones a measure of the new document gives.
func TestTotalsCountEachUncreatableElementApart(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Alpha paragraph opens.\n\n:::plan_task{#t1 pull_request=\"https://example.com/pull/1\"}\nShip it.\n:::\n\n:::plan_task{#t2 workspace=\"pod\"}\nShip that.\n:::\n\n:::plan_task{#t3 pull_request=\"https://example.com/pull/3\"}\nShip more.\n:::\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	pullRequest := Element{Kind: AttributeElement, Block: "plan_task", Name: "pull_request"}
	workspace := Element{Kind: AttributeElement, Block: "plan_task", Name: "workspace"}
	r, totals, ok := freshTotals(t, doc)
	if !ok {
		t.Fatal("the document measures no totals")
	}
	if uncreatable := r.layout.schemaContext().manifest.uncreatable; !uncreatable[pullRequest] || !uncreatable[workspace] {
		t.Fatalf("this build creates %s or %s: the fixture counts nothing", pullRequest, workspace)
	}
	check := func(what string, totals DocumentTotals, want map[Element]int64) {
		t.Helper()
		counts := totals.UncreatableElements
		for at := 1; at < len(counts); at++ {
			if compareElementBlocks(counts[at-1], counts[at].Element) >= 0 {
				t.Errorf("%s: the counts %+v are not each once, ordered by kind, block, attribute and name", what, counts)
			}
		}
		for element, blocks := range want {
			got := int64(0)
			for _, count := range counts {
				if count.Element == element {
					got += count.Blocks
				}
			}
			if got != blocks {
				t.Errorf("%s: the counts %+v give %d blocks holding %s; want %d", what, counts, got, element, blocks)
			}
		}
	}
	check("a measure of every block", totals, map[Element]int64{pullRequest: 2, workspace: 1})
	change := newBlockChanger(doc, "deleted", "block 1 deleted").keep(1).remove().done()
	copy := r.layout.ForEdit()
	if err := copy.MeasureBlock(r.markdown, 1, doc.Children[1]); err != nil {
		t.Fatalf("measure the deleted block: %v", err)
	}
	_, _, next, spliced, cause, _ := copy.AgentSplice(r.markdown, r.offsets, change.runs, func(index int) (*Node, error) { return change.next.Children[index], nil })
	if !spliced || !next.HoldsDocumentTotals() {
		t.Fatalf("the splice declined (%q) or holds no totals", cause)
	}
	kept, _ := next.DocumentTotals()
	check("the splice deleting block 1", kept, map[Element]int64{pullRequest: 1, workspace: 1})
	if _, fresh, ok := freshTotals(t, change.next); !ok || !reflect.DeepEqual(kept.UncreatableElements, fresh.UncreatableElements) {
		t.Errorf("the splice keeps the counts %+v; a measure of the new document gives %+v (%t)", kept.UncreatableElements, fresh.UncreatableElements, ok)
	}
}
