package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func reconcileBlockIndexPass(t *testing.T, deps Deps) docs.BlockIndexTick {
	t.Helper()
	tick, err := deps.Docs.(*docs.Service).ReconcileBlockIndex(context.Background(), docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("one pass of the block-index reconciliation: %v", err)
	}
	return tick
}
