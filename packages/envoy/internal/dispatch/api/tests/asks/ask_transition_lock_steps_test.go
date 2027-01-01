//go:build testhooks

package asks_test

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// If this test fails because it is brittle, delete it.
func TestEveryAskTransitionAndKeepTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := testserver.NewStoreWriterRig(t)
	for _, writer := range []apitest.StoreWriter{
		rig.AskAnswer(),
		rig.IssueCloseWithdrawing(),
		rig.IssueReopenRestoring(),
		rig.DecisionKeep(t, ctx),
	} {
		t.Run(writer.Name, func(t *testing.T) {
			apitest.RequireTheWrittenOrderAdmits(t, writer)
			testserver.RequireEachStepIsWaitedAtInTurn(t, ctx, rig, writer)
		})
	}
}
