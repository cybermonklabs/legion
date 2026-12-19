package outbox

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

// A judgment the outbox asks of Deps.WriterJudge reads the API server's pool, never the outbox's,
// so it still reads while a sibling batch of the same scan holds the scan's one poolguard mark
// (lease.go's scan, lanes). The stub reads nothing and answers poolguard's own refusal, which every
// guarded statement of a pool (store.Pool.guard) meets on a context whose mark another holds.
func TestAJudgmentWhileASiblingBatchHoldsTheScansMarkStillReadsAPool(t *testing.T) {
	t.Parallel()
	held := poolguard.WithTransactionTracking(context.Background())
	release := poolguard.Hold(held)
	defer release()
	deps := Deps{WriterJudge: func(ctx context.Context, _ model.Actor, _, _ *string) func(model.Route) (bool, error) {
		return func(model.Route) (bool, error) {
			if err := poolguard.Check(ctx); err != nil {
				return false, err
			}
			return true, nil
		}
	}}
	reach := newCopyReach(held, deps, model.Event{ID: 1, Type: "comment.created"}, true)
	if reached, err := reach.reaches(model.Route{Kind: "role", ID: "legion-test-test-1-reviewer"}, "the owner's route"); !reached || err != nil {
		t.Fatalf("the judgment under a sibling batch's held mark answered %t, %v; want true, nil", reached, err)
	}
}
