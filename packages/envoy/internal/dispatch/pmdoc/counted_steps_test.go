package pmdoc

import "testing"

// stepScale is how many times each counted step's input holds the last one's units; a step's
// bound is linearSlack times that, as a counted leaf's is.
const stepScale = 16

// countedSteps is one of a test's counted leaves judged again at three sizes, each stepScale times
// the last, up to full units. At a leaf's own small sizes a search over the rest of the text from
// each opener can stay near the bound; across a step of these sizes it grows about stepScale²
// times, far past it.
type countedSteps struct {
	shape, operation string
	full             int
}

// countedStepRows holds each test's counted steps, which take the builder and reading of the
// test's counted leaf of the same shape and operation.
var countedStepRows = map[string][]countedSteps{
	"TestParseAndRenderAreLinearOnDelimiterAndOpenerHeavyText": {{shape: "a_b&", operation: "Render", full: (512 << 10) / len("a_b&")}},
}

// runCountedSteps judges each of the test's counted steps in turn and stops at the first that
// fails.
func runCountedSteps(t *testing.T, row string) {
	t.Helper()
	for _, steps := range countedStepRows[row] {
		t.Run(steps.shape+"/"+steps.operation+" steps", func(t *testing.T) {
			t.Parallel()
			var leaf countedShape
			for _, shape := range countedRows[row]() {
				if shape.shape == steps.shape && shape.operation == steps.operation {
					leaf = shape
				}
			}
			if leaf.prepare == nil {
				t.Fatalf("%s has no counted leaf %q with operation %q", row, steps.shape, steps.operation)
			}
			if err := countedBuildReady(t); err != nil {
				t.Fatal(err)
			}
			sizes := []int{steps.full / stepScale / stepScale, steps.full / stepScale, steps.full}
			previous := readCountedSample(t, row, leaf, sizes[0], nil, false)
			for _, size := range sizes[1:] {
				next := readCountedSample(t, row, leaf, size, nil, false)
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
		})
	}
}
