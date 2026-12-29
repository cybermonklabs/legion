package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestAMergedThroughDeliveryIsHeldWhileItsDefaultBranchRowIsMissing holds a merged-through input
// while no record names its repository's default branch. The merge window has no row for the
// repository and repository_default_branches has none, so the joiner's merge into main is not a
// proven protected delivery: the input is not delivered, no production duty is offered, and the
// verified close is refused for the missing delivery. With a repository_default_branches row that
// names main and the same GitHub facts, the input is delivered at the joiner's merge, and the
// close waits for the production check of that merge instead.
func TestAMergedThroughDeliveryIsHeldWhileItsDefaultBranchRowIsMissing(t *testing.T) {
	const joiner = settlementPull + 100
	const projectRole = "tester"
	intermediate, joined := strings.Repeat("c", 40), strings.Repeat("d", 40)
	rig := newTaskWorkflowRig(t)
	f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
	rig.holdSettlementRepository(t)
	decodeBody[model.PlanRecord](t, wantStatus(t, "register the plan with production verification",
		f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon, map[string]any{
			"source": "default", "generation": 1, "production_check_role": projectRole,
			"tasks": []map[string]any{{"id": "input", "role": "implementer", "merges": true}},
		}), http.StatusOK))
	if _, err := f.database.Pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, settlementRepo, strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}
	writeHead(t, f.database, settlementRepo, settlementPull, taskWorkflowHead, "open", f.issue.Key)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	if _, err := f.database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2`, settlementRepo, settlementPull); err != nil {
		t.Fatal(err)
	}
	implementer := f.worker(t, "session-merged-through-input")
	input := f.take(t, "input", f.team)
	f.reportFor(t, input, f.confirm(t, input, f.team, implementer), implementer, report.Facts{
		Summary: "Work published", Body: "{}", Commit: taskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull},
	})

	// GitHub's facts: the input lands on main at the head of the joiner it merged through, and the
	// joiner merges into main at its own merge commit. Then the merge window forgets the
	// repository, so only a repository_default_branches row could name its default branch.
	writeKnownMergeOnBase(t, f.database, settlementRepo, settlementPull, taskWorkflowHead, f.issue.Key, "main", intermediate)
	writeKnownMergeOnBase(t, f.database, settlementRepo, joiner, intermediate, "", "main", joined)
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
	if _, err := f.database.Pool.Exec(t.Context(), `delete from merge_window_repositories where repo = $1`, settlementRepo); err != nil {
		t.Fatal(err)
	}
	seedExec(t, f.database, "forget the default branch read at repository setup",
		`delete from repository_default_branches where repo = $1`, settlementRepo)

	stored := func() *workflowstore.TaskWorkflow {
		t.Helper()
		workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), f.database.Pool, f.issue.Key)
		if err != nil {
			t.Fatalf("read the input's delivery evidence: %v", err)
		}
		if workflow.Pull(settlementRepo, settlementPull) == nil {
			t.Fatal("the workflow did not read the input pull request")
		}
		return workflow
	}
	offered := func() []workflowstore.TaskSlot {
		var slots []workflowstore.TaskSlot
		for _, slot := range f.workflow(t).Tasks {
			if slot.Role == projectRole && slot.Serves != nil {
				slots = append(slots, slot)
			}
		}
		return slots
	}
	close := verifiedCloseRig{routeTour: f.routeTour, project: legionProjectOf(f.issue.Key), issue: f.issue.Key, daemon: f.daemon}

	held := stored()
	if got := held.DeliveryMerge(held.Pull(settlementRepo, settlementPull)); got != "" {
		t.Fatalf("with no default branch row the input's delivery merge = %q, want none", got)
	}
	if row := taskAttemptIn(t, *held, input); row.Delivered {
		t.Fatalf("with no default branch row the merged-through input counts as delivered: %+v", row)
	}
	if slots := offered(); len(slots) != 0 {
		t.Fatalf("with no default branch row the input yielded production duties %+v", slots)
	}
	wantCloseRefused(t, close.close(t, close.daemon, uuid.NewString(), close.revision(t)), apicode.CloseDeliveryMissing, "input")
	if state := close.closeState(t, close.daemon); state.State != "open" || close.events(t, "issue.closed") != 0 {
		t.Fatalf("an unproven delivery let the issue close: %+v", state)
	}

	if _, err := f.database.Pool.Exec(t.Context(), `
		insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now())`, settlementRepo); err != nil {
		t.Fatal(err)
	}
	delivered := stored()
	if got := delivered.DeliveryMerge(delivered.Pull(settlementRepo, settlementPull)); got != joined {
		t.Fatalf("with the default branch row the input's delivery merge = %q, want the joiner's merge %q", got, joined)
	}
	source := taskAttemptIn(t, *delivered, input)
	if !source.Delivered {
		t.Fatalf("with the default branch row the merged-through input is not delivered: %+v", source)
	}
	production := workflowstore.GeneratedProductionTaskKey(delivered.Plan.Generation, source.TaskKey)
	wantCloseRefused(t, close.close(t, close.daemon, uuid.NewString(), close.revision(t)), apicode.CloseCheckPending, production)
	if state := close.closeState(t, close.daemon); state.State != "open" || close.events(t, "issue.closed") != 0 {
		t.Fatalf("a delivery with no production check let the issue close: %+v", state)
	}
}
