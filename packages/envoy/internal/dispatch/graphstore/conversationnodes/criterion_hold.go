package conversationnodes

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type criterionWritesOpen struct{}

// OpenCriterionWrites is ctx with the criterion writes open on every issue: a create of a
// criterion, and a create or a move that places a node under one. Only a test server opens them
// so (core.TestHooks.OpensCriterionWrites); a server of this release opens them on an issue only
// where IssueTakesCriteria does, which no issue does yet.
func OpenCriterionWrites(ctx context.Context) context.Context {
	return context.WithValue(ctx, criterionWritesOpen{}, true)
}

// IssueTakesCriteria reports whether the issue takes a criterion write: a create of a criterion,
// and a create or a move that places a node under one. No issue does yet, unless ctx opens the
// writes on every issue (OpenCriterionWrites). A write asks it in its own transaction, which holds
// the issue's lock; the conversation read asks it to answer may_write_criteria.
func IssueTakesCriteria(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	if open, _ := ctx.Value(criterionWritesOpen{}).(bool); open {
		return true, nil
	}
	return false, nil
}

func (b *batch) refuseHeldCriterionWrite(ctx context.Context, kind string, parent nodeKey) error {
	if kind != graphstore.KindCriterion && parent.kind != graphstore.KindCriterion {
		return nil
	}
	takes, err := IssueTakesCriteria(ctx, b.tx, b.issue)
	if err != nil || takes {
		return err
	}
	return refuse(apicode.NodeOperationInput,
		"issue %s takes no criterion write yet: no criterion is written and no node is placed under one", b.issue)
}
