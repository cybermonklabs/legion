//go:build testhooks

package legion_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// TestAMergedThroughDeliveryIsHeldWhileItsDefaultBranchRowIsMissing holds a merged-through input
// while no record names its repository's default branch. The merge window has no row for the
// repository and repository_default_branches has none, so the joiner's merge into main is not a
// proven protected delivery: the input is not delivered, no production duty is offered, and the
// verified close is refused for the missing delivery. With a repository_default_branches row that
// names main and the same GitHub facts, the input is delivered at the joiner's merge, and the
// close waits for the production check of that merge instead.
func TestAMergedThroughDeliveryIsHeldWhileItsDefaultBranchRowIsMissing(t *testing.T) {
	const joiner = apitest.SettlementPull + 100
	const projectRole = "tester"
	intermediate, joined := strings.Repeat("c", 40), strings.Repeat("d", 40)
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	rig.HoldSettlementRepository(t)
	apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "register the plan with production verification",
		f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
			"source": "default", "generation": 1, "production_check_role": projectRole,
			"tasks": []map[string]any{{"id": "input", "role": "implementer", "merges": true}},
		}), http.StatusOK))
	if _, err := f.Database.Pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull); err != nil {
		t.Fatal(err)
	}
	implementer := f.Worker(t, "session-merged-through-input")
	input := f.Take(t, "input", f.Team)
	f.ReportFor(t, input, f.Confirm(t, input, f.Team, implementer), implementer, report.Facts{
		Summary: "Work published", Body: "{}", Commit: apitest.TaskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})

	// GitHub's facts: the input lands on main at the head of the joiner it merged through, and the
	// joiner merges into main at its own merge commit. Then the merge window forgets the
	// repository, so only a repository_default_branches row could name its default branch.
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", intermediate)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, joiner, intermediate, "", "main", joined)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	if _, err := f.Database.Pool.Exec(t.Context(), `delete from merge_window_repositories where repo = $1`, apitest.SettlementRepo); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, f.Database, "forget the default branch read at repository setup",
		`delete from repository_default_branches where repo = $1`, apitest.SettlementRepo)
	// The Verification configures work after the merge, so a production duty that is not offered
	// while the default branch is unknown is the store's answer, not the Verification's.
	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", ownCheckAfterMerge)

	stored := func() *workflowstore.TaskWorkflow {
		t.Helper()
		workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
		if err != nil {
			t.Fatalf("read the input's delivery evidence: %v", err)
		}
		if workflow.Pull(apitest.SettlementRepo, apitest.SettlementPull) == nil {
			t.Fatal("the workflow did not read the input pull request")
		}
		return workflow
	}
	offered := func() []workflowstore.TaskSlot {
		var slots []workflowstore.TaskSlot
		for _, slot := range f.Workflow(t).Tasks {
			if slot.Role == projectRole && slot.Serves != nil {
				slots = append(slots, slot)
			}
		}
		return slots
	}
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}

	held := stored()
	if got := held.DeliveryMerge(held.Pull(apitest.SettlementRepo, apitest.SettlementPull)); got != "" {
		t.Fatalf("with no default branch row the input's delivery merge = %q, want none", got)
	}
	if row := apitest.TaskAttemptIn(t, *held, input); row.Delivered {
		t.Fatalf("with no default branch row the merged-through input counts as delivered: %+v", row)
	}
	if slots := offered(); len(slots) != 0 {
		t.Fatalf("with no default branch row the input yielded production duties %+v", slots)
	}
	testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseDeliveryMissing, "input")
	if state := close.CloseState(t, close.Daemon); state.State != "open" || close.Events(t, "issue.closed") != 0 {
		t.Fatalf("an unproven delivery let the issue close: %+v", state)
	}

	if _, err := f.Database.Pool.Exec(t.Context(), `
		insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now())`, apitest.SettlementRepo); err != nil {
		t.Fatal(err)
	}
	delivered := stored()
	if got := delivered.DeliveryMerge(delivered.Pull(apitest.SettlementRepo, apitest.SettlementPull)); got != joined {
		t.Fatalf("with the default branch row the input's delivery merge = %q, want the joiner's merge %q", got, joined)
	}
	source := apitest.TaskAttemptIn(t, *delivered, input)
	if !source.Delivered {
		t.Fatalf("with the default branch row the merged-through input is not delivered: %+v", source)
	}
	production := workflowstore.GeneratedProductionTaskKey(delivered.Plan.Generation, source.TaskKey)
	testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, production)
	if state := close.CloseState(t, close.Daemon); state.State != "open" || close.Events(t, "issue.closed") != 0 {
		t.Fatalf("a delivery with no production check let the issue close: %+v", state)
	}
}
