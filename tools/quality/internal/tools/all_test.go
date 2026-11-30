package tools

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/census"
)

// TestAllIsEveryCensusToolInItsOrder: All finds each adapter by its own name, in the order of
// census.ToolNames, and panics on a census tool with no adapter.
func TestAllIsEveryCensusToolInItsOrder(t *testing.T) {
	var names []string
	for _, tool := range All() {
		names = append(names, tool.Name())
	}
	if !slices.Equal(names, census.ToolNames) {
		t.Fatalf("All() = %v, want %v", names, census.ToolNames)
	}
}
