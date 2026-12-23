package pmdoc

import "testing"

// stepScale is how many times each counted step's input holds the last one's units.
const stepScale = 16

// runCountedSteps judges a counted leaf again at three sizes, each stepScale times the last, up to
// leaf.stepsFull, by the verdict of its own two sizes (countedVerdict), and stops at the first step
// that fails. At a leaf's own small sizes a search over the rest of the text from each opener can
// stay near the bound; across a step of these sizes it grows about stepScale² times, far past it.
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
