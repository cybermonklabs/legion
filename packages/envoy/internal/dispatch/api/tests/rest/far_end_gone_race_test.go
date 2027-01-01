//go:build testhooks

package rest_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
)

// lock, so it reads the far end again once the gone has committed (refuseGoneFarEnds) and answers
func TestAFarEndTakenGoneWhileAWriteWaitsAnswersNotFound(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	requireNothingAt := func(kind, toKind, toID string) {
		t.Helper()
		if pointed := apitest.CountRows(t, rig.Database, `select count(*) from graph_tuples where kind = $1 and to_kind = $2 and to_id = $3`,
			kind, toKind, toID); pointed != 0 {
			t.Errorf("%d %s tuples point at the gone %s %s, want none", pointed, kind, toKind, toID)
		}
	}

	trigger := rig.Invoke(rig.Spec, "trade-off", "alice", nil)
	lenses, _ := rig.Counts(graphstore.KindLens, graphstore.TupleTriggeredBy)
	invoked := testserver.HoldGone(t, rig, "a lens triggered by "+trigger.Address, testserver.LensTarget(trigger), func() *httptest.ResponseRecorder {
		return rig.Post("/lenses", map[string]any{"on": rig.Spec, "kind": "botec", "triggered_by": trigger.Address}, "alice")
	})
	apitest.RequireRefusedNaming(t, "a lens triggered by "+trigger.Address+" as it is taken gone", invoked, http.StatusNotFound, "NOT_FOUND", trigger.Address)
	requireNothingAt(graphstore.TupleTriggeredBy, graphstore.KindLens, trigger.ID)
	if after, _ := rig.Counts(graphstore.KindLens, graphstore.TupleTriggeredBy); after != lenses {
		t.Errorf("the store holds %d lenses after the refused invocation, and held %d before", after, lenses)
	}

	earlier := rig.Invoke(rig.Spec, "trade-off", "alice", nil)
	later := rig.Invoke(rig.Spec, "botec", "alice", nil)
	pointed := testserver.HoldGone(t, rig, "a triggered_by at "+earlier.Address, testserver.LensTarget(earlier), func() *httptest.ResponseRecorder {
		return rig.Post(apitest.NodePath(later.Address, "pointers"), map[string]any{
			"kind": graphstore.TupleTriggeredBy, "action": issuekit.PointerAppendForTest, "to": earlier.Address,
		}, "alice")
	})
	apitest.RequireRefusedNaming(t, "a triggered_by at "+earlier.Address+" as it is taken gone", pointed, http.StatusNotFound, "NOT_FOUND", earlier.Address)
	requireNothingAt(graphstore.TupleTriggeredBy, graphstore.KindLens, earlier.ID)

	written := rig.Post("/constraints", map[string]any{"standard": "Every read answers in a second", "reference": "the service's own target"}, "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("write the constraint: status=%d body=%s", written.Code, written.Body.String())
	}
	constraint := apitest.DecodeBody[issues.ConstraintReadForTest](t, written)
	target := *issues.NewStateTargetForTest(graphkit.StateTargetFieldsForTest{Kind: graphstore.KindConstraint, Address: constraint.Address, End: *graphkit.NewStoredEndForTest(core.StoredEndFieldsForTest{Kind: graphstore.KindConstraint, Id: constraint.ID})})
	constrained := testserver.HoldGone(t, rig, "a constrained_by at "+constraint.Address, target, func() *httptest.ResponseRecorder {
		return rig.Post(apitest.NodePath(rig.Requirement, "pointers"), map[string]any{
			"kind": graphstore.TupleConstrainedBy, "action": issuekit.PointerAppendForTest, "to": constraint.Address,
		}, "alice")
	})
	apitest.RequireRefusedNaming(t, "a constrained_by at "+constraint.Address+" as it is taken gone", constrained, http.StatusNotFound, "NOT_FOUND", constraint.Address)
	requireNothingAt(graphstore.TupleConstrainedBy, graphstore.KindConstraint, constraint.ID)
}
