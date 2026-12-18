package tools

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/census"
)

// TestAllIsEveryCensusToolInItsOrder: All returns one adapter for each name of census.ToolNames,
// in that order.
func TestAllIsEveryCensusToolInItsOrder(t *testing.T) {
	var names []string
	for _, tool := range All() {
		names = append(names, tool.Name())
	}
	if !slices.Equal(names, census.ToolNames) {
		t.Fatalf("All() = %v, want %v", names, census.ToolNames)
	}
}

// TestBiomeIsNoWholeTreeTool: Biome reads only the changed files, so it needs no base worktree and
// runs even when the job's start is unknown.
func TestBiomeIsNoWholeTreeTool(t *testing.T) {
	if WholeTree(census.Biome) {
		t.Fatal("WholeTree(biome) = true, want false")
	}
	if !WholeTree(census.Knip) {
		t.Fatal("WholeTree(knip) = false, want true: the check reads the list it tests")
	}
}
