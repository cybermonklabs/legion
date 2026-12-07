package pmdoc

import "testing"

// A rebuild reads a stored version's formulas as math nodes only when its renderer_version is at
// or above 100, the first renderer version of a build that creates the math nodes; a version stamped
// above this build's RendererVersion and below 100, which a newer build that creates no math
// writes, reads as the base reads it (LINUX-2768, plan v56, "A rebuild"; Verification v14, c-read
// step 5, whose negative control is a stamp of 5).
func TestAStoredRenderingStampedBelowTheMathRendererVersionReadsItsDollarsAsText(t *testing.T) {
	const markdown = "Head wrote $x$ here.\n\n$$\n\\sum_{i=1}^{n} a_i\n$$\n"
	formulas := func(stamp int) int {
		t.Helper()
		tree, err := ParseStoredRendering(markdown, &stamp)
		if err != nil {
			t.Fatalf("renderer_version %d: %v", stamp, err)
		}
		count := 0
		Walk(tree, func(node *Node) bool {
			if node.Type == "math_inline" || node.Type == "math_block" {
				count++
			}
			return true
		})
		return count
	}
	for _, stamp := range []int{RendererVersion + 1, RendererVersion + 2, 99} {
		if count := formulas(stamp); count != 0 {
			t.Errorf("renderer_version %d reads %d formulas, want the base's text", stamp, count)
		}
	}
	if count := formulas(100); count != 2 {
		t.Errorf("renderer_version 100 reads %d formulas, want both", count)
	}
}
