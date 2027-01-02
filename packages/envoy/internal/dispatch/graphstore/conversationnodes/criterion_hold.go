package conversationnodes

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type criterionWritesOpen struct{}

// OpenCriterionWrites is ctx with the criterion writes open on every issue: a create or a restore
// of a criterion, and a create or a move that places a node under one. Only a test server opens
// them so (core.TestHooks.OpensCriterionWrites); every other server opens them where
// IssueTakesCriteria does.
func OpenCriterionWrites(ctx context.Context) context.Context {
	return context.WithValue(ctx, criterionWritesOpen{}, true)
}

// IssueTakesCriteria reports whether the issue takes a criterion write: a create or a restore of a
// criterion, and a create or a move that places a node under one. An issue with no parent issue
// takes them; a child issue is a view of its parent and takes none. ctx may open the writes on
// every issue (OpenCriterionWrites). A write asks it in its own transaction, which holds the
// issue's lock; the conversation read asks it to answer may_write_criteria.
func IssueTakesCriteria(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	if open, _ := ctx.Value(criterionWritesOpen{}).(bool); open {
		return true, nil
	}
	var top bool
	err := q.QueryRow(ctx, `select parent_key is null from issues where key = $1`, issue).Scan(&top)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether issue %s has a parent issue: %w", issue, err)
	}
	return top, nil
}

func (b *batch) refuseHeldCriterionWrite(ctx context.Context, kind string, parent nodeKey) error {
	if kind != graphstore.KindCriterion && parent.kind != graphstore.KindCriterion {
		return nil
	}
	takes, err := IssueTakesCriteria(ctx, b.tx, b.issue)
	if err != nil || takes {
		return err
	}
	return refuse(apicode.NodeNeedsSource,
		"issue %s is a child issue, a view of its parent, and takes no criterion and no node under one: write the criterion on the issue with no parent", b.issue)
}
