package specresults

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture/notes"
)

// TestTheSetBoundFitsTheChecksCache: notes.MaxSetSize is the bytes of the checks cache, which
// keeps no entry larger than itself, so the judged files of a set within the bound are kept and
// read once for each commit (notes.MaxSetSize's doc).
func TestTheSetBoundFitsTheChecksCache(t *testing.T) {
	t.Parallel()
	if notes.MaxSetSize != specChecksCacheBytes {
		t.Fatalf("notes.MaxSetSize is %d and the checks cache holds %d bytes: change the two together", notes.MaxSetSize, specChecksCacheBytes)
	}
}
