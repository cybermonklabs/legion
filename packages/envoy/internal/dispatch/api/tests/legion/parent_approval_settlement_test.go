//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

func TestAnUngatedChildRepairsItsPublishedVerificationBasisAfterParentChanges(t *testing.T) {
	t.Parallel()
	f := testserver.NewParentApprovalFixture(t)
	handler, database := f.Rig.Handler, f.Rig.Database
	apitest.PublishGatedSteps(t, handler, f.Parent.Project, []string{})
	testserver.SetDefaultRepository(t, handler, f.Parent.Project, apitest.CiJobRepository)
	child := f.Child(t, f.ParentRequirementRef())
	verification := f.Verification(t, child.Key, apitest.CheckStatesBlock("read", apitest.CiCheckOrdinary, apitest.ParentApprovalReadCheck))
	apitest.WriteHead(t, database, apitest.CiJobRepository, 70, apitest.EachHeadH1, "open", child.Key)

	served, _ := testserver.NewSettlerServer(t, database)
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open settlement lease pool: %v", err)
	}
	leases, err := callers.For("parent approval settlement")
	if err != nil {
		t.Fatalf("reserve settlement lease: %v", err)
	}
	settler := delivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(served)), leases, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	ctx := poolguard.WithTransactionTracking(t.Context())
	published := func(wantVersion int, wantState, wantReason string) {
		t.Helper()
		var version int
		var state, reason string
		if err := database.Pool.QueryRow(ctx, `select check_version, state, reason from check_states
			where issue_key = $1 and head_sha = $2 and check_block_id = 'read'`,
			child.Key, apitest.EachHeadH1).Scan(&version, &state, &reason); err != nil {
			t.Fatalf("read published check of %s at %s: %v", child.Key, apitest.EachHeadH1, err)
		}
		if version != wantVersion || state != wantState || reason != wantReason {
			t.Fatalf("published check for %s at %s = v%d %s %q, want v%d %s %q",
				child.Key, apitest.EachHeadH1, version, state, reason, wantVersion, wantState, wantReason)
		}
	}
	repairOwed := func(wantReview, wantParent bool) {
		t.Helper()
		var review, parent bool
		if err := database.Pool.QueryRow(ctx, `select basis_owed is not null, parent_verification_owed is not null
			from check_state_serials where issue_key = $1`, child.Key).Scan(&review, &parent); err != nil {
			t.Fatalf("read the repair flag for %s: %v", child.Key, err)
		}
		if review != wantReview || parent != wantParent {
			t.Fatalf("review and parent repairs owed for %s = (%t, %t), want (%t, %t)", child.Key, review, parent, wantReview, wantParent)
		}
	}
	drainOlderBuildMarks := func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `delete from check_states_owed where issue_key = $1`, child.Key); err != nil {
			t.Fatalf("drain ordinary settlement marks: %v", err)
		}
	}

	delivery.CheckStatesSettlerPassForTest(settler, ctx)
	published(1, "no", "no_result")

	apitest.RequireTaken(t, "approve the ungated child's Verification", f.Approve(t, child.Key, apitest.ParentApprovalOwnerToken,
		map[string]any{"verification_version": 1}), http.StatusCreated)
	f.RequireReview(t, verification.Artifact.ID, 1)
	repairOwed(true, false)
	drainOlderBuildMarks()
	delivery.CheckStatesSettlerPassForTest(settler, ctx)
	published(1, "no", "no_result")
	repairOwed(false, false)

	testserver.EachHeadResult(t, handler, child.Key, "read", "tester", "pass", apitest.EachHeadH1)
	delivery.CheckStatesSettlerPassForTest(settler, ctx)
	published(1, "yes", "")

	draft := f.Verification(t, child.Key, apitest.CheckStatesBlock("read", apitest.CiCheckOrdinary, parentApprovalDraftCheck))
	if draft.Version.Number != 2 {
		t.Fatalf("draft version = %d, want 2", draft.Version.Number)
	}
	delivery.CheckStatesSettlerPassForTest(settler, ctx)
	published(1, "yes", "")

	other := apitest.AsOfIssue(t, handler, map[string]any{"project": f.Parent.Project, "title": "Own the reparented child"})
	apitest.RequireTaken(t, "move the child to a different parent", apitest.DispatchRequest(t, handler, http.MethodPatch,
		"/api/v1/issues/"+child.Key, map[string]any{"parent": other.Key}, "alice"), http.StatusOK)
	repairOwed(false, true)
	drainOlderBuildMarks()
	delivery.CheckStatesSettlerPassForTest(settler, ctx)
	published(2, "no", "no_result")
	repairOwed(false, false)
}
