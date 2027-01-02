//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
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
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestLegacyPlanWriteCannotReplaceSelectedTaskPlan(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	path := "/plans/" + uuid.NewString()
	empty := map[string]any{"source": "default", "generation": 1, "tasks": []any{}}
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, rig.Daemon, empty),
		http.StatusBadRequest, apicode.PlanInput.Name(), "tasks is empty")
	cancel := apitest.WithFields(empty, map[string]any{
		"cancellations": []report.PlanTaskCancellation{{Task: "legacy", Reason: "The work is no longer needed."}},
	})
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, rig.Daemon, cancel),
		http.StatusBadRequest, apicode.PlanInput.Name())
	legacy := map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "legacy", "steps": []string{"implementer"}}}}
	original := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "record a step plan",
		rig.Call(t, http.MethodPut, path, rig.Daemon, legacy), http.StatusOK))
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, rig.Daemon,
		apitest.WithFields(cancel, map[string]any{"generation": 2})), http.StatusBadRequest, apicode.PlanInput.Name())

	taskID := uuid.NewString()
	apitest.WantStatus(t, "select a structured task plan before claiming plan custody",
		rig.Call(t, http.MethodPut, "/plans/"+taskID, rig.Daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": []map[string]any{{"id": "work", "role": "implementer"}},
		}), http.StatusOK)
	snapshot := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected plan and custody",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if snapshot.Plan == nil || snapshot.Plan.ID != taskID || snapshot.PlanCustody != nil && snapshot.PlanCustody.Attempt != "" {
		t.Fatalf("fixture must hold the structured plan before custody: plan=%+v custody=%+v", snapshot.Plan, snapshot.PlanCustody)
	}

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			put := func(path string, body any) *http.Request {
				t.Helper()
				return rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.Issue.Key + path}}), testserver.TourRequest{As: rig.Daemon, Body: body}, "")
			}
			replayed := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "reuse the exact recorded legacy plan",
				rig.Serve(put(path, legacy)), http.StatusOK))
			if replayed.ID != original.ID {
				t.Fatalf("legacy replay returned %s, want %s", replayed.ID, original.ID)
			}
			newPath := "/plans/" + uuid.NewString()
			apitest.RequireRefused(t, rig.Serve(put(newPath, apitest.WithFields(legacy, map[string]any{"generation": 3}))),
				http.StatusBadRequest, "PLAN_INPUT")
		})
	}
	after := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan after legacy requests",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if after.Plan == nil || after.Plan.ID != taskID || after.Revision != snapshot.Revision {
		t.Fatalf("legacy requests replaced selected work: %+v", after)
	}
}

func TestDaemonPlanRelayRequiresTheCurrentArchitectSession(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	testserver.ActivateTaskTeam(t, rig)
	before := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read current plan custody",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if before.Plan != nil || before.PlanCustody == nil || before.PlanCustody.Attempt == "" {
		t.Fatalf("fixture must hold a plan attempt with nothing selected: %+v", before)
	}
	const oldSession, newSession = "session-architect", "session-architect-new"
	apitest.WantStatus(t, "replace the architect without releasing its team's plan attempt",
		rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": newSession}},
		}), http.StatusOK)
	body := map[string]any{"source": "default", "generation": 1, "plan_attempt": before.PlanCustody.Attempt,
		"tasks": []map[string]any{{"id": "work", "role": "implementer"}, apitest.GraphTester("check", "work")}}
	apitest.WantStatus(t, "the daemon's plan attempt alone does not authorize the relay",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, body), http.StatusForbidden)
	apitest.WantStatus(t, "the daemon cannot relay a replaced architect's plan",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon,
			apitest.WithFields(body, map[string]any{"architect_session": oldSession})), http.StatusForbidden)
	refused := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read after both refused relays",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if refused.Plan != nil || len(refused.Tasks) != 0 {
		t.Fatalf("refused relays selected work: %+v", refused)
	}
	id := uuid.NewString()
	apitest.WantStatus(t, "relay the current architect's plan for the same attempt", rig.Call(t, http.MethodPut, "/plans/"+id,
		rig.Daemon, apitest.WithFields(body, map[string]any{"architect_session": newSession})), http.StatusOK)
	after := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected plan and its original custody",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if after.Plan == nil || after.Plan.ID != id || after.PlanCustody == nil || after.PlanCustody.Attempt != before.PlanCustody.Attempt {
		t.Fatalf("the accepted relay did not keep the plan attempt: %+v", after)
	}
}

func TestSuppliedPlanSelectionRecordsTheVerifiedArchitect(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"direct", "held relay", "relay before custody"} {
		t.Run(mode, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t)
			const architectID = "session-architect"
			work := "dispatch://" + f.Issue.Key + "/artifact/plan-md#b-work"
			authored := ":::plan_task{#work role=\"implementer\" merges=\"false\"}\nBuild the widget.\n:::\n\n" +
				fmt.Sprintf(":::plan_task{#check role=\"tester\" needs=%q attests=%q}\nCheck the widget.\n:::\n", work, work)
			artifact := apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md", authored)
			if mode == "relay before custody" {
				testserver.ActivateTaskTeamIssue(t, f.TaskWorkflowRig)
			} else {
				testserver.ActivateTaskTeamRun(t, f.TaskWorkflowRig, f.Team)
			}
			unselected := testserver.ReadDependencyWorkflow(t, f.TaskWorkflowRig)
			if unselected.Plan != nil || slices.ContainsFunc(unselected.Attempts, func(a report.TaskAttempt) bool {
				return a.TaskKey != "@plan" || len(a.Launches) != 0 || a.Report != nil
			}) {
				t.Fatalf("work started before the supplied plan was selected: %+v", unselected)
			}
			architect := f.Worker(t, architectID)
			id := uuid.NewString()
			path := "/plans/" + id
			body := map[string]any{"source": "owner", "generation": 1, "plan_group": "owner", "artifact_id": artifact, "version": 1,
				"tasks": []map[string]any{apitest.GraphTask("work"), apitest.WithFields(apitest.GraphTester("check", "work"), map[string]any{"needs": []string{"work"}})}}
			caller, writer := architect, architectID
			if mode != "direct" {
				caller, writer = f.Daemon, core.LegionDaemonSessionOfForTest(f.Issue.Key)
				if mode == "held relay" {
					body["architect_session"] = architectID
					if unselected.PlanCustody == nil || unselected.PlanCustody.Attempt == "" {
						t.Fatal("held relay has no planning attempt")
					}
					body["plan_attempt"] = unselected.PlanCustody.Attempt
				}
			}
			relay := ""
			if mode == "relay before custody" {
				relay = architectID
			}
			before := apitest.EventHead(t, f.Database)
			apitest.WantStatus(t, "the wrong credential cannot take the architect's name",
				callPlanRelay(t, f.TaskWorkflowRig, f.Worker(t, "session-wrong-holder"), path, architectID, body), http.StatusForbidden)
			apitest.WantStatus(t, "a missing document revision cannot be selected",
				callPlanRelay(t, f.TaskWorkflowRig, caller, path, relay, apitest.WithFields(body, map[string]any{"version": 2})), http.StatusBadRequest)
			if mode == "held relay" {
				apitest.WantStatus(t, "a daemon cannot relay a forged holder",
					f.Call(t, http.MethodPut, path, caller, apitest.WithFields(body, map[string]any{"architect_session": "session-forged"})), http.StatusForbidden)
				apitest.WantStatus(t, "a daemon cannot relay a stale planning attempt",
					f.Call(t, http.MethodPut, path, caller, apitest.WithFields(body, map[string]any{"plan_attempt": uuid.NewString()})), http.StatusConflict)
			}
			apitest.WantStatus(t, "register the exact supplied plan",
				callPlanRelay(t, f.TaskWorkflowRig, caller, path, relay, body), http.StatusOK)
			eventID := planEventAfter(t, f.RouteTour, f.Issue.Key, before)
			var raw json.RawMessage
			if err := f.Database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, eventID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			requirePlanSelector(t, raw, "")
			_, log := apitest.ReadEventLogBehindHorizon(t, f.Handler, f.Database, "the committed supplied-plan selection", func(rows []apitest.EventLogRow) bool {
				return slices.ContainsFunc(rows, func(row apitest.EventLogRow) bool { return row.ID == eventID })
			})
			var event struct {
				Actor     model.Actor `json:"actor"`
				CreatedAt time.Time   `json:"created_at"`
				Payload   struct {
					model.PlanRecord
					Selector string `json:"selector_session"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(log[eventID], &event); err != nil {
				t.Fatal(err)
			}
			if !event.Actor.Proven || event.Actor.ID != writer || event.Payload.Selector != architectID ||
				event.Payload.Issue != f.Issue.Key || event.Payload.ID != id || event.Payload.Source != "owner" ||
				event.Payload.ArtifactID == nil || *event.Payload.ArtifactID != artifact ||
				event.Payload.Version == nil || *event.Payload.Version != 1 || event.Payload.Generation != 1 {
				t.Fatalf("committed selection lacks the authenticated writer, distinct verified selector or immutable version: %+v", event)
			}
			apitest.WantStatus(t, "replay the same selection", callPlanRelay(t, f.TaskWorkflowRig, caller, path, relay, body), http.StatusOK)
			if got := planEventAfter(t, f.RouteTour, f.Issue.Key, before); got != eventID {
				t.Fatalf("replay changed selection event %d to %d", eventID, got)
			}
			if mode == "relay before custody" {
				testserver.ActivateTaskTeamRun(t, f.TaskWorkflowRig, f.Team)
			}
			bound := slices.IndexFunc(event.Payload.Tasks, func(task report.PlanTask) bool { return task.ID == "work" })
			if bound < 0 || event.Payload.Tasks[bound].BlockID == "" {
				t.Fatalf("the committed selection binds no block to the first task: %+v", event.Payload.Tasks)
			}
			attempt := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the first supplied task by its block",
				f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(event.Payload.Tasks[bound].BlockID)+"/take", f.Daemon,
					apitest.TakeTaskBody(f.Team, uuid.NewString(), f.Revision(t, "work"))), http.StatusOK)).Attempt
			launched, _ := f.LaunchAt(t, attempt, f.Worker(t, "session-work"), apitest.TaskWorkflowHead)
			apitest.WantStatus(t, "launch the first supplied task", launched, http.StatusOK)
			started := testserver.ReadDependencyWorkflow(t, f.TaskWorkflowRig).Attempts
			index := slices.IndexFunc(started, func(a report.TaskAttempt) bool { return a.ID == attempt })
			if index < 0 {
				t.Fatal("the first supplied task did not start")
			}
			if a := started[index]; a.PlanID != id || a.PlanVersion != 1 || a.StartedAt == nil ||
				!a.StartedAt.After(event.CreatedAt) || len(a.Launches) != 1 {
				t.Fatalf("first start did not follow selection of the exact version: %+v; selection at %s", a, event.CreatedAt)
			}
		})
	}
}

func TestSuppliedPlanLogHidesTheSameProjectArchitectFromAnUnauthorizedReader(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	selectorPrivate, writerPrivate := rig.RouteTour.Project(t), rig.RouteTour.Project(t)
	makeSightProjectPrivate(t, rig.RouteTour, selectorPrivate)
	makeSightProjectPrivate(t, rig.RouteTour, writerPrivate)
	const architect = "session-architect"
	const text = ":::plan_task{#work role=\"implementer\" merges=\"false\"}\nBuild the widget.\n:::\n"
	artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", text)
	testserver.ActivateTaskTeamIssue(t, rig)
	apitest.SeedExec(t, rig.Database, "place the local architect also in a private project", `
		insert into session_projects (session_id, project_key) values ($1, $2), ($1, $3)`,
		architect, project, selectorPrivate)
	caller := testserver.NewBrokerCaller(t)
	readers := []struct {
		token    string
		projects []string
		selector string
	}{
		{token: "writer-only-plan-reader", projects: []string{project, writerPrivate}},
		{token: "selector-only-plan-reader", projects: []string{project, selectorPrivate}},
		{token: "both-plan-reader", projects: []string{project, selectorPrivate, writerPrivate}, selector: architect},
	}
	for _, reader := range readers {
		answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
		answer.Projects = reader.projects
		rig.BrokerSays(reader.token, answer)
	}
	apitest.WantStatus(t, "the outsider can read the public source issue", rig.Serve(caller.Presenting(t, http.MethodGet,
		"/api/v2/issues/"+rig.Issue.Key, readers[0].token, nil)), http.StatusOK)
	before := apitest.EventHead(t, rig.Database)
	id := uuid.NewString()
	apitest.WantStatus(t, "select the supplied plan through the public project's daemon",
		callPlanRelay(t, rig, rig.Daemon, "/plans/"+id, architect, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": artifact, "version": 1,
			"tasks": []map[string]any{apitest.GraphTask("work")},
		}), http.StatusOK)
	eventID := planEventAfter(t, rig.RouteTour, rig.Issue.Key, before)
	writer := core.LegionDaemonSessionOfForTest(rig.Issue.Key)
	apitest.SeedExec(t, rig.Database, "place the writer in a different private project before reading the receipt", `
		insert into session_projects (session_id, project_key) values ($1, $2)`, writer, writerPrivate)
	path := fmt.Sprintf("/api/v2/events?after=%d", before)
	for _, reader := range readers {
		page := apitest.AwaitHorizonRead(t, rig.Database, "read the committed plan as "+reader.token,
			func() []model.Event {
				response := apitest.WantStatus(t, path, rig.Serve(caller.Presenting(t, http.MethodGet, path, reader.token, nil)), http.StatusOK)
				return apitest.DecodeBody[core.PageForTest[model.Event]](t, response).Items
			}, func(events []model.Event) bool {
				return slices.ContainsFunc(events, func(event model.Event) bool { return event.ID == eventID })
			}, func(events []model.Event) string { return fmt.Sprintf("%d rows", len(events)) })
		for _, event := range page {
			if event.ID != eventID {
				continue
			}
			if event.Actor.ID != writer || !event.Actor.Proven {
				t.Fatalf("the public writer was not preserved: %+v", event.Actor)
			}
			raw, err := json.Marshal(event.Payload)
			if err != nil {
				t.Fatal(err)
			}
			requirePlanSelector(t, raw, reader.selector)
		}
	}
}

func requirePlanSelector(t *testing.T, payload json.RawMessage, want string) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	raw, found := fields["selector_session"]
	if want == "" {
		if found {
			t.Fatal("the plan event discloses a selector this reader must not receive")
		}
		return
	}
	var got string
	if err := json.Unmarshal(raw, &got); err != nil || got != want {
		t.Fatalf("the authorized plan event did not identify the verified architect: %q (%v)", got, err)
	}
}

func TestSuppliedPlanLegacyRelayDoesNotInventASelector(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const authored = ":::plan_task{#work role=\"implementer\" merges=\"false\"}\nBuild the widget.\n:::\n"
	artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", authored,
		authored+"\nKeep the change small.\n", authored+"\nPreserve the output.\n")
	planID := uuid.NewString()
	for i, session := range []string{"session-of-no-recorded-architect", "session-local-not-yet-published", ""} {
		begin := apitest.EventHead(t, rig.Database)
		body := map[string]any{"source": "owner", "generation": 1, "artifact_id": artifact, "version": i + 1,
			"tasks": []map[string]any{apitest.GraphTask("work")}}
		path := "/plans/" + planID
		switch i {
		case 1:
			apitest.WantStatus(t, "activate an issue without publishing its architect's session yet",
				rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{
					"labels_add": []string{"legion"}, "status": "in_progress",
				}), http.StatusOK)
		case 2:
			apitest.WantStatus(t, "publish the current architect",
				rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, map[string]any{
					"holders": []map[string]any{{"role": "architect", "session": "session-architect"}},
				}), http.StatusOK)
			apitest.WantStatus(t, "refuse a hint that conflicts with the recorded current architect",
				callPlanRelay(t, rig, rig.Daemon, path, "session-replaced", body), http.StatusForbidden)
		}
		apitest.WantStatus(t, "a plan without proof of a selector still selects its version",
			callPlanRelay(t, rig, rig.Daemon, path, session, body), http.StatusOK)
		eventID := planEventAfter(t, rig.RouteTour, rig.Issue.Key, begin)
		_, log := apitest.ReadEventLogBehindHorizon(t, rig.Handler, rig.Database, "the legacy selection", func(rows []apitest.EventLogRow) bool {
			return slices.ContainsFunc(rows, func(row apitest.EventLogRow) bool { return row.ID == eventID })
		})
		var row struct {
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(log[eventID], &row); err != nil {
			t.Fatal(err)
		}
		requirePlanSelector(t, row.Payload, "")
	}
}

func TestSuppliedPlanRelayVerifiesTheArchitectOfTheParkedChildsTree(t *testing.T) {
	t.Parallel()
	const parentArchitect, childArchitect = "session-parent-architect", "session-child-architect"
	for _, tc := range []struct {
		name, childHolder, relayed, selector string
	}{
		{name: "the parent's architect plans a child with no architect", relayed: parentArchitect, selector: parentArchitect},
		{name: "a session outside the tree cannot plan the child", relayed: "session-outside-the-tree"},
		{name: "the parent's architect plans a child with its own architect", childHolder: childArchitect, relayed: parentArchitect, selector: parentArchitect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			parent := testserver.NewTaskWorkflowRig(t)
			child := parent
			child.Issue = apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the nested issue",
				apitest.DispatchRequest(t, parent.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": core.LegionProjectOfForTest(parent.Issue.Key), "title": "The nested work", "force": true,
				}, "alice"), http.StatusCreated))
			apitest.WantStatus(t, "nest the parked child under the parent", child.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
				map[string]any{"parent": parent.Issue.Key}), http.StatusOK)
			publish := func(rig testserver.TaskWorkflowRig, session string) {
				t.Helper()
				apitest.WantStatus(t, "publish the architect of "+rig.Issue.Key, rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon,
					map[string]any{"holders": []map[string]any{{"role": "architect", "session": session}}}), http.StatusOK)
			}
			startRelayIssue(t, parent)
			publish(parent, parentArchitect)
			if tc.childHolder != "" {
				publish(child, tc.childHolder)
			}
			const authored = ":::plan_task{#work role=\"implementer\" merges=\"false\"}\nBuild the widget.\n:::\n"
			artifact := apitest.UploadVersionsTo(t, child.Handler, child.Issue.Key, "plan.md", authored)
			before := apitest.EventHead(t, child.Database)
			response := callPlanRelay(t, child, child.Daemon, "/plans/"+uuid.NewString(), tc.relayed, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": artifact, "version": 1,
				"tasks": []map[string]any{apitest.GraphTask("work")},
			})
			if tc.selector == "" {
				apitest.RequireRefused(t, response, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
				if plan, err := workflowstore.NewestPlan(t.Context(), child.Database.Pool, child.Issue.Key); err != nil || plan != nil {
					t.Fatalf("the refused relay stored a plan for the child: %+v (%v)", plan, err)
				}
				return
			}
			apitest.WantStatus(t, "register the child's supplied plan", response, http.StatusOK)
			eventID := planEventAfter(t, child.RouteTour, child.Issue.Key, before)
			if got, found := apitest.AuthorizedPlanSelector(t, child.Handler, child.Database, before, eventID); !found || got != tc.selector {
				t.Fatalf("the authorized log names selector %q (present %t), want %q", got, found, tc.selector)
			}
		})
	}
}

func TestSuppliedPlanSelectorNeedsTheDocumentsTaskGraph(t *testing.T) {
	t.Parallel()
	const implemented = ":::plan_task{#work role=\"implementer\" merges=\"false\"}\nBuild the widget.\n:::\n\n" +
		":::plan_task{#docs role=\"implementer\" merges=\"false\"}\nDocument the widget.\n:::\n\n"
	check := func(fields map[string]any) map[string]any {
		return apitest.WithFields(apitest.WithFields(apitest.GraphTester("check", "work"), map[string]any{"needs": []string{"work"}}), fields)
	}
	work, docs := apitest.GraphTask("work"), apitest.GraphTask("docs")
	for _, tc := range []struct {
		name     string
		tasks    []map[string]any
		selected bool
	}{
		{name: "the document's graph", tasks: []map[string]any{work, docs, check(nil)}, selected: true},
		{name: "an authored block omitted", tasks: []map[string]any{work, check(nil)}},
		{name: "a changed role", tasks: []map[string]any{work, docs, check(map[string]any{"role": "reviewer"})}},
		{name: "changed needs", tasks: []map[string]any{work, docs, check(map[string]any{"needs": []string{"docs"}})}},
		{name: "changed attests", tasks: []map[string]any{work, docs, check(map[string]any{"attests": []string{"docs"}})}},
		{name: "a changed merge", tasks: []map[string]any{apitest.WithFields(work, map[string]any{"merges": true}), docs, check(nil)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			target := "dispatch://" + rig.Issue.Key + "/artifact/plan-md#b-work"
			authored := implemented + fmt.Sprintf(":::plan_task{#check role=\"tester\" needs=%q attests=%q}\nCheck the widget.\n:::\n", target, target)
			artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", authored)
			testserver.ActivateTaskTeamIssue(t, rig)
			before := apitest.EventHead(t, rig.Database)
			apitest.WantStatus(t, "the daemon relays the architect's plan", callPlanRelay(t, rig, rig.Daemon, "/plans/"+uuid.NewString(), "session-architect",
				map[string]any{"source": "owner", "generation": 1, "artifact_id": artifact, "version": 1, "tasks": tc.tasks}), http.StatusOK)
			eventID := planEventAfter(t, rig.RouteTour, rig.Issue.Key, before)
			selector, found := apitest.AuthorizedPlanSelector(t, rig.Handler, rig.Database, before, eventID)
			if found != tc.selected || tc.selected && selector != "session-architect" {
				t.Fatalf("the authorized log names selector %q (present %t), want present %t", selector, found, tc.selected)
			}
		})
	}
}

func TestDirectPlanSelectorStaysHiddenWithItsHiddenArchitect(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	project, private := core.LegionProjectOfForTest(rig.Issue.Key), rig.RouteTour.Project(t)
	makeSightProjectPrivate(t, rig.RouteTour, private)
	const architect = "session-architect"
	work := "dispatch://" + rig.Issue.Key + "/artifact/plan-md#b-work"
	authored := ":::plan_task{#work role=\"implementer\" merges=\"false\"}\nBuild the widget.\n:::\n\n" +
		fmt.Sprintf(":::plan_task{#check role=\"tester\" needs=%q attests=%q}\nCheck the widget.\n:::\n", work, work)
	artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", authored)
	testserver.ActivateTaskTeam(t, rig)
	apitest.SeedExec(t, rig.Database, "place the architect also in a private project", `
		insert into session_projects (session_id, project_key) values ($1, $2), ($1, $3)`, architect, project, private)
	caller := testserver.NewBrokerCaller(t)
	readers := []struct {
		token    string
		projects []string
		selector string
	}{
		{token: "public-plan-reader", projects: []string{project}},
		{token: "private-plan-reader", projects: []string{project, private}, selector: architect},
	}
	for _, reader := range readers {
		answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
		answer.Projects = reader.projects
		rig.BrokerSays(reader.token, answer)
	}
	before := apitest.EventHead(t, rig.Database)
	apitest.WantStatus(t, "the architect selects the supplied plan with its own credential",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Worker(t, architect), map[string]any{
			"source": "owner", "generation": 1, "plan_group": "owner", "artifact_id": artifact, "version": 1,
			"tasks": []map[string]any{apitest.GraphTask("work"), apitest.WithFields(apitest.GraphTester("check", "work"), map[string]any{"needs": []string{"work"}})},
		}), http.StatusOK)
	eventID := planEventAfter(t, rig.RouteTour, rig.Issue.Key, before)
	path := fmt.Sprintf("/api/v2/events?after=%d", before)
	for _, reader := range readers {
		page := apitest.AwaitHorizonRead(t, rig.Database, "read the committed plan as "+reader.token,
			func() []model.Event {
				response := apitest.WantStatus(t, path, rig.Serve(caller.Presenting(t, http.MethodGet, path, reader.token, nil)), http.StatusOK)
				return apitest.DecodeBody[core.PageForTest[model.Event]](t, response).Items
			}, func(events []model.Event) bool {
				return slices.ContainsFunc(events, func(event model.Event) bool { return event.ID == eventID })
			}, func(events []model.Event) string { return fmt.Sprintf("%d rows", len(events)) })
		for _, event := range page {
			if event.ID != eventID {
				continue
			}
			if event.Actor.ID != architect {
				t.Fatalf("%s reads the actor %q, want the architect", reader.token, event.Actor.ID)
			}
			raw, err := json.Marshal(event.Payload)
			if err != nil {
				t.Fatal(err)
			}
			requirePlanSelector(t, raw, reader.selector)
		}
	}
}

func callPlanRelay(t *testing.T, rig testserver.TaskWorkflowRig, caller testserver.TourCaller, path, relay string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := rig.RequestFor(t, http.MethodPut, path, caller, body)
	if relay != "" {
		request.Header.Set("Legion-Plan-Relay-Architect", relay)
	}
	return rig.Serve(request)
}

func TestGeneratedDefaultNeedsAnAttestationUnderHeldPlanCustody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, role, kind string
	}{
		{name: "implementer testing", role: "implementer", kind: "testing"},
		{name: "implementer reviewing", role: "implementer", kind: "review"},
		{name: "built-in reviewer", role: "reviewer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			testserver.ActivateTaskTeam(t, rig)
			custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read held plan task",
				rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
			if custody == nil || custody.Attempt == "" {
				t.Fatalf("fixture does not hold the plan task: %+v", custody)
			}
			work := map[string]any{"id": "implementer", "role": "implementer", "type": "implementation"}
			accept := map[string]any{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"implementer"}}
			body := map[string]any{"source": "default", "plan_group": "default", "generation": 1,
				"plan_attempt": custody.Attempt, "architect_session": "session-architect", "production_check_role": "",
				"tasks": []map[string]any{work, accept}}
			path := "/plans/" + uuid.NewString()
			before := readPlanRefusalWorkflow(t, rig)
			requirePlanInputReason(t, rig.Call(t, http.MethodPut, path, rig.Daemon, body),
				"no task checks implementer. Add a task whose attests names implementer.")
			requirePlanRefusalWorkflowKept(t, rig, before)
			check := map[string]any{"id": "reviewer", "role": tc.role, "needs": []string{"implementer"}, "attests": []string{"implementer"}}
			tasks := []map[string]any{work, check}
			if tc.kind != "" {
				check["type"] = tc.kind
				tasks = append(tasks, apitest.GraphTester("check-the-checker", "reviewer"))
			}
			accept["needs"] = []string{"reviewer"}
			body["tasks"] = append(tasks, accept)
			apitest.WantStatus(t, "select the default with the named checker", rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK)
			selected := readPlanRefusalWorkflow(t, rig)
			reviewer := selected.PlanTask("reviewer")
			if selected.Plan == nil || selected.Plan.Group != "default" || len(selected.Plan.Tasks) != len(tasks)+1 ||
				reviewer == nil || reviewer.Role != tc.role || !slices.Equal(reviewer.Attests, []string{"implementer"}) {
				t.Fatalf("the default plan did not keep just the assigned work and checks: %+v", selected.Plan)
			}
		})
	}
}

func TestHeldArchitectOnlyPlanKeepsItsExceptionToIndependentReview(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	testserver.ActivateTaskTeam(t, rig)
	custody := testserver.ReadDependencyWorkflow(t, rig).PlanCustody
	if custody == nil || custody.Attempt == "" {
		t.Fatalf("fixture has no held plan attempt: %+v", custody)
	}
	apitest.WantStatus(t, "select the architect-only experiment without an independent checker",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "default", "plan_group": "owner-alone", "generation": 1,
			"plan_attempt": custody.Attempt, "architect_session": "session-architect",
			"tasks": []map[string]any{
				{"id": "implementer", "role": "implementer", "agent": "owner"},
				{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"implementer"}},
			},
		}), http.StatusOK)
	selected := readPlanRefusalWorkflow(t, rig)
	if selected.Plan == nil || selected.Plan.Group != "owner-alone" || len(selected.Plan.Tasks) != 2 ||
		!apitest.TaskSlotIn(t, *selected, "implementer").Ready || apitest.TaskSlotIn(t, *selected, "acceptance").Ready {
		t.Fatalf("architect-only plan did not keep just the work and its later acceptance: %+v", selected)
	}
	if slices.ContainsFunc(selected.Tasks, func(slot workflowstore.TaskSlot) bool {
		return slot.Role == "tester" || slot.Role == "reviewer"
	}) {
		t.Fatalf("the architect-only plan assigned an independent checker: %+v", selected.Tasks)
	}
}

func TestArchitectPlanSelectionAndRelayRefuseUncheckedWrites(t *testing.T) {
	t.Parallel()
	for _, relay := range []bool{false, true} {
		name := "architect_session"
		if relay {
			name = "daemon_relay"
		}
		t.Run(name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t)
			rig := f.TaskWorkflowRig
			const work = ":::plan_task{#work}\nBuild the widget.\n:::\n"
			const review = "\n:::plan_task{#review}\nReview the widget.\n:::\n"
			const follow = "\n:::plan_task{#follow}\nBuild another widget.\n:::\n"
			const join = "\n:::plan_task{#join}\nCombine the widgets.\n:::\n"
			const accept = "\n:::plan_task{#accept}\nAccept the widget.\n:::\n"
			const secondReview = "\n:::plan_task{#second-review}\nReview the added widget.\n:::\n"
			const original = work + review + follow + join + accept
			artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
				original, original+"\nStart the widget.\n", original+secondReview, original+secondReview+"\nRefine the plan.\n")
			testserver.ActivateTaskTeamRun(t, rig, f.Team)
			architect := rig.Worker(t, "session-architect")
			custody := testserver.ReadDependencyWorkflow(t, rig).PlanCustody
			if custody == nil || custody.Attempt == "" || custody.TeamRun != f.Team {
				t.Fatalf("plan task has no current custody for the architect's team: %+v", custody)
			}
			path := "/plans/" + uuid.NewString()
			bodyFor := func(version int, tasks ...map[string]any) map[string]any {
				return map[string]any{"source": "owner", "plan_group": "owner", "generation": 1,
					"artifact_id": artifact, "version": version, "tasks": tasks}
			}
			selectVersion := func(t *testing.T, version int, tasks ...map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				body, caller := bodyFor(version, tasks...), architect
				if relay {
					body["plan_attempt"], body["architect_session"] = custody.Attempt, architect.Token
					caller = rig.Daemon
				}
				return rig.Call(t, http.MethodPut, path, caller, body)
			}
			build := map[string]any{"id": "work", "role": "implementer", "merges": false}
			mergeBuild := apitest.WithFields(build, map[string]any{"merges": true})
			check := map[string]any{"id": "review", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}}
			more := map[string]any{"id": "follow", "role": "implementer", "merges": false}
			requireUnchecked := func(t *testing.T, task string, answer *httptest.ResponseRecorder) {
				t.Helper()
				requirePlanInputReason(t, answer, "no task checks "+task+". Add a task whose attests names "+task+".")
			}
			empty := readPlanRefusalWorkflow(t, rig)
			if empty.Plan != nil || len(empty.Tasks) != 0 {
				t.Fatalf("the fixture already selected work: %+v", empty)
			}
			for _, row := range []struct {
				name, unchecked string
				tasks           []map[string]any
			}{
				{"implementation alone", "work", []map[string]any{build}},
				{"planned delivery without a check", "work", []map[string]any{mergeBuild}},
				{"dependency without an assignment", "work", []map[string]any{build,
					{"id": "review", "role": "reviewer", "needs": []string{"work"}}}},
				{"architect acceptance without an assignment", "work", []map[string]any{build,
					{"id": "accept", "role": "acceptance", "agent": "owner", "needs": []string{"work"}}}},
				{"one unchecked input to a delivering join", "follow", []map[string]any{build, more,
					{"id": "join", "role": "joiner", "needs": []string{"work", "follow"}, "merges": true},
					apitest.WithFields(check, map[string]any{"needs": []string{"work", "join"}, "attests": []string{"work", "join"}})}},
			} {
				t.Run(row.name, func(t *testing.T) {
					requireUnchecked(t, row.unchecked, selectVersion(t, 1, row.tasks...))
					requirePlanRefusalWorkflowKept(t, rig, empty)
				})
			}
			if !relay {
				requireUnchecked(t, "work", rig.Call(t, http.MethodPut, path, architect, map[string]any{
					"source": "default", "generation": 1, "tasks": []map[string]any{build},
				}))
				requirePlanRefusalWorkflowKept(t, rig, empty)
			}
			requireVersion := func(version int) *workflowstore.TaskWorkflow {
				t.Helper()
				state := readPlanRefusalWorkflow(t, rig)
				if state.Plan == nil || state.Plan.Document == nil || state.Plan.Document.Version != version {
					t.Fatalf("selected plan = %+v, want document version %d", state.Plan, version)
				}
				return state
			}
			apitest.WantStatus(t, "select the original version with one assigned reviewer", selectVersion(t, 2, mergeBuild, check), http.StatusOK)
			attempt := testserver.TakeDispositionTask(t, rig, apitest.TaskSlotIn(t, *requireVersion(2), "work"), f.Team)
			worker := rig.Worker(t, "session-running-plan-comparison")
			binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
			before := requireVersion(2)
			running := apitest.TaskAttemptIn(t, *before, attempt)
			originalLaunch := running.LatestLaunch()
			if originalLaunch == nil || originalLaunch.Placement == nil || originalLaunch.Placement.Repository != apitest.SettlementRepo ||
				originalLaunch.Placement.PullRequest != apitest.SettlementPull || originalLaunch.Placement.Revision != apitest.TaskWorkflowHead {
				t.Fatalf("the fixture did not bind the running attempt to the original pull request: %+v", originalLaunch)
			}
			requireUnchecked(t, "follow", selectVersion(t, 3, mergeBuild, check, more))
			requirePlanRefusalWorkflowKept(t, rig, before)

			newReviewer := map[string]any{"id": "second-review", "role": "reviewer", "attests": []string{"follow"}}
			workerDenial := rig.Call(t, http.MethodPut, path, worker, bodyFor(3, mergeBuild, check, more, newReviewer))
			apitest.RequireRefused(t, workerDenial, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
			if !strings.Contains(workerDenial.Body.String(), "only the plan holder's current architect can write the plan") {
				t.Fatalf("refusal does not identify the required plan writer: %s", workerDenial.Body)
			}
			requirePlanRefusalWorkflowKept(t, rig, before)
			apitest.WantStatus(t, "correct the addition with a new reviewer", selectVersion(t, 3, mergeBuild, check, more, newReviewer), http.StatusOK)
			corrected := requireVersion(3)
			if added := corrected.PlanTask("second-review"); added == nil || !slices.Equal(added.Attests, []string{"follow"}) {
				t.Fatalf("the new reviewer was not selected with the corrected assignment: %+v", corrected.Plan)
			}

			contextOnly := map[string]any{"id": "review", "role": "reviewer", "needs": []string{"work"}}
			requireUnchecked(t, "work", selectVersion(t, 4, mergeBuild, contextOnly, more, newReviewer))
			requirePlanRefusalWorkflowKept(t, rig, corrected)

			sharedReview := apitest.WithFields(newReviewer, map[string]any{"attests": []string{"work", "follow"}})
			eventsBefore := len(apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key))
			apitest.WantStatus(t, "add the missing target to the existing reviewer", selectVersion(t, 4, mergeBuild, contextOnly, more, sharedReview), http.StatusOK)
			restored := requireVersion(4)
			if reviewer := restored.PlanTask("second-review"); reviewer == nil || !slices.Equal(reviewer.Attests, []string{"work", "follow"}) {
				t.Fatalf("the corrected assignments were not selected: %+v", restored.Plan)
			}
			for _, run := range restored.Attempts {
				if run.Report != nil {
					t.Fatalf("the architect needed no report to select the corrected version, got %+v", run.Report)
				}
			}
			apitest.WantStatus(t, "retry the identical corrected version", selectVersion(t, 4, mergeBuild, contextOnly, more, sharedReview), http.StatusOK)
			requirePlanRefusalWorkflowKept(t, rig, restored)
			if events := len(apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key)); events != eventsBefore+1 {
				t.Fatalf("correction and retry wrote %d plan records, want 1", events-eventsBefore)
			}
			f.ReportFor(t, attempt, binding, worker, report.Facts{
				Summary: "Published the widget", Commit: apitest.TaskWorkflowHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
			})
		})
	}
}

func readPlanRefusalWorkflow(t *testing.T, rig testserver.TaskWorkflowRig) *workflowstore.TaskWorkflow {
	t.Helper()
	state, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.Database.Pool, rig.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func requirePlanRefusalWorkflowKept(t *testing.T, rig testserver.TaskWorkflowRig, before *workflowstore.TaskWorkflow) {
	t.Helper()
	after := readPlanRefusalWorkflow(t, rig)
	if before.Revision != after.Revision || !reflect.DeepEqual(before.Plan, after.Plan) ||
		!reflect.DeepEqual(before.Tasks, after.Tasks) || !reflect.DeepEqual(before.Attempts, after.Attempts) {
		t.Fatalf("plan selection changed the version, task slots or attempts:\nbefore %+v %+v %+v\nafter %+v %+v %+v",
			before.Plan, before.Tasks, before.Attempts, after.Plan, after.Tasks, after.Attempts)
	}
}

func requirePlanInputReason(t *testing.T, answer *httptest.ResponseRecorder, detail string) {
	t.Helper()
	refusal := apitest.RequireRefused(t, answer, http.StatusBadRequest, "PLAN_INPUT")
	if !strings.Contains(refusal.Error, detail) {
		t.Fatalf("refusal omitted %q: %s", detail, answer.Body)
	}
}

func TestArchitectPlanWritersRefuseCyclesAndUnavailableQualifiedInputs(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	target := testserver.NewDependencyPlanIssue(t, tour, "work")
	private := testserver.NewDependencyPlanIssue(t, tour, "work")
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(private.Issue.Key))
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.WantStatus(t, "read the other plan's prose block",
		apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/artifacts/"+target.Issue.Document+"/blocks", nil, "alice"), http.StatusOK))
	prose := slices.IndexFunc(blocks, func(block model.ArtifactBlock) bool { return block.Type == "heading" })
	if prose < 0 {
		t.Fatal("the target plan has no ordinary heading to reference")
	}
	targetKey := apitest.TaskSlotIn(t, *readPlanRefusalWorkflow(t, target.TaskWorkflowRig), "work").Key
	for _, writer := range []string{"architect_session", "daemon_relay"} {
		t.Run(writer, func(t *testing.T) {
			consumer := testserver.NewDependencyPlanIssue(t, tour, "work", "review")
			rig := consumer.TaskWorkflowRig
			team := testserver.ActivateTaskTeam(t, rig)
			architect := rig.Worker(t, "session-architect")
			custody := testserver.ReadDependencyWorkflow(t, rig).PlanCustody
			if custody == nil || custody.Attempt == "" || custody.TeamRun != team {
				t.Fatalf("fixture has no held plan attempt: %+v", custody)
			}
			selectPlan := func(t *testing.T, generation int, work, review map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				body := map[string]any{"source": "owner", "artifact_id": rig.Issue.Document, "version": 1,
					"generation": generation, "tasks": []map[string]any{work, review}}
				caller := architect
				if writer == "daemon_relay" {
					body["plan_attempt"], body["architect_session"] = custody.Attempt, architect.Token
					caller = rig.Daemon
				}
				return rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), caller, body)
			}
			review := map[string]any{"id": "review", "role": "reviewer", "needs": []string{"work"}, "attests": []string{"work"}}
			apitest.WantStatus(t, "select an independent task and its reviewer", selectPlan(t, 2, apitest.GraphTask("work"), review), http.StatusOK)
			attempt := testserver.TakeDispositionTask(t, rig, apitest.TaskSlotIn(t, *readPlanRefusalWorkflow(t, rig), "work"), team)
			rig.Confirm(t, attempt, team, rig.Worker(t, "session-independent-work"))
			before := readPlanRefusalWorkflow(t, rig)
			t.Run("explicit cycle", func(t *testing.T) {
				requirePlanInputReason(t, selectPlan(t, 3, apitest.GraphTask("work", "review"), review), "task work is in a cycle of dependencies")
				requirePlanRefusalWorkflowKept(t, rig, before)
			})
			for _, row := range []struct{ name, ref string }{
				{"missing task", target.Need("missing")},
				{"inaccessible task", private.Need("work")},
				{"planning prose", target.Need(blocks[prose].ID)},
			} {
				t.Run(row.name, func(t *testing.T) {
					requirePlanInputReason(t, selectPlan(t, 3, apitest.GraphTask("work", row.ref), review),
						fmt.Sprintf("task work names %q, which is missing, inaccessible or not an executable task of the selected plan", row.ref))
					requirePlanRefusalWorkflowKept(t, rig, before)
				})
			}
			ref := target.Need("work")
			apitest.WantStatus(t, "select the valid qualified reference through the same writer",
				selectPlan(t, 3, apitest.GraphTask("work", ref), review), http.StatusOK)
			selected := readPlanRefusalWorkflow(t, rig)
			needs := selected.PlanTask("work").QualifiedNeeds
			if len(needs) != 1 || needs[0].Reference != ref || needs[0].Issue != target.Issue.Key || needs[0].TaskKey != targetKey {
				t.Fatalf("the accepted reference did not resolve to task %s of %s: %+v", targetKey, target.Issue.Key, needs)
			}
		})
	}
}

func TestArchitectPlanWritersRefuseConflictingModels(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"architect_session", "daemon_relay"} {
		t.Run(writer, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			const document = ":::plan_task{#audit}\nAudit the widget.\n:::\n\n" +
				":::plan_task{#inspect}\nInspect the widget.\n:::\n\n" +
				":::plan_task{#verify}\nVerify the widget.\n:::\n\n" +
				":::plan_task{#probe}\nProbe the widget.\n:::\n\n" +
				":::plan_task{#sample}\nSample the widget.\n:::\n"
			artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", document, document+"\nUpdated plan.\n")
			put := planModelWriter(t, rig, writer)
			tasks := []report.PlanTaskInput{
				{ID: "audit", Role: "repo-checker", Agent: "shared-auditor", Model: "fixture-a"},
				{ID: "inspect", Role: "repo-checker", Agent: "shared-auditor"},
				{ID: "verify", Role: "repo-checker", Agent: "shared-auditor", Model: "fixture-a"},
				{ID: "probe", Role: "repo-checker", Model: "fixture-a"},
				{ID: "sample", Role: "repo-checker", Model: "fixture-b"},
			}
			id := uuid.NewString()
			body := map[string]any{
				"source": "owner", "plan_group": "owner", "generation": 1,
				"artifact_id": artifact, "version": 1, "tasks": tasks,
			}
			apitest.WantStatus(t, "select equal or unspecified models for the explicit key",
				put(id, body), http.StatusOK)
			before := testserver.ReadDependencyWorkflow(t, rig)
			events := len(apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key))
			conflicting := slices.Clone(tasks)
			conflicting[2].Model = "fixture-b"
			rejected := put(id, apitest.WithFields(body, map[string]any{"version": 2, "tasks": conflicting}))
			requireModelConflict(t, rejected, "shared-auditor", "fixture-a", "fixture-b")
			after := testserver.ReadDependencyWorkflow(t, rig)
			if before.Plan == nil || before.Plan.ID != id || before.Plan.Version == nil || *before.Plan.Version != 1 ||
				!reflect.DeepEqual(before.TaskWorkflow, after.TaskWorkflow) || !reflect.DeepEqual(before.Plan, after.Plan) ||
				len(apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key)) != events {
				t.Fatalf("refusal changed the plan or work: before=%+v after=%+v", before.Plan, after.Plan)
			}
			apitest.WantStatus(t, "select the amendment after assigning a different explicit key",
				put(id, apitest.WithFields(body, map[string]any{"version": 2, "tasks": []report.PlanTaskInput{
					tasks[0], tasks[1], {ID: "verify", Role: "repo-checker", Agent: "other-auditor", Model: "fixture-b"},
					tasks[3], tasks[4],
				}})), http.StatusOK)
		})
	}
}

func TestGeneratedDefaultRefusesConflictingModels(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	put := planModelWriter(t, rig, "daemon_relay")
	tasks := []map[string]any{
		{"id": "implementer", "role": "implementer", "type": "implementation", "agent": "default-worker", "model": "fixture-a"},
		{"id": "reviewer", "role": "reviewer", "attests": []string{"implementer"}},
		{"id": "acceptance", "role": "acceptance", "agent": "default-worker", "model": "fixture-b", "needs": []string{"reviewer"}},
	}
	id := uuid.NewString()
	body := map[string]any{"source": "default", "plan_group": "default", "generation": 1, "tasks": tasks}
	before := testserver.ReadDependencyWorkflow(t, rig)
	requireModelConflict(t, put(id, body), "default-worker", "fixture-a", "fixture-b")
	if after := testserver.ReadDependencyWorkflow(t, rig); after.Plan != nil ||
		!reflect.DeepEqual(before.TaskWorkflow, after.TaskWorkflow) ||
		len(apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key)) != 0 {
		t.Fatalf("refused default selected a plan or started work: %+v", after)
	}
	tasks[2] = apitest.WithFields(tasks[2], map[string]any{"agent": "owner"})
	apitest.WantStatus(t, "select the default after assigning acceptance to a different agent", put(id, body), http.StatusOK)
}

func TestArchitectPlanWritersReplaySelectedLegacyModelConflict(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"architect_session", "daemon_relay"} {
		t.Run(writer, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			const document = ":::plan_task{#audit}\nAudit the widget.\n:::\n\n:::plan_task{#verify}\nVerify the widget.\n:::\n"
			artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", document)
			put := planModelWriter(t, rig, writer)
			id := uuid.NewString()
			tasks := []report.PlanTaskInput{
				{ID: "audit", Role: "repo-checker", Agent: "legacy-auditor", Model: "fixture-a"},
				{ID: "verify", Role: "repo-checker", Agent: "legacy-auditor", Model: "fixture-a"},
			}
			body := map[string]any{
				"source": "owner", "plan_group": "owner", "generation": 1,
				"artifact_id": artifact, "version": 1, "tasks": tasks,
			}
			initial := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the plan used by the legacy fixture",
				put(id, body), http.StatusOK))
			apitest.SeedExec(t, rig.Database, "restore the pre-validation model in the stored selection", `
				update workflow_nodes
				set attributes = jsonb_set(attributes, '{tasks,1,model}', to_jsonb('fixture-b'::text))
				where kind = 'plan' and id = $1`, id)
			tasks[1].Model = "fixture-b"
			withBlockIDs := slices.Clone(tasks)
			for i := range withBlockIDs {
				withBlockIDs[i].BlockID = initial.Tasks[i].BlockID
			}
			before := testserver.ReadDependencyWorkflow(t, rig)
			events := len(apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key))
			for _, retry := range [][]report.PlanTaskInput{tasks, withBlockIDs} {
				reply := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "retry the selected legacy conflict",
					put(id, apitest.WithFields(body, map[string]any{"tasks": retry})), http.StatusOK))
				if reply.ID != id || len(reply.Tasks) != 2 || reply.Tasks[0].Model != "fixture-a" || reply.Tasks[1].Model != "fixture-b" {
					t.Fatalf("the legacy replay did not return the accepted conflict: %+v", reply)
				}
			}
			changed := slices.Clone(tasks)
			changed[1].Model = "fixture-c"
			requireModelConflict(t, put(id, apitest.WithFields(body, map[string]any{"tasks": changed})),
				"legacy-auditor", "fixture-a", "fixture-c")
			after := testserver.ReadDependencyWorkflow(t, rig)
			if !reflect.DeepEqual(before.TaskWorkflow, after.TaskWorkflow) || !reflect.DeepEqual(before.Plan, after.Plan) ||
				len(apitest.PlanEventsOf(t, rig.Database, rig.Issue.Key)) != events {
				t.Fatalf("legacy plan replay changed the workflow: before=%+v after=%+v", before.Plan, after.Plan)
			}
		})
	}
}

func planModelWriter(t *testing.T, rig testserver.TaskWorkflowRig, writer string) func(string, map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	team := testserver.ActivateTaskTeam(t, rig)
	architect := rig.Worker(t, "session-architect")
	custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read held plan task",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
	if custody == nil || custody.Attempt == "" || custody.TeamRun != team {
		t.Fatalf("plan task has no current custody for the architect's team: %+v", custody)
	}
	return func(id string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		if writer == "daemon_relay" {
			body = apitest.WithFields(body, map[string]any{"plan_attempt": custody.Attempt, "architect_session": architect.Token})
			return rig.Call(t, http.MethodPut, "/plans/"+id, rig.Daemon, body)
		}
		return rig.Call(t, http.MethodPut, "/plans/"+id, architect, body)
	}
}

func requireModelConflict(t *testing.T, response *httptest.ResponseRecorder, agent, first, second string) {
	t.Helper()
	apitest.RequireRefused(t, response, http.StatusBadRequest, "PLAN_INPUT")
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	for _, name := range []string{agent, first, second} {
		if !strings.Contains(refusal.Error, name) {
			t.Errorf("model conflict does not name %q: %s", name, refusal.Error)
		}
	}
}

func TestAnImplementationRoleCanGiveTheOnlyIndependentPassForAMerge(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, role, declaredType, launchType string
		sameAuthor                           bool
	}{
		{name: "reviewer", role: "reviewer", declaredType: "review", launchType: "review"},
		{name: "explicit", role: "implementer", declaredType: "implementation", launchType: "implementation"},
		{name: "explicit_testing", role: "tester", declaredType: "testing", launchType: "testing"},
		{name: "repository", role: "repo-checker", launchType: "implementation"},
		{name: "plan_defined_implementation", role: "plan-checker", declaredType: "implementation", launchType: "implementation"},
		{name: "same_author", role: "repo-checker", launchType: "implementation", sameAuthor: true},
		{name: "repository_testing", role: "repo-checker", launchType: "testing"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const head = apitest.TaskWorkflowHead
			f := testserver.NewTaskSettlementFixture(t)
			target := "dispatch://" + f.Issue.Key + "/artifact/plan-md#b-a"
			document := ":::plan_task{#a role=\"implementer\"}\nWrite the change.\n:::\n\n" +
				fmt.Sprintf(":::plan_task{#b role=%q agent=\"checker\" attests=%q}\nCheck the change.\n:::\n", row.role, target)
			if row.role == "plan-checker" {
				document = ":::plan_role{#plan-checker type=\"implementation\"}\nInspect the implementation.\n:::\n\n" + document
			}
			artifact := apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md", document)
			testserver.ActivateTaskTeamRun(t, f.TaskWorkflowRig, f.Team)
			work := map[string]any{"id": "a", "role": "implementer", "type": "implementation", "merges": true, "agent": "writer"}
			check := map[string]any{"id": "b", "role": row.role, "agent": "checker", "needs": []string{"a"}, "attests": []string{"a"}}
			if row.declaredType != "" {
				check["type"] = row.declaredType
			}
			architect := f.Worker(t, "session-architect")
			selectPlan := func(check map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				return f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), architect, map[string]any{
					"source": "owner", "plan_group": "owner", "generation": 1,
					"artifact_id": artifact, "version": 1, "tasks": []map[string]any{work, check},
				})
			}
			wrongTarget := apitest.WithFields(check, map[string]any{"attests": []string{"b"}})
			apitest.RequireRefused(t, selectPlan(wrongTarget), http.StatusBadRequest, "PLAN_INPUT")
			apitest.WantStatus(t, "select a producer and its only assigned checker", selectPlan(check), http.StatusOK)
			selected := readPlanRefusalWorkflow(t, f.TaskWorkflowRig).PlanTask("b")
			if selected == nil || selected.Role != row.role || selected.Type != row.declaredType ||
				selected.Agent != "checker" || !slices.Equal(selected.Attests, []string{"a"}) {
				t.Fatalf("selected checker did not keep its role, agent and target: %+v", selected)
			}

			apitest.SeedExec(t, f.Database, "record the protected default branch", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
			apitest.SeedExec(t, f.Database, "attribute the pull request to the issue", `
				update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			take := func(slot workflowstore.TaskSlot) string {
				t.Helper()
				return testserver.TakeDispositionTask(t, f.TaskWorkflowRig, slot, f.Team)
			}
			workSlot := apitest.TaskSlotIn(t, f.Workflow(t), "a")
			a := take(workSlot)
			writer := f.Worker(t, "session-write-a")
			f.ReportFor(t, a, f.ConfirmAt(t, a, writer, head), writer, report.Facts{
				Summary: "Wrote the change", Commit: head, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
			})
			mergeSlot := func() workflowstore.TaskSlot {
				t.Helper()
				state, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				for _, slot := range state.Tasks {
					if slot.Role == "merger" && slot.Serves != nil && *slot.Serves == workSlot.Key {
						return slot
					}
				}
				t.Fatal("the plan has no merger for a")
				return workflowstore.TaskSlot{}
			}
			heldMerge := mergeSlot()
			if heldMerge.Ready || heldMerge.Attempt != "" {
				t.Fatal("merger became ready before the sole check passed")
			}
			apitest.WantStatus(t, "refuse taking the merge before the independent pass",
				f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(heldMerge.Key)+"/take", f.Daemon,
					apitest.TakeTaskBody(f.Team, uuid.NewString(), max(heldMerge.ReadinessRevision, 1))), http.StatusConflict)
			b := take(apitest.TaskSlotIn(t, f.Workflow(t), "b"))
			checker := f.Worker(t, "session-check-b")
			agent := checker.Token
			if row.sameAuthor {
				agent = writer.Token
			}
			binding := uuid.NewString()
			roleType := row.launchType
			apitest.WantStatus(t, "confirm the assigned checker at the reported revision", f.Call(t, http.MethodPut,
				"/runs/"+b+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
					"team_run": f.Team, "session": checker.Token, "binding_id": binding, "agent_key": agent,
					"role_type": roleType, "repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull,
					"revision": head, "readiness_revision": f.LaunchRevision(t, b),
				}), http.StatusOK)
			started := apitest.TaskAttemptIn(t, f.Workflow(t), b)
			launch := started.LatestLaunch()
			if len(started.Launches) != 1 || launch.RoleType != roleType || launch.Session != checker.Token || launch.Agent != agent ||
				launch.Placement == nil || launch.Placement.Revision != head ||
				!slices.Equal(started.Inputs, []workflowstore.AttemptInput{{Attempt: a, Attests: true}}) {
				t.Fatalf("checker did not launch with the configured type and attested attempt: %+v", started)
			}
			facts := report.Facts{Summary: "Checked the change", Verdict: "pass"}
			if report.HandoffPhase(row.role) != "" {
				facts.Body = "{}"
			}
			var receipt report.Receipt
			if roleType == "testing" {
				f.PublishAt(t, head, nil, pendingProof())
				facts.Commit = head
				receipt = f.ReportFor(t, b, binding, checker, facts)
				f.RequireStoredDecision(t, receipt.ID, "waiting")
				if mergeSlot().Ready {
					t.Fatal("repository testing role released its merger while the applicable check is pending")
				}
				passed := *apidelivery.NewCheckStateAtForTest(apidelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
				f.PublishAt(t, head, nil, passed)
				f.RequireStoredDecision(t, receipt.ID, "pass")
			} else {
				apitest.RequireRefused(t, f.Submit(t, b, binding, checker, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
				facts.Commit = head
				receipt = f.ReportFor(t, b, binding, checker, facts)
			}
			settled := apitest.TaskAttemptIn(t, f.Workflow(t), b)
			if settled.RoleType != roleType || settled.Report == nil || settled.Report.ID != receipt.ID || settled.Report.Commit != head {
				t.Fatalf("settlement lost the checker type %q or its receipt %s at %s: %+v", roleType, receipt.ID, head, settled)
			}
			if row.sameAuthor {
				if slices.Contains(settled.Independent, workSlot.Key) || mergeSlot().Ready {
					t.Fatalf("the author satisfied the independent check using a different session: %+v", settled)
				}
				return
			}
			if !settled.PassStands || !slices.Equal(settled.Independent, []string{workSlot.Key}) || settled.Delivered {
				t.Fatalf("checker did not give a standing independent pass on a: %+v", settled)
			}
			m := take(mergeSlot())
			merger := f.Worker(t, "session-merge-a")
			mergeBinding := f.ConfirmAt(t, m, merger, head)
			merging := apitest.TaskAttemptIn(t, f.Workflow(t), m)
			if !slices.ContainsFunc(merging.Inputs, func(input workflowstore.AttemptInput) bool { return input.Attempt == b }) {
				t.Fatalf("the merger launched without b's pass: %+v", merging)
			}
			mergeCommit := strings.Repeat("c", 40)
			now := time.Now()
			if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events,
				apitest.WithTestPullIDs(delivery.PullRequestHead{
					Repo: apitest.SettlementRepo, Number: apitest.SettlementPull, HeadSHA: head, HeadRef: "legion/" + f.Issue.Key,
					BaseRef: "main", IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
					State: "merged", MergeCommitSHA: mergeCommit, MergedAt: &now, EventAt: &now, CheckedAt: &now,
					VerifiedHeadRepository: apitest.SettlementRepo,
				})); err != nil {
				t.Fatal(err)
			}
			f.ReportFor(t, m, mergeBinding, merger, report.Facts{
				Summary: "Merged the checked change", Commit: head,
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, MergeCommit: mergeCommit},
			})
			workflow := f.Workflow(t)
			if !apitest.TaskAttemptIn(t, workflow, a).Delivered || apitest.TaskAttemptIn(t, workflow, b).Delivered {
				t.Fatal("protected merge did not deliver only the producer's work")
			}
			close := testserver.CloseRig{RouteTour: f.RouteTour, Issue: f.Issue.Key, Daemon: f.Daemon}
			testserver.WantClosed(t, close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t)), core.CloseOutcomeClosedForTest)
		})
	}
}

func TestAnOlderImplementerLaunchCannotMergeUncheckedWork(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"architect", "daemon"} {
		t.Run(writer, func(t *testing.T) {
			t.Parallel()
			const head = apitest.TaskWorkflowHead
			f := testserver.NewTaskSettlementFixture(t)
			artifact := apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md",
				":::plan_task{#a}\nWrite the change.\n:::\n\n:::plan_task{#b}\nCheck the change.\n:::\n")
			testserver.ActivateTaskTeamRun(t, f.TaskWorkflowRig, f.Team)
			architect := f.Worker(t, "session-architect")
			custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read held plan task",
				f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
			if custody == nil || custody.Attempt == "" || custody.TeamRun != f.Team {
				t.Fatalf("no held plan attempt for the team: %+v", custody)
			}
			work := map[string]any{"id": "a", "role": "implementer"}
			check := map[string]any{"id": "b", "role": "implementer", "needs": []string{"a"}, "attests": []string{"a"}}
			selectPlan := func(b map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				body := map[string]any{"source": "owner", "plan_group": "owner", "generation": 1,
					"artifact_id": artifact, "version": 1, "tasks": []map[string]any{work, b}}
				caller := architect
				if writer == "daemon" {
					body["plan_attempt"], body["architect_session"] = custody.Attempt, architect.Token
					caller = f.Daemon
				}
				return f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), caller, body)
			}
			apitest.RequireRefused(t, selectPlan(apitest.WithFields(check, map[string]any{"attests": []string{"b"}})),
				http.StatusBadRequest, "PLAN_INPUT")
			apitest.WantStatus(t, "select the built-in implementer as the only assigned checker", selectPlan(check), http.StatusOK)
			apitest.SeedExec(t, f.Database, "record the protected default branch", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
			apitest.SeedExec(t, f.Database, "attribute the pull request to the issue", `
				update pull_request_heads set attribution_complete = true
				where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			a := testserver.TakeDispositionTask(t, f.TaskWorkflowRig, apitest.TaskSlotIn(t, f.Workflow(t), "a"), f.Team)
			author := f.Worker(t, "session-write-a")
			pull := &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}
			f.ReportFor(t, a, f.ConfirmAt(t, a, author, head), author,
				report.Facts{Summary: "Wrote a", Commit: head, Body: "{}", PullRequest: pull})
			gate := apidelivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
			before, err := gate.ResultsAt(t.Context(), f.Issue.Key, head, pull.Repository, "", pull.Number)
			if err != nil || !before.Read || !slices.Contains(before.Failing, "independent_pass:a") {
				t.Fatalf("before b reports, a's pull must require its independent pass: %+v, %v", before, err)
			}
			b := testserver.TakeDispositionTask(t, f.TaskWorkflowRig, apitest.TaskSlotIn(t, f.Workflow(t), "b"), f.Team)
			worker := f.Worker(t, "session-write-b")
			binding := report.Binding{TeamRun: f.Team, BindingID: uuid.NewString(), AgentKey: worker.Token,
				ReadinessRevision: f.LaunchRevision(t, b), Repository: apitest.SettlementRepo, Revision: head}
			path := "/runs/" + b + "/launches/1" + apitest.DurableReportBind
			confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "reserve the untyped worker launch",
				f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusOK))
			binding.Repository, binding.Revision, binding.PullRequest = confirmed.Placement.Repository, confirmed.Placement.Revision, confirmed.Placement.PullRequest
			binding.Session = worker.Token
			apitest.WantStatus(t, "bind the untyped worker", f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusOK)
			receipt := f.ReportFor(t, b, binding.BindingID, worker,
				report.Facts{Summary: "Checked a without opening another pull", Commit: head, Body: "{}", Verdict: "pass"})
			w, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			built := apitest.TaskAttemptIn(t, *w, b)
			merger := func(taskKey string) *workflowstore.TaskSlot {
				t.Helper()
				for _, slot := range w.Tasks {
					if slot.Role == "merger" && slot.Serves != nil && *slot.Serves == taskKey {
						return &slot
					}
				}
				return nil
			}
			akey := apitest.TaskAttemptIn(t, *w, a).TaskKey
			mergeA := merger(akey)
			mergeB := merger(built.TaskKey)
			var bMerges bool
			var bDuties int
			if err := f.Database.Pool.QueryRow(t.Context(), `select merges, (select count(*) from workflow_task_slots
				where issue_key = $1 and task_key = any($3::text[])) from workflow_task_slots where issue_key = $1 and task_key = $2`,
				f.Issue.Key, built.TaskKey, []string{"generated/merger/1/" + built.TaskKey, "generated/retro/1/" + built.TaskKey}).Scan(&bMerges, &bDuties); err != nil {
				t.Fatal(err)
			}
			at, err := gate.ResultsAt(t.Context(), f.Issue.Key, head, pull.Repository, "", pull.Number)
			t.Logf("launch %+v, target %s at %s (%s#%d), receipt %s, b independent %v, b merge flag %t, b generated duties %d",
				binding, akey, head, pull.Repository, pull.Number, receipt.ID, built.Independent, bMerges, bDuties)
			if !built.PassStands || built.RoleType != "" || w.TaskForAttempt(w.Attempt(b)).ProducesWork() || !slices.Equal(built.Independent, []string{akey}) ||
				mergeA == nil || !mergeA.Ready || err != nil || !at.Read || !at.AcceptancePassed || len(at.Failing) != 0 {
				t.Fatalf("a's merger must be ready with b's independent pass")
			}
			if mergeB != nil || bMerges || bDuties != 0 {
				t.Errorf("b has no pull request, but the old report gave it implicit merge duties")
			}
			m := testserver.TakeDispositionTask(t, f.TaskWorkflowRig, *mergeA, f.Team)
			merged, _ := f.WorkflowWithPlan(t)
			if !slices.ContainsFunc(apitest.TaskAttemptIn(t, merged, m).Inputs, func(input workflowstore.AttemptInput) bool { return input.Attempt == b }) {
				t.Fatal("a's merger did not bind b's independent pass")
			}
			mergerAgent := f.Worker(t, "session-merge-a")
			mergeBinding := f.ConfirmAt(t, m, mergerAgent, head)
			now := time.Now()
			pull.MergeCommit = strings.Repeat("c", 40)
			if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events,
				apitest.WithTestPullIDs(delivery.PullRequestHead{
					Repo: pull.Repository, Number: pull.Number, HeadSHA: head, HeadRef: "legion/" + f.Issue.Key,
					BaseRef: "main", IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
					State: "merged", MergeCommitSHA: pull.MergeCommit, MergedAt: &now, EventAt: &now, CheckedAt: &now,
					VerifiedHeadRepository: pull.Repository,
				})); err != nil {
				t.Fatal(err)
			}
			f.ReportFor(t, m, mergeBinding, mergerAgent, report.Facts{Summary: "Merged a", Commit: head, PullRequest: pull})
			close := testserver.CloseRig{RouteTour: f.RouteTour, Issue: f.Issue.Key, Daemon: f.Daemon}
			testserver.WantClosed(t, close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t)), core.CloseOutcomeClosedForTest)
		})
	}
}

func TestStoredRepositoryImplementationKeepsItsOwnCheckedDelivery(t *testing.T) {
	t.Parallel()
	const head = apitest.TaskWorkflowHead
	start := strings.Repeat("d", 40)
	baseTask := map[string]any{"id": "base", "role": "implementer", "merges": false}
	buildTask := map[string]any{"id": "build", "role": "repo-builder", "needs": []string{"base"}}
	reviewTask := map[string]any{"id": "review", "role": "reviewer", "attests": []string{"base", "build"}}
	f := testserver.NewTaskSettlementFixture(t, baseTask, buildTask, reviewTask)
	apitest.SeedExec(t, f.Database, "record the protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	apitest.SeedExec(t, f.Database, "attribute the pull request to the issue", `
		update pull_request_heads set attribution_complete = true where repo = $1 and number = $2`,
		apitest.SettlementRepo, apitest.SettlementPull)
	base := f.Take(t, "base", f.Team)
	baseWorker := f.Worker(t, "session-write-base")
	baseBinding := report.Binding{TeamRun: f.Team, BindingID: uuid.NewString(), AgentKey: baseWorker.Token, Session: baseWorker.Token,
		Repository: apitest.SettlementRepo, Revision: head, ReadinessRevision: f.LaunchRevision(t, base)}
	apitest.WantStatus(t, "record the original input author", f.Call(t, http.MethodPut,
		"/runs/"+base+"/launches/1"+apitest.DurableReportBind, f.Daemon, baseBinding), http.StatusOK)
	f.ReportFor(t, base, baseBinding.BindingID, baseWorker, report.Facts{
		Summary: "Prepared the input", Commit: head, Body: "{}",
	})
	build := f.Take(t, "build", f.Team)
	builder := f.Worker(t, "session-repository-builder")
	binding := report.Binding{TeamRun: f.Team, BindingID: uuid.NewString(), AgentKey: builder.Token,
		Repository: apitest.SettlementRepo, Revision: start, ReadinessRevision: f.LaunchRevision(t, build)}
	path := "/runs/" + build + "/launches/1" + apitest.DurableReportBind
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "reserve the repository worker launch",
		f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusOK))
	binding.Repository, binding.Revision, binding.PullRequest = confirmed.Placement.Repository, confirmed.Placement.Revision, confirmed.Placement.PullRequest
	binding.Session, binding.RoleType = builder.Token, "implementation"
	apitest.WantStatus(t, "bind the repository worker with its implementation type",
		f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusOK)
	buildTask["attests"] = []string{"base"}
	f.SetPlan(t, baseTask, buildTask, reviewTask)
	pull := &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}
	receipt := f.ReportFor(t, build, binding.BindingID, builder, report.Facts{
		Summary: "Published the repository worker's pull request", Commit: head, Verdict: "pass", PullRequest: pull,
	})
	w, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	producer := w.Attempt(build)
	if producer == nil || producer.Report == nil || producer.Report.ID != receipt.ID ||
		producer.Definition.Type != "" || len(producer.Definition.Attests) != 0 || len(w.Plan.TaskByKey(producer.TaskKey).Attests) == 0 ||
		producer.RoleType != "implementation" || producer.Launches[0].Placement.Revision != start ||
		w.MergeProducer(pull.Repository, pull.Number) != producer {
		t.Fatalf("the retained repository launch and its pull request were not selected: %+v", producer)
	}
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-review-repository-builder")
	reviewBinding := f.ConfirmAt(t, review, reviewer, head)
	f.ReportReview(t, review, reviewBinding, reviewer, "pass")
	w, err = workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	check := w.Attempt(review)
	if !slices.Contains(check.Independent, producer.TaskKey) {
		t.Fatalf("the producer's pull request lost its independent check: %+v", check)
	}
	authorReview := *check
	authorReview.Launches = slices.Clone(check.Launches)
	authorReview.Launches[0].Agent = builder.Token
	if w.IndependentOf(&authorReview, w.Attempt(build)) {
		t.Fatal("the repository producer was able to check its own work in a second session")
	}
	mergeIndex := slices.IndexFunc(w.Tasks, func(slot workflowstore.TaskSlot) bool {
		return slot.Role == "merger" && slot.Serves != nil && *slot.Serves == producer.TaskKey && slot.Ready
	})
	if mergeIndex < 0 {
		t.Fatal("the independently checked repository producer has no ready merger")
	}
	merge := testserver.TakeGeneratedRolesTask(t, f, w.Tasks[mergeIndex])
	merger := f.Worker(t, "session-merge-repository-builder")
	mergeBinding := f.ConfirmAt(t, merge, merger, head)
	now := time.Now()
	pull.MergeCommit = strings.Repeat("c", 40)
	if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events,
		apitest.WithTestPullIDs(delivery.PullRequestHead{
			Repo: pull.Repository, Number: pull.Number, HeadSHA: head, HeadRef: "legion/" + f.Issue.Key,
			BaseRef: "main", IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
			State: "merged", MergeCommitSHA: pull.MergeCommit, MergedAt: &now, EventAt: &now, CheckedAt: &now,
			VerifiedHeadRepository: pull.Repository,
		})); err != nil {
		t.Fatal(err)
	}
	f.ReportFor(t, merge, mergeBinding, merger, report.Facts{Summary: "Delivered the checked work", Commit: head, PullRequest: pull})
	saved := apitest.TaskAttemptIn(t, f.Workflow(t), build)
	t.Logf("launch %+v, result pull %s#%d, original receipt %s, read receipt %s, delivered %t, independent check %v",
		binding, pull.Repository, pull.Number, receipt.ID, saved.Report.ID, saved.Delivered, check.Independent)
	if saved.Report.ID != receipt.ID || !saved.Delivered {
		t.Fatalf("the stored producer receipt changed or lost delivery: %+v", saved)
	}
}

func TestARepositoryAttesterKeepsItsCheckAcrossLaunchReplay(t *testing.T) {
	t.Parallel()
	const head = apitest.TaskWorkflowHead
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "build", "role": "implementer", "merges": false},
		map[string]any{"id": "check", "role": "repo-builder", "type": "implementation", "attests": []string{"build"}},
		map[string]any{"id": "next", "role": "planner", "needs": []string{"check"}})
	build := f.Take(t, "build", f.Team)
	writer := f.Worker(t, "session-build")
	buildBinding := report.Binding{TeamRun: f.Team, BindingID: uuid.NewString(), AgentKey: writer.Token, Session: writer.Token,
		Repository: apitest.SettlementRepo, Revision: head, ReadinessRevision: f.LaunchRevision(t, build)}
	apitest.WantStatus(t, "bind the implementation launch", f.Call(t, http.MethodPut,
		"/runs/"+build+"/launches/1"+apitest.DurableReportBind, f.Daemon, buildBinding), http.StatusOK)
	f.ReportFor(t, build, buildBinding.BindingID, writer, report.Facts{Summary: "Built the change", Commit: head, Body: "{}"})

	check := f.Take(t, "check", f.Team)
	worker := f.Worker(t, "session-check")
	path := "/runs/" + check + "/launches/1" + apitest.DurableReportBind
	body := report.Binding{TeamRun: f.Team, BindingID: uuid.NewString(), AgentKey: worker.Token,
		Repository: apitest.SettlementRepo, Revision: head, ReadinessRevision: f.LaunchRevision(t, check),
		RoleType: "implementation"}
	apitest.WantStatus(t, "save the old launch reservation before its reply is lost",
		f.Call(t, http.MethodPut, path, f.Daemon, body), http.StatusOK)
	body.RoleType, body.Session = "review", worker.Token
	apitest.WantStatus(t, "bind the worker to the same launch after replacement",
		f.Call(t, http.MethodPut, path, f.Daemon, body), http.StatusOK)
	started := apitest.TaskAttemptIn(t, f.Workflow(t), check)
	if len(started.Launches) != 1 || started.Launches[0].Session != worker.Token || started.Launches[0].RoleType != "implementation" {
		t.Fatalf("the replacement did not keep the original launch and its saved type: %+v", started.Launches)
	}

	pull := &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}
	request := f.ReportRequest(t, check, worker, report.Submission{Launch: 1, BindingID: body.BindingID, Facts: report.Facts{
		Summary: "The implementation passes", Commit: head, Verdict: "pass", PullRequest: pull,
	}}, uuid.NewString())
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the report that names an unrelated pull", f.Serve(request), http.StatusOK))
	w, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	checked := w.Attempt(check)
	if checked.Report == nil || checked.Report.ID != receipt.ID || !slices.Contains(checked.Independent, w.Attempt(build).TaskKey) ||
		w.TaskForAttempt(checked).ProducesWork() || w.MergeProducer(pull.Repository, pull.Number) != nil ||
		slices.ContainsFunc(w.Tasks, func(slot workflowstore.TaskSlot) bool { return slot.Serves != nil && *slot.Serves == checked.TaskKey }) ||
		!apitest.TaskSlotIn(t, f.Workflow(t), "next").Ready {
		t.Fatalf("launch 1 report must check build and release next without making check a producer or creating merge duties: %+v", checked)
	}
}

func TestNativePlanSizeEditKeepsTheRunningAttempt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	doc := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, "plan.md",
		":::plan_task{#work size=\"45\"}\nBuild the widget.\n:::\n\n:::plan_task{#check}\nCheck the widget.\n:::\n")
	testserver.AwaitSettled(t, rig.Database, doc.ID)
	team := testserver.ActivateTaskTeam(t, rig)
	architect := rig.Worker(t, "session-architect")
	read := func() legionkit.IssueWorkflowSnapshotForTest {
		t.Helper()
		return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected plan and attempts",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	custody := read().PlanCustody
	if custody == nil || custody.Attempt == "" || custody.TeamRun != team {
		t.Fatalf("the fixture must hold the plan task for team %s: %+v", team, custody)
	}
	planID := uuid.NewString()
	register := func(version int) {
		t.Helper()
		apitest.WantStatus(t, fmt.Sprintf("register plan version %d", version),
			rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, map[string]any{
				"source": "owner", "plan_group": "owner", "generation": 1, "artifact_id": doc.ID, "version": version,
				"plan_attempt": custody.Attempt, "architect_session": architect.Token,
				"tasks": []map[string]any{
					{"id": "work", "role": "implementer", "type": "implementation", "merges": false},
					apitest.GraphTester("check", "work"),
				},
			}), http.StatusOK)
	}
	requireSelectedSize := func(state legionkit.IssueWorkflowSnapshotForTest, version int, size string) {
		t.Helper()
		plan := state.Plan
		if plan == nil || plan.ID != planID || plan.ArtifactID == nil || *plan.ArtifactID != doc.ID ||
			plan.Version == nil || *plan.Version != version {
			t.Fatalf("selected plan = %+v, want plan %s at version %d of %s", plan, planID, version, doc.ID)
		}
		saved := apitest.ReadVersionBlocks(t, rig.Handler, fmt.Sprintf("/api/v2/artifacts/%s/versions/%d?include=blocks", doc.ID, version))
		if saved.Number != version {
			t.Fatalf("read stored plan version %d, want %d", saved.Number, version)
		}
		apitest.RequireTaskAttribute(t, fmt.Sprintf("the stored plan at version %d", version), saved, "size",
			pmdoc.BlockAttributeMinutes, map[string]string{"work": size, "check": ""})
	}
	register(1)
	slot := apitest.TaskSlotIn(t, *read().TaskWorkflow, "work")
	attempt := testserver.TakeDispositionTask(t, rig, slot, team)
	worker := rig.Worker(t, "session-sized-plan-implementer")
	binding := rig.Confirm(t, attempt, team, worker)

	requireRunning := func(when string, state legionkit.IssueWorkflowSnapshotForTest) {
		t.Helper()
		held := apitest.TaskSlotIn(t, *state.TaskWorkflow, "work")
		running := apitest.TaskAttemptIn(t, *state.TaskWorkflow, attempt)
		if held.Key != slot.Key || held.Attempt != attempt || held.TeamRun != team || held.ClosedAt != nil || held.Cancelled ||
			!running.Current || running.TaskKey != slot.Key || running.TeamRun != team || running.PlanID != planID || running.PlanVersion != 1 {
			t.Fatalf("%s: slot %+v and attempt %+v, want the original slot %s with current attempt %s from plan version 1",
				when, held, running, slot.Key, attempt)
		}
		launch := running.LatestLaunch()
		if len(running.Launches) != 1 || launch.Number != 1 || launch.Session != worker.Token || launch.Retired || launch.EndedAt != nil {
			t.Fatalf("%s: launches = %+v, want only open launch 1 for worker %s", when, running.Launches, worker.Token)
		}
		saved, err := workflowstore.ReadRunLaunch(t.Context(), rig.Database.Pool, rig.Issue.Key, attempt, 1)
		if err != nil || saved.BindingID != binding {
			t.Fatalf("%s: stored binding = %s, error = %v, want binding %s", when, saved.BindingID, err, binding)
		}
	}
	before := read()
	requireSelectedSize(before, 1, "45")
	requireRunning("before the size edit", before)

	edit := rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/api/v1/artifacts/" + doc.ID + "/edits",
	}}), testserver.TourRequest{As: architect, Body: map[string]any{
		"ops": []map[string]any{{"op": "retype", "block": "work", "type": "plan_task", "attributes": map[string]any{"size": 90}}},
	}}, "")
	apitest.WantStatus(t, "change only the running task's size", rig.Serve(edit), http.StatusOK)
	testserver.AwaitSettled(t, rig.Database, doc.ID)
	register(2)

	after := read()
	requireSelectedSize(after, 2, "90")
	requireRunning("after registering the size edit", after)
	if !reflect.DeepEqual(before.Plan.Tasks, after.Plan.Tasks) || len(after.Attempts) != len(before.Attempts) {
		t.Fatalf("registering the size edit changed the task definitions or added an attempt: tasks %+v to %+v, attempts %d to %d",
			before.Plan.Tasks, after.Plan.Tasks, len(before.Attempts), len(after.Attempts))
	}
}

// A child with its own architect holds its own plan: the daemon cannot relay the child's architect's
// version of the parent's plan, nor the parent's architect's version of the child's.
func TestANestedIssueAndItsParentEachChangeOnlyTheirOwnPlan(t *testing.T) {
	parent := testserver.NewTaskWorkflowRig(t)
	person := testserver.TourPerson("alice")
	child := parent
	child.Issue = apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the nested issue",
		apitest.DispatchRequest(t, parent.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": core.LegionProjectOfForTest(parent.Issue.Key), "title": "The nested work", "force": true,
		}, "alice"), http.StatusCreated))
	apitest.WantStatus(t, "nest the child under the parent", child.Call(t, http.MethodPatch, "", person,
		map[string]any{"parent": parent.Issue.Key}), http.StatusOK)
	const parentArchitect, childArchitect = "session-parent-architect", "session-child-architect"
	activate := func(rig testserver.TaskWorkflowRig, session string) string {
		t.Helper()
		apitest.WantStatus(t, "start "+rig.Issue.Key, rig.Call(t, http.MethodPatch, "", person,
			map[string]any{"labels_add": []string{"legion"}, "status": "in_progress"}), http.StatusOK)
		apitest.WantStatus(t, "publish the architect of "+rig.Issue.Key, rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon,
			map[string]any{"holders": []map[string]any{{"role": "architect", "session": session}}}), http.StatusOK)
		state := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan task of "+rig.Issue.Key,
			rig.Call(t, http.MethodGet, "/workflow", person, nil), http.StatusOK))
		if state.PlanCustody == nil || !state.PlanCustody.Ready {
			t.Fatalf("the plan task of %s is missing or unready: %+v", rig.Issue.Key, state.PlanCustody)
		}
		take := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the plan task of "+rig.Issue.Key,
			rig.Call(t, http.MethodPost, "/tasks/@plan/take", rig.Daemon,
				apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), state.PlanCustody.ReadinessRevision)), http.StatusOK))
		return take.Attempt
	}
	parentAttempt, childAttempt := activate(parent, parentArchitect), activate(child, childArchitect)
	relay := func(rig testserver.TaskWorkflowRig, attempt, session string, generation int, tasks ...map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "default", "generation": generation, "plan_attempt": attempt, "architect_session": session, "tasks": tasks,
		})
	}
	f, g, h := apitest.GraphTask("f"), apitest.GraphTask("g"), apitest.GraphTask("h", "f")
	f["child_issue"] = child.Issue.Key
	f1, f2 := apitest.GraphTask("f1"), apitest.GraphTask("f2")
	parentCheck, childCheck := apitest.GraphTester("check", "g", "h"), apitest.GraphTester("check", "f1", "f2")
	apitest.WantStatus(t, "the parent's architect selects its plan", relay(parent, parentAttempt, parentArchitect, 1, f, g, h, parentCheck), http.StatusOK)
	apitest.WantStatus(t, "the child's architect selects its plan", relay(child, childAttempt, childArchitect, 1, f1, f2, childCheck), http.StatusOK)
	selected := func(rig testserver.TaskWorkflowRig) string {
		t.Helper()
		state := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan of "+rig.Issue.Key,
			rig.Call(t, http.MethodGet, "/workflow", person, nil), http.StatusOK))
		if state.Plan == nil {
			t.Fatalf("%s has no selected plan", rig.Issue.Key)
		}
		return state.Plan.ID
	}
	parentPlan, childPlan := selected(parent), selected(child)
	changedH := apitest.WithFields(h, map[string]any{"role": "reviewer"})
	const refusal = "only the plan holder's current architect can write the plan"
	for _, tc := range []struct {
		name, want string
		response   *httptest.ResponseRecorder
	}{
		{"the child's architect changes task h of the parent's plan", refusal + ", so this version cannot change or remove task h of " + parent.Issue.Key,
			relay(parent, parentAttempt, childArchitect, 2, f, g, changedH, parentCheck)},
		{"the parent's architect removes task f1 of the child's plan", refusal + ", so this version cannot change or remove task f1 of " + child.Issue.Key,
			relay(child, childAttempt, parentArchitect, 2, f2, childCheck)},
		{"the child's architect gives the parent's plan unchanged", refusal, relay(parent, parentAttempt, childArchitect, 2, f, g, h, parentCheck)},
	} {
		apitest.RequireRefused(t, tc.response, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
		if _, text := testserver.RefusalOf(t, tc.response); text != tc.want {
			t.Fatalf("%s: the refusal says %q, want %q", tc.name, text, tc.want)
		}
	}
	if selected(parent) != parentPlan || selected(child) != childPlan {
		t.Fatal("a refused version replaced a selected plan")
	}
	apitest.WantStatus(t, "the parent's own architect changes task h", relay(parent, parentAttempt, parentArchitect, 2, f, g, changedH, parentCheck), http.StatusOK)
	apitest.WantStatus(t, "the child's own architect removes task f1", relay(child, childAttempt, childArchitect, 2, f2, apitest.GraphTester("check", "f2")), http.StatusOK)
	if selected(parent) == parentPlan || selected(child) == childPlan {
		t.Fatal("the own architects' versions were not selected")
	}
}

func TestUnselectedTaskPlanWriteStillRefusesDependencyCycle(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	a := testserver.NewDependencyPlanIssue(t, tour, "work")
	b := testserver.NewDependencyPlanIssue(t, tour, "work")
	active := uuid.NewString()
	apitest.WantStatus(t, "select an independent newer plan", tour.Serve(a.Selection(t, active, 2, apitest.GraphTask("work"))), http.StatusOK)
	apitest.WantStatus(t, "select B's wait on A", tour.Serve(b.Selection(t, uuid.NewString(), 2, apitest.GraphTask("work", a.Need("work")))), http.StatusOK)

	apitest.WantStatus(t, "an independent plan can be recorded at an older generation",
		tour.Serve(a.Selection(t, uuid.NewString(), 1, apitest.GraphTask("work"))), http.StatusOK)
	id := uuid.NewString()
	response := tour.Serve(a.Selection(t, id, 1, apitest.GraphTask("work", b.Need("work"))))
	apitest.WantStatus(t, "refuse the older plan that would form A to B to A", response, http.StatusBadRequest)
	if code, _ := testserver.RefusalOf(t, response); code != "PLAN_INPUT" {
		t.Fatalf("cycle returned %s, want PLAN_INPUT", code)
	}
	if plan, found, err := workflowstore.PlanOfIssue(t.Context(), tour.Database.Pool, a.Issue.Key, id); err != nil || found {
		t.Fatalf("refused plan was stored: found=%t plan=%+v err=%v", found, plan, err)
	}
	a.AssertSelected(t, active)
}

func TestFixedPlanOnlyTheDefaultWorkTextCanChange(t *testing.T) {
	for _, group := range []string{"default", "owner-alone"} {
		t.Run(group, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			path := "/plans/" + uuid.NewString()
			tasks := []map[string]any{
				{"id": "implementer", "role": "implementer", "type": "implementation", "agent": "owner"},
				{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"implementer"}},
			}
			put := func(body map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				return rig.Call(t, http.MethodPut, path, rig.Daemon, body)
			}
			seed := map[string]any{"source": "default", "generation": 1, "plan_group": group, "tasks": tasks}
			apitest.WantStatus(t, "record the fixed plan from the issue's assigned group", put(seed), http.StatusOK)
			read := func() *workflowstore.Plan {
				t.Helper()
				p, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
				if err != nil || p == nil || p.Group != group || len(p.Tasks) != 2 {
					t.Fatalf("read the selected fixed plan: %+v (%v)", p, err)
				}
				return p
			}
			held := read()
			writeDoc := func(name, work, acceptance string, definitions []map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				doc := testserver.CreateIssueDocument(t, rig.Handler, rig.Issue.Key, name,
					":::plan_task{#implementer role=\"implementer\"}\n"+work+"\n:::\n\n"+
						":::plan_task{#acceptance role=\"acceptance\"}\n"+acceptance+"\n:::\n")
				return put(apitest.WithFields(seed, map[string]any{
					"source": "owner", "artifact_id": doc.ID, "version": 1, "tasks": definitions,
				}))
			}
			structural := []map[string]any{apitest.WithFields(tasks[0], map[string]any{"merges": false}), tasks[1]}
			apitest.WantStatus(t, "the assigned plan structure cannot change", writeDoc("graph.md", "Refine implementation.", "", structural), http.StatusBadRequest)
			apitest.WantStatus(t, "acceptance text is not the default work", writeDoc("wrong.md", "", "Accept without evidence.", tasks), http.StatusBadRequest)
			if after := read(); !reflect.DeepEqual(after.Tasks, held.Tasks) || after.Document != nil {
				t.Fatalf("a refused edit replaced selected work: %+v", after)
			}
			apitest.WantStatus(t, "revise the default work's text", writeDoc("work.md", "Refine implementation.", "", tasks), http.StatusOK)
			after := read()
			if after.Document == nil || after.Tasks[0].Text != "Refine implementation." || after.Tasks[1].Text != "" ||
				after.Tasks[0].TaskKey() != held.Tasks[0].TaskKey() || after.Tasks[1].TaskKey() != held.Tasks[1].TaskKey() {
				t.Fatalf("reloading the edit did not keep the fixed task identities: %+v", after)
			}
			for i, task := range after.Tasks {
				task.BlockID = held.Tasks[i].BlockID
				task.Text = held.Tasks[i].Text
				task.SlotKey = held.Tasks[i].SlotKey
				if !reflect.DeepEqual(task, held.Tasks[i]) {
					t.Fatalf("the text edit changed task %d's definition: got %+v, want %+v", i, task, held.Tasks[i])
				}
			}
		})
	}
}

// While the implementer's task runs, the owner selects a version that changes that task and then a
// version that adds a task needing it. Neither version ends or starts a step of the running task:
// its attempt stays current with the definition it was granted, its one launch stays bound, and the
// added task cannot start while the task it needs runs.
func TestVersionsThatChangeAndAddTasksEndOrStartNoStepOfTheRunningTask(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const firstText, changedText, followText = "Build the widget.", "Build the widget and its manual.", "Document the widget."
	document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md",
		":::plan_task{#work}\n"+firstText+"\n:::\n",
		":::plan_task{#work}\n"+changedText+"\n:::\n",
		":::plan_task{#work}\n"+changedText+"\n:::\n\n:::plan_task{#follow}\n"+followText+"\n:::\n")
	plan := "/plans/" + uuid.NewString()
	work := func(agent, model, text string) map[string]any {
		return map[string]any{"id": "work", "role": "implementer", "agent": agent, "model": model, "text": text}
	}
	selectVersion := func(n int, tasks ...map[string]any) {
		t.Helper()
		selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select a plan version", rig.Call(t, http.MethodPut, plan, rig.Daemon,
			map[string]any{"source": "owner", "generation": 1, "artifact_id": document, "version": n, "tasks": tasks}), http.StatusOK))
		if selected.Version == nil || *selected.Version != n {
			t.Fatalf("the selected plan = %+v, want version %d", selected, n)
		}
	}
	read := func() workflowstore.TaskWorkflow {
		t.Helper()
		return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the workflow",
			rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	}
	selectVersion(1, work("impl-a", "model-a", firstText))
	team := uuid.NewString()
	attempt := testserver.TakeDispositionTask(t, rig, apitest.TaskSlotIn(t, read(), "work"), team)
	worker := rig.Worker(t, "session-running-work")
	rig.Confirm(t, attempt, team, worker)
	requireUntouched := func(when string) {
		t.Helper()
		now := read()
		running := apitest.TaskAttemptIn(t, now, attempt)
		launch := running.LatestLaunch()
		definition := running.Definition
		if apitest.TaskSlotIn(t, now, "work").Attempt != attempt || !running.Current ||
			definition.Agent != "impl-a" || definition.Model != "model-a" || definition.Text != firstText {
			t.Fatalf("%s the running task holds attempt %s, current=%t, agent %q, model %q, text %q; want attempt %s current with version 1's task",
				when, apitest.TaskSlotIn(t, now, "work").Attempt, running.Current, definition.Agent, definition.Model, definition.Text, attempt)
		}
		if len(now.Attempts) != 1 || len(running.Launches) != 1 || launch == nil || launch.Retired || launch.EndedAt != nil || launch.Session != worker.Token {
			t.Fatalf("%s the workflow holds attempts %+v and launches %+v; want the one attempt with its one launch bound to %s",
				when, now.Attempts, running.Launches, worker.Token)
		}
	}

	selectVersion(2, work("impl-b", "model-b", changedText))
	requireUntouched("after the version that changes the running task")
	selectVersion(3, work("impl-b", "model-b", changedText), map[string]any{"id": "follow", "role": "implementer", "text": followText, "needs": []string{"work"}})
	requireUntouched("after the version that adds a task needing it")
	follow := apitest.TaskSlotIn(t, read(), "follow")
	if follow.Ready || follow.Attempt != "" {
		t.Fatalf("the added task is ready=%t with attempt %q while the task it needs runs, want it waiting", follow.Ready, follow.Attempt)
	}
	apitest.WantStatus(t, "the added task cannot start while the task it needs runs", rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(follow.Key)+"/take",
		rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), max(follow.ReadinessRevision, 1))), http.StatusConflict)
	requireUntouched("after the refused take of the added task")
}

func TestAnEditCannotDropTheLastCheckOfATaskRecordedAsAnImplementation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		relay    bool
		roleType string
	}{{false, "implementation"}, {true, "implementation"}, {false, "testing"}, {true, "testing"}} {
		name := "architect_session"
		if tc.relay {
			name = "daemon_relay"
		}
		relay := tc.relay
		t.Run(name+"/"+tc.roleType, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			target := "dispatch://" + rig.Issue.Key + "/artifact/plan-md#b-gen"
			assignment := fmt.Sprintf(" attests=%q", target)
			text := ":::plan_task{#gen role=\"client-generator\"}\nGenerate the client.\n:::\n\n" +
				fmt.Sprintf(":::plan_task{#review role=\"reviewer\" needs=%q%s}\nReview the client.\n:::\n", target, assignment)
			withoutAssignment := strings.Replace(text, assignment, "", 1)
			artifact := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", text, withoutAssignment)
			team := testserver.ActivateTaskTeam(t, rig)
			architect := rig.Worker(t, "session-architect")
			custody := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read held plan task",
				rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK)).PlanCustody
			path := "/plans/" + uuid.NewString()
			selectVersion := func(version int, tasks ...map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				body := map[string]any{"source": "owner", "plan_group": "owner", "generation": 1,
					"artifact_id": artifact, "version": version, "tasks": tasks}
				caller := architect
				if relay {
					body["plan_attempt"], body["architect_session"] = custody.Attempt, architect.Token
					caller = rig.Daemon
				}
				return rig.Call(t, http.MethodPut, path, caller, body)
			}
			gen := map[string]any{"id": "gen", "role": "client-generator"}
			review := map[string]any{"id": "review", "role": "reviewer", "needs": []string{"gen"}, "attests": []string{"gen"}}
			unchecked := map[string]any{"id": "review", "role": "reviewer", "needs": []string{"gen"}}
			read := func() *workflowstore.TaskWorkflow {
				t.Helper()
				return readPlanRefusalWorkflow(t, rig)
			}
			apitest.WantStatus(t, "select the repository-role task with its checker", selectVersion(1, gen, review), http.StatusOK)
			attempt := testserver.TakeDispositionTask(t, rig, apitest.TaskSlotIn(t, *read(), "gen"), team)
			worker := rig.Worker(t, "session-client-generator")
			binding := uuid.NewString()
			apitest.WantStatus(t, "confirm the launch with the type the repository role resolved to", rig.Call(t, http.MethodPut,
				"/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
					"team_run": team, "session": worker.Token, "binding_id": binding, "role_type": tc.roleType,
					"readiness_revision": rig.LaunchRevision(t, attempt),
				}), http.StatusOK)
			if got := apitest.TaskAttemptIn(t, *read(), attempt); got.RoleType != tc.roleType {
				t.Fatalf("the launch recorded type %q, want %s", got.RoleType, tc.roleType)
			}
			if tc.roleType != "implementation" {
				apitest.WantStatus(t, "drop the check of a task recorded as "+tc.roleType, selectVersion(2, gen, unchecked), http.StatusOK)
				if version := read().Plan.Document.Version; version != 2 {
					t.Fatalf("the accepted edit left version %d selected, want 2", version)
				}
				return
			}
			requireRefusedEdit := func() {
				t.Helper()
				before := read()
				requirePlanInputReason(t, selectVersion(2, gen, unchecked), "no task checks gen. Add a task whose attests names gen.")
				requirePlanRefusalWorkflowKept(t, rig, before)
			}
			requireRefusedEdit()
			receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "gen reports its commit", rig.Submit(t, attempt, binding, worker,
				report.Facts{Summary: "Generated the client", Commit: apitest.TaskWorkflowHead}), http.StatusOK))
			if got := apitest.TaskAttemptIn(t, *read(), attempt); got.Report == nil || got.Report.ID != receipt.ID || receipt.ID == "" {
				t.Fatalf("gen's original receipt %s was not kept: %+v", receipt.ID, got)
			}
			requireRefusedEdit()
		})
	}
}

func TestPlanSelectionRefusesOnlyDefiniteDuplicatePullBindings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		resultOffset int
		hasResult    bool
		merges       bool
		explicit     bool
		legacy       bool
		refuse       bool
	}{
		{name: "two explicit bindings", explicit: true, refuse: true},
		{name: "explicit binding and saved result", hasResult: true, merges: true, refuse: true},
		{name: "explicit binding and saved launch identity", hasResult: true, merges: true, legacy: true, refuse: true},
		{name: "explicit binding and different saved launch identity", hasResult: true, merges: true, legacy: true, resultOffset: 1},
		{name: "check reads the same pull only", hasResult: true},
		{name: "check reports a distinct pull", resultOffset: 1, hasResult: true, merges: true},
		{name: "check has not reported", merges: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			workTask := map[string]any{"id": "work", "role": "implementer", "merges": true}
			checkTask := map[string]any{"id": "check", "role": "reviewer", "attests": []string{"work"}, "merges": false}
			f := testserver.NewTaskSettlementFixture(t, workTask, checkTask)
			p := nextChangeWork{head: apitest.TaskWorkflowHead, pull: apitest.SettlementPull}
			q := nextChangeWork{head: p.head, pull: p.pull + 1}
			openNextChangePulls(t, f, p, q)
			work, binding, writer := p.launch(t, f, "work", "session-binding-implementer")
			f.ReportFor(t, work, binding, writer, p.published("Published the work"))
			check, checkBinding, reviewer := p.launch(t, f, "check", "session-binding-reviewer")
			if tc.hasResult {
				receipt := f.ReportFor(t, check, checkBinding, reviewer, report.Facts{Summary: "Independent pass", Verdict: "pass", Commit: p.head, Body: "{}",
					PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: p.pull + tc.resultOffset}})
				if tc.legacy {
					repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, p.pull)
					apitest.SeedExec(t, f.Database, "retain the reporting launch's immutable pull reference", `update workflow_run_launches
						set placement = placement || jsonb_build_object('repository', $3::text, 'pull_request', $4::integer,
							'repository_id', $5::bigint, 'pull_id', $6::bigint)
						where issue_key = $1 and run_id = $2 and launch = 1`,
						f.Issue.Key, check, apitest.SettlementRepo, p.pull, repositoryID, pullID)
					apitest.SeedExec(t, f.Database, "restore a receipt from before identity checks", `update workflow_run_reports
						set pull_identity_checked = false, pull_repository_id = null, pull_request_id = null,
							result_pull_request = result_pull_request - 'repository_id' - 'pull_id'
						where issue_key = $1 and id = $2`, f.Issue.Key, receipt.ID)
				}
			}
			readSelected := func() *workflowstore.Plan {
				t.Helper()
				plan, err := workflowstore.NewestPlan(t.Context(), f.Database.Pool, f.Issue.Key)
				if err != nil || plan == nil {
					t.Fatalf("read the selected plan: %+v, %v", plan, err)
				}
				return plan
			}
			prior := readSelected()
			before := f.Workflow(t)
			checkTask["merges"] = tc.merges
			workTask["repository"], workTask["pull_request"] = apitest.SettlementRepo, p.pull
			if tc.explicit {
				checkTask["repository"], checkTask["pull_request"] = apitest.SettlementRepo, p.pull
			}
			plan := uuid.NewString()
			response := f.Call(t, http.MethodPut, "/plans/"+plan, f.Daemon, map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{workTask, checkTask}})
			if !tc.refuse {
				apitest.WantStatus(t, "select the plan while only the implementer binds its pull request", response, http.StatusOK)
				if now := readSelected(); now.ID != plan {
					t.Fatalf("the accepted plan did not become selected: %+v", now)
				}
				if !tc.hasResult {
					f.ReportFor(t, check, checkBinding, reviewer, report.Facts{Summary: "Independent pass", Verdict: "pass", Commit: p.head, Body: "{}",
						PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: p.pull}})
					gate := apidelivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
					state, err := gate.ResultsAt(t.Context(), f.Issue.Key, p.head, apitest.SettlementRepo, "", p.pull)
					if err != nil || !state.Read || state.AcceptancePassed || len(state.MissingEvidence) != 1 ||
						!slices.Equal(state.Failing, []string{workflowstore.MissingPullRequestBinding}) {
						t.Fatalf("the later report did not produce the existing binding refusal: %+v, %v", state, err)
					}
					for _, want := range []string{"work", "check", "bind", "separate merge task", "depends on the work or the merge task"} {
						if !strings.Contains(state.MissingEvidence[0].Detail, want) {
							t.Errorf("the later binding refusal does not explain %q: %+v", want, state.MissingEvidence)
						}
					}
					detail := state.MissingEvidence[0].Detail
					visible := f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil)
					apitest.WantStatus(t, "read the selected issue's merge evidence", visible, http.StatusOK)
					evidence := apitest.DecodeBody[struct {
						MergeBindingRefusals []string `json:"merge_binding_refusals"`
					}](t, visible)
					if !slices.Equal(evidence.MergeBindingRefusals, []string{detail}) {
						t.Errorf("the issue workflow's binding refusals are %v, want %q", evidence.MergeBindingRefusals, detail)
					}
					close := testserver.CloseRig{RouteTour: f.RouteTour, Issue: f.Issue.Key, Daemon: f.Daemon}
					testserver.WantCloseRefused(t, close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t)), apicode.ClosePullRequestOpen, detail)
					repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, p.pull)
					apitest.SeedExec(t, f.Database, "retain a result for an older pull with the same name", `update workflow_run_reports
						set pull_repository_id = $3, pull_request_id = $4 where issue_key = $1 and run_id = $2`,
						f.Issue.Key, work, repositoryID+1, pullID+1)
					state, err = gate.ResultsAt(t.Context(), f.Issue.Key, p.head, apitest.SettlementRepo, "", p.pull)
					if err != nil || !state.Read || len(state.MissingEvidence) != 1 ||
						!slices.Equal(state.Failing, []string{workflowstore.MissingPullRequestBinding}) ||
						state.MissingEvidence[0].Detail != "" {
						t.Fatalf("the reused name should keep the generic binding refusal: %+v, %v", state, err)
					}
				}
				return
			}
			apitest.RequireRefused(t, response, http.StatusBadRequest, "PLAN_INPUT")
			reasons := []string{"task check", fmt.Sprintf("%s#%d", apitest.SettlementRepo, p.pull)}
			reasons = append(reasons, "by task work", "separate merge task", "depends on the work or the merge task")
			for _, want := range reasons {
				if !strings.Contains(response.Body.String(), want) {
					t.Errorf("the plan refusal does not explain %q: %s", want, response.Body.String())
				}
			}
			if now := readSelected(); !workflowstore.SameSelectedTaskPlan(prior, now) {
				t.Fatalf("the refusal changed the selected plan: before=%+v after=%+v", prior, now)
			}
			after := f.Workflow(t)
			if before.Revision != after.Revision || !reflect.DeepEqual(before.Tasks, after.Tasks) || !reflect.DeepEqual(before.Attempts, after.Attempts) {
				t.Fatal("the refused plan changed task slots or attempts")
			}
		})
	}
}

func TestReviewAnAssignedPullNeedsAReportedContribution(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, roleType string
		merges         bool
		wantBinder     bool
	}{
		{name: "recorded check without a merge", roleType: "review"},
		{name: "recorded check with a merge", roleType: "review", merges: true},
		{name: "untyped check with a merge", merges: true, wantBinder: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := nextChangeWork{head: apitest.TaskWorkflowHead, pull: apitest.SettlementPull}
			source := nextChangeWork{head: target.head, pull: target.pull + 1}
			work := map[string]any{"id": "work", "role": "implementer", "merges": true}
			check := map[string]any{"id": "check", "role": "reviewer", "attests": []string{"work"}, "merges": tc.merges}
			follow := map[string]any{"id": "follow", "role": "reviewer", "attests": []string{"check"}}
			f := testserver.NewTaskSettlementFixture(t, work, check, follow)
			openNextChangePulls(t, f, target, source)
			check["repository"], check["pull_request"] = apitest.SettlementRepo, target.pull
			f.SetPlan(t, work, check, follow)
			workID, binding, writer := source.launch(t, f, "work", "session-unbrought-work")
			f.ReportFor(t, workID, binding, writer, source.published("Published the only implementation on another pull"))

			confirm := func(attempt, binding string, worker testserver.TourCaller, roleType string) *httptest.ResponseRecorder {
				t.Helper()
				return f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
					TeamRun: f.Team, BindingID: binding, AgentKey: worker.Token, Session: worker.Token, RoleType: roleType,
					Repository: apitest.SettlementRepo, PullRequest: target.pull, Revision: target.head, ReadinessRevision: f.LaunchRevision(t, attempt),
				})
			}
			checkID, checkBinding := f.Take(t, "check", f.Team), uuid.NewString()
			reviewer := f.Worker(t, "session-unbrought-check")
			apitest.WantStatus(t, "place the check on its declared pull", confirm(checkID, checkBinding, reviewer, tc.roleType), http.StatusOK)
			f.ReportFor(t, checkID, checkBinding, reviewer, report.Facts{Summary: "Reviewed the other pull's work", Commit: target.head, Verdict: "pass", Body: "{}"})

			workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			attempt := workflow.Attempt(checkID)
			if attempt == nil || attempt.Report == nil || attempt.Report.PullRequest != nil || !attempt.PassStands {
				t.Fatalf("want a standing check without a reported pull: %+v", attempt)
			}
			binder := workflow.MergeProducer(apitest.SettlementRepo, target.pull)
			if tc.wantBinder && (binder == nil || binder.ID != checkID) || !tc.wantBinder && binder != nil {
				t.Errorf("merge binder for pull #%d = %+v, want the check to bind = %t", target.pull, binder, tc.wantBinder)
			}
			followID := f.Take(t, "follow", f.Team)
			response := confirm(followID, uuid.NewString(), f.Worker(t, "session-unbrought-follow"), "review")
			t.Logf("reporting role_type=%q merge binder=%t downstream launch=%d", tc.roleType, binder != nil, response.Code)
			apitest.RequireRefused(t, response, http.StatusConflict, "RUN_REPORT_CONFLICT")
		})
	}
}

func TestAnUpgradeKeepsAlreadySelectedPullBindings(t *testing.T) {
	t.Parallel()
	const migration = 20261231232218
	database := storetest.OpenWithout(t, migration)
	planID, team := uuid.NewString(), uuid.NewString()
	p := nextChangeWork{head: apitest.TaskWorkflowHead, pull: apitest.SettlementPull}
	tasks := []map[string]any{
		{"id": "implementer", "role": "implementer", "merges": true, "repository": apitest.SettlementRepo, "pull_request": p.pull},
		{"id": "check", "role": "reviewer", "attests": []string{"implementer"}, "merges": true},
		{"id": "next", "role": "reviewer", "needs": []string{"check"}},
	}
	body := map[string]any{"source": "default", "generation": 1, "plan_group": "default", "tasks": tasks}
	var issue apitest.TourIssue
	var before workflowstore.TaskWorkflow
	var work, check, workReceipt, checkReceipt string
	connect := func(t *testing.T, tour *testserver.RouteTour) testserver.TaskSettlementFixture {
		t.Helper()
		daemon := testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As
		return testserver.TaskSettlementFixture{TaskWorkflowRig: testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: daemon}, Team: team}
	}
	t.Run("populate the earlier schema", func(t *testing.T) {
		tour := testserver.NewRouteTourOnStore(t, database)
		issue = tour.Issue(t)
		f := connect(t, tour)
		f.HoldSettlementRepository(t)
		openNextChangePulls(t, f, p)
		apitest.WantStatus(t, "select the plan before it has the two results", f.Call(t, http.MethodPut, "/plans/"+planID, f.Daemon, body), http.StatusOK)
		var binding string
		var writer testserver.TourCaller
		work, binding, writer = p.launch(t, f, "implementer", "session-kept-work")
		workReceipt = f.ReportFor(t, work, binding, writer, p.published("Published the work")).ID
		check, binding, writer = p.launch(t, f, "check", "session-kept-check")
		checkReceipt = f.ReportFor(t, check, binding, writer, report.Facts{Summary: "Independent pass", Verdict: "pass", Commit: p.head, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: p.pull}}).ID
		before = f.Workflow(t)
		if workReceipt == "" || checkReceipt == "" || !apitest.TaskSlotIn(t, before, "next").Ready {
			t.Fatalf("the earlier schema did not hold the two saved results and ready successor: %+v", before)
		}
	})
	if t.Failed() {
		return
	}
	applied, err := storetest.MigrateVersions(t.Context(), database, []int{migration})
	if err != nil || !slices.Equal(applied, []int{migration}) {
		t.Fatalf("upgrade the populated store: applied %v, err=%v", applied, err)
	}
	t.Run("keep the selected plan and refuse a fresh selection", func(t *testing.T) {
		f := connect(t, testserver.NewRouteTourOnStore(t, database))
		f.ServeTaskPullIdentity(apitest.SettlementRepo, p.pull)
		apitest.WantStatus(t, "replay the earlier selection", f.Call(t, http.MethodPut, "/plans/"+planID, f.Daemon, body), http.StatusOK)
		refused := f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, body)
		apitest.RequireRefused(t, refused, http.StatusBadRequest, "PLAN_INPUT")
		if !strings.Contains(refused.Body.String(), "duplicates the binding") || !strings.Contains(refused.Body.String(), "by task implementer") {
			t.Fatalf("fresh selection was refused for a different reason: %s", refused.Body.String())
		}
		selected, err := workflowstore.NewestPlan(t.Context(), database.Pool, issue.Key)
		if err != nil || selected == nil || selected.ID != planID {
			t.Fatalf("the upgrade or fresh refusal replaced the selected plan: %+v, %v", selected, err)
		}
		after := f.Workflow(t)
		if before.Revision != after.Revision || !reflect.DeepEqual(before.Tasks, after.Tasks) || !reflect.DeepEqual(before.Attempts, after.Attempts) ||
			apitest.TaskAttemptIn(t, after, work).Report.ID != workReceipt || apitest.TaskAttemptIn(t, after, check).Report.ID != checkReceipt {
			t.Fatal("the saved plan lost its tasks, attempts, or accepted reports after upgrade")
		}
		const text = "Refine the retained implementation."
		doc := testserver.CreateIssueDocument(t, f.Handler, issue.Key, "work.md",
			":::plan_task{#implementer role=\"implementer\"}\n"+text+"\n:::\n\n"+
				":::plan_task{#check role=\"reviewer\"}\n:::\n\n:::plan_task{#next role=\"reviewer\"}\n:::\n")
		apitest.WantStatus(t, "attach the first document and refine the work text",
			f.Call(t, http.MethodPut, "/plans/"+planID, f.Daemon, apitest.WithFields(body,
				map[string]any{"source": "owner", "artifact_id": doc.ID, "version": 1})), http.StatusOK)
		edited, err := workflowstore.NewestPlan(t.Context(), database.Pool, issue.Key)
		if err != nil || edited == nil || edited.Document == nil || edited.Tasks[0].Text != text ||
			!slices.EqualFunc(edited.Tasks, selected.Tasks, func(a, b workflowstore.PlanTask) bool { return a.TaskKey() == b.TaskKey() }) {
			t.Fatalf("the first document did not keep the selected task identities: %+v, %v", edited, err)
		}
		after = f.Workflow(t)
		if apitest.TaskAttemptIn(t, after, work).Report.ID != workReceipt || apitest.TaskAttemptIn(t, after, check).Report.ID != checkReceipt {
			t.Fatal("the text edit lost an accepted report")
		}
		testserver.TakeDispositionTask(t, f.TaskWorkflowRig, apitest.TaskSlotIn(t, after, "next"), f.Team)
	})
}

func TestMergeEvidenceUsesTheSavedAuthorAfterHolderReplacement(t *testing.T) {
	t.Parallel()
	for _, missingAuthor := range []bool{false, true} {
		name := "saved author and independent replacement"
		if missingAuthor {
			name = "reporting launch lacks the writer identity"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t,
				map[string]any{"id": "work", "role": "implementer", "merges": true},
				map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}},
				map[string]any{"id": "independent", "role": "reviewer", "attests": []string{"work"}})
			p := nextChangeWork{head: apitest.TaskWorkflowHead, pull: apitest.SettlementPull}
			openNextChangePulls(t, f, p)
			prefix := "legion-" + strings.ToLower(core.LegionProjectOfForTest(f.Issue.Key)) + "-" + strings.ToLower(f.Issue.Key) + "-"
			const author = "original-author"
			setHolder := func(session, claim string) {
				t.Helper()
				apitest.WantStatus(t, "publish the current holder", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
					map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "implementer", Session: session, Claim: claim}}}), http.StatusOK)
			}
			launch := func(task, session, agent string) (string, string, testserver.TourCaller) {
				t.Helper()
				attempt, binding := f.Take(t, task, f.Team), uuid.NewString()
				worker := f.Worker(t, session)
				apitest.WantStatus(t, "bind the reporting launch", f.Call(t, http.MethodPut,
					"/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
						TeamRun: f.Team, BindingID: binding, Session: session, AgentKey: agent,
						Repository: apitest.SettlementRepo, PullRequest: p.pull, Revision: p.head, ReadinessRevision: f.LaunchRevision(t, attempt),
					}), http.StatusOK)
				return attempt, binding, worker
			}
			original := prefix + author
			if missingAuthor {
				original = ""
			}
			setHolder("session-original-holder", original)
			work, binding, writer := launch("work", "session-original-holder", original)
			published := f.ReportFor(t, work, binding, writer, p.published("Published the work"))
			saved := apitest.TaskAttemptIn(t, f.Workflow(t), work)
			if reporting := saved.LatestLaunch(); reporting == nil || reporting.Agent != original {
				t.Fatalf("the writer's reporting launch did not retain the old identity %q: %+v", original, reporting)
			}

			setHolder("session-replacement-holder", prefix+author)
			actual := apitest.WantStatus(t, "read the replaced holder", f.Call(t, http.MethodGet, "/role-holder-session-set", f.Daemon, nil), http.StatusOK)
			if !strings.Contains(actual.Body.String(), "session-replacement-holder") || strings.Contains(actual.Body.String(), "session-original-holder") {
				t.Fatalf("the original holder was not replaced: %s", actual.Body.String())
			}
			review, binding, reviewer := launch("review", "session-replacement-holder", author)
			pass := report.Facts{Summary: "The revision passes", Commit: p.head, Verdict: "pass", Body: "{}"}
			f.ReportFor(t, review, binding, reviewer, pass)
			if received := apitest.TaskAttemptIn(t, f.Workflow(t), review); !received.PassStands || len(received.Independent) != 0 {
				t.Fatalf("the holder's report should stand without proving independence from the old writer: %+v", received)
			}
			gate := apidelivery.NewGateReader((*api.ServerDepsForTest(f.Served)), nil)
			readGate := func() []workflowstore.MissingEvidence {
				t.Helper()
				state, err := gate.ResultsAt(t.Context(), f.Issue.Key, p.head, apitest.SettlementRepo, "", p.pull)
				if err != nil || !state.Read || !state.AcceptancePassed {
					t.Fatalf("read merge evidence: %+v, err=%v", state, err)
				}
				return apitest.EvidenceOfKind(state.MissingEvidence, workflowstore.MissingIndependentPass)
			}
			if missing := readGate(); len(missing) != 1 || missing[0].Input != saved.TaskKey {
				t.Fatalf("the replacement holder did not leave the writer's independent pass missing: %+v", missing)
			}
			setHolder("session-independent-holder", prefix+"independent-agent")
			independent, binding, reviewer := launch("independent", "session-independent-holder", "independent-agent")
			f.ReportFor(t, independent, binding, reviewer, pass)
			setHolder("session-later-holder", prefix+"later-agent")
			workflow := f.Workflow(t)
			if got := apitest.TaskAttemptIn(t, workflow, work); got.Report == nil || got.Report.ID != published.ID || got.LatestLaunch().Agent != original {
				t.Fatalf("holder replacement changed the earlier work's stored evidence: %+v", got)
			}
			check := apitest.TaskAttemptIn(t, workflow, independent)
			if !check.PassStands || slices.Contains(check.Independent, saved.TaskKey) == missingAuthor {
				t.Fatalf("independence after holder replacement = %+v (missing writer identity %t)", check, missingAuthor)
			}
			missing := readGate()
			if missingAuthor {
				if len(missing) != 1 || missing[0].Input != saved.TaskKey || !strings.Contains(missing[0].Detail, "agent identity") || !strings.Contains(missing[0].Detail, work) {
					t.Errorf("the gate does not name the missing writer identity of attempt %s: %+v", work, missing)
				}
			} else if len(missing) != 0 {
				t.Errorf("the independent replacement did not clear the writer's gate: %+v", missing)
			}
		})
	}
}

func TestASelectedPlanKeepsAliasBindingsOnTextEdit(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	const renamed = "acme/widgets-renamed"
	const old = apitest.SettlementRepo
	const number = apitest.SettlementPull
	repositoryID, pullID := apitest.TestPullIDs(old, number)
	for _, repo := range []string{old, renamed} {
		apitest.WriteHead(t, rig.Database, repo, number, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
		apitest.SeedExec(t, rig.Database, "GitHub keeps the same identity across a rename", `update pull_request_heads set pull_repository_id=$3, pull_request_id=$4 where repo=$1 and number=$2`, repo, number, repositoryID, pullID)
		apitest.VerifyFixturePullRepository(t, rig.Database, repo, number)
	}
	first := ":::plan_task{#one}\nFirst work.\n:::\n\n:::plan_task{#two}\nSecond work.\n:::\n"
	second := strings.Replace(first, "First work.", "First work with revised instructions.", 1)
	third := strings.Replace(second, "Second work.", "Review the work.", 1)
	fourth := strings.Replace(third, "Review the work.", "Review and merge the work.", 1)
	document := apitest.UploadVersionsTo(t, rig.Handler, rig.Issue.Key, "plan.md", first, second, third, fourth)
	path := "/plans/" + uuid.NewString()
	tasks := []map[string]any{
		{"id": "one", "role": "implementer", "merges": true, "repository": old, "pull_request": number},
		{"id": "two", "role": "implementer", "merges": true, "repository": renamed, "pull_request": number},
	}
	selectVersion := func(version int) *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{"source": "owner", "generation": 1, "artifact_id": document, "version": version, "tasks": tasks})
	}
	if response := selectVersion(1); response.Code == http.StatusBadRequest && strings.Contains(response.Body.String(), "duplicates the binding") {
		apitest.SeedExec(t, rig.Database, "model distinct read aliases before importing the prior selection", `update pull_request_heads set pull_request_id=$3, verified_repository_pull_request_id=$3 where repo=$1 and number=$2`, renamed, number, pullID+1)
		apitest.WantStatus(t, "select the setup plan", selectVersion(1), http.StatusOK)
		apitest.SeedExec(t, rig.Database, "load the immutable binding saved by the prior server", `update workflow_task_pull_requests set original_pull_request_id=$3 where repo=$1 and number=$2`, renamed, number, pullID)
		apitest.SeedExec(t, rig.Database, "restore matching observation", `update pull_request_heads set pull_request_id=$3, verified_repository_pull_request_id=$3 where repo=$1 and number=$2`, renamed, number, pullID)
	} else {
		apitest.WantStatus(t, "the previous server can select aliases for one immutable pull", response, http.StatusOK)
	}
	before, err := workflowstore.NewestPlan(t.Context(), rig.Database.Pool, rig.Issue.Key)
	if err != nil || before == nil || before.Document == nil || before.Document.Version != 1 {
		t.Fatalf("selected before edit: %+v, %v", before, err)
	}
	one, err := workflowstore.TaskBoundPullIdentity(t.Context(), rig.Database.Pool, rig.Issue.Key, before.Tasks[0].TaskKey(), old, number)
	if err != nil || !one.Known() {
		t.Fatalf("first saved binding: %+v, %v", one, err)
	}
	two, err := workflowstore.TaskBoundPullIdentity(t.Context(), rig.Database.Pool, rig.Issue.Key, before.Tasks[1].TaskKey(), renamed, number)
	if err != nil || two != one {
		t.Fatalf("second saved binding %+v, %v: want %+v", two, err, one)
	}
	tasks[0]["text"] = "First work with revised instructions."
	apitest.WantStatus(t, "an in-flight plan keeps its original task and pull bindings on a text-only version", selectVersion(2), http.StatusOK)

	tasks[1]["role"], tasks[1]["merges"] = "reviewer", false
	tasks[1]["attests"] = []string{"one"}
	apitest.WantStatus(t, "keep the second alias as a review input", selectVersion(3), http.StatusOK)
	refuseNewOwner := func() {
		t.Helper()
		tasks[1]["merges"] = true
		response := selectVersion(4)
		tasks[1]["merges"] = false
		apitest.RequireRefused(t, response, http.StatusBadRequest, "PLAN_INPUT")
		reason := workflowstore.DuplicateTaskPullBindingReason("two", "one", renamed, number)
		if !strings.Contains(response.Body.String(), reason) {
			t.Fatalf("the new merge binding was refused for a different reason: %s", response.Body)
		}
	}
	refuseNewOwner()
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	work := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "one"))
	worker := f.Worker(t, "session-alias-producer")
	pull := nextChangeWork{head: apitest.TaskWorkflowHead, pull: number}
	f.ReportFor(t, work, f.ConfirmAt(t, work, worker, pull.head), worker, pull.published("Published the work"))

	refuseNewOwner()
}
