package pmdoc

import "testing"

const stepScale = 16

func runCountedSteps(t *testing.T, row string, leaf countedShape) {
	t.Helper()
	t.Parallel()
	if leaf.fixedSize {
		t.Fatalf("%s: a fixed-size leaf has no growth to judge in steps", leaf.name)
	}
	if err := countedBuildReady(t); err != nil {
		t.Fatal(err)
	}
	none := countedNone(t, leaf)
	previous := readCountedLeafSample(t, row, leaf, leaf.stepsFull/stepScale/stepScale, none)
	for _, size := range []int{leaf.stepsFull / stepScale, leaf.stepsFull} {
		next := readCountedLeafSample(t, row, leaf, size, none)
		failures, readings := countedVerdict(leaf.countedLeaf, [2]countedSample{previous, next})
		t.Log(readings)
		for _, failure := range failures {
			t.Error(failure)
		}
		if len(failures) != 0 {
			return
		}
		previous = next
	}
}
