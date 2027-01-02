package conversationnodes

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

type criterionWritesOpen struct{}

// OpenCriterionWrites is ctx with the criterion writes open on every issue: a create of a
// criterion, and a create or a move that places a node under one. Only a test server opens them
// so (core.TestHooks.OpensCriterionWrites); a server of this release opens them on an issue only
// where issueTakesCriteria does, which no issue does yet.
func OpenCriterionWrites(ctx context.Context) context.Context {
	return context.WithValue(ctx, criterionWritesOpen{}, true)
}

func issueTakesCriteria(context.Context, pgx.Tx, string) (bool, error) {
	return false, nil
}

func (b *batch) refuseHeldCriterionWrite(ctx context.Context, kind string, parent nodeKey) error {
	if kind != graphstore.KindCriterion && parent.kind != graphstore.KindCriterion {
		return nil
	}
	if open, _ := ctx.Value(criterionWritesOpen{}).(bool); open {
		return nil
	}
	takes, err := issueTakesCriteria(ctx, b.tx, b.issue)
	if err != nil || takes {
		return err
	}
	return refuse(apicode.NodeOperationInput,
		"issue %s takes no criterion write yet: no criterion is written and no node is placed under one", b.issue)
}
