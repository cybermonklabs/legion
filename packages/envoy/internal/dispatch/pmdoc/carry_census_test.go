package pmdoc

import (
	"errors"
	"reflect"
	"testing"
)

// A carry census of an unmeasured layout (WithCarryCensus) answers every carry read as the
// measured layout of the same rendering does, over every shape of the corpus: the ask nodes, the
// typed facts, the marked checks, and the carry stream under each mask - or, for the stream, the
// whole carry where the carry's drops would change a plain block the census holds no unit of
// (causeCensusPlainBlock). It reads no block that holds no typed block.
func TestACarryCensusAnswersAsTheMeasuredLayout(t *testing.T) {
	t.Parallel()
	shapes, typed, streams, whole := 0, 0, 0, 0
	for _, shape := range editCostCorpus(t) {
		measured := renderingOf(t, shape.tree)
		_, _, plain, err := RenderWithLayout(shape.tree)
		if err != nil {
			t.Fatalf("%s: render: %v", shape.name, err)
		}
		if plain.carryWholeCause != "" || !plain.measuredBlocks {
			continue
		}
		var read []int
		census, err := plain.WithCarryCensus(measured.markdown, measured.offsets, func(index int) (*Node, error) {
			read = append(read, index)
			return shape.tree.Children[index], nil
		})
		if err != nil {
			t.Fatalf("%s: census: %v", shape.name, err)
		}
		shapes++
		for _, index := range read {
			if !holdsTypedBlock(shape.tree.Children[index]) {
				t.Errorf("%s: the census read block %d, which holds no typed block", shape.name, index)
			}
		}
		typed += len(read)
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
			var censusWhole *CarryWholeError
			if errors.As(gotErr, &censusWhole) && censusWhole.Cause == causeCensusPlainBlock {
				whole++
				continue
			}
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
	t.Logf("shapes %d, typed blocks read %d, streams compared %d, whole carries %d", shapes, typed, streams, whole)
	if shapes == 0 || typed == 0 || streams == 0 {
		t.Fatalf("the corpus gave %d shapes, %d typed blocks and %d streams: the test compares nothing", shapes, typed, streams)
	}
}

// holdsTypedBlock reports whether node is or holds a typed block.
func holdsTypedBlock(node *Node) bool {
	held := false
	Walk(node, func(n *Node) bool {
		held = held || IsTypedBlock(n.Type)
		return !held
	})
	return held
}

// answeredAll is every id of nodes, answered.
func answeredAll(nodes map[string]*Node) map[string]bool {
	answered := make(map[string]bool, len(nodes))
	for id := range nodes {
		answered[id] = true
	}
	return answered
}
