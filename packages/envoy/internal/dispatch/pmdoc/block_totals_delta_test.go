package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
)

// unheldSpreads is doc with no list or list item holding a spread, as the browser's editor writes
// a list it has not been told the spacing of: such a block's bytes read back holding one, so its
// record is not the record of the block its bytes read as.
func unheldSpreads(doc *Node) *Node {
	out := cloneNode(doc)
	var clear func(*Node)
	clear = func(node *Node) {
		node.ClearListSpread()
		for _, child := range node.Children {
			clear(child)
		}
	}
	clear(out)
	return out
}

// freshTotals is the rendering of doc as an edit or a room holds it with the totals a measure of
// every block sums to (WithDocumentTotals), and false where doc does not render or its layout
// measures no totals.
func freshTotals(t *testing.T, doc *Node) (editCostRendering, DocumentTotals, bool) {
	t.Helper()
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		return editCostRendering{}, DocumentTotals{}, false
	}
	measured, err := layout.WithMeasuredTotals(markdown, func(index int) (*Node, error) { return doc.Children[index], nil })
	if err != nil {
		return editCostRendering{}, DocumentTotals{}, false
	}
	totals, held := measured.DocumentTotals()
	if !held {
		return editCostRendering{}, DocumentTotals{}, false
	}
	return editCostRendering{markdown: markdown, offsets: offsets, layout: layout.WithDocumentTotals(totals)}, totals, true
}

// Totals kept by delta through a run of edits equal what a measure of every block of the new
// rendering sums to after each edit, over every shape of the corpus, the same shapes with every
// list's spread unheld, and random runs of changed, inserted, deleted and moved blocks: an agent
// edit's splice, which measured each block it replaces or deletes when it read it (MeasureBlock),
// and a room's splice of a browser's commit, which measures each from its bytes and the flags its
// render recorded (keptTotalsFromBytes). The facts a block takes from its neighbours - the
// footnote labels, the list marker a list continues with, the first block - are the splice's to
// keep or to decline for: a splice that declines answers one of AgentSplice's decline causes
// (layout_splice.go), and the run goes on from a fresh measure, as the version a whole render
// writes does.
func TestTotalsKeptByDeltaEqualAFreshMeasure(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(7430, 2603))
	mint := countingMint("delta")
	const steps = 8
	var shapes []editCostShape
	for _, shape := range editCostCorpus(t) {
		shapes = append(shapes, shape, editCostShape{name: shape.name + " (spreads unheld)", tree: unheldSpreads(shape.tree)})
	}
	kept := map[bool]int{}
	declined, unheld := 0, 0
	for _, shape := range shapes {
		for _, agent := range []bool{true, false} {
			tree := shape.tree
			r, _, ok := freshTotals(t, tree)
			if !ok {
				continue
			}
			for step := range steps {
				changes := blockChangesOf(t, tree, mint)
				if len(changes) == 0 {
					break
				}
				change := changes[rng.IntN(len(changes))]
				name := fmt.Sprintf("%s: step %d: %s", shape.name, step, change.name)
				read := func(index int) (*Node, error) { return change.next.Children[index], nil }
				layout := r.layout
				if agent {
					layout = layout.ForEdit()
					for _, old := range change.deleted {
						if err := layout.MeasureBlock(r.markdown, old, tree.Children[old]); err != nil {
							t.Fatalf("%s: measure deleted block %d: %v", name, old, err)
						}
					}
					for index, from := range change.from {
						if from >= 0 && change.changed[index] {
							if err := layout.MeasureBlock(r.markdown, from, tree.Children[from]); err != nil {
								t.Fatalf("%s: measure replaced block %d: %v", name, from, err)
							}
						}
					}
				}
				var markdown string
				var offsets []BlockOffset
				var next *Layout
				var spliced bool
				var cause string
				if agent {
					markdown, offsets, next, spliced, cause, _ = layout.AgentSplice(r.markdown, r.offsets, change.runs, read)
				} else {
					markdown, offsets, next, spliced = layout.Splice(r.markdown, r.offsets, change.runs, read)
				}
				_, want, fresh := freshTotals(t, change.next)
				switch {
				case !spliced:
					if agent && cause == "" {
						t.Errorf("%s: the agent splice declined with no cause", name)
					}
					declined++
				case !fresh:
					// The new document does not measure (its blocks do not read as their own
					// bytes): neither path holds totals of it.
					if next.HoldsDocumentTotals() {
						t.Errorf("%s: the splice holds totals of a document whose blocks do not measure", name)
					}
				case !agent && !next.HoldsDocumentTotals() && !layout.measuredBlocks:
					// No block of the document reads as its own bytes alone: every agent edit of
					// it declines with a listed cause, so the room keeps no totals of it.
					if cause := layout.verbatimCause(); cause == "" {
						t.Errorf("%s: the room's splice keeps no totals of a document the agent splice continues", name)
					}
					declined++
				default:
					got, held := next.DocumentTotals()
					if !held || !reflect.DeepEqual(got, want) {
						t.Fatalf("%s (agent %t): the totals kept by delta are %+v (%t); a measure of every block of the new rendering sums to %+v", name, agent, got, held, want)
					}
					kept[agent]++
					if want.Spreading > 0 {
						unheld++
					}
				}
				tree = change.next
				if spliced && fresh && next.HoldsDocumentTotals() {
					r = editCostRendering{markdown: markdown, offsets: offsets, layout: next}
					continue
				}
				if r, _, ok = freshTotals(t, tree); !ok {
					break
				}
			}
		}
	}
	t.Logf("shapes %d, steps kept by delta: agent %d, room %d; declined %d; kept over a document holding an unheld spread %d", len(shapes), kept[true], kept[false], declined, unheld)
	if kept[true] == 0 || kept[false] == 0 || unheld == 0 {
		t.Fatalf("the runs kept totals by delta %d times on the agent path, %d on the room's, %d over an unheld spread: the test compares nothing", kept[true], kept[false], unheld)
	}
}

// An edit's copy holding totals decides the stored verdict wherever the measured layouts decide
// it, in a document whose untouched blocks hold spread readings - every list the browser's editor
// writes holds no spread - over every shape of the corpus with spreads unheld and every
// single-block change: an untouched block's readings stand before and after alike, so only the
// readings of the blocks the edit measured need an excuse, and those it excuses by the measured
// blocks' own readings before the change. Where it decides, every misread it excuses is one the
// measured verdict excuses.
func TestATotalsCopyDecidesTheStoredVerdictBesideUntouchedSpreadReadings(t *testing.T) {
	t.Parallel()
	mint := countingMint("beside")
	decided, beside := 0, 0
	for _, shape := range editCostCorpus(t) {
		tree := unheldSpreads(shape.tree)
		markdown, _, plain, err := RenderWithLayout(tree)
		if err != nil || !plain.measuredBlocks {
			continue
		}
		measured := renderingOf(t, tree)
		totals, _ := measured.layout.DocumentTotals()
		for _, change := range editCostChanges(t, tree, mint) {
			name := shape.name + " (spreads unheld): " + change.name
			r, copy := totalsCopy(t, name, tree, totals, change)
			read := func(index int) (*Node, error) { return change.next.Children[index], nil }
			_, _, copyNext, copyOK, _, _ := r.layout.AgentSplice(markdown, r.offsets, change.runs, read)
			_, _, measuredNext, measuredOK, _, _ := measured.layout.AgentSplice(measured.markdown, measured.offsets, change.runs, read)
			if !copyOK || !measuredOK {
				continue
			}
			wantVerdict, wantCause := measuredNext.StoredVerdictFromBlocks(measured.layout, sparseDocument(tree), sparseDocument(change.next))
			gotVerdict, gotCause := copyNext.StoredVerdictFromBlocks(copy, sparseDocument(tree), sparseDocument(change.next))
			if wantCause != "" {
				continue
			}
			if gotCause != "" {
				t.Errorf("%s: the copies' stored verdict takes the whole judgment for %q; the measured layouts' decides %+v", name, gotCause, wantVerdict)
				continue
			}
			for _, misread := range gotVerdict.Excused {
				if !slices.Contains(wantVerdict.Excused, misread) {
					t.Errorf("%s: the copies' stored verdict excuses %+v, which the measured layouts' does not", name, misread)
				}
			}
			decided++
			if totals.Spreading > 0 {
				beside++
			}
		}
	}
	t.Logf("stored verdicts the copies decided %d, of them beside a spread reading %d", decided, beside)
	if beside == 0 {
		t.Fatal("no change decided its stored verdict beside a spread reading: the test compares nothing")
	}
}
