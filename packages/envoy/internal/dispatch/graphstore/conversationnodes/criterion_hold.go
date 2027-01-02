package conversationnodes

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

type criterionWritesOpen struct{}

// OpenCriterionWrites is ctx with the criterion writes that this release holds open: a create of a
// criterion, and a create or a move that places a node under one. Only a test server opens them
// (core.TestHooks.OpensCriterionWrites). A server of the release before lists no node that stands
// under a criterion, so a later release opens these writes once no such server reads the store.
func OpenCriterionWrites(ctx context.Context) context.Context {
	return context.WithValue(ctx, criterionWritesOpen{}, true)
}

func refuseHeldCriterionWrite(ctx context.Context, kind string, parent nodeKey) error {
	if open, _ := ctx.Value(criterionWritesOpen{}).(bool); open {
		return nil
	}
	if kind != graphstore.KindCriterion && parent.kind != graphstore.KindCriterion {
		return nil
	}
	return refuse(apicode.NodeOperationInput,
		"this release of Dispatch writes no criterion and places no node under one; a later release opens these writes")
}
