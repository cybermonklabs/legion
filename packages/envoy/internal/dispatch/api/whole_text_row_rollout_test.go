package api

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func reconcileBlockIndexPass(t *testing.T, deps Deps) docs.BlockIndexTick {
	t.Helper()
	service, ok := documentServiceOf(deps.Docs)
	if !ok {
		t.Fatalf("document service is %T, want *docs.Service", deps.Docs)
	}
	tick, err := service.ReconcileBlockIndex(context.Background(), docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("one pass of the block-index reconciliation: %v", err)
	}
	return tick
}
