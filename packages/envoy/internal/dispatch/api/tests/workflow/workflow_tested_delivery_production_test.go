//go:build testhooks

package workflow_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const testedDeliveryAfterMergeCheck = ":::check{#k1 when=\"after_merge\"}\nThe merged change answers in production.\n:::\n"

func TestAttestedProtectedDeliveriesDoNotOfferAutomaticTesters(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t)
	f.ServeTaskPullIdentity(apitest.SettlementRepo, apitest.SettlementPull+1)
	apitest.WantStatus(t, "register works with explicit testers and reviewers", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
		"source": "default", "generation": 1,
		"tasks": []map[string]any{
			{"id": "tested", "role": "implementer", "agent": "implement-tested", "merges": true},
			{"id": "test-tested", "role": "tester", "agent": "test-tested", "attests": []string{"tested"}},
			{"id": "reviewed", "role": "implementer", "agent": "implement-reviewed", "merges": true},
			{"id": "review-reviewed", "role": "reviewer", "agent": "review-reviewed", "attests": []string{"reviewed"}},
		},
	}), http.StatusOK)
	apitest.SeedExec(t, f.Database, "record the default branch", storetest.WindowSeed(`insert into merge_window_repositories
		(repo, followed_branch, followed_commit, required_checks, read_at) values ($1, 'main', $2, '{}', now())`),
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
		worker := f.Worker(t, "session-"+d.check)
		binding := launch(check, worker, d.number, d.head)
		// A tester's pass stands on the check states settled at the head it tested.
		settle("at the head " + d.check + " checks")
		f.ReportFor(t, check, binding, worker, report.Facts{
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
	for _, delivery := range []merge{tested, reviewed} {
		deliver(delivery)
		for _, slot := range f.Workflow(t).Tasks {
			if strings.HasPrefix(slot.Key, "generated/production/") {
				t.Fatalf("the delivery of %s exposed an automatic tester: %+v", delivery.task, slot)
			}
		}
	}
}
