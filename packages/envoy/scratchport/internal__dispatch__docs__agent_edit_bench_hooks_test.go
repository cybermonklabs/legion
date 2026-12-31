//go:build !race

// The head's calls BenchmarkAgentEdit's render arm and owed-deferred row make: the cold edit's own
// load render (Service.ColdLoadRenderingForTest), and an edit that leaves an owed block index to
// the reconciliation, which the base's edit never does. job.sh lists this file in copySkipped, so
// the base tree compiles without it. Its !race tag is agent_edit_bench_test.go's, whose hooks it
// installs.

package docs

import (
	"context"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func init() {
	coldLoadRendering = func(ctx context.Context, service *Service, artifactID string, fork *crdt.Doc) (string, error) {
		return service.ColdLoadRenderingForTest(ctx, artifactID, fork)
	}
	leaveIndexOwed = leaveIndexOwedPastTheWriteBound
}

// leaveIndexOwedPastTheWriteBound marks artifactID's block index owed, as a document marked for
// re-indexing owes it, and lowers the write's block bound below the document's blocks, as
// TestAnOwedIndexAboveTheWriteBoundIsReconciled does, so the edit that follows records the owed
// index and leaves it to the reconciliation.
func leaveIndexOwedPastTheWriteBound(tb testing.TB, service *Service, artifactID string) (restore func()) {
	tb.Helper()
	if err := oweDocumentIndex(context.Background(), service.store.Pool, artifactID, refs.BlockIndexMarkingRule); err != nil {
		tb.Fatalf("mark the block index of %s owed: %v", artifactID, err)
	}
	bound := service.blockIndexBound
	service.blockIndexBound = 1
	return func() { service.blockIndexBound = bound }
}
