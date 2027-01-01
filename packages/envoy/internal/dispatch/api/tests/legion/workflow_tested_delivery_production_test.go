//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

const testedDeliveryAfterMergeCheck = ":::check{#k1 when=\"after_merge\"}\nThe merged change answers in production.\n:::\n"

// TestTheProductionCheckOfATestedMergeGoesToItsTester merges a task that its own tester attested
// and a task that only a reviewer checked. The production check of the tested merge names the
// tester's agent, and the tester's own session confirms it and reports its pass at the merge. The
// production check of the reviewer-only merge names no agent, so it goes to a fresh tester. The
// Verification lists an after_merge check with no pass, so each production check has a check to
// run.
func TestTheProductionCheckOfATestedMergeGoesToItsTester(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t)
	f.ServeTaskPullIdentity(apitest.SettlementRepo, apitest.SettlementPull+1)
	apitest.WantStatus(t, "register the plan with production verification", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
		"source": "default", "generation": 1, "production_check_role": "tester",
		"tasks": []map[string]any{
			{"id": "tested", "role": "implementer", "agent": "implement-tested", "merges": true},
			{"id": "test-tested", "role": "tester", "agent": "test-tested", "attests": []string{"tested"}},
			{"id": "reviewed", "role": "implementer", "agent": "implement-reviewed", "merges": true},
			{"id": "review-reviewed", "role": "reviewer", "agent": "review-reviewed", "attests": []string{"reviewed"}},
		},
	}), http.StatusOK)
	apitest.SeedExec(t, f.Database, "record the default branch", `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`,
		apitest.SettlementRepo, strings.Repeat("b", 40))
	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", testedDeliveryAfterMergeCheck)
	settle := func(stage string) {
		t.Helper()
		for round := 1; ; round++ {
			more, err := delivery.CheckStatesSettlerSettleRoundForTest(f.Settler, t.Context(), f.Issue.Key)
			if err != nil {
				t.Fatalf("settle the check states %s, round %d: %v", stage, round, err)
			}
			if !more {
				return
			}
			if round == 5 {
				t.Fatalf("the check states %s still owed work after five rounds", stage)
			}
		}
	}

	type merge struct {
		task, check, head, landed string
		number                    int
	}
	tested := merge{"tested", "test-tested", apitest.TaskWorkflowHead, strings.Repeat("a", 40), apitest.SettlementPull}
	reviewed := merge{"reviewed", "review-reviewed", apitest.LifecycleNextHead, strings.Repeat("c", 40), apitest.SettlementPull + 1}
	implementer := f.Worker(t, "session-implementer")
	launch := func(attempt string, worker testserver.TourCaller, number int, revision string) string {
		t.Helper()
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm "+attempt+" at "+revision, f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": worker.Token, "binding_id": binding, "repository": apitest.SettlementRepo,
			"pull_request": number, "revision": revision, "readiness_revision": f.LaunchRevision(t, attempt),
		}), http.StatusOK)
		return binding
	}
	checkers := map[string]testserver.TourCaller{}
	deliver := func(d merge) {
		t.Helper()
		apitest.WriteHead(t, f.Database, apitest.SettlementRepo, d.number, d.head, "open", f.Issue.Key)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, d.number)
		apitest.SeedExec(t, f.Database, "complete the pull request's attribution", `update pull_request_heads
			set attribution_complete = true where repo = $1 and number = $2`, apitest.SettlementRepo, d.number)
		work := f.Take(t, d.task, f.Team)
		f.ReportFor(t, work, f.Confirm(t, work, f.Team, implementer), implementer, report.Facts{
			Summary: "Work published", Body: "{}", Commit: d.head,
			PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: d.number},
		})
		check := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), d.check))
		checkers[d.task] = f.Worker(t, "session-"+d.check)
		binding := launch(check, checkers[d.task], d.number, d.head)
		// A tester's pass stands on the check states settled at the head it tested.
		settle("at the head " + d.check + " checks")
		f.ReportFor(t, check, binding, checkers[d.task], report.Facts{
			Summary: "Checked the pull request", Body: "{}", Commit: d.head, Verdict: "pass",
		})
		state := f.Workflow(t)
		if row := apitest.TaskAttemptIn(t, state, check); !row.PassStands || !slices.Contains(row.Independent, apitest.TaskSlotIn(t, state, d.task).Key) {
			t.Fatalf("%s did not attest %s independently: %+v", d.check, d.task, row)
		}
		apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, d.number, d.head, f.Issue.Key, "main", d.landed)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, d.number)
		if row := apitest.TaskAttemptIn(t, f.Workflow(t), work); !row.Delivered {
			t.Fatalf("the protected merge of %s did not deliver it: %+v", d.task, row)
		}
	}
	// production takes the production check of d's merge at that merge, as the executing daemon does
	// at its next read, and returns the attempt as the daemon reads it: the daemon starts the worker
	// that the attempt's definition names.
	production := func(d merge) workflowstore.TaskAttempt {
		t.Helper()
		key := workflowstore.GeneratedProductionTaskKey(1, apitest.TaskSlotIn(t, f.Workflow(t), d.task).Key)
		var slot *workflowstore.TaskSlot
		for _, candidate := range f.Workflow(t).Tasks {
			if candidate.Key == key {
				slot = &candidate
			}
		}
		if slot == nil || !slot.Ready {
			t.Fatalf("the protected merge of %s offered no ready production check %s: %+v", d.task, key, slot)
		}
		attempt := testserver.TakeGeneratedRolesTask(t, f, *slot)
		read := apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "the daemon reads the workflow",
			f.Call(t, http.MethodGet, "/workflow", f.Daemon, nil), http.StatusOK))
		return apitest.TaskAttemptIn(t, read, attempt)
	}

	deliver(tested)
	check := production(tested)
	if check.Definition.Agent != "test-tested" {
		t.Fatalf("the production check of the tested merge names agent %q, want the tester's agent test-tested: %+v", check.Definition.Agent, check.Definition)
	}
	tester := checkers[tested.task]
	binding := launch(check.ID, tester, tested.number, tested.landed)
	f.ReportFor(t, check.ID, binding, tester, report.Facts{Summary: "Checked the protected merge", Body: "{}", Commit: tested.landed, Verdict: "pass"})
	row := apitest.TaskAttemptIn(t, f.Workflow(t), check.ID)
	if launched := row.LatestLaunch(); !row.PassStands || launched == nil || launched.Session != tester.Token || launched.Agent != "test-tested" ||
		launched.Placement == nil || launched.Placement.Revision != tested.landed {
		t.Fatalf("the tester's session did not check its tested merge: %+v, launch %+v", row, launched)
	}

	deliver(reviewed)
	fresh := production(reviewed)
	if fresh.Definition.Agent != "" {
		t.Fatalf("the production check of the reviewer-only merge names agent %q, want none so that a fresh tester takes it", fresh.Definition.Agent)
	}
}
