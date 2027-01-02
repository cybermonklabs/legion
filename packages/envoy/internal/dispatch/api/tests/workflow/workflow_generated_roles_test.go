//go:build testhooks

package workflow_test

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
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestAnExplicitlyMergingAttesterGetsDutiesForItsInputPull(t *testing.T) {
	t.Parallel()
	const head = apitest.TaskWorkflowHead
	for _, role := range []struct {
		name, kind string
	}{
		{name: "tester", kind: "testing"},
		{name: "repo-checker", kind: "implementation"},
	} {
		for _, namesPull := range []bool{true, false} {
			name := role.name + "/launch_pull"
			if namesPull {
				name = role.name + "/reported_pull"
			}
			waitForScope := role.kind == "testing" && !namesPull
			if waitForScope {
				name += "_after_checks"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f := testserver.NewTaskSettlementFixture(t,
					map[string]any{"id": "work", "role": "implementer", "merges": false},
					map[string]any{"id": "check", "role": role.name, "type": role.kind, "attests": []string{"work"}, "merges": true})
				apitest.SeedExec(t, f.Database, "record the protected branch", `
					insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
				apitest.SeedExec(t, f.Database, "attribute the input pull request", `
					update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`,
					apitest.SettlementRepo, apitest.SettlementPull)
				pull := &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}
				work, writer := f.Take(t, "work", f.Team), f.Worker(t, "session-write-the-change")
				f.ReportFor(t, work, f.ConfirmAt(t, work, writer, head), writer,
					report.Facts{Summary: "Built the change", Commit: head, Body: "{}", PullRequest: pull})

				check, tester := f.Take(t, "check", f.Team), f.Worker(t, "session-check-the-change")
				binding := report.Binding{TeamRun: f.Team, BindingID: uuid.NewString(), Session: tester.Token, AgentKey: tester.Token,
					Repository: pull.Repository, PullRequest: pull.Number, Revision: head, RoleType: role.kind, ReadinessRevision: f.LaunchRevision(t, check)}
				apitest.WantStatus(t, "bind the attester to the work's pull request",
					f.Call(t, http.MethodPut, "/runs/"+check+"/launches/1"+apitest.DurableReportBind, f.Daemon, binding), http.StatusOK)
				if !waitForScope {
					f.PublishAt(t, head, nil)
				}
				facts := report.Facts{Summary: "The implementation passes", Commit: head, Verdict: "pass"}
				if role.name == "tester" {
					facts.Body = "{}"
				}
				if namesPull {
					facts.PullRequest = pull
				}
				f.ReportFor(t, check, binding.BindingID, tester, facts)
				if waitForScope {
					if pending := apitest.TaskAttemptIn(t, f.Workflow(t), check); pending.Decision != report.TaskWaiting {
						t.Fatalf("the tester must wait for its assigned check scope, got %q", pending.Decision)
					}
					f.PublishAt(t, head, nil)
				}

				w, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				checked, input := w.Attempt(check), w.Attempt(work)
				if !checked.PassStands || !slices.Contains(checked.Independent, input.TaskKey) {
					t.Fatalf("the attester must have passed its input independently: %+v", checked)
				}
				var duties []string
				for _, slot := range w.Tasks {
					if slot.Ready && slot.Serves != nil && *slot.Serves == checked.TaskKey {
						duties = append(duties, slot.Role)
					}
				}
				slices.Sort(duties)
				if !slices.Equal(duties, []string{"merger", "retro"}) {
					t.Errorf("the attester of the same pull must get a ready merger and retrospective, got %v", duties)
				}
			})
		}
	}
}

func TestGeneratedMergerTakeUsesRecordedIssueRepositoryWithoutPull(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestGeneratedMergerAndRetroKeepTheirReportRulesAcrossLaunchTypes(t *testing.T) {
	t.Parallel()
	for _, roleType := range []string{"", "design", "planning", "implementation", "joining", "testing", "review", "reviewing", "security"} {
		t.Run(fmt.Sprintf("role_type=%q", roleType), func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t,
				map[string]any{"id": "work", "role": "implementer", "merges": true},
				map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
			source := nextChangeWork{head: apitest.TaskWorkflowHead, pull: apitest.SettlementPull, merge: strings.Repeat("a", 40)}
			openNextChangePulls(t, f, source)
			work, binding, implementer := source.launch(t, f, "work", "session-generated-type-implementer")
			f.ReportFor(t, work, binding, implementer, source.published("Work ready"))
			review, binding, reviewer := source.launch(t, f, "review", "session-generated-type-reviewer")
			f.ReportReview(t, review, binding, reviewer, "pass")
			ready := generatedRoleSlots(f.Workflow(t), "work", "review")
			for _, role := range []string{"retro", "merger"} {
				t.Run(role, func(t *testing.T) {
					index := slices.IndexFunc(ready, func(slot workflowstore.TaskSlot) bool { return slot.Role == role })
					if index < 0 || !ready[index].Ready {
						t.Fatalf("no ready generated %s: %+v", role, ready)
					}
					attempt := testserver.TakeGeneratedRolesTask(t, f, ready[index])
					worker, binding := f.Worker(t, "session-generated-type-"+role), uuid.NewString()
					launch := report.Binding{TeamRun: f.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding,
						Repository: apitest.SettlementRepo, Revision: source.head, PullRequest: source.pull,
						RoleType: roleType, ReadinessRevision: f.LaunchRevision(t, attempt)}
					apitest.WantStatus(t, "confirm the generated "+role,
						f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, launch), http.StatusOK)
					facts := report.Facts{Summary: "Completed the retrospective"}
					if role == "merger" {
						source.merged(t, f)
						facts = report.Facts{Summary: "Merged the assigned pull", Commit: source.head,
							PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: source.pull, MergeCommit: source.merge}}
					}
					receipt := f.ReportFor(t, attempt, binding, worker, facts)
					saved := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
					if saved.Report == nil || saved.Report.ID != receipt.ID || saved.Report.Commit != facts.Commit ||
						saved.LatestLaunch() == nil || saved.LatestLaunch().RoleType != roleType || saved.Decision != report.TaskPass {
						t.Fatalf("generated %s did not record a passing report at its bound launch: %+v", role, saved)
					}
					t.Logf("generated %s: role_type=%q commit=%q decision=%s", role, roleType, receipt.Commit, saved.Decision)
				})
			}
		})
	}
}

// Both checks can run together, and the duties wait for the architect's acceptance.
func TestTheDefaultPlansMergerAndRetroWaitForAcceptance(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "planner", "role": "planner", "type": "planning"},
		map[string]any{"id": "implementer", "role": "implementer", "type": "implementation", "needs": []string{"planner"}},
		map[string]any{"id": "tester", "role": "tester", "type": "testing", "needs": []string{"implementer"}, "attests": []string{"implementer"}},
		map[string]any{"id": "reviewer", "role": "reviewer", "type": "review", "needs": []string{"implementer"}, "attests": []string{"implementer"}},
		map[string]any{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"tester", "reviewer"}})
	if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
	start := func(task string, worker testserver.TourCaller) (string, string) {
		t.Helper()
		attempt := f.Take(t, task, f.Team)
		return attempt, f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	}
	finish := func(task string, worker testserver.TourCaller, facts report.Facts) string {
		t.Helper()
		attempt, binding := start(task, worker)
		f.ReportFor(t, attempt, binding, worker, facts)
		return attempt
	}
	duties := func() []workflowstore.TaskSlot {
		slots := f.Workflow(t).Tasks
		return slices.DeleteFunc(slots, func(slot workflowstore.TaskSlot) bool {
			return slot.Role != "merger" && slot.Role != "retro"
		})
	}
	held := func(task string) {
		t.Helper()
		if slot := apitest.TaskSlotIn(t, f.Workflow(t), task); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
			t.Fatalf("%s can start before its prerequisites settled: %+v", task, slot)
		}
	}
	held("implementer")
	finish("planner", f.Worker(t, "session-default-planner"), report.Facts{Summary: "Planned the change", Body: "{}"})
	held("tester")
	held("reviewer")
	finish("implementer", f.Worker(t, "session-default-implementer"), report.Facts{Summary: "The change is ready", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	tester, reviewer := f.Worker(t, "session-default-tester"), f.Worker(t, "session-default-reviewer")
	testerID, testBinding := start("tester", tester)
	reviewerID, reviewBinding := start("reviewer", reviewer)
	held("acceptance")
	f.PublishAt(t, apitest.TaskWorkflowHead, nil)
	f.ReportFor(t, testerID, testBinding, tester, report.Facts{Summary: "Tested the change", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	held("acceptance")
	f.ReportReview(t, reviewerID, reviewBinding, reviewer, "pass")
	for _, id := range []string{testerID, reviewerID} {
		if pass := apitest.TaskAttemptIn(t, f.Workflow(t), id); !pass.PassStands {
			t.Fatalf("the independent check did not stand: %+v", pass)
		}
	}
	for _, slot := range duties() {
		if slot.Ready || slot.LaunchReady || slot.Attempt != "" {
			t.Fatalf("%s could start while acceptance was pending: %+v", slot.Role, slot)
		}
	}
	architect := f.Worker(t, "session-default-architect")
	apitest.WantStatus(t, "the daemon names the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
	accepted := finish("acceptance", architect, report.Facts{Summary: "Accepted the change", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
	acceptance := apitest.TaskAttemptIn(t, f.Workflow(t), accepted)
	if !acceptance.PassStands || acceptance.Report == nil || acceptance.Report.ReceivedAt == nil {
		t.Fatalf("the architect's accepted report is missing: %+v", acceptance)
	}
	ready := slices.DeleteFunc(duties(), func(slot workflowstore.TaskSlot) bool { return !slot.Ready })
	roles := make([]string, 0, len(ready))
	for _, slot := range ready {
		roles = append(roles, slot.Role)
	}
	slices.Sort(roles)
	if !slices.Equal(roles, []string{"merger", "retro"}) {
		t.Fatalf("acceptance made %v ready, want one merger and one retro", roles)
	}
	for _, slot := range ready {
		attempt := testserver.TakeGeneratedRolesTask(t, f, slot)
		worker := f.Worker(t, "session-default-"+slot.Role)
		f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
		started := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
		if started.StartedAt == nil || started.StartedAt.Before(*acceptance.Report.ReceivedAt) ||
			len(started.Launches) != 1 || started.Launches[0].Session != worker.Token {
			t.Fatalf("%s did not start once after acceptance at %v: %+v", slot.Role, acceptance.Report.ReceivedAt, started)
		}
		apitest.WantStatus(t, "a second take cannot start "+slot.Role, f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", f.Daemon,
			apitest.TakeTaskBody(f.Team, uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict)
	}
}

func TestGeneratedRolesKeepTwoMergingTasksIndependent(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	contract := testserver.NewTourContract(t)
	for _, tc := range []struct {
		name string
		base string
	}{
		{name: "unprotected finalization", base: "integration"},
		{name: "protected finalization", base: "main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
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

func TestSeparateProtectedDeliveriesKeepTheirOwnDependencies(t *testing.T) {
	for _, tc := range []struct {
		name         string
		siblingFirst bool
	}{
		{name: "the input merges first"},
		{name: "the sibling merges first", siblingFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if found := checkSeparateProtectedDeliveries(t, tc.siblingFirst, ""); found != "" {
				t.Fatalf("protected delivery reported fault %q", found)
			}
		})
	}
}

type separateDeliveryFault string

const (
	omitReviewerDelivery separateDeliveryFault = "omitted reviewer-only delivery"
	suppressClose        separateDeliveryFault = "suppressed Dispatch close"
	suppressVerification separateDeliveryFault = "missing verification pass at the delivered merge"
	prematureClose       separateDeliveryFault = "premature Dispatch close"
	holdUnrelatedStart   separateDeliveryFault = "unrelated start held until verification passed"
)

func TestSeparateDeliveryVerificationControls(t *testing.T) {
	for _, fault := range []separateDeliveryFault{
		omitReviewerDelivery, suppressClose, suppressVerification, prematureClose, holdUnrelatedStart,
	} {
		t.Run(string(fault), func(t *testing.T) {
			if found := checkSeparateProtectedDeliveries(t, false, fault); found != fault {
				t.Fatalf("damaged delivery reported %q, want %q", found, fault)
			}
		})
	}
}

func checkSeparateProtectedDeliveries(t *testing.T, siblingFirst bool, fault separateDeliveryFault) separateDeliveryFault {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	rig.HoldSettlementRepository(t)
	rig.ServeTaskPullIdentity(apitest.SettlementRepo, apitest.SettlementPull+1)
	apitest.WantStatus(t, "register the plan's separate deliveries",
		f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
			"source": "default", "generation": 1,
			"tasks": []map[string]any{
				{"id": "first", "role": "implementer", "agent": "implement-first", "merges": true},
				{"id": "second", "role": "implementer", "agent": "implement-second", "merges": true},
				{"id": "review-second", "role": "reviewer", "agent": "review-second", "attests": []string{"second"}},
				{"id": "unrelated", "role": "reviewer"},
				{"id": "follow", "role": "design", "needs": []string{"first"}},
			},
		}), http.StatusOK)
	if _, err := f.Database.Pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}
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
	for _, slot := range observed.Tasks {
		if strings.HasPrefix(slot.Key, "generated/production/") {
			t.Fatalf("the protected merges exposed an automatic tester: %+v", slot)
		}
	}
	unrelated := apitest.TaskSlotIn(t, observed, "unrelated")
	if unrelated.Attempt == "" {
		return holdUnrelatedStart
	}
	unrelatedAttempt := apitest.TaskAttemptIn(t, observed, unrelated.Attempt)
	if unrelatedAttempt.LatestLaunch() == nil {
		return holdUnrelatedStart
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
	if fault == suppressVerification {
		testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, "d1")
		return suppressVerification
	}
	passAfterMerge(t, f, "d1", second.landed)
	if fault != suppressClose {
		requireVerifiedCloseOnce(t, close)
	}
	state := close.CloseState(t, close.Daemon)
	if state.State != "closed" || state.Disposition == nil || *state.Disposition != "verified" || close.Events(t, "issue.closed") != 1 {
		return suppressClose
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
	t.Parallel()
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
			t.Parallel()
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
		t.Parallel()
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

func TestAPlanVersionWhoseChecksWaitOnEachOthersDeliveryIsRefusedNamingTheCycle(t *testing.T) {
	t.Parallel()
	const prior = ":::plan_task{#retained}\nReview the unrelated work.\n:::\n"
	var document strings.Builder
	document.WriteString(prior)
	for _, id := range []string{"a", "ma", "u", "t", "b", "mb", "ua", "ub", "ta", "tb"} {
		fmt.Fprintf(&document, "\n:::plan_task{#%s}\nCarry out task %s.\n:::\n", id, id)
	}
	kept := map[string]any{"id": "retained", "role": "reviewer"}
	a, b := apitest.GraphTask("a"), apitest.GraphTask("b")
	ma := map[string]any{"id": "ma", "role": "merger", "needs": []string{"a"}, "merges": true}
	mb := map[string]any{"id": "mb", "role": "merger", "needs": []string{"b"}, "merges": true}
	u := map[string]any{"id": "u", "role": "planner", "needs": []string{"ma"}}
	ua := map[string]any{"id": "ua", "role": "planner", "needs": []string{"ma"}}
	ub := map[string]any{"id": "ub", "role": "planner", "needs": []string{"mb"}}
	check := map[string]any{"id": "t", "role": "reviewer", "needs": []string{"a", "u"}, "attests": []string{"a"}}
	ta := map[string]any{"id": "ta", "role": "reviewer", "needs": []string{"ub"}, "attests": []string{"a"}}
	tb := map[string]any{"id": "tb", "role": "reviewer", "needs": []string{"ua"}, "attests": []string{"b"}}
	for _, writer := range []string{"architect_session", "daemon_relay"} {
		t.Run(writer, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", prior, document.String())
			team := testserver.ActivateTaskTeam(t, rig)
			architect := rig.Worker(t, "session-architect")
			custody := testserver.ReadDependencyWorkflow(t, rig).PlanCustody
			if custody == nil || custody.Attempt == "" || custody.TeamRun != team {
				t.Fatalf("fixture has no held plan attempt: %+v", custody)
			}
			path := "/plans/" + uuid.NewString()
			submit := func(t *testing.T, version int, tasks ...map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				body := map[string]any{"source": "owner", "plan_group": "owner", "generation": 1, "artifact_id": artifact,
					"version": version, "tasks": append([]map[string]any{kept}, tasks...)}
				caller := architect
				if writer == "daemon_relay" {
					body["plan_attempt"], body["architect_session"] = custody.Attempt, architect.Token
					caller = rig.Daemon
				}
				return rig.Call(t, http.MethodPut, path, caller, body)
			}
			apitest.WantStatus(t, "select the unrelated task", submit(t, 1), http.StatusOK)
			attempt := testserver.TakeDispositionTask(t, rig, apitest.TaskSlotIn(t, *readPlanRefusalWorkflow(t, rig), "retained"), team)
			rig.Confirm(t, attempt, team, rig.Worker(t, "session-retained-review"))
			before := readPlanRefusalWorkflow(t, rig)
			for _, row := range []struct {
				name, cycle string
				tasks       []map[string]any
			}{
				{"one merge", "u (ready) needs ma (delivered) needs t (ready) needs u (ready)",
					[]map[string]any{a, ma, u, check}},
				{"two merges", "ua (ready) needs ma (delivered) needs ta (ready) needs ub (ready) needs mb (delivered) needs tb (ready) needs ua (ready)",
					[]map[string]any{a, ma, ua, ta, b, mb, ub, tb}},
			} {
				t.Run(row.name, func(t *testing.T) {
					requirePlanInputReason(t, submit(t, 2, row.tasks...), "cycle of task dependencies through merge delivery: "+row.cycle)
					requirePlanRefusalWorkflowKept(t, rig, before)
				})
			}
			fixed := apitest.WithFields(check, map[string]any{"needs": []string{"a"}})
			apitest.WantStatus(t, "select the same merge after dropping the reviewer's wait on delivery", submit(t, 2, a, ma, u, fixed), http.StatusOK)
			after := readPlanRefusalWorkflow(t, rig)
			if after.Plan == nil || after.Plan.Document == nil || after.Plan.Document.Version != 2 ||
				!apitest.TaskSlotIn(t, *after, "a").Ready || apitest.TaskSlotIn(t, *after, "u").Ready {
				t.Fatalf("the corrected version did not make only the producer ready ahead of delivery: %+v", after)
			}
		})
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

func TestTaskMergeGateKeepsTheAuthoredPullBindingAfterRetro(t *testing.T) {
	t.Parallel()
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
	gate := apidelivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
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
	f.ReportFor(t, retro, f.ConfirmAt(t, retro, worker, apitest.TaskWorkflowHead), worker, report.Facts{Summary: "Retro complete"})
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
	t.Parallel()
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
			verified_head_repository = repo, verified_repository_head_sha = head_sha, verified_repository_event_at = event_at,
			verified_repository_pull_repository_id = pull_repository_id, verified_repository_pull_request_id = pull_request_id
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
	gate := apidelivery.NewGateReader(deps, h.Evaluator.Worker)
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

const inputPull = apitest.SettlementPull + 1

const apiPull = inputPull + 1

func joinedInputFixture(t *testing.T, tasks ...map[string]any) testserver.TaskSettlementFixture {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t, tasks...)
	holdInputPull(t, f, inputPull)
	return f
}

func holdInputPull(t *testing.T, f testserver.TaskSettlementFixture, pull int) {
	t.Helper()
	f.ServeTaskPullIdentity(apitest.SettlementRepo, pull)
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, pull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, pull)
	apitest.SeedExec(t, f.Database, "complete the attribution of the fixture's heads",
		`update pull_request_heads set attribution_complete = true where repo = $1 and issue_key = $2`, apitest.SettlementRepo, f.Issue.Key)
}

func passJoinedInputTasks(t *testing.T, f testserver.TaskSettlementFixture, tasks ...string) {
	t.Helper()
	for _, task := range tasks {
		pull := apitest.SettlementPull
		switch {
		case strings.HasPrefix(task, "runner"):
			pull = inputPull
		case strings.HasPrefix(task, "api"):
			pull = apiPull
		}
		_, pass := f.StartOn(t, task, apitest.SettlementRepo, pull, apitest.TaskWorkflowHead)
		pass()
	}
}

func passJoinedAcceptance(t *testing.T, f testserver.TaskSettlementFixture, task string) {
	t.Helper()
	owner := f.Worker(t, "session-architect")
	apitest.WantStatus(t, "the daemon names the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	attempt, binding := f.Take(t, task, f.Team), uuid.NewString()
	apitest.WantStatus(t, "launch "+task+" as the architect without a pull assignment", f.Call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
			"team_run": f.Team, "session": owner.Token, "binding_id": binding, "agent_key": owner.Token,
			"repository": apitest.SettlementRepo, "revision": apitest.TaskWorkflowHead, "readiness_revision": f.LaunchRevision(t, attempt),
		}), http.StatusOK)
	f.ReportFor(t, attempt, binding, owner, report.Facts{Summary: task + " is done", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
}

func joinAcceptancePassed(t *testing.T, f testserver.TaskSettlementFixture, when string) bool {
	t.Helper()
	result, err := apidelivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil).ResultsAt(t.Context(), f.Issue.Key,
		apitest.TaskWorkflowHead, apitest.SettlementRepo, "", apitest.SettlementPull)
	if err != nil || !result.Read {
		t.Fatalf("%s: the gate read %+v, err=%v", when, result, err)
	}
	return result.AcceptancePassed
}

func readyGeneratedRoles(t *testing.T, f testserver.TaskSettlementFixture, authored ...string) []string {
	t.Helper()
	var ready []string
	for _, slot := range generatedRoleSlots(f.Workflow(t), authored...) {
		if slot.Ready {
			ready = append(ready, slot.Role)
		}
	}
	slices.Sort(ready)
	return ready
}

// A join that attests its input checks that input itself, and the gate counts the join's pass as
// the input's independent pass. Once the review of the join passes, the merger and the retro of the
// join are ready. Control: the join that needs its input, whose review attests both.
func TestTheMergeOfAJoinThatChecksItsInputStartsAfterTheReviewOfTheJoin(t *testing.T) {
	t.Parallel()
	for _, edge := range []string{"attests", "needs"} {
		t.Run(edge, func(t *testing.T) {
			t.Parallel()
			review := map[string]any{"id": "join-review", "role": "reviewer", "attests": []string{"join"}}
			if edge == "needs" {
				review["attests"] = []string{"join", "runner"}
			}
			f := joinedInputFixture(t, map[string]any{"id": "runner", "role": "implementer", "merges": false},
				map[string]any{"id": "join", "role": "joiner", "merges": true, edge: []string{"runner"}}, review)
			authored := []string{"runner", "join", "join-review"}
			passJoinedInputTasks(t, f, "runner", "join")
			if ready := readyGeneratedRoles(t, f, authored...); len(ready) != 0 {
				t.Fatalf("before the review of the join, the generated tasks %v are ready, want none", ready)
			}
			passJoinedInputTasks(t, f, "join-review")
			if ready := readyGeneratedRoles(t, f, authored...); !slices.Equal(ready, []string{"merger", "retro"}) {
				t.Fatalf("after the review of the join, the ready generated tasks are %v, want the merger and the retro", ready)
			}
		})
	}
}

// After runner, its review, the join and the review of the join passed, a plan version adds accept,
// which needs runner's review, and gives runner a new id through transfers or keeps its id. The
// gate then asks for accept, which has not started, whether the join reaches runner by attests or
// by needs.
func TestAnAcceptanceAddedBesideARenameOfTheJoinsInputHoldsTheMerge(t *testing.T) {
	t.Parallel()
	for _, edge := range []string{"attests", "needs"} {
		for _, rename := range []bool{false, true} {
			name := edge
			if rename {
				name += "_renamed"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				plan := func(runner string, accept bool) []map[string]any {
					tasks := []map[string]any{
						{"id": runner, "role": "implementer", "merges": false},
						{"id": "runner-review", "role": "reviewer", "attests": []string{runner}},
						{"id": "join", "role": "joiner", "merges": true, edge: []string{runner}},
						{"id": "join-review", "role": "reviewer", "attests": []string{"join"}},
					}
					if accept {
						tasks = append(tasks, map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"runner-review"}})
					}
					return tasks
				}
				f := joinedInputFixture(t, plan("runner", false)...)
				passJoinedInputTasks(t, f, "runner", "runner-review", "join", "join-review")
				if !joinAcceptancePassed(t, f, "before the version with accept") {
					t.Fatal("before the version with accept, the gate asks for an acceptance, want none")
				}
				body := map[string]any{"source": "default", "generation": 2, "tasks": plan("runner", true)}
				if rename {
					body["tasks"] = plan("runner-new", true)
					body["transfers"] = []map[string]string{{"task": "runner", "binding": "runner-new"}}
				}
				apitest.WantStatus(t, "select the version with accept", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, body), http.StatusOK)
				if joinAcceptancePassed(t, f, "with accept not started") {
					t.Fatal("with accept not started, the gate says that the planned acceptance passed")
				}
			})
		}
	}
}

// After api, runner, the review of each, the join and the review of the join passed, a plan version
// drops runner from the join. The join's result and its pull request still hold runner's work, so
// the gate still asks for accept, which needs runner's review and has not started, whether the join
// reached runner by attests or by needs. Once accept passes, the gate counts its pass.
func TestAnAcceptanceOfWorkThatAPlanVersionDropsFromTheJoinStillHoldsTheMerge(t *testing.T) {
	t.Parallel()
	for _, edge := range []string{"attests", "needs"} {
		t.Run(edge, func(t *testing.T) {
			t.Parallel()
			plan := func(inputs ...string) []map[string]any {
				return []map[string]any{
					{"id": "api", "role": "implementer", "merges": false},
					{"id": "runner", "role": "implementer", "merges": false},
					{"id": "api-review", "role": "reviewer", "attests": []string{"api"}},
					{"id": "runner-review", "role": "reviewer", "attests": []string{"runner"}},
					{"id": "join", "role": "joiner", "merges": true, edge: inputs},
					{"id": "join-review", "role": "reviewer", "attests": []string{"join"}},
					{"id": "accept", "role": "acceptance", "needs": []string{"runner-review"}},
				}
			}
			f := joinedInputFixture(t, plan("api", "runner")...)
			holdInputPull(t, f, apiPull)
			passJoinedInputTasks(t, f, "api", "runner", "api-review", "runner-review", "join", "join-review")
			if joinAcceptancePassed(t, f, "before the version that drops runner") {
				t.Fatal("before the version that drops runner, the gate says that accept passed")
			}
			body := map[string]any{"source": "default", "generation": 2, "tasks": plan("api")}
			apitest.WantStatus(t, "select the version that drops runner from the join", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, body), http.StatusOK)
			if joinAcceptancePassed(t, f, "after the version that drops runner") {
				t.Fatal("after the version that drops runner from the join, the gate says that accept passed, though the join's result holds runner's work")
			}
			passJoinedAcceptance(t, f, "accept")
			if !joinAcceptancePassed(t, f, "after accept passes") {
				t.Fatal("after accept passes, the gate says that accept has not passed")
			}
		})
	}
}

// After api, runner, the review of each, the join and the review of the join passed, a plan version
// drops runner from the join and adds next, which needs the join's merge. The join's result still
// holds runner's work, so the gate holds the join's merge for each check of that work: accept,
// which needs runner's review, and any review of runner. When such a check also needs next, the
// join's merge waits for itself, and the write refuses the version and keeps the selected plan,
// whether the join reached runner by attests or by needs, and also when the version gives runner a
// new id. The same holds while the join runs: it took runner's work and has not reported, and once it
// reports, the gate holds its merge for the same checks. A join that took runner's work and did not
// launch is taken again with the version's inputs, so its merge will not hold runner's work, and the
// write selects the version. So is a running join that also needs a review of api that the version
// removes: that input no longer stands, so the join's report will not stand, and the join is taken
// again with the version's inputs. Controls: the version in which no check of runner needs next, and
// the same version after a join that never held runner's work, standing or running; the write selects
// each, and the gate then waits for accept, which has not started, only where the standing join held
// runner's work.
func TestAVersionInWhichACheckOfWorkDroppedFromTheJoinWaitsForTheJoinsMergeIsRefused(t *testing.T) {
	t.Parallel()
	for _, edge := range []string{"attests", "needs"} {
		for _, row := range []struct {
			name                            string
			held, renamed, running, refused bool
			taken, recheck                  bool
			waiting                         string
		}{
			{name: "no_check_needs_next", held: true},
			{name: "accept_needs_next", held: true, waiting: "accept", refused: true},
			{name: "a_review_of_runner_needs_next", held: true, waiting: "recheck", refused: true},
			{name: "renamed_runner_accept_needs_next", held: true, renamed: true, waiting: "accept", refused: true},
			{name: "join_never_held_runner_accept_needs_next", waiting: "accept"},
			{name: "running_join_accept_needs_next", held: true, running: true, waiting: "accept", refused: true},
			{name: "running_join_never_held_runner_accept_needs_next", running: true, waiting: "accept"},
			{name: "join_taken_and_not_launched_accept_needs_next", held: true, taken: true, waiting: "accept"},
			{name: "running_join_needs_a_removed_review_accept_needs_next", held: true, running: true, recheck: true, waiting: "accept"},
		} {
			t.Run(edge+"_"+row.name, func(t *testing.T) {
				t.Parallel()
				plan := func(runner string, recheck bool, inputs ...string) []map[string]any {
					join := map[string]any{"id": "join", "role": "joiner", "merges": true, edge: inputs}
					tasks := []map[string]any{
						{"id": "api", "role": "implementer", "merges": false},
						{"id": runner, "role": "implementer", "merges": false},
						{"id": "api-review", "role": "reviewer", "attests": []string{"api"}},
						{"id": "runner-review", "role": "reviewer", "attests": []string{runner}},
					}
					if recheck {
						needs, _ := join["needs"].([]string)
						join["needs"] = append(slices.Clone(needs), "api-recheck")
						tasks = append(tasks, map[string]any{"id": "api-recheck", "role": "reviewer", "attests": []string{"api"}})
					}
					return append(tasks, join, map[string]any{"id": "join-review", "role": "reviewer", "attests": []string{"join"}})
				}
				first := plan("runner", false, "api")
				if row.held {
					first = plan("runner", row.recheck, "api", "runner")
				}
				f := joinedInputFixture(t, first...)
				holdInputPull(t, f, apiPull)
				switch {
				case row.running:
					passJoinedInputTasks(t, f, "api", "runner", "api-review", "runner-review")
					if row.recheck {
						passJoinedInputTasks(t, f, "api-recheck")
					}
					f.StartOn(t, "join", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
				case row.taken:
					passJoinedInputTasks(t, f, "api", "runner", "api-review", "runner-review")
					f.Take(t, "join", f.Team)
				default:
					passJoinedInputTasks(t, f, "api", "runner", "api-review", "runner-review", "join", "join-review")
				}
				runner := "runner"
				if row.renamed {
					runner = "runner-new"
				}
				accept := map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"runner-review"}}
				if row.waiting == "accept" {
					accept["needs"] = []string{"runner-review", "next"}
				}
				tasks := append(plan(runner, false, "api"),
					map[string]any{"id": "next", "role": "implementer", "merges": true, "needs": []string{"join"}},
					map[string]any{"id": "next-review", "role": "reviewer", "attests": []string{"next"}},
					accept)
				if row.waiting == "recheck" {
					tasks = append(tasks, map[string]any{"id": "recheck", "role": "reviewer", "attests": []string{runner}, "needs": []string{"next"}})
				}
				body := map[string]any{"source": "default", "generation": 2, "tasks": tasks}
				if row.renamed {
					body["transfers"] = []map[string]string{{"task": "runner", "binding": "runner-new"}}
				}
				_, before := f.WorkflowWithPlan(t)
				response := f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, body)
				if !row.refused {
					apitest.WantStatus(t, "select the version", response, http.StatusOK)
					if _, after := f.WorkflowWithPlan(t); after == before {
						t.Fatalf("selecting the version kept the plan %s", before)
					}
					if row.running || row.taken {
						return
					}
					if passed := joinAcceptancePassed(t, f, "after the version"); passed == row.held {
						t.Fatalf("after the version, the gate says that accept passed %t; want %t, since the join held runner's work %t and accept has not started",
							passed, !row.held, row.held)
					}
					return
				}
				apitest.WantStatus(t, "refuse the version in which "+row.waiting+" needs next", response, http.StatusBadRequest)
				want := fmt.Sprintf("cycle of task dependencies through merge delivery: next (ready) needs join (delivered) needs %s (ready) needs next (ready)", row.waiting)
				if code := apitest.ResponseCode(t, response); code != "PLAN_INPUT" || !strings.Contains(response.Body.String(), want) {
					t.Fatalf("refusal = %s %s, want PLAN_INPUT naming the cycle %q", code, response.Body.String(), want)
				}
				if _, after := f.WorkflowWithPlan(t); after != before {
					t.Fatalf("refusing the version changed the selected plan from %s to %s", before, after)
				}
			})
		}
	}
}

// mid, which does not merge on its own, passed on api and runner, or runs on them, and top, which
// merges mid's work, is not taken. A plan version drops runner from mid and adds next, which needs
// top's merge. top will take mid's result, which holds runner's work, so the gate will hold top's
// merge for accept, which needs runner's review. The same holds when mid is not taken either and
// builds on m0, which passed on api and runner and which the version drops runner from: mid will take
// m0's standing result. When accept also needs next, that merge waits for itself, and the write
// refuses the version and keeps the selected plan. Controls: the same version after the result below
// top never held runner's work, and the version in which accept does not need next, after which mid
// keeps the standing result that top will take; the write selects each.
func TestAVersionInWhichTheMergeOfATaskNotTakenYetWaitsForItselfIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, below         string
		held, next, refused bool
	}{
		{name: "mid_held_runner_accept_needs_next", held: true, next: true, refused: true},
		{name: "mid_never_held_runner_accept_needs_next", next: true},
		{name: "mid_held_runner_accept_does_not_need_next", held: true},
		{name: "running_mid_holds_runner_accept_needs_next", below: "running", held: true, next: true, refused: true},
		{name: "running_mid_never_held_runner_accept_needs_next", below: "running", next: true},
		{name: "m0_below_mid_held_runner_accept_needs_next", below: "m0", held: true, next: true, refused: true},
		{name: "m0_below_mid_never_held_runner_accept_needs_next", below: "m0", next: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			plan := func(inputs ...string) []map[string]any {
				tasks := []map[string]any{
					{"id": "api", "role": "implementer", "merges": false},
					{"id": "runner", "role": "implementer", "merges": false},
					{"id": "api-review", "role": "reviewer", "attests": []string{"api"}},
					{"id": "runner-review", "role": "reviewer", "attests": []string{"runner"}},
				}
				mid := map[string]any{"id": "mid", "role": "joiner", "merges": false, "needs": inputs}
				if row.below == "m0" {
					tasks = append(tasks, map[string]any{"id": "m0", "role": "joiner", "merges": false, "needs": inputs})
					mid["needs"] = []string{"m0"}
				}
				return append(tasks, mid, map[string]any{"id": "top", "role": "joiner", "merges": true, "needs": []string{"mid"}})
			}
			first := plan("api")
			if row.held {
				first = plan("api", "runner")
			}
			f := joinedInputFixture(t, first...)
			holdInputPull(t, f, apiPull)
			passJoinedInputTasks(t, f, "api", "runner", "api-review", "runner-review")
			held, untaken := "mid", []string{"top"}
			switch row.below {
			case "running":
				f.StartOn(t, "mid", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
			case "m0":
				passJoinedInputTasks(t, f, "m0")
				held, untaken = "m0", []string{"mid", "top"}
			default:
				passJoinedInputTasks(t, f, "mid")
			}
			recorded := f.Workflow(t)
			result := apitest.TaskAttemptIn(t, recorded, apitest.TaskSlotIn(t, recorded, held).Attempt)
			if taken := slices.ContainsFunc(untaken, func(id string) bool { return apitest.TaskSlotIn(t, recorded, id).Attempt != "" }); taken ||
				row.below == "running" && (result.Report != nil || !result.Current) || row.below != "running" && !result.PassStands {
				t.Fatalf("UNKNOWN: setup wants %s's result, running %t, with %v not taken: %+v", held, row.below == "running", untaken, result)
			}
			accept := map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"runner-review"}}
			if row.next {
				accept["needs"] = []string{"runner-review", "next"}
			}
			tasks := append(plan("api"), map[string]any{"id": "next", "role": "implementer", "merges": true, "needs": []string{"top"}}, accept)
			_, before := f.WorkflowWithPlan(t)
			response := f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{"source": "default", "generation": 2, "tasks": tasks})
			cycle := ""
			if row.refused {
				cycle = "next (ready) needs top (delivered) needs accept (ready) needs next (ready)"
			}
			wantMergeWaitVersion(t, f, before, response, cycle)
			if row.below == "" && row.held && !row.refused {
				updated := f.Workflow(t)
				if slot := apitest.TaskSlotIn(t, updated, "mid"); slot.Attempt != result.ID || !apitest.TaskAttemptIn(t, updated, slot.Attempt).PassStands {
					t.Fatalf("after the version, mid's slot is %+v, want its standing result %s", slot, result.ID)
				}
			}
		})
	}
}

// The join passed on api and runner with needs and no merges, so its result merges on its own. A
// plan version makes the join attest api alone, which by the plan alone does not merge on its own,
// and adds next, a planner's task that needs the join. The join's result still gives it its merge,
// which next waits for, and the gate holds that merge for accept, which needs runner's review or the
// join. When accept also needs next, the merge waits for itself, and the write refuses the version
// and keeps the selected plan. The same holds while the join runs on the definition with which it
// was taken: that definition gives its report the merge. A join whose report failed is taken again
// with the version's definition, so the write selects the version. Controls: the version in which
// accept does not need next, after which the gate waits for accept, which has not started; and the
// version in which next builds on the join's work, so that the join's result no longer merges on its
// own; the write selects each.
func TestAVersionInWhichTheMergeThatAJoinsResultGivesItWaitsForItselfIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, join, nextRole, check string
		acceptNeedsNext, refused    bool
	}{
		{name: "planner_next_accept_needs_next", nextRole: "planner", check: "runner-review", acceptNeedsNext: true, refused: true},
		{name: "planner_next_accept_does_not_need_next", nextRole: "planner", check: "runner-review"},
		{name: "next_builds_on_the_join_accept_needs_next", nextRole: "implementer", check: "runner-review", acceptNeedsNext: true},
		{name: "planner_next_accept_needs_the_join_and_next", nextRole: "planner", check: "join", acceptNeedsNext: true, refused: true},
		{name: "failed_join_planner_next_accept_needs_the_join_and_next", join: "failed", nextRole: "planner", check: "join", acceptNeedsNext: true},
		{name: "running_join_planner_next_accept_needs_the_join_and_next", join: "running", nextRole: "planner", check: "join", acceptNeedsNext: true, refused: true},
		{name: "running_join_planner_next_accept_needs_the_join", join: "running", nextRole: "planner", check: "join"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			inputs := []map[string]any{
				{"id": "api", "role": "implementer", "merges": false},
				{"id": "runner", "role": "implementer", "merges": false},
				{"id": "api-review", "role": "reviewer", "attests": []string{"api"}},
				{"id": "runner-review", "role": "reviewer", "attests": []string{"runner"}},
			}
			f := joinedInputFixture(t, append(slices.Clone(inputs),
				map[string]any{"id": "join", "role": "joiner", "needs": []string{"api", "runner"}},
				map[string]any{"id": "join-review", "role": "reviewer", "attests": []string{"join"}})...)
			holdInputPull(t, f, apiPull)
			passJoinedInputTasks(t, f, "api", "runner", "api-review", "runner-review")
			switch row.join {
			case "failed":
				failJoin(t, f)
			case "running":
				f.StartOn(t, "join", apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead)
			default:
				passJoinedInputTasks(t, f, "join", "join-review")
			}
			accept := map[string]any{"id": "accept", "role": "acceptance", "needs": []string{row.check}}
			if row.acceptNeedsNext {
				accept["needs"] = []string{row.check, "next"}
			}
			tasks := append(slices.Clone(inputs),
				map[string]any{"id": "join", "role": "joiner", "attests": []string{"api"}},
				map[string]any{"id": "join-review", "role": "reviewer", "attests": []string{"join"}},
				map[string]any{"id": "next", "role": row.nextRole, "needs": []string{"join"}},
				accept)
			_, before := f.WorkflowWithPlan(t)
			response := f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{"source": "default", "generation": 2, "tasks": tasks})
			cycle := ""
			if row.refused {
				cycle = "next (ready) needs join (delivered) needs accept (ready) needs next (ready)"
			}
			wantMergeWaitVersion(t, f, before, response, cycle)
			if row.join == "" && row.nextRole == "planner" && !row.refused && joinAcceptancePassed(t, f, "after the version") {
				t.Fatal("after the version, the gate says that accept passed, though the join's result holds runner's work and accept has not started")
			}
		})
	}
}

func failJoin(t *testing.T, f testserver.TaskSettlementFixture) {
	t.Helper()
	attempt, worker, binding := f.Take(t, "join", f.Team), f.Worker(t, "session-join"), uuid.NewString()
	apitest.WantStatus(t, "launch join", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
		"team_run": f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token, "repository": apitest.SettlementRepo,
		"pull_request": apitest.SettlementPull, "revision": apitest.TaskWorkflowHead, "readiness_revision": f.LaunchRevision(t, attempt),
	}), http.StatusOK)
	f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "join cannot join its inputs", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	recorded := f.Workflow(t)
	if slot := apitest.TaskSlotIn(t, recorded, "join"); slot.Attempt != attempt || apitest.TaskAttemptIn(t, recorded, attempt).PassStands {
		t.Fatalf("UNKNOWN: setup wants the join's failed report on its slot: slot %+v", slot)
	}
}

func wantMergeWaitVersion(t *testing.T, f testserver.TaskSettlementFixture, before string, response *httptest.ResponseRecorder, cycle string) {
	t.Helper()
	if cycle == "" {
		apitest.WantStatus(t, "select the version", response, http.StatusOK)
		if _, after := f.WorkflowWithPlan(t); after == before {
			t.Fatalf("selecting the version kept the plan %s", before)
		}
		return
	}
	apitest.WantStatus(t, "refuse the version", response, http.StatusBadRequest)
	want := "cycle of task dependencies through merge delivery: " + cycle
	if code := apitest.ResponseCode(t, response); code != "PLAN_INPUT" || !strings.Contains(response.Body.String(), want) {
		t.Fatalf("refusal = %s %s, want PLAN_INPUT naming the cycle %q", code, response.Body.String(), want)
	}
	if _, after := f.WorkflowWithPlan(t); after != before {
		t.Fatalf("refusing the version changed the selected plan from %s to %s", before, after)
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
		Settler: apidelivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(rig.Served)), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})},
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
	r.PublishAt(t, pushed, nil, *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "functional-proof", State: "yes", Version: 1}))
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
