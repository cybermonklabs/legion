package tools

import (
	"os"
	"path/filepath"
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

// TestEachPinFileIsAFileOfTheRepository: every path pinFiles names is a file of this repository,
// so a pin that moves to another file takes its entry along, and the summary never waits on a
// path no change can touch.
func TestEachPinFileIsAFileOfTheRepository(t *testing.T) {
	for _, p := range pinFiles {
		info, err := os.Stat(filepath.Join("..", "..", "..", "..", p))
		if err != nil {
			t.Errorf("pin file %s: %v", p, err)
		} else if !info.Mode().IsRegular() {
			t.Errorf("pin file %s is no regular file (%s)", p, info.Mode())
		}
	}
}
