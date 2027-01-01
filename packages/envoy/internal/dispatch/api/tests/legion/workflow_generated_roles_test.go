//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestGeneratedMergerTakeUsesRecordedIssueRepositoryWithoutPull(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	work := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-no-pull-implementer")
	receipt := f.ReportFor(t, work, f.ConfirmRevision(t, work, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "Work ready", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	if receipt.PullRequest != nil {
		t.Fatalf("the implementation unexpectedly named a pull: %+v", receipt.PullRequest)
	}
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-no-pull-reviewer")
	f.ReportReview(t, review, f.ConfirmRevision(t, review, reviewer, apitest.TaskWorkflowHead), reviewer, "pass")
	slots := generatedRoleSlots(f.Workflow(t), "work", "review")
	index := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" })
	if index < 0 || !slots[index].Ready || slots[index].Attempt != "" {
		t.Fatalf("passing review of work with no pull did not produce an unheld ready merger: %+v", slots)
	}
	merger := slots[index]
	team, run := testserver.ActiveTaskTeam(t, f.RouteTour)
	if core.LegionProjectOfForTest(team.Issue.Key) == core.LegionProjectOfForTest(f.Issue.Key) {
		t.Fatal("the outside reader needs its own project")
	}
	readRepository := func(caller testserver.TourCaller, want string) {
		t.Helper()
		response := apitest.WantStatus(t, "read the merger by original slot key",
			f.Call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK)
		view := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, response)
		index := slices.IndexFunc(view.Tasks, func(slot report.TaskSlot) bool { return slot.Key == merger.Key })
		if index < 0 || view.Tasks[index].TakeRepository != want {
			t.Fatalf("generated merger without a pull: slot %+v, want Take repository %q", view.Tasks, want)
		}
	}
	readRepository(team.Daemon, apitest.SettlementRepo)
	readRepository(testserver.TourPerson("alice"), "")
	body := apitest.OutsideTaskTakeBody(team.Issue.Key, run, merger.ReadinessRevision, apitest.SettlementRepo, "merger")
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the generated merger using the recorded issue repository",
		f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(merger.Key)+"/take", team.Daemon, body), http.StatusOK))
	if grant.Attempt == "" {
		t.Fatal("the outside team did not get the original generated merger attempt")
	}
	readRepository(team.Daemon, apitest.SettlementRepo)
}

func TestGeneratedMergerAndRetroUseOrdinaryTaskCustody(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	doc := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", ":::plan_task{#work}\nImplement the change.\n:::\n\n:::plan_task{#review}\nReview the change.\n:::\n")
	planID := uuid.NewString()
	selectPlan := func(version int) model.PlanRecord {
		t.Helper()
		return apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the architect's plan",
			f.Call(t, http.MethodPut, "/plans/"+planID, f.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": version,
				"tasks": []map[string]any{
					{"id": "work", "role": "implementer", "merges": true},
					{"id": "review", "role": "reviewer", "attests": []string{"work"}},
				},
			}), http.StatusOK))
	}
	selected := selectPlan(1)
	if selected.ID != planID || len(selected.Tasks) != 2 || selected.Tasks[0].ID != "work" || selected.Tasks[1].ID != "review" {
		t.Fatalf("selected plan = %+v, want the architect's work and review", selected)
	}
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)

	work := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "work"))
	implementer := f.Worker(t, "session-generated-implementer")
	f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer,
		report.Facts{Summary: "The change is ready", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	for _, slot := range generatedRoleSlots(f.Workflow(t), "work", "review") {
		if slot.Ready {
			t.Fatalf("generated task %s became ready before independent review", slot.Key)
		}
	}
	review := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "review"))
	reviewer := f.Worker(t, "session-generated-reviewer")
	f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead), reviewer, "pass")
	standing := f.Workflow(t)
	if pass := apitest.TaskAttemptIn(t, standing, review); !pass.PassStands || !slices.Contains(pass.Independent, apitest.TaskSlotIn(t, standing, "work").Key) {
		t.Fatalf("the independent review did not qualify: %+v", pass)
	}

	ready := generatedRoleSlots(standing, "work", "review")
	if len(ready) != 2 || !ready[0].Ready || !ready[1].Ready || ready[0].Key == ready[1].Key {
		t.Fatalf("standing review yielded generated slots %+v, want distinct ready merger and retro", ready)
	}
	firstOccurrence := generatedRoleOccurrence(t, f, apitest.TaskSlotIn(t, standing, "work").Key, ready)
	byRole := make(map[string]workflowstore.TaskAttempt)
	var retroWorker testserver.TourCaller
	var retroBinding string
	for _, slot := range ready {
		attempt := testserver.TakeGeneratedRolesTask(t, f, slot)
		worker := f.Worker(t, "session-generated-"+uuid.NewString())
		binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
		stored := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
		if stored.TaskKey != slot.Key || len(stored.Launches) != 1 || stored.Launches[0].Session != worker.Token {
			t.Fatalf("ordinary confirmation did not bind the generated task %s: %+v", slot.Key, stored)
		}
		byRole[stored.Definition.Role] = stored
		if stored.Definition.Role == "retro" {
			retroWorker, retroBinding = worker, binding
		}
	}
	merger, retro := byRole["merger"], byRole["retro"]
	if merger.ID == "" || retro.ID == "" {
		t.Fatalf("confirmed roles = %v, want merger and retro", byRole)
	}
	selectPlan(1)
	apitest.EditToVersion(t, f.Handler, doc.ID, 2, map[string]any{
		"op": "replace", "find": "Implement the change.", "with": "Implement the same change.",
	})
	if revised := selectPlan(2); revised.ID != selected.ID || revised.Version == nil || *revised.Version != 2 {
		t.Fatalf("the plan edit did not select version 2 of %s: %+v", selected.ID, revised)
	}
	launches := "/runs/" + merger.ID + "/launches/"
	apitest.WantStatus(t, "retire the merger's exited launch", f.Call(t, http.MethodDelete, launches+"1", f.Daemon, nil), http.StatusOK)
	retry := map[string]any{
		"team_run": f.Team, "session": merger.Launches[0].Session, "binding_id": uuid.NewString(),
		"readiness_revision": f.LaunchRevision(t, merger.ID),
	}
	apitest.WantStatus(t, "refuse the merger retry from another team",
		f.Call(t, http.MethodPut, launches+"2", f.Daemon, apitest.WithFields(retry, map[string]any{"team_run": uuid.NewString()})), http.StatusConflict)
	apitest.WantStatus(t, "confirm the merger's next launch", f.Call(t, http.MethodPut, launches+"2", f.Daemon, retry), http.StatusOK)

	if _, err := f.Database.Pool.Exec(t.Context(), `update issues set closed_at = clock_timestamp() where key = $1`, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
	if f.Workflow(t).Open {
		t.Fatal("the fixture did not observe the issue closure")
	}
	f.ReportFor(t, retro.ID, retroBinding, retroWorker, report.Facts{Summary: "Reviewed the workflow after close"})

	after := f.Workflow(t)
	slots := generatedRoleSlots(after, "work", "review")
	if len(slots) != 2 {
		t.Fatalf("replay, edit and retry left %d generated slots, want the original pair: %+v", len(slots), slots)
	}
	if current := generatedRoleOccurrence(t, f, apitest.TaskSlotIn(t, after, "work").Key, slots); current != firstOccurrence {
		t.Fatalf("plan replay, edit or retry changed the merge occurrence from %s to %s", firstOccurrence, current)
	}
	for _, slot := range slots {
		if slot.Key == retro.TaskKey && slot.Attempt == retro.ID && !slot.Ready {
			continue
		}
		if slot.Key != merger.TaskKey || slot.Attempt != merger.ID {
			t.Fatalf("replay, edit or retry changed generated slot identity or custody: %+v", slot)
		}
	}
	if now := apitest.TaskAttemptIn(t, after, retro.ID); now.Report == nil || len(now.Launches) != 1 {
		t.Fatalf("the original retro lost its result or launched again: %+v", now)
	}
	if now := apitest.TaskAttemptIn(t, after, merger.ID); len(now.Launches) != 2 || now.Launches[1].Number != 2 {
		t.Fatalf("the merger did not retry under its original task and attempt: %+v", now)
	}
}

// R2 and R13: in the default plan, whose tasks are those taskgraph.DefaultGraph makes of an
// implementer, a reviewer and acceptance, the generated merger and retro wait for the architect's
// acceptance as well as the independent review. After the review passes neither is ready; the
// acceptance at the reviewed head makes one of each ready.
func TestTheDefaultPlansMergerAndRetroWaitForAcceptance(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	rig.SetPlan(t,
		map[string]any{"id": "implementer", "role": "implementer", "type": "implementation"},
		map[string]any{"id": "reviewer", "role": "reviewer", "type": "review", "needs": []string{"implementer"}, "attests": []string{"implementer"}},
		map[string]any{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"reviewer"}})
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	finish := func(task string, worker testserver.TourCaller, facts report.Facts) {
		t.Helper()
		attempt := f.Take(t, task, f.Team)
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm "+task+" at the pull request's head", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "revision": apitest.TaskWorkflowHead,
			"readiness_revision": f.LaunchRevision(t, attempt),
		}), http.StatusOK)
		f.ReportFor(t, attempt, binding, worker, facts)
	}
	ready := func() []workflowstore.TaskSlot {
		slots := generatedRoleSlots(f.Workflow(t), "implementer", "reviewer", "acceptance")
		return slices.DeleteFunc(slots, func(slot workflowstore.TaskSlot) bool { return !slot.Ready })
	}
	finish("implementer", f.Worker(t, "session-default-implementer"), report.Facts{Summary: "The change is ready", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	finish("reviewer", f.Worker(t, "session-default-reviewer"), report.Facts{Summary: "Independent review", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	if pass := apitest.TaskAttemptIn(t, f.Workflow(t), apitest.TaskSlotIn(t, f.Workflow(t), "reviewer").Attempt); !pass.PassStands {
		t.Fatalf("the independent review did not stand: %+v", pass)
	}
	if early := ready(); len(early) != 0 {
		t.Fatalf("generated tasks %+v became ready while acceptance was pending", early)
	}
	architect := f.Worker(t, "session-default-architect")
	apitest.WantStatus(t, "the daemon names the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
	finish("acceptance", architect, report.Facts{Summary: "Accepted the change", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
	after := ready()
	roles := make([]string, 0, len(after))
	for _, slot := range after {
		roles = append(roles, slot.Role)
	}
	slices.Sort(roles)
	if !slices.Equal(roles, []string{"merger", "retro"}) {
		t.Fatalf("acceptance made generated tasks %+v ready, want one merger and one retro", after)
	}
}

func TestGeneratedRolesKeepTwoMergingTasksIndependent(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	first := map[string]any{"id": "first", "role": "implementer", "merges": true}
	second := map[string]any{"id": "second", "role": "implementer", "merges": true}
	review := func(id string) map[string]any {
		return map[string]any{"id": id + "-review", "role": "reviewer", "attests": []string{id}}
	}
	rig.SetPlan(t, first, review("first"), second, review("second"))
	const secondPull = 71
	rig.ServeTaskPullIdentity(apitest.SettlementRepo, secondPull)
	for _, item := range []struct {
		number int
		head   string
	}{{apitest.SettlementPull, apitest.TaskWorkflowHead}, {secondPull, apitest.LifecycleNextHead}} {
		apitest.WriteHead(t, f.Database, apitest.SettlementRepo, item.number, item.head, "open", f.Issue.Key)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, item.number)
	}
	if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and issue_key = $2`, apitest.SettlementRepo, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
	implementer := f.Worker(t, "session-generated-implementer")
	reviewer := f.Worker(t, "session-generated-reviewer")
	confirm := func(attempt string, worker testserver.TourCaller, pull int, head string) string {
		t.Helper()
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm at the task's pull request", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"repository": apitest.SettlementRepo, "pull_request": pull, "revision": head, "readiness_revision": f.LaunchRevision(t, attempt),
		}), http.StatusOK)
		return binding
	}
	finish := func(id string, pull int, head string) string {
		t.Helper()
		attempt := f.Take(t, id, f.Team)
		f.ReportFor(t, attempt, confirm(attempt, implementer, pull, head), implementer,
			report.Facts{Summary: "Work is ready", Commit: head, Body: "{}"})
		return attempt
	}
	pass := func(id string, pull int, head string) {
		t.Helper()
		attempt := f.Take(t, id+"-review", f.Team)
		f.ReportFor(t, attempt, confirm(attempt, reviewer, pull, head), reviewer,
			report.Facts{Summary: "Independent review", Verdict: "pass", Commit: head, Body: "{}"})
	}
	ready := func() []workflowstore.TaskSlot {
		slots := generatedRoleSlots(f.Workflow(t), "first", "first-review", "second", "second-review")
		return slices.DeleteFunc(slots, func(slot workflowstore.TaskSlot) bool { return !slot.Ready })
	}
	firstWork := finish("first", apitest.SettlementPull, apitest.TaskWorkflowHead)
	secondWork := finish("second", secondPull, apitest.LifecycleNextHead)
	pass("first", apitest.SettlementPull, apitest.TaskWorkflowHead)
	firstSlots := ready()
	if len(firstSlots) != 2 {
		t.Fatalf("only the first pull request has a standing review; ready generated slots = %+v, want its pair", firstSlots)
	}
	firstOccurrence := generatedRoleOccurrence(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "first").Key, firstSlots)
	for _, slot := range firstSlots {
		id := testserver.TakeGeneratedRolesTask(t, f, slot)
		attempt := apitest.TaskAttemptIn(t, f.Workflow(t), id)
		if !slices.ContainsFunc(attempt.Inputs, func(in workflowstore.AttemptInput) bool { return in.Attempt == firstWork }) ||
			slices.ContainsFunc(attempt.Inputs, func(in workflowstore.AttemptInput) bool { return in.Attempt == secondWork }) {
			t.Fatalf("the first pull request's generated slot %s uses the wrong attempt inputs: %+v", slot.Key, attempt.Inputs)
		}
	}
	pass("second", secondPull, apitest.LifecycleNextHead)
	secondSlots := ready()
	if len(secondSlots) != 2 {
		t.Fatalf("second independent review yielded %+v, want a second ready pair", secondSlots)
	}
	if secondOccurrence := generatedRoleOccurrence(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "second").Key, secondSlots); firstOccurrence == secondOccurrence {
		t.Fatalf("two distinct merging tasks share merge occurrence %s", firstOccurrence)
	}
	for _, slot := range secondSlots {
		if slices.ContainsFunc(firstSlots, func(first workflowstore.TaskSlot) bool { return first.Key == slot.Key }) {
			t.Fatalf("second pull request reused a generated slot from the first pull request: %s", slot.Key)
		}
		id := testserver.TakeGeneratedRolesTask(t, f, slot)
		attempt := apitest.TaskAttemptIn(t, f.Workflow(t), id)
		if !slices.ContainsFunc(attempt.Inputs, func(in workflowstore.AttemptInput) bool { return in.Attempt == secondWork }) ||
			slices.ContainsFunc(attempt.Inputs, func(in workflowstore.AttemptInput) bool { return in.Attempt == firstWork }) {
			t.Fatalf("the second pull request's generated slot %s uses the wrong attempt inputs: %+v", slot.Key, attempt.Inputs)
		}
	}
}

func TestTypedMergerReportRequiresExactProtectedFinalization(t *testing.T) {
	contract := testserver.NewTourContract(t)
	for _, tc := range []struct {
		name string
		base string
	}{
		{name: "unprotected finalization", base: "integration"},
		{name: "protected finalization", base: "main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t,
				map[string]any{"id": "work", "role": "implementer", "merges": true},
				map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), apitest.SettlementRepo)
			if _, err := f.Database.Pool.Exec(t.Context(), `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40)); err != nil {
				t.Fatal(err)
			}
			if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key); err != nil {
				t.Fatal(err)
			}
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			work := f.Take(t, "work", f.Team)
			implementer := f.Worker(t, "session-merger-test-implementer")
			f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer,
				report.Facts{Summary: "Work ready", Commit: apitest.TaskWorkflowHead, Body: "{}"})
			review := f.Take(t, "review", f.Team)
			reviewer := f.Worker(t, "session-merger-test-reviewer")
			f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead), reviewer, "pass")
			slots := generatedRoleSlots(f.HeldWorkflow(t, contract), "work", "review")
			index := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" })
			if index < 0 || !slots[index].Ready {
				t.Fatalf("the standing review produced no ready merger: %+v", slots)
			}
			attempt := testserver.TakeGeneratedRolesTask(t, f, slots[index])
			worker := f.Worker(t, "session-merger-test-worker")
			binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
			const merge = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			sendReport := func(body map[string]any, key string) *httptest.ResponseRecorder {
				return f.Serve(f.ReportRequest(t, attempt, worker, body, key))
			}
			submission := func(head, landed string, number int) map[string]any {
				return map[string]any{
					"launch": 1, "binding_id": binding, "summary": "GitHub merged the assigned pull.", "body": "",
					"commit": head, "pull_request": map[string]any{
						"repository": apitest.SettlementRepo, "number": number, "merge_commit": landed,
					},
				}
			}
			exact := submission(apitest.TaskWorkflowHead, merge, apitest.SettlementPull)
			if tc.base == "main" {
				apitest.WantStatus(t, "refuse a merge report while the pull is open",
					sendReport(exact, uuid.NewString()), http.StatusConflict)
			}
			now := time.Now()
			if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, apitest.WithTestPullIDs(delivery.PullRequestHead{
				Repo: apitest.SettlementRepo, Number: apitest.SettlementPull, HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/" + f.Issue.Key,
				BaseRef: tc.base, IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
				State: "merged", MergeCommitSHA: merge, MergedAt: &now, EventAt: &now, CheckedAt: &now,
				VerifiedHeadRepository: apitest.SettlementRepo,
			})); err != nil {
				t.Fatal(err)
			}
			var final model.PullRequestFinalizedEventPayload
			if err := f.Database.Pool.QueryRow(t.Context(),
				`select payload from events where issue_key = $1 and type = $2`, f.Issue.Key, delivery.FinalizedEventType).Scan(&final); err != nil {
				t.Fatalf("read the issue's actual finalization event: %v", err)
			}
			if final.Repository != apitest.SettlementRepo || final.Number != apitest.SettlementPull || final.Head != apitest.TaskWorkflowHead ||
				final.Merge != merge || final.State != "merged" || final.Base != tc.base || final.Protected != (tc.base == "main") {
				t.Fatalf("unexpected finalization evidence: %+v", final)
			}
			if !final.Protected {
				apitest.WantStatus(t, "refuse an exact report for the unprotected merge",
					sendReport(exact, uuid.NewString()), http.StatusBadRequest)
				state := f.HeldWorkflow(t, contract)
				if apitest.TaskAttemptIn(t, state, work).Delivered || apitest.TaskAttemptIn(t, state, attempt).Report != nil {
					t.Fatalf("unprotected finalization conferred delivery or a report: %+v", state.Attempts)
				}
				return
			}
			for _, wrong := range []map[string]any{
				submission(apitest.LifecycleNextHead, merge, apitest.SettlementPull),
				submission(apitest.TaskWorkflowHead, apitest.LifecycleNextHead, apitest.SettlementPull),
				submission(apitest.TaskWorkflowHead, merge, apitest.SettlementPull+1),
			} {
				apitest.WantStatus(t, "refuse a report that names different merge facts",
					sendReport(wrong, uuid.NewString()), http.StatusBadRequest)
			}
			acceptedKey := uuid.NewString()
			reports := f.RequireMounted(t, http.MethodPut, "/issues/{key}/runs/{run}/reports")
			recorded := apitest.WantStatus(t, "record the bound merger's exact report",
				sendReport(exact, acceptedKey), http.StatusOK)
			contract.Hold(t, reports, recorded)
			receipted := apitest.DecodeBody[report.Receipt](t, recorded)
			if receipted.ID == "" || !receipted.ForLaunch(f.Issue.Key, attempt, 1, worker.Token) ||
				receipted.Status != report.Accepted || receipted.Commit != apitest.TaskWorkflowHead ||
				receipted.PullRequest == nil || receipted.PullRequest.MergeCommit != merge {
				t.Fatalf("the merger did not receive its exact typed receipt: %+v", receipted)
			}
			replayed := apitest.WantStatus(t, "recover the same merger receipt",
				sendReport(exact, acceptedKey), http.StatusOK)
			contract.Hold(t, reports, replayed)
			replay := apitest.DecodeBody[report.Receipt](t, replayed)
			if replay.ID != receipted.ID || !replay.Facts.SameAs(receipted.Facts) {
				t.Fatalf("replayed merger report %+v, want original receipt %+v", replay, receipted)
			}
			var applied int
			if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_reports
				where issue_key = $1 and run_id = $2::uuid and launch = 1`, f.Issue.Key, attempt).Scan(&applied); err != nil || applied != 1 {
				t.Fatalf("the exact merger replay left %d reports for the bound launch, want 1: %v", applied, err)
			}
			var events int
			if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from events
				where issue_key = $1 and type = $2 and payload->>'run' = $3`, f.Issue.Key, report.Event, attempt).Scan(&events); err != nil || events != 1 {
				t.Fatalf("the exact merger replay published %d report events for the bound attempt, want 1: %v", events, err)
			}
			apitest.WantStatus(t, "refuse changed merge facts for an existing receipt",
				sendReport(submission(apitest.TaskWorkflowHead, apitest.LifecycleNextHead, apitest.SettlementPull), uuid.NewString()), http.StatusConflict)
			state := f.HeldWorkflow(t, contract)
			if !apitest.TaskAttemptIn(t, state, work).Delivered || apitest.TaskAttemptIn(t, state, attempt).Report == nil {
				t.Fatalf("the protected merge or the bound receipt is missing: %+v", state.Attempts)
			}
		})
	}
}

func TestGeneratedProductionFollowsEachProtectedMerge(t *testing.T) {
	for _, tc := range []struct {
		name         string
		siblingFirst bool
		failLast     bool
		laterFirst   bool
	}{
		{name: "the input merges first"},
		{name: "the sibling merges first", siblingFirst: true},
		{name: "the input merges first and only the later merge reports", laterFirst: true},
		{name: "the sibling merges first and only the later merge reports", siblingFirst: true, laterFirst: true},
		{name: "a defect belongs to its own delivery", failLast: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if found := checkProductionFollowsEachProtectedMerge(t, tc.siblingFirst, tc.failLast, tc.laterFirst, ""); found != "" {
				t.Fatalf("healthy delivery reported fault %q", found)
			}
		})
	}
}

type separateDeliveryFault string

const (
	omitReviewerDelivery  separateDeliveryFault = "omitted reviewer-only delivery"
	suppressClose         separateDeliveryFault = "suppressed Dispatch close"
	suppressProduction    separateDeliveryFault = "suppressed production check"
	creditProductionTwice separateDeliveryFault = "one production check credited to both deliveries"
	prematureClose        separateDeliveryFault = "premature Dispatch close"
	holdUnrelatedStart    separateDeliveryFault = "unrelated start held until a production result"
)

func TestSeparateDeliveryVerificationControls(t *testing.T) {
	for _, fault := range []separateDeliveryFault{
		omitReviewerDelivery, suppressClose, suppressProduction,
		creditProductionTwice, prematureClose, holdUnrelatedStart,
	} {
		t.Run(string(fault), func(t *testing.T) {
			if found := checkProductionFollowsEachProtectedMerge(t, false, false, false, fault); found != fault {
				t.Fatalf("damaged delivery reported %q, want %q", found, fault)
			}
		})
	}
}

// checkProductionFollowsEachProtectedMerge delivers two tasks at two protected merges, the earlier
// merge (first) and the later one (second). With laterFirst, only the later merge's production
// check reports at first, and the earlier merge's still holds the close; otherwise the earlier
// merge's reports first, and the later merge's holds the close.
func checkProductionFollowsEachProtectedMerge(t *testing.T, siblingFirst, failLast, laterFirst bool, fault separateDeliveryFault) separateDeliveryFault {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	rig.HoldSettlementRepository(t)
	rig.ServeTaskPullIdentity(apitest.SettlementRepo, apitest.SettlementPull+1)
	const projectRole = "tester"
	selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "register the plan with configured production verification",
		f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
			"source": "default", "generation": 1, "production_check_role": projectRole,
			"tasks": []map[string]any{
				{"id": "first", "role": "implementer", "agent": "implement-first", "merges": true},
				{"id": "second", "role": "implementer", "agent": "implement-second", "merges": true},
				{"id": "review-second", "role": "reviewer", "agent": "review-second", "attests": []string{"second"}},
				{"id": "unrelated", "role": "reviewer"},
				{"id": "follow", "role": "design", "needs": []string{"first"}},
			},
		}), http.StatusOK))
	if selected.ProductionCheckRole != projectRole {
		t.Fatalf("selected plan lost its production verification configuration: %+v", selected)
	}
	if _, err := f.Database.Pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}
	// The Verification configures work after the merge from the start, so a production duty that is
	// not offered before protected delivery is the store's answer, not the Verification's.
	listAfterMergeCheck(t, f)
	type mergeCase struct {
		task, head, landed string
		number             int
	}
	first := mergeCase{"first", apitest.TaskWorkflowHead, strings.Repeat("a", 40), apitest.SettlementPull}
	second := mergeCase{"second", apitest.LifecycleNextHead, strings.Repeat("c", 40), apitest.SettlementPull + 1}
	implementer := f.Worker(t, "session-production-source")
	recordWork := func(m mergeCase) string {
		t.Helper()
		apitest.WriteHead(t, f.Database, apitest.SettlementRepo, m.number, m.head, "open", f.Issue.Key)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, m.number)
		if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
			where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, m.number, f.Issue.Key); err != nil {
			t.Fatal(err)
		}
		attempt := f.Take(t, m.task, f.Team)
		binding := f.Confirm(t, attempt, f.Team, implementer)
		f.ReportFor(t, attempt, binding, implementer, report.Facts{
			Summary: "Work published", Body: "{}", Commit: m.head,
			PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: m.number},
		})
		return attempt
	}
	firstAttempt, secondAttempt := recordWork(first), recordWork(second)
	review := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "review-second"))
	reviewer := f.Worker(t, "session-review-only-delivery")
	reviewBinding := uuid.NewString()
	reviewPlacement := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the reviewer on the second pull request",
		f.Call(t, http.MethodPut, "/runs/"+review+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": reviewer.Token, "binding_id": reviewBinding,
			"repository": apitest.SettlementRepo, "pull_request": second.number, "revision": second.head,
			"readiness_revision": f.LaunchRevision(t, review),
		}), http.StatusOK)).Placement
	if reviewPlacement == nil || reviewPlacement.Repository != apitest.SettlementRepo ||
		reviewPlacement.PullRequest != second.number || reviewPlacement.Revision != second.head {
		t.Fatalf("the second task's reviewer has the wrong placement: %+v", reviewPlacement)
	}
	f.ReportFor(t, review, reviewBinding, reviewer, report.Facts{
		Summary: "Independent review of the second pull request", Body: "{}", Commit: second.head, Verdict: "pass",
	})
	reviewed := f.Workflow(t)
	if verdict := apitest.TaskAttemptIn(t, reviewed, review); !verdict.PassStands ||
		!slices.Contains(verdict.Independent, apitest.TaskSlotIn(t, reviewed, "second").Key) {
		t.Fatalf("the reviewer-only delivery lacks its independent review: %+v", verdict)
	}
	followInput, followMerge := firstAttempt, first.landed
	if siblingFirst {
		first, second = second, first
		firstAttempt, secondAttempt = secondAttempt, firstAttempt
	}
	productionSlots := func() []workflowstore.TaskSlot {
		var slots []workflowstore.TaskSlot
		for _, slot := range f.Workflow(t).Tasks {
			if slot.Role == projectRole && slot.Serves != nil {
				slots = append(slots, slot)
			}
		}
		return slots
	}
	if slots := productionSlots(); len(slots) != 0 {
		t.Fatalf("two open pull requests produced verification duties before protected delivery: %+v", slots)
	}
	requireFollowHeld := func() {
		t.Helper()
		slot := apitest.TaskSlotIn(t, f.Workflow(t), "follow")
		if slot.Ready || slot.Attempt != "" || slot.ReadinessRevision <= 0 {
			t.Fatalf("the dependent did not stay waiting on its input pull: %+v", slot)
		}
		apitest.WantStatus(t, "refuse the dependent's take while its input is open",
			f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take",
				f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict)
	}
	requireFollowHeld()
	reportFollow := func() {
		t.Helper()
		follow := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "follow"))
		if row := apitest.TaskAttemptIn(t, f.Workflow(t), follow); !slices.Equal(row.Inputs, []workflowstore.AttemptInput{{Attempt: followInput}}) {
			t.Fatalf("the dependent did not take its own input delivery: %+v", row)
		}
		worker := f.Worker(t, "session-production-follow")
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm the dependent on its protected input without a pull assignment",
			f.Call(t, http.MethodPut, "/runs/"+follow+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
				"team_run": f.Team, "session": worker.Token, "binding_id": binding, "repository": apitest.SettlementRepo,
				"revision": followMerge, "readiness_revision": f.LaunchRevision(t, follow),
			}), http.StatusOK)
		receipt := f.ReportFor(t, follow, binding, worker, report.Facts{
			Summary: "Checked the delivered input", Commit: followMerge, Verdict: "pass",
		})
		row := apitest.TaskAttemptIn(t, f.Workflow(t), follow)
		if !row.PassStands || row.Report == nil ||
			row.Report.ID != receipt.ID || row.Report.Commit != followMerge || row.Report.PullRequest != nil {
			t.Fatalf("the dependent did not report its exact input merge: %+v", row)
		}
		launch := row.LatestLaunch()
		if launch == nil || launch.Session != worker.Token || launch.Placement == nil ||
			launch.Placement.Repository != apitest.SettlementRepo || launch.Placement.Revision != followMerge || launch.Placement.PullRequest != 0 {
			t.Fatalf("the dependent launch did not keep its input merge without a pull assignment: %+v", launch)
		}
	}
	observe := func(m mergeCase, attempt string) {
		t.Helper()
		apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, m.number, m.head, f.Issue.Key, "main", m.landed)
		apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, m.number)
		if row := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); !row.Delivered {
			t.Fatalf("the test did not record the original task's protected delivery: %+v", row)
		}
	}
	observe(first, firstAttempt)
	slots := productionSlots()
	sourceKey := apitest.TaskSlotIn(t, f.Workflow(t), first.task).Key
	if len(slots) != 1 || *slots[0].Serves != sourceKey || !slots[0].Ready {
		t.Fatalf("first protected delivery yielded production slots %+v, want one ready duty for %s", slots, sourceKey)
	}
	if apitest.TaskAttemptIn(t, f.Workflow(t), secondAttempt).Delivered {
		t.Fatal("the first protected merge delivered the still-open task")
	}
	if siblingFirst {
		requireFollowHeld()
	} else {
		reportFollow()
		if apitest.TaskAttemptIn(t, f.Workflow(t), secondAttempt).Delivered {
			t.Fatal("the dependent's report delivered the still-open sibling")
		}
	}
	firstSlot := slots[0]
	type slotRead struct {
		Key            string `json:"key"`
		TakeRepository string `json:"take_repository"`
	}
	for _, reader := range []struct {
		caller     testserver.TourCaller
		repository string
	}{
		{f.Daemon, apitest.SettlementRepo},
		{testserver.TourPerson("alice"), ""},
	} {
		type workflowRead struct {
			Tasks []slotRead `json:"tasks"`
		}
		response := apitest.WantStatus(t, "read the ready generated duty", f.Call(t, http.MethodGet, "/workflow", reader.caller, nil), http.StatusOK)
		view := apitest.DecodeBody[workflowRead](t, response)
		i := slices.IndexFunc(view.Tasks, func(slot slotRead) bool { return slot.Key == firstSlot.Key })
		if i < 0 || view.Tasks[i].TakeRepository != reader.repository {
			t.Fatalf("the generated duty %s has the wrong Take repository in %+v, want %q", firstSlot.Key, view.Tasks, reader.repository)
		}
	}
	attempt := testserver.TakeGeneratedRolesTask(t, f, firstSlot)
	worker := f.Worker(t, "session-production-first")
	binding := uuid.NewString()
	input := map[string]any{
		"team_run": f.Team, "session": worker.Token, "binding_id": binding,
		"repository": apitest.SettlementRepo, "pull_request": first.number, "readiness_revision": f.LaunchRevision(t, attempt),
	}
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	apitest.WantStatus(t, "refuse production confirmation on the unmerged head",
		f.Call(t, http.MethodPut, path, f.Daemon, apitest.WithFields(input, map[string]any{"revision": first.head})), http.StatusConflict)
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm on the actual merge",
		f.Call(t, http.MethodPut, path, f.Daemon, apitest.WithFields(input, map[string]any{"revision": first.landed})), http.StatusOK))
	if pin := confirmed.Placement; pin == nil || pin.Repository != apitest.SettlementRepo || pin.PullRequest != first.number || pin.Revision != first.landed {
		t.Fatalf("production launch placement %+v does not pin the protected delivery", confirmed.Placement)
	}
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	observe(first, firstAttempt)
	if fault != omitReviewerDelivery {
		observe(second, secondAttempt)
	}
	if !apitest.TaskAttemptIn(t, f.Workflow(t), secondAttempt).Delivered {
		testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)),
			apicode.ClosePullRequestOpen, "still open")
		state := close.CloseState(t, close.Daemon)
		if !slices.ContainsFunc(state.Blockers, func(blocker issuekit.IssueCloseBlockerForTest) bool {
			return blocker.Rule == apicode.CloseDeliveryMissing.Name() && slices.Contains(blocker.Keys, second.task)
		}) {
			t.Fatalf("the open reviewer-only task did not hold delivery and close: %+v", state)
		}
		return omitReviewerDelivery
	}
	if siblingFirst {
		reportFollow()
	}
	if fault != holdUnrelatedStart {
		unrelated := f.Take(t, "unrelated", f.Team)
		unrelatedWorker := f.Worker(t, "session-production-unrelated")
		unrelatedBinding := f.Confirm(t, unrelated, f.Team, unrelatedWorker)
		f.ReportFor(t, unrelated, unrelatedBinding, unrelatedWorker, report.Facts{
			Summary: "Finished the independent review", Commit: first.landed, Body: "{}", Verdict: "pass",
		})
	}
	observed := f.Workflow(t)
	if check := apitest.TaskAttemptIn(t, observed, attempt); check.Report != nil {
		t.Fatalf("the unrelated launch was measured after a production result: %+v", check.Report)
	}
	unrelated := apitest.TaskSlotIn(t, observed, "unrelated")
	if unrelated.Attempt == "" {
		return holdUnrelatedStart
	}
	unrelatedAttempt := apitest.TaskAttemptIn(t, observed, unrelated.Attempt)
	if unrelatedAttempt.LatestLaunch() == nil {
		return holdUnrelatedStart
	}
	slots = productionSlots()
	if len(slots) != 2 {
		t.Fatalf("delivering and replaying two protected merges yielded %+v, want two production duties", slots)
	}
	secondKey := apitest.TaskSlotIn(t, f.Workflow(t), second.task).Key
	var secondSlot workflowstore.TaskSlot
	for _, slot := range slots {
		if slot.Key == firstSlot.Key {
			if slot.Attempt != attempt {
				t.Fatalf("the second delivery replaced the first production attempt: %+v", slot)
			}
			continue
		}
		if *slot.Serves != secondKey || !slot.Ready || slot.MergeOccurrence == nil ||
			firstSlot.MergeOccurrence == nil || *slot.MergeOccurrence == *firstSlot.MergeOccurrence {
			t.Fatalf("the second delivery failed to create its own production duty: %+v", slot)
		}
		secondSlot = slot
	}
	requireProductionHold := func(keys ...string) {
		t.Helper()
		slices.Sort(keys)
		testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, keys...)
		state := close.CloseState(t, close.Daemon)
		if state.State != "open" || close.Events(t, "issue.closed") != 0 || !slices.ContainsFunc(state.Blockers, func(blocker issuekit.IssueCloseBlockerForTest) bool {
			return blocker.Rule == apicode.CloseCheckPending.Name() && slices.Equal(slices.Sorted(slices.Values(blocker.Keys)), keys)
		}) {
			t.Fatalf("close did not preserve the exact pending production checks %v: %+v", keys, state)
		}
	}
	if fault == prematureClose {
		if _, err := f.Database.Pool.Exec(t.Context(), `update issues set closed_at = clock_timestamp() where key = $1`, f.Issue.Key); err != nil {
			t.Fatal(err)
		}
	}
	if !f.Workflow(t).Open || close.Events(t, "issue.closed") != 0 {
		return prematureClose
	}
	// d1 passes at the later merge, which holds the earlier one. Both merges carry the fixture's
	// one merge time, so the stored ancestry is what makes the later merge the default branch's
	// merge of the issue, in either order.
	apitest.SeedExec(t, f.Database, "the later merge holds the earlier one", `insert into commit_holds
		(repo, commit_sha, merge_sha, holds, checked_at) values (lower($1), $2, $3, true, now())`,
		apitest.SettlementRepo, second.landed, first.landed)
	passAfterMerge(t, f, "d1", second.landed)
	requireProductionHold(firstSlot.Key, secondSlot.Key)
	facts := report.Facts{Summary: "Check of the protected delivery", Body: "{}", Commit: first.head, Verdict: "pass"}
	var secondCheck, secondBinding string
	var secondWorker testserver.TourCaller
	takeSecond := func() {
		t.Helper()
		secondCheck = testserver.TakeGeneratedRolesTask(t, f, secondSlot)
		secondWorker = f.Worker(t, "session-production-second")
		secondBinding = uuid.NewString()
		apitest.WantStatus(t, "confirm the second production check at its exact merge",
			f.Call(t, http.MethodPut, "/runs/"+secondCheck+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
				"team_run": f.Team, "session": secondWorker.Token, "binding_id": secondBinding,
				"repository": apitest.SettlementRepo, "pull_request": second.number, "revision": second.landed,
				"readiness_revision": f.LaunchRevision(t, secondCheck),
			}), http.StatusOK)
	}
	if laterFirst {
		takeSecond()
		f.ReportFor(t, secondCheck, secondBinding, secondWorker, report.Facts{
			Summary: "Check of the later protected delivery", Body: "{}", Commit: second.landed, Verdict: "pass",
		})
		if result := apitest.TaskAttemptIn(t, f.Workflow(t), secondCheck); !result.PassStands || result.Decision != "pass" {
			t.Fatalf("the later merge's exact production result did not stand: %+v", result)
		}
		requireProductionHold(firstSlot.Key)
	}
	apitest.WantStatus(t, "refuse a production report on the pull request head", f.Submit(t, attempt, binding, worker, facts), http.StatusBadRequest)
	facts.Commit = first.landed
	firstReceipt := f.ReportFor(t, attempt, binding, worker, facts)
	if result := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); !result.PassStands || result.Decision != "pass" {
		t.Fatalf("the exact protected-delivery result did not stand: %+v", result)
	}
	if laterFirst {
		testserver.WantClosed(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), core.CloseOutcomeClosedForTest)
		if state := close.CloseState(t, close.Daemon); state.State != "closed" || state.Disposition == nil || *state.Disposition != "verified" || close.Events(t, "issue.closed") != 1 {
			t.Fatalf("the close did not verify once each merge's production check passed: %+v", state)
		}
		return ""
	}
	requireProductionHold(secondSlot.Key)
	takeSecond()
	if !failLast {
		if fault == creditProductionTwice {
			apitest.WantStatus(t, "refuse crediting the first delivery's pass to the second",
				f.Submit(t, secondCheck, secondBinding, secondWorker, facts), http.StatusBadRequest)
		} else if fault != suppressProduction {
			facts.Commit = second.landed
			f.ReportFor(t, secondCheck, secondBinding, secondWorker, facts)
		}
		result := apitest.TaskAttemptIn(t, f.Workflow(t), secondCheck)
		if !result.PassStands || result.Report == nil {
			requireProductionHold(secondSlot.Key)
			if fault == creditProductionTwice {
				return creditProductionTwice
			}
			return suppressProduction
		}
		if result.Report.ID == firstReceipt.ID || result.Report.Commit != second.landed {
			return creditProductionTwice
		}
		if launch := result.LatestLaunch(); launch == nil || launch.Session != secondWorker.Token ||
			launch.Session == worker.Token || launch.Session == reviewer.Token ||
			launch.Placement == nil || launch.Placement.Revision != second.landed {
			t.Fatalf("the second delivery did not verify with its own tester at its merge: %+v", launch)
		}
		if fault != suppressClose {
			testserver.WantClosed(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), core.CloseOutcomeClosedForTest)
		}
		state := close.CloseState(t, close.Daemon)
		if state.State != "closed" || state.Disposition == nil || *state.Disposition != "verified" || close.Events(t, "issue.closed") != 1 {
			return suppressClose
		}
		return ""
	}
	failure := report.Facts{Summary: "The second production check found a regression", Body: "{}", Commit: second.landed,
		Verdict: "fail", FailedTasks: []string{second.task}}
	wrongTarget := failure
	wrongTarget.FailedTasks = []string{first.task}
	apitest.WantStatus(t, "refuse a failure attributed to the other protected merge",
		f.Submit(t, secondCheck, secondBinding, secondWorker, wrongTarget), http.StatusBadRequest)
	receipt := f.ReportFor(t, secondCheck, secondBinding, secondWorker, failure)
	if replay := f.ReportFor(t, secondCheck, secondBinding, secondWorker, failure); replay.ID != receipt.ID {
		t.Fatalf("retry returned receipt %s, want %s", replay.ID, receipt.ID)
	}
	after := f.Workflow(t)
	want := []workflowstore.TaskDefect{{Attempt: secondAttempt, Receipt: receipt.ID}}
	if !slices.Equal(after.Defects, want) {
		t.Fatalf("production report %s recorded defects %+v, want one for its delivered attempt %+v", receipt.ID, after.Defects, want)
	}
	if result := apitest.TaskAttemptIn(t, after, secondCheck); result.Decision != "fail" || result.PassStands {
		t.Errorf("production failure passed verification: %+v", result)
	}
	if source := apitest.TaskSlotIn(t, after, second.task); source.Attempt != secondAttempt || source.Ready || !apitest.TaskAttemptIn(t, after, secondAttempt).Delivered {
		t.Errorf("production failure restarted delivered work: %+v", source)
	}
	return ""
}

func generatedRoleOccurrence(t *testing.T, f testserver.TaskSettlementFixture, sourceKey string, generated []workflowstore.TaskSlot) string {
	t.Helper()
	snapshot := apitest.DecodeBody[struct {
		Tasks []struct {
			Key        string  `json:"key"`
			Role       string  `json:"role"`
			Serves     *string `json:"serves"`
			Occurrence *string `json:"merge_occurrence"`
		} `json:"tasks"`
	}](t, apitest.WantStatus(t, "read the generated tasks with the authored ones", f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	var occurrence string
	var found int
	for _, slot := range snapshot.Tasks {
		if slot.Key == sourceKey && (slot.Serves != nil || slot.Occurrence != nil) {
			t.Fatalf("authored task %s carries generated metadata: %+v", sourceKey, slot)
		}
		if !slices.ContainsFunc(generated, func(task workflowstore.TaskSlot) bool { return task.Key == slot.Key }) {
			continue
		}
		if slot.Serves == nil || *slot.Serves != sourceKey || slot.Occurrence == nil || *slot.Occurrence == "" || slot.Role == "" {
			t.Fatalf("generated task %s does not identify its role and merge of %s: %+v", slot.Key, sourceKey, slot)
		}
		if occurrence != "" && *slot.Occurrence != occurrence {
			t.Fatalf("generated tasks for the same source have different merge occurrences: %s and %s", occurrence, *slot.Occurrence)
		}
		occurrence = *slot.Occurrence
		found++
	}
	if found != len(generated) {
		t.Fatalf("read %d of %d generated tasks for %s", found, len(generated), sourceKey)
	}
	return occurrence
}

func TestTaskPlanRefusesTransitiveMergeWaitCycles(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tasks []map[string]any
	}{
		{
			name: "review waits through a delivery consumer",
			tasks: []map[string]any{
				{"id": "source", "role": "implementer", "merges": true},
				{"id": "consumer", "role": "implementer", "needs": []string{"source"}},
				{"id": "checker", "role": "reviewer", "attests": []string{"source"}, "needs": []string{"consumer"}},
			},
		},
		{
			name: "two mergers wait through each other's consumers",
			tasks: []map[string]any{
				{"id": "first", "role": "implementer", "merges": true},
				{"id": "second", "role": "implementer", "merges": true},
				{"id": "first-consumer", "role": "implementer", "needs": []string{"first"}},
				{"id": "second-consumer", "role": "implementer", "needs": []string{"second"}},
				{"id": "first-review", "role": "reviewer", "attests": []string{"first"}, "needs": []string{"second-consumer"}},
				{"id": "second-review", "role": "reviewer", "attests": []string{"second"}, "needs": []string{"first-consumer"}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			unrelated := map[string]any{"id": "unrelated", "role": "reviewer"}
			rig.SetPlan(t, unrelated)
			attempt := rig.Take(t, "unrelated", uuid.NewString())
			before := rig.Snapshot(t)
			response := rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
				"source": "default", "generation": 2, "tasks": append(slices.Clone(tc.tasks), unrelated),
			})
			apitest.WantStatus(t, "refuse the plan whose check waits for its own delivery", response, http.StatusBadRequest)
			if code := apitest.ResponseCode(t, response); code != "PLAN_INPUT" ||
				!strings.Contains(response.Body.String(), "merge") || !strings.Contains(response.Body.String(), "cycle") {
				t.Fatalf("refusal does not identify the implicit merge cycle: %s", response.Body.String())
			}
			after := rig.Snapshot(t)
			if after.Revision != before.Revision || len(after.Tasks) != 1 || after.Tasks[0].Attempt != attempt {
				t.Fatalf("refusing the cycle changed the selected plan or unrelated attempt: %+v", after)
			}
		})
	}

	t.Run("review waits through a join that uses ready work", func(t *testing.T) {
		rig := testserver.NewTaskWorkflowRig(t)
		rig.SetPlan(t,
			map[string]any{"id": "source", "role": "implementer", "merges": true},
			map[string]any{"id": "join", "role": "joiner", "needs": []string{"source"}},
			map[string]any{"id": "checker", "role": "reviewer", "attests": []string{"source"}, "needs": []string{"join"}},
		)
		if snapshot := rig.Snapshot(t); len(snapshot.Plan.Tasks) != 3 {
			t.Fatalf("plan with a ready-work join was not selected: %+v", snapshot.Plan)
		}
	})
}

// An issue's architect selects f1 and f2, which start at once, and f3, which joins them and merges.
// Before f3 runs, the architect's next version adds two merges whose checks wait, through each
// other's consumers, on each other's delivery. Dispatch refuses the version, names each task of the
// cycle in its order, and keeps the selected plan.
func TestAPlanVersionWhoseChecksWaitOnEachOthersDeliveryIsRefusedNamingTheCycle(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	selected := []map[string]any{
		{"id": "f1", "role": "implementer"},
		{"id": "f2", "role": "implementer"},
		{"id": "f3", "role": "joiner", "needs": []string{"f1", "f2"}, "merges": true},
	}
	rig.SetPlan(t, selected...)
	before := rig.Snapshot(t)
	ready := make(map[string]bool, len(before.Tasks))
	for _, task := range before.Tasks {
		ready[task.ID] = task.Ready
	}
	if !ready["f1"] || !ready["f2"] || ready["f3"] {
		t.Fatalf("selected plan readiness = %v, want f1 and f2 ready at once and f3 waiting for them", ready)
	}
	cycle := []map[string]any{
		{"id": "f4", "role": "implementer"},
		{"id": "m4", "role": "implementer", "needs": []string{"f4"}, "merges": true},
		{"id": "u4", "role": "implementer", "needs": []string{"m4"}},
		{"id": "ft4", "role": "reviewer", "attests": []string{"f4"}, "needs": []string{"u5"}},
		{"id": "f5", "role": "implementer"},
		{"id": "m5", "role": "implementer", "needs": []string{"f5"}, "merges": true},
		{"id": "u5", "role": "implementer", "needs": []string{"m5"}},
		{"id": "ft5", "role": "reviewer", "attests": []string{"f5"}, "needs": []string{"u4"}},
	}
	response := rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": append(slices.Clone(selected), cycle...),
	})
	apitest.WantStatus(t, "refuse the version whose checks wait on each other's delivery", response, http.StatusBadRequest)
	const want = "cycle of task dependencies through merge delivery: " +
		"u4 (ready) needs m4 (delivered) needs ft4 (ready) needs u5 (ready) needs m5 (delivered) needs ft5 (ready) needs u4 (ready)"
	if code := apitest.ResponseCode(t, response); code != "PLAN_INPUT" || !strings.Contains(response.Body.String(), want) {
		t.Fatalf("refusal = %s %s, want PLAN_INPUT naming the cycle %q", code, response.Body.String(), want)
	}
	after := rig.Snapshot(t)
	kept := make([]string, 0, len(after.Plan.Tasks))
	for _, task := range after.Plan.Tasks {
		kept = append(kept, task.ID)
	}
	if after.Revision != before.Revision || !slices.Equal(kept, []string{"f1", "f2", "f3"}) {
		t.Fatalf("refusing the cycle changed the selected plan: revision %d -> %d, tasks %v", before.Revision, after.Revision, kept)
	}
}

func TestTaskPlanHoldsMergeWorkUntilTheReviewerReportsItsBoundHead(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
	if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
	join := f.Take(t, "join", f.Team)
	f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)

	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-head-recovery-reviewer")
	binding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
	apitest.WantStatus(t, "refuse a new review without its reviewed commit",
		f.Submit(t, review, binding, reviewer, report.Facts{Summary: "The review omitted its head", Verdict: "pass", Body: "{}"}),
		http.StatusBadRequest)
	after := f.Workflow(t)
	kept := apitest.TaskAttemptIn(t, after, review)
	slot := apitest.TaskSlotIn(t, after, "review")
	if kept.Report != nil || kept.PassStands || slot.Attempt != review || !slot.LaunchReady {
		t.Fatalf("the refusal changed the still-bound review: attempt=%+v, slot=%+v", kept, slot)
	}
	if slots := generatedRoleSlots(after, "join", "review"); len(slots) != 0 {
		t.Fatalf("merge work started while its required review was missing a head: %+v", slots)
	}
	if source := apitest.TaskSlotIn(t, after, "join"); source.Attempt != join || source.Ready {
		t.Fatalf("missing review evidence returned the completed join: %+v", source)
	}

	f.ReportReview(t, review, binding, reviewer, "pass")
	after = f.Workflow(t)
	if result := apitest.TaskAttemptIn(t, after, review); !result.PassStands || result.Report == nil || result.Report.Commit != apitest.TaskWorkflowHead {
		t.Fatalf("the same bound reviewer could not report the exact head: %+v", result)
	}
	if slots := generatedRoleSlots(after, "join", "review"); len(slots) != 2 || !slots[0].Ready || !slots[1].Ready {
		t.Fatalf("the exact-head replacement review left merge work unavailable: %+v", slots)
	}
}

func TestTaskMergeEvidenceUsesTheRecordedLaunchKind(t *testing.T) {
	const head = apitest.TaskWorkflowHead
	for _, tc := range []struct {
		name, builderKind, checker, checkerKind string
		retypeTask                              string
		previousWriter, hold                    bool
	}{
		{name: "repository implementer without a check", builderKind: "implementation", hold: true},
		{name: "repository implementer with a built-in review", builderKind: "implementation", checker: "reviewer"},
		{name: "repository implementer cannot check the work of another", builderKind: "implementation", checker: "repo-auditor", checkerKind: "implementation", hold: true},
		{name: "repository reviewer can check the work", builderKind: "implementation", checker: "repo-auditor", checkerKind: "review"},
		{name: "reselecting the check as review keeps its implementation launch", builderKind: "implementation",
			checker: "repo-auditor", checkerKind: "implementation", retypeTask: "check", hold: true},
		{name: "reselecting another task keeps the review launch", builderKind: "implementation",
			checker: "repo-auditor", checkerKind: "review", retypeTask: "work"},
		{name: "previous writer recorded the implementer", builderKind: "implementation", previousWriter: true, hold: true},
		{name: "previous writer recorded the wrong checker", builderKind: "implementation", checker: "repo-auditor", checkerKind: "implementation", previousWriter: true, hold: true},
		{name: "previous writer recorded the reviewer", builderKind: "implementation", checker: "repo-auditor", checkerKind: "review", previousWriter: true},
		{name: "unknown role without a recorded kind can attest", builderKind: "implementation", checker: "repo-auditor"},
		{name: "unknown role without a recorded kind does not produce work"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t)
			apitest.SeedExec(t, f.Database, "attribute the pull request to this issue", `
				update pull_request_heads set attribution_complete = true, head_ref = 'legion/' || issue_key
				where repo = $1 and number = $2 and issue_key = $3`,
				apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key)
			tasks := []map[string]any{{"id": "work", "role": "repo-builder", "merges": true}}
			doc := ":::plan_task{#work}\nBuild the widget.\n:::\n"
			if tc.checker != "" {
				tasks = append(tasks, map[string]any{"id": "check", "role": tc.checker, "attests": []string{"work"}})
				doc += "\n:::plan_task{#check}\nCheck the widget.\n:::\n"
			}
			if tc.retypeTask != "" {
				doc = "Widget plan.\n\n" + doc
			}
			artifact := apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md", doc)
			testserver.ActivateTaskTeamRun(t, f.TaskWorkflowRig, f.Team)
			architect := f.Worker(t, "session-architect")
			planID := uuid.NewString()
			selectPlan := func(version int) {
				t.Helper()
				apitest.WantStatus(t, "select the plan", f.Call(t, http.MethodPut, "/plans/"+planID, architect,
					map[string]any{"source": "owner", "generation": 1, "artifact_id": artifact, "version": version, "tasks": tasks}), http.StatusOK)
			}
			selectPlan(1)

			run := func(slug, kind string, facts report.Facts) string {
				t.Helper()
				attempt := testserver.TakeDispositionTask(t, f.TaskWorkflowRig, apitest.TaskSlotIn(t, f.Workflow(t), slug), f.Team)
				worker := f.Worker(t, "session-launch-kind-"+slug)
				binding := uuid.NewString()
				submittedKind := kind
				if tc.previousWriter {
					submittedKind = ""
				}
				apitest.WantStatus(t, "confirm the launch", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind,
					f.Daemon, map[string]any{"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
						"role_type": submittedKind, "repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull,
						"revision": head, "readiness_revision": f.LaunchRevision(t, attempt)}), http.StatusOK)
				f.ReportFor(t, attempt, binding, worker, facts)
				if tc.previousWriter && kind != "" {
					apitest.SeedExec(t, f.Database, "restore the launch metadata written by the previous writer", `
						update workflow_task_attempts
						set task = jsonb_set(task, '{launch_role_types}', jsonb_build_object('1', $3::text))
						where issue_key = $1 and id = $2`, f.Issue.Key, attempt, kind)
				}
				if got := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); got.Definition.Type != "" || got.LatestLaunch().RoleType != kind {
					t.Fatalf("launch kind was not recorded separately from the plan: %+v", got)
				}
				return attempt
			}
			run("work", tc.builderKind, report.Facts{Summary: "Build the widget", Commit: head,
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}})
			work := apitest.TaskSlotIn(t, f.Workflow(t), "work").Key
			if tc.checker != "" {
				facts := report.Facts{Summary: "Checked the widget", Verdict: "pass", Commit: head}
				if tc.checker == "reviewer" {
					facts.Body = "{}"
				}
				check := run("check", tc.checkerKind, facts)
				if tc.retypeTask != "" {
					for _, task := range tasks {
						if task["id"] == tc.retypeTask {
							task["type"] = "review"
						}
					}
					edit := core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
						Method: http.MethodPost, Pattern: "/api/v1/artifacts/" + artifact + "/edits",
					}})
					apitest.WantStatus(t, "the current architect edits the plan", f.Serve(f.Request(t, *edit, testserver.TourRequest{
						As: architect,
						Body: map[string]any{"ops": []map[string]string{
							{"op": "replace", "find": "Widget plan.", "with": "Plan for the example widget."},
						}},
					}, "")), http.StatusOK)
					selectPlan(2)
				}
				observed := apitest.TaskAttemptIn(t, f.Workflow(t), check)
				if observed.Report == nil || observed.LatestLaunch().RoleType != tc.checkerKind {
					t.Fatalf("the active result no longer has the original check launch: %+v", observed)
				}
				if got := slices.Contains(observed.Independent, work); got == tc.hold {
					t.Errorf("the check's independent inputs are %v, want it to attest %q: %t", observed.Independent, work, !tc.hold)
				}
			}
			gate := apiMoveDelivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
			result, err := gate.ResultsAt(t.Context(), f.Issue.Key, head, apitest.SettlementRepo, "", apitest.SettlementPull)
			if err != nil || !result.Read {
				t.Fatalf("merge evidence was unreadable: %+v, %v", result, err)
			}
			readiness := convertedGateReadiness(f.Issue.Key, head, apitest.SettlementPull, result)
			t.Logf("merge readiness: %+v, evidence: %+v", readiness, result)
			if tc.hold {
				missing := slices.ContainsFunc(result.MissingEvidence, func(item workflowstore.MissingEvidence) bool {
					return item.Kind == "independent_pass" && item.Task == work && item.Input == work && item.Slug == "work" && item.Expected == head
				})
				if !missing || readiness.Ready || readiness.Reason != mergebot.LeftOutIssueResultsNotPassed ||
					!slices.Contains(result.Failing, "independent_pass:work") {
					t.Fatalf("want merge held for an independent pass on %s at %s, got %+v", work, head, result)
				}
			} else if !readiness.Ready || len(result.Failing) != 0 || len(result.MissingEvidence) != 0 {
				t.Fatalf("want a passing merge gate, got %+v", result)
			}
		})
	}
}

func TestTaskMergeGateKeepsTheAuthoredPullBindingAfterRetro(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t)
	doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md",
		":::plan_task{#join}\nJoin the work.\n:::\n\n:::plan_task{#review}\nReview the work.\n:::\n\n"+
			":::plan_task{#other}\nPrepare the other work.\n:::\n")
	planID := uuid.NewString()
	reviewToProducer := false
	selectPlan := func(version int, reviewMerges bool) {
		t.Helper()
		reviewTask := apitest.ReviewOfJoin("review")
		reviewTask["merges"] = reviewMerges
		if reviewToProducer {
			reviewTask["role"] = "implementer"
			delete(reviewTask, "merges")
		}
		apitest.WantStatus(t, "select the owner plan", f.Call(t, http.MethodPut, "/plans/"+planID, f.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": version,
			"tasks": []map[string]any{apitest.JoinedTask(), reviewTask, {"id": "other", "role": "implementer", "merges": false}},
		}), http.StatusOK)
	}
	selectPlan(1, false)
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), apitest.SettlementRepo)
	if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	join := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "join"))
	f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	review := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "review"))
	reviewer := f.Worker(t, "session-gate-reviewer")
	binding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
	if _, err := f.Database.Pool.Exec(t.Context(), `
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
		values ($1, $2, 'alice', 1, 'APPROVED', $3, clock_timestamp(), true)`,
		apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead); err != nil {
		t.Fatal(err)
	}
	gate := apiMoveDelivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
	beforeReport, err := gate.ResultsAt(t.Context(), f.Issue.Key, apitest.TaskWorkflowHead, apitest.SettlementRepo, "", apitest.SettlementPull)
	if err != nil || !slices.Contains(beforeReport.Failing, "task_check:review") {
		t.Fatalf("a person's GitHub approval substituted for the authored review: %+v, err=%v", beforeReport, err)
	}
	originalReview := f.ReportReview(t, review, binding, reviewer, "pass")
	requireGatePass := func(stage string) {
		t.Helper()
		state, err := gate.ResultsAt(t.Context(), f.Issue.Key, apitest.TaskWorkflowHead, apitest.SettlementRepo, "", apitest.SettlementPull)
		if err != nil || !state.Read || !state.AcceptancePassed || len(state.Failing) != 0 {
			t.Fatalf("merge gate %s = %+v, err=%v, want the authored binding and its independent review", stage, state, err)
		}
	}
	requireGatePass("before retro")
	slots := generatedRoleSlots(f.Workflow(t), "join", "review")
	index := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == "retro" })
	if index < 0 {
		t.Fatalf("the current review started no generated retro: %+v", slots)
	}
	retro := testserver.TakeGeneratedRolesTask(t, f, slots[index])
	worker := f.Worker(t, "session-gate-retro")
	retroBinding := uuid.NewString()
	apitest.WantStatus(t, "confirm the daemon's generated retro launch",
		f.Call(t, http.MethodPut, "/runs/"+retro+"/launches/1"+apitest.DurableReportBind,
			f.Daemon, map[string]any{"team_run": f.Team, "session": worker.Token, "binding_id": retroBinding, "agent_key": worker.Token,
				"role_type": "review", "repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull,
				"revision": apitest.TaskWorkflowHead, "readiness_revision": f.LaunchRevision(t, retro)}), http.StatusOK)
	f.ReportFor(t, retro, retroBinding, worker, report.Facts{Summary: "Retro complete"})
	requireGatePass("after retro")

	requireBindingRefusal := func(stage string) {
		t.Helper()
		state, err := gate.ResultsAt(t.Context(), f.Issue.Key, apitest.TaskWorkflowHead, apitest.SettlementRepo, "", apitest.SettlementPull)
		if err != nil || !state.Read || state.AcceptancePassed || !slices.Equal(state.Failing, []string{"task_pull_request_binding"}) {
			t.Fatalf("merge gate %s = %+v, err=%v, want a pull binding refusal", stage, state, err)
		}
	}
	apitest.EditToVersion(t, f.Handler, doc.ID, 2, map[string]any{"op": "replace", "find": "Review the work.", "with": "Review the joined work."})
	selectPlan(2, true)
	requireBindingRefusal("after selecting a second merge owner")
	apitest.EditToVersion(t, f.Handler, doc.ID, 3, map[string]any{"op": "replace", "find": "Review the joined work.", "with": "Review the work."})
	selectPlan(3, false)
	requireGatePass("after restoring the original merge intent")
	if standing := apitest.TaskAttemptIn(t, f.Workflow(t), review); !standing.PassStands || standing.Report == nil || standing.Report.ID != originalReview.ID {
		t.Fatalf("reselection replaced the original exact review: %+v", standing)
	}
	apitest.EditToVersion(t, f.Handler, doc.ID, 4, map[string]any{"op": "replace", "find": "Review the work.", "with": "Keep the original independent result."})
	reviewToProducer = true
	selectPlan(4, false)
	requireGatePass("after relabeling the original review with no authored output")

	other := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "other"))
	otherWorker := f.Worker(t, "session-other-producer")
	f.ReportFor(t, other, f.ConfirmAt(t, other, otherWorker, apitest.TaskWorkflowHead), otherWorker, report.Facts{
		Summary: "The other producer also claims the pull", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	requireBindingRefusal("after a nonmerging producer explicitly claims the same pull")
}

func TestGeneratedMergerCarriesTheGateVerifiedForwardMerge(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	h := mergewindowtest.NewHarness(t, f.Database)
	repo := mergewindowtest.Repo
	rig.ServeTaskPullIdentity(repo, apitest.SettlementPull)
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
	forward := h.Origin.SHA("m_apart")
	worktree := h.Origin.Clone(t)
	checked := h.Origin.Git(t, worktree, "rev-parse", forward+"^2")
	base := h.Origin.SHA("main")
	h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, base, repo)
	readHead := func(head string) {
		t.Helper()
		apitest.WriteHead(t, f.Database, repo, apitest.SettlementPull, head, "open", f.Issue.Key)
		h.Exec(`update pull_request_heads set attribution_complete = true,
			verified_head_repository = repo, verified_repository_head_sha = head_sha, verified_repository_event_at = event_at
			where repo = $1 and number = $2 and issue_key = $3`, repo, apitest.SettlementPull, f.Issue.Key)
	}
	f.SetPlan(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"),
		map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"review"}})
	readHead(checked)
	confirm := func(attempt string, worker testserver.TourCaller, head string) {
		t.Helper()
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm the exact current pull head", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
			"repository": repo, "pull_request": apitest.SettlementPull, "revision": head, "readiness_revision": f.LaunchRevision(t, attempt),
		}), http.StatusOK)
		if head != checked {
			return
		}
		facts := report.Facts{Summary: "Work finished", Verdict: "pass", Commit: checked}
		if worker.Token == "session-forward-reviewer" {
			facts.Body = "{}"
		}
		f.ReportFor(t, attempt, binding, worker, facts)
	}
	join := f.Take(t, "join", f.Team)
	confirm(join, f.Worker(t, "session-forward-joiner"), checked)
	review := f.Take(t, "review", f.Team)
	confirm(review, f.Worker(t, "session-forward-reviewer"), checked)
	owner := f.Worker(t, "session-forward-architect")
	apitest.WantStatus(t, "the daemon names the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	accept := f.Take(t, "accept", f.Team)
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the acceptance on the shared revision without a pull assignment", f.Call(t, http.MethodPut,
		"/runs/"+accept+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": owner.Token, "binding_id": binding, "agent_key": owner.Token,
			"repository": repo, "revision": checked, "readiness_revision": f.LaunchRevision(t, accept),
		}), http.StatusOK)
	f.ReportFor(t, accept, binding, owner, report.Facts{Summary: "Accepted the joined work", Verdict: "pass", Commit: checked})
	accepted := apitest.TaskAttemptIn(t, f.Workflow(t), accept)
	launch := accepted.LatestLaunch()
	if !accepted.PassStands || accepted.Report == nil || accepted.Report.Commit != checked ||
		launch == nil || launch.Session != owner.Token || launch.Placement == nil || launch.Placement.PullRequest != 0 ||
		!slices.Equal(accepted.Inputs, []workflowstore.AttemptInput{{Attempt: review}}) {
		t.Fatalf("acceptance did not stand on the exact reviewer input and shared revision without a pull: %+v", accepted)
	}
	if slots := generatedRoleSlots(f.Workflow(t), "join", "review", "accept"); len(slots) != 2 {
		t.Fatalf("same-head review did not qualify both generated tasks: %+v", slots)
	}
	deps := (*api.ServerDepsForTest(f.Served))
	deps.GitHub = h.GitHubClient()
	gate := apiMoveDelivery.NewGateReader(deps, h.Evaluator.Worker)
	ordinary := h.Origin.Commit(t, worktree, checked, "ordinary change", map[string]string{"ordinary.txt": "new code\n"})
	h.Origin.Push(t, worktree, ordinary)
	readHead(ordinary)
	if result, err := gate.ResultsAt(t.Context(), f.Issue.Key, ordinary, repo, base, apitest.SettlementPull); err != nil || result.AcceptancePassed {
		t.Fatalf("the gate carried a pass over an ordinary commit: %+v, %v", result, err)
	}
	if slots := generatedRoleSlots(f.Workflow(t), "join", "review", "accept"); len(slots) != 0 {
		t.Fatalf("the ordinary commit made generated work ready: %+v", slots)
	}
	readHead(forward)
	if slots := generatedRoleSlots(f.Workflow(t), "join", "review", "accept"); len(slots) != 0 {
		t.Fatalf("the forward head was trusted before the gate verified it: %+v", slots)
	}
	if result, err := gate.ResultsAt(t.Context(), f.Issue.Key, forward, repo, base, apitest.SettlementPull); err != nil ||
		!result.AcceptancePassed || len(result.Failing) != 0 {
		t.Fatalf("the gate fixture did not verify the actual base merge: %+v, %v", result, err)
	}
	after := f.Workflow(t)
	if slots := generatedRoleSlots(after, "join", "review", "accept"); len(slots) != 2 || !slots[0].Ready || !slots[1].Ready {
		t.Fatalf("verified forward merge did not carry the needs-only acceptance into merger and retro readiness: %+v", slots)
	}
	if got := apitest.TaskSlotIn(t, after, "review"); got.Ready || got.Attempt != review {
		t.Fatalf("verified forward merge reopened the existing review: %+v", got)
	}
	if _, err := gate.ResultsAt(t.Context(), f.Issue.Key, forward, repo, base, apitest.SettlementPull); err != nil {
		t.Fatalf("repeat the same verified pair: %v", err)
	}
	if replay := f.Workflow(t); replay.Revision != after.Revision {
		t.Fatalf("replaying the same proof moved the issue revision from %d to %d", after.Revision, replay.Revision)
	}
	slots := generatedRoleSlots(after, "join", "review", "accept")
	index := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" })
	if index < 0 {
		t.Fatalf("verified forward merge produced no merger: %+v", slots)
	}
	merger := slots[index]
	attempt := testserver.TakeGeneratedRolesTask(t, f, merger)
	recordDefaultBranch := func(branch string) {
		t.Helper()
		if changed := h.Exec(`update merge_window_repositories set default_branch = $2, read_at = clock_timestamp() where repo = $1`, repo, branch); changed.RowsAffected() != 1 {
			t.Fatalf("record %s as the default branch of %s: changed %d rows", branch, repo, changed.RowsAffected())
		}
	}
	recordDefaultBranch("trunk")
	if after := f.Workflow(t); apitest.TaskSlotIn(t, after, merger.ID).LaunchReady {
		t.Fatal("the merger kept its proof after the default branch changed at the same revision")
	}
	recordDefaultBranch("main")
	if after := f.Workflow(t); !apitest.TaskSlotIn(t, after, merger.ID).LaunchReady {
		t.Fatal("the merger did not regain its proof on the original default branch and revision")
	}
	confirm(attempt, f.Worker(t, "session-forward-merger"), forward)
	h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, ordinary, repo)
	if after := f.Workflow(t); apitest.TaskSlotIn(t, after, merger.ID).LaunchReady {
		t.Fatal("the merger kept its proof after the repository's recorded default-base revision changed")
	}
}

func generatedRoleSlots(workflow workflowstore.TaskWorkflow, authored ...string) []workflowstore.TaskSlot {
	var slots []workflowstore.TaskSlot
	for _, slot := range workflow.Tasks {
		if !slices.Contains(authored, slot.ID) && !slot.Cancelled {
			slots = append(slots, slot)
		}
	}
	return slots
}

type recordedAttempt struct {
	task, kind, role, agent, session, model, result, start, end string
	pull, rating                                                int
	reason                                                      string
}

type recordsIssue struct {
	testserver.TaskSettlementFixture
	plan  report.StepPlanDocument
	trace map[string]recordedAttempt
}

func newRecordsIssue(t *testing.T, heads map[int]string, tasks ...map[string]any) *recordsIssue {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	text := ""
	for _, task := range tasks {
		text += fmt.Sprintf(":::plan_task{#%s}\nDo %[1]s.\n:::\n\n", task["id"])
	}
	doc := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", text)
	apitest.WantStatus(t, "select the architect's plan", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1, "tasks": tasks,
	}), http.StatusOK)
	r := &recordsIssue{TaskSettlementFixture: testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString(),
		Settler: apiMoveDelivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(rig.Served)), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})},
		plan: report.StepPlanDocument{ArtifactID: doc.ID, Version: 1}, trace: map[string]recordedAttempt{}}
	if _, err := r.Database.Pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}
	for number, head := range heads {
		if number != apitest.SettlementPull {
			rig.ServeTaskPullIdentity(apitest.SettlementRepo, number)
		}
		r.openPull(t, number, head)
	}
	return r
}

func (r *recordsIssue) openPull(t *testing.T, number int, head string) {
	t.Helper()
	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, number, head, "open", r.Issue.Key)
	if _, err := r.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, number, r.Issue.Key); err != nil {
		t.Fatal(err)
	}
	apitest.VerifyFixturePullRepository(t, r.Database, apitest.SettlementRepo, number)
}

func (r *recordsIssue) launch(t *testing.T, attempt, task, kind, role string, pull int, head string) (testserver.TourCaller, string) {
	t.Helper()
	worker := r.Worker(t, "session-records-"+uuid.NewString())
	binding := uuid.NewString()
	body := map[string]any{"team_run": r.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
		"repository": apitest.SettlementRepo, "readiness_revision": r.LaunchRevision(t, attempt)}
	if pull != 0 {
		body["pull_request"], body["revision"] = pull, head
	}
	apitest.WantStatus(t, "launch "+task, r.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, r.Daemon, body), http.StatusOK)
	ran := "model-of-" + task
	apitest.WantStatus(t, "record the model that ran "+task, r.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1/execution", r.Daemon,
		map[string]any{"team_run": r.Team, "binding_id": binding, "execution_model": ran}), http.StatusOK)
	r.trace[attempt] = recordedAttempt{task: task, kind: kind, role: role, agent: worker.Token, session: worker.Token, model: ran, start: head, pull: pull}
	return worker, binding
}

func (r *recordsIssue) finish(t *testing.T, attempt, binding string, worker testserver.TourCaller, facts report.Facts) {
	t.Helper()
	r.ReportFor(t, attempt, binding, worker, facts)
	traced := r.trace[attempt]
	traced.result, traced.end = "passed", facts.Commit
	if facts.PullRequest != nil {
		traced.pull = facts.PullRequest.Number
	}
	if facts.Rating != nil {
		traced.rating, traced.reason = *facts.Rating, *facts.RatingReason
	}
	r.trace[attempt] = traced
}

func (r *recordsIssue) take(t *testing.T, task string) string {
	t.Helper()
	return testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), task))
}

func (r *recordsIssue) deliver(t *testing.T, source, review string, pull int, head, merge string, rated *report.Facts) {
	t.Helper()
	reported := &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: pull}
	work := r.take(t, source)
	worker, binding := r.launch(t, work, source, "step", "implementer", pull, head)
	r.finish(t, work, binding, worker, report.Facts{Summary: "Work ready", Commit: head, Body: "{}", PullRequest: reported})
	reviewed := r.take(t, review)
	worker, binding = r.launch(t, reviewed, review, "step", "reviewer", pull, head)
	r.finish(t, reviewed, binding, worker, report.Facts{Summary: "Review pass", Verdict: "pass", Commit: head, Body: "{}"})
	r.merge(t, source, pull, head, merge, rated)
}

func (r *recordsIssue) merge(t *testing.T, source string, pull int, head, merge string, rated *report.Facts) {
	t.Helper()
	workflow := r.Workflow(t)
	served := apitest.TaskSlotIn(t, workflow, source).Key
	var merger, retro workflowstore.TaskSlot
	for _, slot := range workflow.Tasks {
		if slot.Serves == nil || *slot.Serves != served || slot.Cancelled {
			continue
		}
		switch slot.Role {
		case "merger":
			merger = slot
		case "retro":
			retro = slot
		}
	}
	if !merger.Ready || !retro.Ready {
		t.Fatalf("the passing review of %s made ready merger %+v and retro %+v, want both", source, merger, retro)
	}
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, merger)
	worker, binding := r.launch(t, attempt, merger.ID, "merge", "merger", pull, head)
	now := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), r.Database.Pool, api.ServerDepsForTest(r.Served).Events, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.SettlementRepo, Number: pull, HeadSHA: head, HeadRef: "legion/" + r.Issue.Key + "-" + source,
		BaseRef: "main", IssueKey: &r.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
		State: "merged", MergeCommitSHA: merge, MergedAt: &now, EventAt: &now, CheckedAt: &now,
		VerifiedHeadRepository: apitest.SettlementRepo,
	})); err != nil {
		t.Fatal(err)
	}
	r.finish(t, attempt, binding, worker, report.Facts{Summary: "Merged", Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: pull, MergeCommit: merge}})
	attempt = testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, retro)
	worker, binding = r.launch(t, attempt, retro.ID, "retro", "retro", 0, "")
	traced := r.trace[attempt]
	traced.pull, traced.start = pull, head
	r.trace[attempt] = traced
	facts := report.Facts{Summary: "Looked back at the plan"}
	if rated != nil {
		facts.Rating, facts.RatingReason = rated.Rating, rated.RatingReason
	}
	r.finish(t, attempt, binding, worker, facts)
}

func (r *recordsIssue) requireRead(t *testing.T) {
	t.Helper()
	request := r.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet,
		Pattern: "/api/v1/issues/" + r.Issue.Key + "/steps"}}), testserver.TourRequest{As: testserver.TourPerson("alice")}, "")
	read := apitest.DecodeBody[model.IssueSteps](t, apitest.WantStatus(t, "read the issue", r.Serve(request), http.StatusOK))
	listed := map[string]bool{}
	for _, task := range read.Tasks {
		for _, step := range task.Steps {
			listed[step.ID] = true
			want, launched := r.trace[step.ID]
			if !launched {
				t.Errorf("the read lists %s, which no launch of the trace made: %s", step.ID, apitest.AsJSON(t, step))
				continue
			}
			got := recordedAttempt{task: step.Task, kind: step.Kind, role: step.Role, agent: step.Agent, session: step.Session,
				model: step.Model, result: step.Result, start: recordedValue(step.StartCommit), end: recordedValue(step.EndCommit),
				pull: recordedValue(step.PullRequest), rating: recordedValue(step.Rating), reason: recordedValue(step.RatingReason)}
			if got.pull != 0 && recordedValue(step.Repo) != apitest.SettlementRepo {
				got.pull = -got.pull
			}
			if got != want {
				t.Errorf("the read gives attempt %s as %+v, want %+v from its launch and report", step.ID, got, want)
			}
			if step.PlanDocument == nil || *step.PlanDocument != r.plan || step.StartedAt == nil || step.EndedAt == nil || step.EndedAt.Before(*step.StartedAt) {
				t.Errorf("the read gives attempt %s plan %+v from %v to %v, want version %+v and an end after its start",
					step.ID, step.PlanDocument, step.StartedAt, step.EndedAt, r.plan)
			}
		}
	}
	for attempt, want := range r.trace {
		if !listed[attempt] {
			t.Errorf("the read omits attempt %s, %+v", attempt, want)
		}
	}
}

func recordedValue[T any](value *T) T {
	var none T
	if value == nil {
		return none
	}
	return *value
}

func TestTheIssueReadTakesEachAttemptFromItsLaunchAndItsReport(t *testing.T) {
	t.Parallel()
	const launched, pushed, merge = apitest.TaskWorkflowHead, apitest.LifecycleNextHead, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pull := apitest.SettlementPull
	r := newRecordsIssue(t, map[int]string{pull: launched},
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	work := r.take(t, "work")
	worker, binding := r.launch(t, work, "work", "step", "implementer", pull, launched)
	r.finish(t, work, binding, worker, report.Facts{Summary: "Work ready", Commit: pushed, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: pull}})
	r.openPull(t, pull, pushed)

	test := r.take(t, "test")
	worker, binding = r.launch(t, test, "test", "step", "tester", pull, pushed)
	r.PublishAt(t, pushed, nil, *apiMoveDelivery.NewCheckStateAtForTest(apiMoveDelivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: "yes", Version: 1}))
	tested := report.Facts{Summary: "Tests pass", Verdict: "pass", Commit: pushed, Body: "{}"}
	rated := tested
	rated.Rating, rated.RatingReason = new(2), new("The tests came late.")
	apitest.WantStatus(t, "refuse a rating from the tester", r.Submit(t, test, binding, worker, rated), http.StatusBadRequest)
	r.finish(t, test, binding, worker, tested)

	review := r.take(t, "review")
	worker, binding = r.launch(t, review, "review", "step", "reviewer", pull, pushed)
	r.finish(t, review, binding, worker, report.Facts{Summary: "Review pass", Verdict: "pass", Commit: pushed, Body: "{}"})
	r.merge(t, "work", pull, pushed, merge, &report.Facts{Rating: new(5), RatingReason: new("The plan fit the work.")})
	r.requireRead(t)
}

func TestTheIssueReadKeepsBothDeliveriesAndEachRetrosOwnRating(t *testing.T) {
	t.Parallel()
	first, second := apitest.SettlementPull, apitest.SettlementPull+1
	const firstHead, secondHead = apitest.TaskWorkflowHead, "fedcba9876543210fedcba9876543210fedcba98"
	r := newRecordsIssue(t, map[int]string{first: firstHead, second: secondHead},
		map[string]any{"id": "left", "role": "implementer", "merges": true},
		map[string]any{"id": "right", "role": "implementer", "merges": true},
		map[string]any{"id": "left-review", "role": "reviewer", "attests": []string{"left"}},
		map[string]any{"id": "right-review", "role": "reviewer", "attests": []string{"right"}})
	r.deliver(t, "left", "left-review", first, firstHead, strings.Repeat("a", 40),
		&report.Facts{Rating: new(4), RatingReason: new("The split kept each merge small.")})
	r.deliver(t, "right", "right-review", second, secondHead, strings.Repeat("c", 40), nil)
	r.requireRead(t)
}
