package pmdoc

import (
	"reflect"
	"testing"
	"unsafe"
)

// The carry census a render records (renderer.blocks) holds the carry units MeasureBlocks
// measures of the same rendering, block by block, over every shape of the corpus, and every carry
// read answers from it what it answers from the measured layout: the ask nodes, the typed facts,
// the marked checks, and the carry stream under each mask. A splice keeps it: the census of the
// layout a splice answers is the census a render of the new document records, over every
// single-block change the splice takes.
func TestACarryCensusAnswersAsTheMeasuredLayout(t *testing.T) {
	t.Parallel()
	shapes, units, streams, spliced := 0, 0, 0, 0
	mint := countingMint("census")
	for _, shape := range editCostCorpus(t) {
		measured := renderingOf(t, shape.tree)
		markdown, offsets, census, err := RenderWithLayout(shape.tree)
		if err != nil {
			t.Fatalf("%s: render: %v", shape.name, err)
		}
		if census.census == nil {
			// A layout whose records the render measured itself (an empty document) holds them.
			continue
		}
		shapes++
		records := measured.layout.measuredRecords()
		if records == nil {
			t.Fatalf("%s: the measured layout holds no records", shape.name)
		}
		units += len(*census.census)
		if !reflect.DeepEqual(*census.census, records.carryUnits) && (len(*census.census) > 0 || len(records.carryUnits) > 0) {
			t.Errorf("%s: the render's census differs from the units MeasureBlocks measures", shape.name)
		}
		for _, change := range editCostChanges(t, shape.tree, mint) {
			_, _, next, ok, _, _ := census.AgentSplice(markdown, offsets, change.runs, func(index int) (*Node, error) { return change.next.Children[index], nil })
			if !ok {
				continue
			}
			_, _, fresh, err := RenderWithLayout(change.next)
			if err != nil || fresh.census == nil {
				continue
			}
			spliced++
			if next.census == nil || !reflect.DeepEqual(*next.census, *fresh.census) && (len(*next.census) > 0 || len(*fresh.census) > 0) {
				t.Errorf("%s: %s: the splice's census differs from a render's of the new document", shape.name, change.name)
			}
		}
		gotNodes, gotOK := census.CarryAskNodes()
		wantNodes, wantOK := measured.layout.CarryAskNodes()
		if gotOK != wantOK || !reflect.DeepEqual(gotNodes, wantNodes) {
			t.Errorf("%s: the census's ask nodes %v (%t); the measured layout's %v (%t)", shape.name, gotNodes, gotOK, wantNodes, wantOK)
		}
		gotFacts, _ := census.TypedFactsTree()
		wantFacts, _ := measured.layout.TypedFactsTree()
		if !reflect.DeepEqual(gotFacts, wantFacts) {
			t.Errorf("%s: the census's typed facts differ from the measured layout's", shape.name)
		}
		gotMarked, _ := census.MarkedCheckBlocks()
		wantMarked, _ := measured.layout.MarkedCheckBlocks()
		if len(gotMarked) != len(wantMarked) || len(gotMarked) > 0 && !reflect.DeepEqual(gotMarked, wantMarked) {
			t.Errorf("%s: the census's marked checks %v; the measured layout's %v", shape.name, gotMarked, wantMarked)
		}
		for _, mask := range []CarryMask{0, CarryReading, CarryAttributes, CarryAnswer, CarryReading | CarryAttributes | CarryAnswer} {
			opts := CarryOptions{Mask: mask, ApproverAnswered: answeredAll(wantNodes), Answered: answeredAll(wantNodes)}
			got, gotErr := census.CarryStream(measured.markdown, measured.offsets, opts)
			want, wantErr := measured.layout.CarryStream(measured.markdown, measured.offsets, opts)
			if (gotErr == nil) != (wantErr == nil) {
				t.Errorf("%s, mask %d: the census's stream answers %v; the measured layout's %v", shape.name, mask, gotErr, wantErr)
				continue
			}
			if gotErr == nil && !got.Equal(want) {
				t.Errorf("%s, mask %d: the census's stream differs from the measured layout's", shape.name, mask)
			}
			streams++
		}
	}
	t.Logf("shapes %d, units recorded %d, streams compared %d, splices keeping the census %d", shapes, units, streams, spliced)
	if shapes == 0 || units == 0 || streams == 0 || spliced == 0 {
		t.Fatalf("the corpus gave %d shapes, %d units, %d streams and %d splices: the test compares nothing", shapes, units, streams, spliced)
	}
}

// A splice that moves no block index and renders no block holding a carry unit hands the new
// layout the old layout's census itself, as it hands it the old measured records
// (sharedBlockRecords), rather than a copy of every unit; a splice that moves an index files the
// units again under their new indexes. Either census is the one a render of the new document
// records.
func TestASpliceSharesTheCensusWhileNoBlockIndexMoves(t *testing.T) {
	t.Parallel()
	tree := parsedTree(t, "First paragraph.\n\n:::ask{#q1}\nWhich day?\n\n- Monday: Start.\n- Friday: Wait.\n:::\n\nLast paragraph.\n")
	markdown, offsets, layout, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	if layout.census == nil || len(*layout.census) != 1 {
		t.Fatalf("the render's census is %v, want the ask's unit alone", layout.census)
	}
	replaced := parsedTree(t, "Last paragraph, changed.\n").Children[0]
	inserted := parsedTree(t, "Inserted paragraph.\n").Children[0]
	for _, row := range []struct {
		name   string
		blocks []*Node
		runs   []BlockRun
		shares bool
	}{
		{"the last paragraph changed", []*Node{tree.Children[0], tree.Children[1], replaced}, []BlockRun{{Edit: BlockKept, Blocks: 2}, {Edit: BlockChanged, Blocks: 1}}, true},
		{"a paragraph inserted first", []*Node{inserted, tree.Children[0], tree.Children[1], tree.Children[2]}, []BlockRun{{Edit: BlockInserted, Blocks: 1}, {Edit: BlockKept, Blocks: 3}}, false},
	} {
		next := document(row.blocks...)
		_, _, spliced, ok, cause, _ := layout.AgentSplice(markdown, offsets, row.runs, func(index int) (*Node, error) { return next.Children[index], nil })
		if !ok {
			t.Fatalf("%s: the splice declined (%s)", row.name, cause)
		}
		_, _, fresh, err := RenderWithLayout(next)
		if err != nil {
			t.Fatalf("%s: render: %v", row.name, err)
		}
		if spliced.census == nil || !reflect.DeepEqual(*spliced.census, *fresh.census) {
			t.Errorf("%s: the splice's census differs from a render's of the new document", row.name)
			continue
		}
		if shares := unsafe.SliceData(*spliced.census) == unsafe.SliceData(*layout.census); shares != row.shares {
			t.Errorf("%s: the splice's census shares the old layout's: %t, want %t", row.name, shares, row.shares)
		}
	}
}

// answeredAll is every id of nodes, answered.
func answeredAll(nodes map[string]*Node) map[string]bool {
	answered := make(map[string]bool, len(nodes))
	for id := range nodes {
		answered[id] = true
	}
	return answered
}
