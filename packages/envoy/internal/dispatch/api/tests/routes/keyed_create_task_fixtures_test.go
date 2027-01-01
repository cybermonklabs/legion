//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

func taskCreateProofFixtures() []createProofFixture {
	fixtures := []createProofFixture{
		{
			Route: "PUT /api/v2/issues/{key}/workflow/import", Variant: "plan-and-current-attempt", Status: http.StatusOK,
			Stores: map[string]int{"workflow_task_imports": 1, "workflow_nodes": 1, "workflow_task_attempts": 1, "workflow_task_slots": 1},
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				issue := tour.Issue(t)
				return tour, testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As,
					Body: map[string]any{
						"import_id": uuid.NewString(),
						"plan": map[string]any{"id": uuid.NewString(), "source": "default", "generation": 1,
							"tasks": []map[string]any{{"id": "check", "role": "tester", "merges": false}}},
						"attempts": []map[string]any{{"id": uuid.NewString(), "task": "check", "team_run": uuid.NewString(), "current": true}},
					}}
			},
			Change: func(t *testing.T, request testserver.TourRequest) testserver.TourRequest {
				t.Helper()
				body := createProofObject(t, request.Body)
				body["import_id"] = uuid.NewString()
				request.Body = body
				return request
			},
			Before: func(t *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent) {
				input := createProofObject(t, request.Body)
				return func(t *testing.T, first *httptest.ResponseRecorder, rows []createProofRow, _ []createProofEvent) {
					answer := createProofAnswer(t, first)
					if answer["import_id"] != input["import_id"] || answer["plan_id"] != input["plan"].(map[string]any)["id"] {
						t.Fatalf("import receipt %+v does not name the submitted import and plan %+v", answer, input)
					}
					attempt := input["attempts"].([]any)[0].(map[string]any)["id"]
					if !containsCreateProofRow(rows, "workflow_task_attempts", "id", attempt) {
						t.Fatalf("import receipt has no independently stored submitted attempt %v: %v", attempt, rows)
					}
				}
			},
		},
		{
			Route: "PUT /api/v2/issues/{key}/workflow/waits/{id}", Variant: "person-answer-wait", Status: http.StatusOK,
			Stores: map[string]int{"workflow_people_waits": 1},
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				f := createProofPeople(t)
				ask := f.Open(t)
				opened := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.opened")
				return f.Tour, testserver.TourRequest{Path: map[string]string{"key": f.Issue.Key, "id": uuid.NewString()}, As: f.Architect,
					Body: map[string]any{"ask_id": ask.ID, "ask_revision": opened.Seq}}
			},
			Change: func(t *testing.T, request testserver.TourRequest) testserver.TourRequest {
				t.Helper()
				body := maps.Clone(request.Body.(map[string]any))
				body["deadline"] = time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)
				request.Body = body
				return request
			},
		},
		{
			Route: "PUT /api/v2/issues/{key}/workflow/waits/{id}", Variant: "task-launch-wait", Status: http.StatusOK,
			Stores: map[string]int{"workflow_task_waits": 1},
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				issue := tour.Issue(t)
				rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
				rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
				team := uuid.NewString()
				attempt := rig.Take(t, "work", team)
				worker := rig.Worker(t, "session-"+uuid.NewString())
				binding := rig.Confirm(t, attempt, team, worker)
				return tour, testserver.TourRequest{Path: map[string]string{"key": issue.Key, "id": uuid.NewString()}, As: rig.Daemon,
					Body: map[string]any{"task_wait": report.TaskWaitDeclaration{
						TaskWaitProof: report.TaskWaitProof{Task: "default/work", Attempt: attempt, Launch: 1, Session: worker.Token, TeamRun: team, BindingID: binding},
						WaitingOn:     "The dependent build", WakeAt: time.Now().UTC().Add(time.Hour),
					}}}
			},
			Change: func(t *testing.T, request testserver.TourRequest) testserver.TourRequest {
				t.Helper()
				body := maps.Clone(request.Body.(map[string]any))
				declaration := body["task_wait"].(report.TaskWaitDeclaration)
				declaration.WaitingOn = "The changed dependent build"
				body["task_wait"] = declaration
				request.Body = body
				return request
			},
		},
	}
	fixtures = append(fixtures, continuationCreateProofFixtures()...)
	for index := range fixtures {
		f := &fixtures[index]
		f.ExpectEvents = func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
			return func(t *testing.T, _ *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
				kind, payload := report.TaskChangedEvent, map[string]any{"task": ""}
				if f.Variant == "person-answer-wait" {
					body := createProofObject(t, request.Body)
					kind, payload = "workflow.wait.declared", map[string]any{"wait_id": request.Path["id"], "ask_id": body["ask_id"], "ask_revision": body["ask_revision"]}
				} else if f.Variant == "task-launch-wait" {
					payload["task"] = "default/work"
				}
				return []createProofExpectedEvent{createProofEventFields(kind, "issue:"+request.Path["key"], payload)}
			}
		}
	}
	return fixtures
}

func containsCreateProofRow(rows []createProofRow, table, field string, value any) bool {
	for _, row := range rows {
		if row.Table == table && row.Body[field] == value {
			return true
		}
	}
	return false
}

func continuationCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, launch := range []struct {
		variant, result, verdict string
		stores                   map[string]int
		based                    bool
	}{
		{variant: "rollback-started-worker"},
		{variant: "launch-with-its-report", result: "passed", verdict: "pass", stores: map[string]int{"workflow_run_reports": 1}},
		{variant: "failed-test-of-a-delivered-input", result: "failed", verdict: "fail",
			stores: map[string]int{"workflow_run_reports": 1, "workflow_task_attempt_inputs": 1, "workflow_task_defects": 1}},
		{variant: "failed-test-of-an-open-input", result: "failed", verdict: "fail",
			stores: map[string]int{"workflow_run_reports": 1, "workflow_task_attempt_inputs": 1, "workflow_task_attempts": 2, "workflow_task_failure_rounds": 1}},
		{variant: "failed-test-of-an-open-input-that-has-an-input", result: "failed", verdict: "fail", based: true,
			stores: map[string]int{"workflow_run_reports": 1, "workflow_task_attempt_inputs": 2, "workflow_task_attempts": 2, "workflow_task_failure_rounds": 1}},
	} {
		var base string
		stores := map[string]int{"workflow_task_import_continuations": 1, "workflow_task_attempts": 1, "workflow_run_launches": 1}
		maps.Copy(stores, launch.stores)
		fixtures = append(fixtures, createProofFixture{
			Route: "PUT /api/v2/issues/{key}/workflow/import/continuation", Variant: launch.variant, Status: http.StatusOK, Stores: stores, Names: createProofSlotsOfInput(1, &base),
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				f := testserver.NewTaskSettlementFixture(t)
				rig, tour, issue := f.TaskWorkflowRig, f.RouteTour, f.Issue
				team, plan, imported := uuid.NewString(), uuid.NewString(), uuid.NewString()
				tester := map[string]any{"id": "default", "role": "tester", "type": "testing", "merges": false}
				build, earlier := map[string]any{"id": "build", "role": "implementer", "merges": false},
					map[string]any{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true}
				if launch.verdict == "fail" {
					if stores["workflow_task_defects"] > 0 {
						testserver.RecordHistoricalDefectTestDelivery(t, f, apitest.TaskWorkflowHead)
					}
					tester["attests"], build = []string{"join"}, apitest.JoinedTask()
					earlier = createProofImportedAttempt(issue.Key, uuid.NewString(), "join", team, f.Worker(t, "session-keyed-joiner").Token,
						map[string]any{"verdict": "pass", "commit": apitest.TaskWorkflowHead, "pull_request": map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull}})
				}
				attempts, tasks := []map[string]any{earlier}, []map[string]any{build, tester}
				if launch.based {
					base = uuid.NewString()
					attempts = slices.Insert(attempts, 0, createProofImportedBase(t, f, base, team, earlier))
					tasks = []map[string]any{apitest.GraphTask("base"), createProofJoinOf("base"), tester}
				}
				apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
					"import_id": imported, "attempts": attempts,
					"plan": map[string]any{"id": plan, "source": "default", "generation": 1, "tasks": tasks},
				}), imported, plan, 1)
				worker := rig.Worker(t, "session-"+uuid.NewString())
				const agent = "legion-leg-leg-1-tester"
				run := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte(issue.Key+"/1/default/step/2/1"))
				step, commits := apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue.Key))),
					map[string]any{"role": "tester", "type": "testing", "agent": agent}), map[string]any{"start_commit": apitest.TaskWorkflowHead}
				attempt := map[string]any{
					"id": run.String(), "task": "default", "team_run": team, "current": true, "role": "tester", "type": "testing",
					"legacy_task": "default", "legacy_place": 2, "started_at": apitest.StepStart, "launches": []map[string]any{{
						"number": 1, "session": worker.Token, "binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(), "agent_key": agent,
						"placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue.Key, "revision": apitest.TaskWorkflowHead},
					}},
				}
				if launch.verdict == "fail" {
					attempt["inputs"] = []map[string]any{{"attempt": earlier["id"], "attests": true}}
					attempt["launches"].([]map[string]any)[0]["placement"].(map[string]any)["repository"] = apitest.SettlementRepo
				}
				if launch.result != "" {
					const body = `{"tested":"HEAD"}`
					var handoff string
					if err := tour.Database.Pool.QueryRow(t.Context(), `insert into handoffs (issue_key, phase, version, body, author, step_session)
						values ($1, 'test', 1, $3, jsonb_build_object('kind', 'session', 'id', $2::text), $2) returning id::text`, issue.Key, worker.Token, body).Scan(&handoff); err != nil {
						t.Fatal(err)
					}
					maps.Copy(step, map[string]any{"ended_at": apitest.StepEnd, "result": launch.result, "report": handoff, "session": worker.Token})
					commits["end_commit"] = apitest.TaskWorkflowHead
					attempt["report"] = map[string]any{"id": uuid.NewSHA1(run, []byte("settled report")).String(), "issue": issue.Key, "run": run.String(), "launch": 1,
						"session": worker.Token, "summary": "Tested", "body": body, "verdict": launch.verdict, "commit": apitest.TaskWorkflowHead,
						"status": "applied", "handoff_id": handoff, "handoff_version": 1}
				}
				rig.WriteStep(t, issue, run.String(), step)
				apitest.WantStatus(t, "record the commits of the earlier step", rig.Send(t, rig.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set"}),
					testserver.StepWriteOf(issue, run.String(), commits), ""), http.StatusOK)
				if launch.verdict == "fail" {
					f.PublishAt(t, apitest.TaskWorkflowHead, nil, *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{
						Check: "proof", State: "no", Reason: "fail", Version: 1,
					}))
				}
				continued := map[string]any{"import_id": imported, "plan_id": plan, "generation": 1, "start": 1, "attempt": attempt}
				return tour, testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: rig.Daemon, Body: continued}
			},
		})
	}
	return fixtures
}
