//go:build testhooks

package legion_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func planOf(id string, body map[string]any) issueAct {
	return issueAct{
		old:      actForm{method: http.MethodPut, path: "/plans/" + id, body: body},
		internal: actForm{method: http.MethodPut, path: "/plan", body: apitest.WithFields(body, map[string]any{"id": id})},
	}
}

func defaultTaskPlan(generation int, tasks ...map[string]any) map[string]any {
	return map[string]any{"source": "default", "generation": generation, "tasks": tasks}
}

func newPlanActs(t *testing.T) (testserver.TaskWorkflowRig, issueActs) {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	return rig, issueActs{rig.RouteTour, rig.Issue, rig.Daemon}
}

func selectedPlan(t *testing.T, rig testserver.TaskWorkflowRig) *workflowstore.Plan {
	t.Helper()
	plan, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
	if err != nil || plan == nil {
		t.Fatalf("read the issue's selected plan: %+v, %v", plan, err)
	}
	return plan
}

func TestAPlanIsSelectedTheSameAtBothAddresses(t *testing.T) {
	t.Parallel()
	one, two := map[string]any{"id": "one", "role": "implementer"}, map[string]any{"id": "two", "role": "tester", "needs": []string{"one"}}
	for _, order := range reportOrders {
		for _, hidden := range []bool{false, true} {
			name := order.name
			if hidden {
				name += ", by the daemon of a person who does not see the project"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig, f := newPlanActs(t)
				id, sender := uuid.NewString(), rig.Daemon
				plan := planOf(id, defaultTaskPlan(1, one, two))
				if hidden {
					sender = daemonOfAStranger(t, rig.RouteTour, rig.Issue)
				} else {
					f.requireSameRefusals(t, plan)
					for what, refused := range map[string]struct {
						act  issueAct
						code apicode.Code
					}{
						"a generation below 1":           {plan.with(map[string]any{"generation": 0}), apicode.PlanInput},
						"an id that is no UUID":          {planOf("one", plan.old.body), apicode.PlanInput},
						"a cancellation in no task plan": {planOf(id, map[string]any{"source": "default", "generation": 1, "tasks": []any{map[string]any{"id": "one", "steps": []string{"implementer"}}}, "cancellations": []any{map[string]any{"task": "two", "reason": "No."}}}), apicode.PlanInput},
						"two tasks that need each other": {planOf(id, defaultTaskPlan(1, apitest.WithFields(one, map[string]any{"needs": []string{"two"}}), two)), apicode.PlanInput},
						"a fix of no recorded defect":    {planOf(id, defaultTaskPlan(1, apitest.WithFields(one, map[string]any{"fixes_defect": uuid.NewString()}), two)), apicode.PlanInput},
						"a generation that is no number": {plan.with(map[string]any{"generation": "one"}), apicode.InvalidJSON},
					} {
						if code := f.requireSameRefusal(t, what, rig.Issue.Key, refused.act, rig.Daemon); code != refused.code.Name() {
							t.Errorf("%s was refused %s, want %s", what, code, refused.code.Name())
						}
					}
				}
				f.requireWrittenOnce(t, "the plan", order.first == core.InternalPrefix, plan, sender)
				if stands := selectedPlan(t, rig); stands.ID != id || len(stands.Tasks) != 2 {
					t.Errorf("the issue follows %+v, want plan %s with its two tasks", stands, id)
				}
				if events := apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key); len(events) != 1 {
					t.Errorf("the plan and its repeats left %d events, want one", len(events))
				}
			})
		}
	}
}

func TestAnOlderPlanDoesNotReplaceANewerOneAtEitherAddress(t *testing.T) {
	t.Parallel()
	rig, f := newPlanActs(t)
	document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", ":::plan_task{#work role=\"implementer\"}\nBuild the parser.\n:::\n")
	apitest.EditToVersion(t, rig.Handler, document.ID, 2, map[string]any{"op": "replace", "find": "Build the parser.", "with": "Build the parser and its tests."})
	id := uuid.NewString()
	version := func(number int) issueAct {
		return planOf(id, map[string]any{"source": "owner", "generation": 1, "artifact_id": document.ID, "version": number,
			"tasks": []map[string]any{{"id": "work", "role": "implementer"}}})
	}
	newer := f.requireWrittenOnce(t, "version 2", true, version(2), rig.Daemon)
	for what, sent := range map[string]issueAct{
		"version 1":                         version(1),
		"a delayed default plan of the run": planOf(uuid.NewString(), defaultTaskPlan(1, map[string]any{"id": "planning", "role": "planner"})),
	} {
		if answer := f.requireWrittenOnce(t, what+" after version 2", true, sent, rig.Daemon); answer != newer {
			t.Errorf("%s after version 2 answered %s, want the plan that stands: %s", what, answer, newer)
		}
	}
	if plan := selectedPlan(t, rig); plan.ID != id || plan.Document == nil || plan.Document.Version != 2 {
		t.Errorf("the issue follows %+v, want version 2 of plan %s", plan, id)
	}
}

func TestAPlanThatCancelsATaskCountsOnceAtBothAddresses(t *testing.T) {
	t.Parallel()
	for _, order := range reportOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			rig, f := newPlanActs(t)
			keep := map[string]any{"id": "keep", "role": "implementer"}
			rig.SetPlan(t, keep, map[string]any{"id": "drop", "role": "implementer"})
			removal := planOf(uuid.NewString(), apitest.WithFields(defaultTaskPlan(2, keep),
				map[string]any{"cancellations": []map[string]string{{"task": "drop", "reason": "The work is outside this issue."}}}))
			f.requireWrittenOnce(t, "the cancellation", order.first == core.InternalPrefix, removal, rig.Daemon)
			if plan := selectedPlan(t, rig); len(plan.Tasks) != 1 || plan.Tasks[0].ID != "keep" {
				t.Errorf("the issue follows %+v, want the kept task alone", plan)
			}
			another := removal.with(map[string]any{"cancellations": []map[string]string{{"task": "drop", "reason": "Another reason."}}})
			if code := f.requireSameRefusal(t, "the same plan with another reason", rig.Issue.Key, another, rig.Daemon); code != apicode.PlanInput.Name() {
				t.Errorf("the same plan with another reason was refused %s, want %s", code, apicode.PlanInput.Name())
			}
		})
	}
}

func TestATextEditAsksForTheCurrentHolderOfThePlanAtBothAddresses(t *testing.T) {
	t.Parallel()
	rig, f := newPlanActs(t)
	const oldText, newText = "Build the parser.", "Build the parser and explain the grammar."
	document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", ":::plan_task{#build steps=\"implementer\"}\n"+oldText+"\n:::\n")
	apitest.EditToVersion(t, rig.Handler, document.ID, 2, map[string]any{"op": "replace", "find": oldText, "with": newText})
	team := testserver.ActivateTaskTeam(t, rig)
	custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan's holder",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
	if custody == nil || custody.Attempt == "" {
		t.Fatalf("the team holds no plan attempt: %+v", custody)
	}
	id, imported := uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": imported,
		"plan": map[string]any{"id": id, "source": "owner", "plan_group": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
			"tasks": []map[string]any{{"id": "build", "role": "implementer", "text": oldText, "merges": false}}},
		"attempts": []map[string]any{{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true}},
	}), imported, id, 1)
	const holder, replacement = "session-architect", "session-architect-replacement"
	edit := planOf(id, map[string]any{"source": "owner", "plan_group": "owner", "generation": 1, "tasks": []any{},
		"artifact_id": document.ID, "previous_version": 1, "version": 2, "plan_attempt": custody.Attempt, "architect_session": holder})
	first := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the new text", f.send(t, true, rig.Issue.Key, edit, rig.Daemon), http.StatusOK))
	if first.Version == nil || *first.Version != 2 || first.Tasks[0].Text != newText {
		t.Fatalf("the edit answered %+v, want version 2 with its text", first)
	}
	f.requireWrittenOnce(t, "the holder's repeat", true, edit, rig.Daemon)
	for what, refused := range map[string]struct {
		act  issueAct
		code apicode.Code
	}{
		"an edit of another base":       {edit.with(map[string]any{"previous_version": 2, "version": 3, "generation": 2}), apicode.RunReportConflict},
		"an edit with no later version": {edit.with(map[string]any{"previous_version": 2}), apicode.PlanInput},
		"an edit by no holder":          {edit.with(map[string]any{"architect_session": replacement}), apicode.RunReportForbidden},
	} {
		if code := f.requireSameRefusal(t, what, rig.Issue.Key, refused.act, rig.Daemon); code != refused.code.Name() {
			t.Errorf("%s was refused %s, want %s", what, code, refused.code.Name())
		}
	}
	apitest.WantStatus(t, "replace the architect", rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, map[string]any{
		"holders": []map[string]any{{"role": "architect", "session": replacement}},
	}), http.StatusOK)
	if code := f.requireSameRefusal(t, "the holder that was replaced", rig.Issue.Key, edit, rig.Daemon); code != apicode.RunReportForbidden.Name() {
		t.Errorf("the holder that was replaced was refused %s, want %s", code, apicode.RunReportForbidden.Name())
	}
	f.requireWrittenOnce(t, "the new holder's repeat", true, edit.with(map[string]any{"architect_session": replacement}), rig.Daemon)
}

func TestAPlanNamesItsWriterTheSameAtBothAddresses(t *testing.T) {
	t.Parallel()
	for _, order := range reportOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			rig, f := newPlanActs(t)
			shared, id := testserver.TourBearer("agent-token"), uuid.NewString()
			byTheDaemon := map[string]any{"kind": "session", "id": core.LegionDaemonSessionOfForTest(rig.Issue.Key)}
			plan := planOf(id, apitest.WithFields(apitest.TourDefaultPlan(), map[string]any{"actor": byTheDaemon}))
			for what, refused := range map[string]struct {
				act    issueAct
				caller testserver.TourCaller
				code   apicode.Code
			}{
				"the shared token, which names no session":      {planOf(id, apitest.TourDefaultPlan()), shared, apicode.ActorKind},
				"the shared token, for another session":         {plan.with(map[string]any{"actor": map[string]any{"kind": "session", "id": "session-of-a-worker"}}), shared, apicode.StepWriter},
				"the shared token, for a plan that roles do":    {planOf(id, apitest.WithFields(defaultTaskPlan(1, map[string]any{"id": "one", "role": "implementer"}), map[string]any{"actor": byTheDaemon})), shared, apicode.StepWriter},
				"the daemon, which names another session":       {plan.with(map[string]any{"actor": map[string]any{"kind": "session", "id": "session-of-a-worker"}}), rig.Daemon, apicode.ActorSessionMismatch},
				"another project's daemon, for the issue's own": {plan, testserver.OutageByItsDaemon(t, rig.RouteTour, rig.Project(t), nil).As, apicode.ActorSessionMismatch},
			} {
				if code := f.requireSameRefusal(t, what, rig.Issue.Key, refused.act, refused.caller); code != refused.code.Name() {
					t.Errorf("%s was refused %s, want %s", what, code, refused.code.Name())
				}
			}
			f.requireWrittenOnce(t, "the plan by the shared token", order.first == core.InternalPrefix, plan, shared)
			if stands := selectedPlan(t, rig); stands.ID != id {
				t.Errorf("the issue follows %+v, want plan %s", stands, id)
			}
		})
	}
}

func TestAnArchitectSelectsThePlanOfADocumentAtBothAddresses(t *testing.T) {
	t.Parallel()
	for _, order := range reportOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			rig, f := newPlanActs(t)
			apitest.WantStatus(t, "start the issue", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
				"labels_add": []string{"legion"}, "status": "in_progress",
			}), http.StatusOK)
			architect, worker := rig.Worker(t, "session-architect"), rig.Worker(t, "session-of-a-worker")
			apitest.WantStatus(t, "publish the architect", rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, map[string]any{
				"holders": []map[string]any{{"role": "architect", "session": "session-architect"}},
			}), http.StatusOK)
			document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", ":::plan_task{#work role=\"implementer\"}\nBuild the parser.\n:::\n")
			notes := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "notes.md", "No task stands here.\n")
			testserver.AwaitSettledDocuments(t, rig.Database)
			id := uuid.NewString()
			plan := planOf(id, map[string]any{"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1, "tasks": nil, "tasks_from_document": true})
			for what, refused := range map[string]struct {
				act    issueAct
				caller testserver.TourCaller
				code   apicode.Code
			}{
				"a session that is no architect":   {plan, worker, apicode.StepWriter},
				"tasks beside those of a document": {plan.with(map[string]any{"tasks": []any{map[string]any{"id": "work", "role": "implementer"}}}), architect, apicode.PlanInput},
				"a document without a task":        {plan.with(map[string]any{"artifact_id": notes.ID}), architect, apicode.PlanInput},
			} {
				if code := f.requireSameRefusal(t, what, rig.Issue.Key, refused.act, refused.caller); code != refused.code.Name() {
					t.Errorf("%s was refused %s, want %s", what, code, refused.code.Name())
				}
			}
			f.requireWrittenOnce(t, "the plan of the document", order.first == core.InternalPrefix, plan, architect)
			if stands := selectedPlan(t, rig); stands.ID != id || len(stands.Tasks) != 1 || stands.Tasks[0].ID != "work" {
				t.Errorf("the issue follows %+v, want plan %s with the document's one task", stands, id)
			}
			if events := apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key); len(events) != 1 {
				t.Errorf("the plan and its repeats left %d events, want one", len(events))
			}
		})
	}
}

func TestAPlanBindsThePullRequestOfItsTaskAtBothAddresses(t *testing.T) {
	t.Parallel()
	for _, order := range reportOrders {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			rig, f := newPlanActs(t)
			rig.ServeRepositoryRead(apitest.DispositionRepo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), apitest.DispositionRepo)
			reads := testserver.ServeOriginalPull(t, rig, http.StatusOK, apitest.DispositionRepo)
			document := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md", ":::plan_task{#work}\nContinue the pull request.\n:::\n")
			testserver.AwaitSettledDocuments(t, rig.Database)
			plan := planOf(uuid.NewString(), map[string]any{"source": "owner", "generation": 1, "artifact_id": document.ID, "version": 1,
				"tasks": []map[string]any{{"id": "work", "role": "implementer", "merges": false, "pull_request": 73}}})
			f.requireWrittenOnce(t, "the plan", order.first == core.InternalPrefix, plan, rig.Daemon)
			if reads.Load() == 0 {
				t.Error("the plan was selected without a read of its pull request")
			}
			if events := apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key); len(events) != 1 {
				t.Errorf("the plan and its repeats left %d events, want one", len(events))
			}
		})
	}
}
