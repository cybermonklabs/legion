//go:build testhooks

package graph_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
)

// issue's owner lock, so it reads the lens again once the gone has committed (refuseGoneParents)
func TestAFindingOrARiskWrittenWhileItsLensIsTakenGoneIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	ctx := context.Background()
	requireNothingUnder := func(lens issues.LensInvokedForTest) {
		t.Helper()
		if node, found, err := graphstore.ReadNode[graphstore.LensAttributes](ctx, rig.Database.Pool, graphstore.KindLens, lens.ID); err != nil || !found || node.State != graphstore.StateGone {
			t.Fatalf("after the gone committed %s reads %+v (found %t, %v), want it gone", lens.Address, node, found, err)
		}
		if under := apitest.CountRows(t, rig.Database, `select count(*) from graph_tuples where kind = $1 and to_kind = $2 and to_id = $3`,
			graphstore.TuplePartOf, graphstore.KindLens, lens.ID); under != 0 {
			t.Fatalf("%d nodes stand under the gone lens %s by a part_of tuple, want none", under, lens.Address)
		}
	}

	lens := rig.Invoke(rig.Spec, "trade-off", "alice", nil)
	finding := testserver.HoldGone(t, rig, "the finding added to "+lens.Address, testserver.LensTarget(lens), func() *httptest.ResponseRecorder {
		return rig.Post(apitest.NodePath(lens.Address, "findings"), map[string]any{"text": "A finding written as its lens is taken out."}, "alice")
	})
	apitest.RequireGoneRefused(t, "the finding added to "+lens.Address+" as it is taken gone", finding, lens.Address)
	requireNothingUnder(lens)

	premortem := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	risk := testserver.HoldGone(t, rig, "the risk written under "+premortem.Address, testserver.LensTarget(premortem), func() *httptest.ResponseRecorder {
		return rig.Post("/risks", map[string]any{
			"lens": premortem.Address, "heading": "A risk written as its lens is taken out",
			"early_warning": "The lens reads gone", "prevention": "The write reads its lens again",
		}, "alice")
	})
	apitest.RequireGoneRefused(t, "the risk written under "+premortem.Address+" as it is taken gone", risk, premortem.Address)
	requireNothingUnder(premortem)
}
