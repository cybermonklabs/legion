package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// reconcileBlockIndexPass runs one pass of the block-index reconciliation - the tick the server
// runs every docs.BlockIndexReconcileInterval, here called straight so the test waits for
// nothing - and answers what it did.
func reconcileBlockIndexPass(t *testing.T, deps Deps) docs.BlockIndexTick {
	t.Helper()
	tick, err := deps.Docs.(*docs.Service).ReconcileBlockIndex(context.Background(), docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("one pass of the block-index reconciliation: %v", err)
	}
	return tick
}
