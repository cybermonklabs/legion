package pmdoc

import "testing"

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
	shapes, changes, spliced, verdicts := 0, 0, 0, 0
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
			if got, want := copy.WriteReadsBackFromBlocks(shape.tree, change.next, change.runs), measured.layout.WriteReadsBackFromBlocks(shape.tree, change.next, change.runs); got != want {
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
			if !gotHeld || gotTotals != wantTotals {
				t.Errorf("%s: the splice's copy holds totals %+v (%t); the measured new layout's are %+v", name, gotTotals, gotHeld, wantTotals)
			}
			gotVerdict, gotCause := copyNext.StoredVerdictFromBlocks(copy, shape.tree, change.next)
			wantVerdict, wantCause := measuredNext.StoredVerdictFromBlocks(measured.layout, shape.tree, change.next)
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
	t.Logf("shapes %d, changes %d, spliced %d, stored verdicts decided from the totals %d", shapes, changes, spliced, verdicts)
	if spliced == 0 || verdicts == 0 {
		t.Fatalf("the corpus gave %d spliced changes and %d stored verdicts the totals decide: the test compares nothing", spliced, verdicts)
	}
}

// fourOf is Layout.Measure's four answers as one comparable value.
func fourOf(weight, nodes, padding int, size DocumentSize) [4]any {
	return [4]any{weight, nodes, padding, size}
}
