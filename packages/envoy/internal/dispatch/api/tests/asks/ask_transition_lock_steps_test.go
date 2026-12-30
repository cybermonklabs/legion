//go:build testhooks

package asks_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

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

func TestDocumentDeleteAndRestoreTakeTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		restore, closed bool
	}{
		{name: "delete withdraws the open ask"},
		{name: "restore opens the withdrawn ask", restore: true},
		{name: "restore rewrites the withdrawn ask on a closed issue", restore: true, closed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewStoreWriterRigWithDeleteFile(t, apitest.DocumentDeleteOn(t))
			writer := rig.DocumentDeleteOrRestore(row.name, row.restore, row.closed)
			apitest.RequireTheWrittenOrderAdmits(t, writer)
			testserver.RequireEachStepIsWaitedAtInTurn(t, t.Context(), rig, writer)
		})
	}
}
