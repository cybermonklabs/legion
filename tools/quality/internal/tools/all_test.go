package tools

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/tools/quality/internal/census"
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
