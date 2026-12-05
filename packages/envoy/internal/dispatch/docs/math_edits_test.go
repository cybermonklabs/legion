package docs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestApplyOperationReplacesDisplayMathAsLiteralSource(t *testing.T) {
	// Not parallel: the fixture temporarily enables staged creation in pmdoc's process-wide policy.
	restore := pmdoc.CreateStagedForTest()
	tree, err := parseInput("Before.\n\n$$\nx_1 + \\text{CORE-1}\n$$\n\nAfter.\n")
	restore()
	if err != nil {
		t.Fatal(err)
	}
	const replacement = `\frac{a_b}{c*d} + \$5`
	next, err := applyAlone(tree, model.EditOp{Op: "replace", Find: `\text{CORE-1}`, With: replacement})
	if err != nil {
		t.Fatal(err)
	}
	formula := next.Children[1]
	if formula.Type != "math_block" || pmdoc.TextContent(formula) != "x_1 + "+replacement {
		t.Fatalf("replace changed formula source: %#v", formula)
	}
	back, err := pmdoc.ReadBack(next)
	if err != nil || !back.Equal(next) {
		t.Fatalf("formula edit did not read back: %v", err)
	}
}
