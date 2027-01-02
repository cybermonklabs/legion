//go:build testhooks

package checks_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
)

// TestApprovingABranchCheckOfAnInputThatDoesNotMergeLeavesThePlanAndItsAttempts selects a plan where b
// needs and attests a, a does not merge separately, and only b merges. A's attempt runs. A person
// approves Verification version 1, whose check c names a's branch, and then version 2, which changes
// only check d. After each approval the selected plan, its task slots and the attempts are as before:
// a's attempt still runs, and no task has a new attempt.
func TestApprovingABranchCheckOfAnInputThatDoesNotMergeLeavesThePlanAndItsAttempts(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t,
		map[string]any{"id": "a", "role": "implementer", "merges": false},
		map[string]any{"id": "b", "role": "joiner", "needs": []string{"a"}, "attests": []string{"a"}, "merges": true},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"b"}},
	)
	team := uuid.NewString()
	running := rig.Take(t, "a", team)
	rig.Confirm(t, running, team, rig.Worker(t, "session-a"))
	read := func() legionkit.IssueWorkflowSnapshotForTest {
		t.Helper()
		return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected workflow",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	before := read()
	if before.Plan == nil || before.Plan.ID == "" || len(before.Plan.Tasks) != 3 || len(before.Attempts) != 1 ||
		apitest.TaskSlotIn(t, *before.TaskWorkflow, "a").Attempt != running || apitest.TaskSlotIn(t, *before.TaskWorkflow, "b").Attempt != "" {
		t.Fatalf("premise: want the selected plan with a running and b unstarted: plan %+v, slots %+v, attempts %+v", before.Plan, before.Tasks, before.Attempts)
	}
	branch := "legion/" + rig.Issue.Key + ".a"
	verification := func(d string) string {
		return ":::check{#c surface=\"cli\" run=\"go test ./...\" branches=\"" + branch + "\"}\nA passes at its own branch.\n:::\n\n" +
			":::check{#d surface=\"cli\" run=\"go test ./...\"}\n" + d + "\n:::\n"
	}
	closeRig := testserver.CloseRig{RouteTour: rig.RouteTour, Project: core.LegionProjectOfForTest(rig.Issue.Key), Issue: rig.Issue.Key, Daemon: rig.Daemon}
	artifact := closeRig.Verification(t, verification("The first words of d."))
	for _, step := range []struct {
		version int
		d       string
	}{{version: 1}, {version: 2, d: "Changed words of d."}} {
		if step.d != "" {
			uploaded := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue.Key, "verification.md", verification(step.d))
			if uploaded.Artifact.ID != artifact || uploaded.Version.Number != step.version {
				t.Fatalf("the verification upload is %s version %d, want %s version %d", uploaded.Artifact.ID, uploaded.Version.Number, artifact, step.version)
			}
		}
		apitest.ApproveVersion(t, rig.Handler, artifact, "alice", step.version)
		after := read()
		if !reflect.DeepEqual(after.Plan, before.Plan) || !reflect.DeepEqual(after.Tasks, before.Tasks) || !reflect.DeepEqual(after.Attempts, before.Attempts) {
			t.Fatalf("the approval of Verification version %d changed the selected workflow: plan %+v, slots %+v, attempts %+v; before: plan %+v, slots %+v, attempts %+v",
				step.version, after.Plan, after.Tasks, after.Attempts, before.Plan, before.Tasks, before.Attempts)
		}
	}
}
