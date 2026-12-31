//go:build testhooks

package rest_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestImplicitProducerKeepsItsOwnMergeWithAnExplicitNonmergingReview(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	rig.HoldSettlementRepository(t)
	rig.ServeTaskPullIdentity(apitest.SettlementRepo, apitest.SettlementPull+1)
	rig.SetPlan(t,
		map[string]any{"id": "producer", "role": "implementer", "agent": "producer-author"},
		map[string]any{"id": "producer-review", "role": "reviewer", "agent": "producer-reader", "merges": false, "attests": []string{"producer"}},
		map[string]any{"id": "sibling", "role": "implementer", "agent": "sibling-author", "merges": true},
		map[string]any{"id": "sibling-review", "role": "reviewer", "agent": "sibling-reader", "merges": false, "attests": []string{"sibling"}},
	)
	pulls := []struct {
		task   string
		number int
		head   string
	}{
		{"producer", apitest.SettlementPull, apitest.TaskWorkflowHead},
		{"sibling", apitest.SettlementPull + 1, apitest.LifecycleNextHead},
	}
	attempts := make(map[string]string, len(pulls))
	for _, pull := range pulls {
		apitest.WriteHead(t, f.Database, apitest.SettlementRepo, pull.number, pull.head, "open", f.Issue.Key)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, pull.number)
		if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
			where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, pull.number, f.Issue.Key); err != nil {
			t.Fatal(err)
		}
		author := f.Worker(t, "session-author-"+pull.task)
		attempt := f.Take(t, pull.task, f.Team)
		f.ReportFor(t, attempt, f.Confirm(t, attempt, f.Team, author), author, report.Facts{
			Summary: "Produced the change", Commit: pull.head, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: pull.number},
		})
		attempts[pull.task] = attempt
	}
	gate := delivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
	assertProducer := func(number int, attempt string) {
		t.Helper()
		w, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		if producer := w.MergeProducer(apitest.SettlementRepo, number); producer == nil || producer.ID != attempt {
			t.Fatalf("pull %d has producer %+v, want attempt %s", number, producer, attempt)
		}
	}
	for _, pull := range pulls {
		assertProducer(pull.number, attempts[pull.task])
		review := pull.task + "-review"
		before, err := gate.ResultsAt(t.Context(), f.Issue.Key, pull.head, apitest.SettlementRepo, "", pull.number)
		if err != nil || !slices.Contains(before.Failing, "task_check:"+review) {
			t.Fatalf("%s lacked its independent review, but its actual gate gave %+v, %v", pull.task, before, err)
		}
		reader := f.Worker(t, "session-reader-"+pull.task)
		attempt := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), review))
		binding := uuid.NewString()
		confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "bind the review to its own pull and revision",
			f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
				"team_run": f.Team, "session": reader.Token, "binding_id": binding,
				"repository": apitest.SettlementRepo, "pull_request": pull.number, "revision": pull.head,
				"readiness_revision": f.LaunchRevision(t, attempt),
			}), http.StatusOK))
		if confirmation.ReportWriteRoute != report.DurableWriteRoute {
			t.Fatalf("%s's confirmation has report route %q, want %q", review, confirmation.ReportWriteRoute, report.DurableWriteRoute)
		}
		placement := confirmation.Placement
		if placement == nil || placement.Repository != apitest.SettlementRepo || placement.PullRequest != pull.number || placement.Revision != pull.head {
			t.Fatalf("%s got another pull's review placement: %+v", review, placement)
		}
		f.ReportFor(t, attempt, binding, reader, report.Facts{Summary: "Read the exact pull head", Commit: pull.head, Verdict: "pass", Body: "{}"})
		after, err := gate.ResultsAt(t.Context(), f.Issue.Key, pull.head, apitest.SettlementRepo, "", pull.number)
		if err != nil || !after.Read || !after.AcceptancePassed || len(after.Failing) != 0 {
			t.Fatalf("%s's approved pull #%d no longer passes with its own producer: %+v, %v", pull.task, pull.number, after, err)
		}
	}
	for _, pull := range pulls {
		assertProducer(pull.number, attempts[pull.task])
		state, err := gate.ResultsAt(t.Context(), f.Issue.Key, pull.head, apitest.SettlementRepo, "", pull.number)
		if err != nil || !state.Read || !state.AcceptancePassed || len(state.Failing) != 0 {
			t.Fatalf("approval of the other pull changed %s's delivery: %+v, %v", pull.task, state, err)
		}
	}
}

func TestCustomPlanWithoutReviewStillNeedsAnIndependentPassToMerge(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	f := testserver.NewTaskSettlementFixture(t)
	const planText = ":::plan_task{#work role=\"implementer\"}\nImplement the change.\n:::\n"
	doc := apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md", planText)
	apitest.WantStatus(t, "select the architect's plan", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc, "version": 1,
		"tasks": []map[string]any{{"id": "work", "role": "implementer"}},
	}), http.StatusOK)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	apitest.SeedExec(t, f.Database, "attribute the exact pull to the issue", `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)

	author := f.Worker(t, "session-author")
	attempt := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "work"))
	f.ReportFor(t, attempt, f.ConfirmAt(t, attempt, author, apitest.TaskWorkflowHead), author, report.Facts{
		Summary: "Implemented the change", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})

	gate := delivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
	result, err := gate.ResultsAt(t.Context(), f.Issue.Key, apitest.TaskWorkflowHead, apitest.SettlementRepo, "", apitest.SettlementPull)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read the selected plan",
		f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if snapshot.Plan == nil || snapshot.Plan.Source != "owner" || len(snapshot.Plan.Tasks) != 1 || snapshot.Plan.Tasks[0].ID != "work" {
		t.Fatalf("the selected plan is %+v, want the architect's one implementation task", snapshot.Plan)
	}
	for _, slot := range snapshot.Tasks {
		if slot.Role == "reviewer" {
			t.Fatalf("Dispatch created an unplanned review task: %+v", slot)
		}
	}
	if !result.Read || !slices.Equal(result.Failing, []string{"independent_pass:work"}) {
		t.Fatalf("the merge gate read %+v, want only the missing independent pass for work", result)
	}
}
