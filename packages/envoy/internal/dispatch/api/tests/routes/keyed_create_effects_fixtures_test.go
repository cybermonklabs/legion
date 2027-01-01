//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func effectCreateProofFixtures() []createProofFixture {
	return slices.Concat(planEffectCreateProofFixtures(), reportEffectCreateProofFixtures(), importEffectCreateProofFixtures(),
		goingSourceCreateProofFixtures(), rewriteQuestionCreateProofFixtures())
}

func createProofNotice(created []createProofRow, owner, session, delivery string, fields map[string]any) []createProofExpectedEvent {
	id, target := createProofCreatedID(created, "messages"), "session:"+session
	message := map[string]any{"id": id, "target": target}
	maps.Copy(message, fields)
	return []createProofExpectedEvent{
		createProofEventFields("message.created", owner, message),
		createProofEventFields("message.delivery", owner, map[string]any{
			"message_id": id, "target": target, "attempt": 1, "delivery": delivery, "session_id": session, "state": model.DeliveryStateSent,
		}),
	}
}

func createProofGeneratedSlots(generation int) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) map[string]string {
	return func(*testing.T, *testserver.RouteTour, testserver.TourRequest) map[string]string {
		return map[string]string{
			"repaired": "default/join", "merger": fmt.Sprintf("generated/merger/%d/default/join", generation), "retro": fmt.Sprintf("generated/retro/%d/default/join", generation),
		}
	}
}

// createProofSlotsOfInput also names the input that a task started again keeps.
func createProofSlotsOfInput(generation int, input *string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) map[string]string {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) map[string]string {
		names := createProofGeneratedSlots(generation)(t, tour, request)
		names["input"] = *input
		return names
	}
}

func createProofJoinOf(input string) map[string]any {
	return apitest.WithFields(apitest.JoinedTask(), map[string]any{"needs": []string{input}})
}

func planEffectCreateProofFixtures() []createProofFixture {
	const route = "PUT /api/v2/issues/{key}/plans/{id}"
	const reason = "The remaining review is enough."
	cancelled := func(task string, tasks ...map[string]any) map[string]any {
		return map[string]any{"source": "default", "generation": 2, "tasks": tasks, "cancellations": []map[string]string{{"task": task, "reason": reason}}}
	}
	plan := func(f testserver.TaskWorkflowRig, body map[string]any) (*testserver.RouteTour, testserver.TourRequest) {
		return f.RouteTour, testserver.TourRequest{Path: map[string]string{"key": f.Issue.Key, "id": uuid.NewString()}, Body: body, As: f.Daemon}
	}
	expect := func(notices func(created []createProofRow) []createProofExpectedEvent) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) createProofEventBuilder {
		return func(t *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
			body := createProofObject(t, request.Body)
			first := createProofObject(t, body["tasks"].([]any)[0])
			recorded := createProofEventFields(model.PlanRecordedEventType, "record:"+request.Path["key"], map[string]any{
				"id": request.Path["id"], "source": body["source"], "generation": body["generation"], "tasks.0.id": first["id"],
			})
			return func(_ *testing.T, _ *httptest.ResponseRecorder, created []createProofRow) []createProofExpectedEvent {
				return append([]createProofExpectedEvent{recorded}, notices(created)...)
			}
		}
	}
	stopped := func(task string) func([]createProofRow) []createProofExpectedEvent {
		return func(created []createProofRow) []createProofExpectedEvent {
			return createProofNotice(created, "agent:"+apitest.TourRecipient, apitest.TourRecipient, "aside", map[string]any{
				"issue_key": nil, "author.kind": "system", "author.id": "dispatch-task-workflow", "body": "Task `" + task + "` was cancelled. Reason: " + reason,
			})
		}
	}
	endsRound := func(variant string, based bool) createProofFixture {
		var input string
		fixture := createProofFixture{
			Route: route, Variant: variant, Status: http.StatusOK,
			Stores: map[string]int{"workflow_nodes": 1, "workflow_plan_cancellation_answers": 1, "workflow_task_attempts": 1,
				"workflow_task_slots": 2, "messages": 1, "message_deliveries": 1, "delivery_intents": 1},
			Names: createProofSlotsOfInput(2, &input), ExpectEvents: expect(stopped("owed")),
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				kept := []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("failed")}
				if based {
					kept = []map[string]any{apitest.GraphTask("base"), createProofJoinOf("base"), apitest.ReviewOfJoin("failed")}
				}
				f := testserver.NewTaskSettlementFixture(t, append(slices.Clone(kept), apitest.ReviewOfJoin("owed"))...)
				if based {
					first := f.Worker(t, "session-keyed-base")
					input = f.Take(t, "base", f.Team)
					f.ReportFor(t, input, f.ConfirmAt(t, input, first, apitest.LifecycleNextHead), first,
						report.Facts{Summary: "Implemented the base", Commit: apitest.LifecycleNextHead, Body: "{}"})
				}
				f.ReportJoin(t, f.Take(t, "join", f.Team), apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
				failed, owed := f.Take(t, "failed", f.Team), f.Take(t, "owed", f.Team)
				reviewer := f.Worker(t, "session-keyed-reviewer")
				binding := f.ConfirmAt(t, failed, reviewer, apitest.TaskWorkflowHead)
				f.ConfirmAt(t, owed, f.Worker(t, apitest.TourRecipient), apitest.TaskWorkflowHead)
				f.ReportReview(t, failed, binding, reviewer, "fail")
				return plan(f.TaskWorkflowRig, cancelled("owed", kept...))
			},
		}
		if based {
			fixture.Stores["workflow_task_attempt_inputs"] = 1
		}
		return fixture
	}
	var waiting struct{ issue, role, need, selected string }
	return []createProofFixture{
		{
			Route: route, Variant: "takes-out-a-running-task", Status: http.StatusOK,
			Stores: map[string]int{"workflow_nodes": 1, "workflow_plan_cancellation_answers": 1, "workflow_task_slots": 2, "messages": 1, "message_deliveries": 1, "delivery_intents": 1},
			Names:  createProofGeneratedSlots(2), ExpectEvents: expect(stopped("review")),
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
				f.ReportJoin(t, f.Take(t, "join", f.Team), apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
				f.ConfirmAt(t, f.Take(t, "review", f.Team), f.Worker(t, apitest.TourRecipient), apitest.TaskWorkflowHead)
				return plan(f.TaskWorkflowRig, cancelled("review", apitest.JoinedTask()))
			},
		},
		endsRound("ends-a-failure-round", false),
		endsRound("ends-a-failure-round-of-a-task-with-an-input", true),
		{
			Route: route, Variant: "names-a-pull-request", Status: http.StatusOK,
			Stores:       map[string]int{"workflow_nodes": 1, "workflow_task_slots": 1, "workflow_task_pull_requests": 1},
			ExpectEvents: expect(func([]createProofRow) []createProofExpectedEvent { return nil }),
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				const repo, number = "acme/widgets", 73
				rig := testserver.NewTaskWorkflowRig(t)
				rig.ServeRepositoryRead(repo)
				testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
				apitest.WriteHead(t, rig.Database, repo, number, apitest.TaskWorkflowHead, "open", rig.Issue.Key)
				apitest.SeedExec(t, rig.Database, "read the repository of the branch", `
					insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
					select repo, number, head_sha, event_at, $3, true from pull_request_heads where repo = $1 and number = $2`, repo, number, rig.Issue.Key)
				return plan(rig, map[string]any{"source": "default", "generation": 1,
					"tasks": []map[string]any{{"id": "verify", "role": "reviewer", "repository": repo, "pull_request": number}}})
			},
		},
		{
			Route: route, Variant: "takes-out-a-task-that-another-waits-for", Status: http.StatusOK,
			Stores: map[string]int{"workflow_nodes": 1, "workflow_task_slots": 1, "comments": 1, "comment_mentions": 1, "comment_deliveries": 1, "delivery_intents": 1},
			Names: func(*testing.T, *testserver.RouteTour, testserver.TourRequest) map[string]string {
				return map[string]string{"selected": waiting.selected}
			},
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				listener, broker := apitest.NewRoleRouteListener(t), ciphertokentest.NewStubBroker(t)
				handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
					EnvoyURL: listener.Server.URL, Relay: true, TestHooks: true, Admins: []string{"alice"}, BrokerTokens: apitest.StubBrokerTokens(t, broker),
				})
				tour := &testserver.RouteTour{Handler: handler, Database: database, Served: served, BrokerTokens: broker}
				apitest.ActivateQualifiedNeedFixture(t, database)
				producer, waiter := testserver.NewDependencyPlanIssue(t, tour, "work"), testserver.NewDependencyPlanIssue(t, tour, "work")
				testserver.SeedHeldQualifiedNeed(t, database, waiter, producer)
				apitest.EditToVersion(t, handler, producer.Issue.Document, 2, map[string]any{"op": "insert", "after": "end", "markdown": ":::plan_task{#remaining}\nCarry out the rest.\n:::\n"})
				testserver.AwaitSettled(t, database, producer.Issue.Document)
				waiting.issue, waiting.role, waiting.need = waiter.Issue.Key, legionkit.LegionRoleTokenOfForTest(waiter.Issue.Key, "architect"), producer.Need("work")
				waiting.selected = producer.Issue.Key + "/spec#remaining@2"
				listener.Claim(waiting.role, apitest.TourRecipient, true)
				return plan(producer.TaskWorkflowRig, map[string]any{"source": "owner", "artifact_id": producer.Issue.Document, "version": 2, "generation": 2,
					"tasks": []map[string]any{apitest.GraphTask("remaining")}})
			},
			ExpectEvents: expect(func(created []createProofRow) []createProofExpectedEvent {
				id, owner := createProofText(createProofCreatedID(created, "comments")), "issue:"+waiting.issue
				return []createProofExpectedEvent{
					createProofEventFields("comment.created", owner, map[string]any{
						"id": id, "author.kind": "system", "author.id": "task-dependencies",
						"body": "dispatch://role/" + waiting.role + " The selected plan removed " + waiting.need + ". This issue still waits for that task's result.",
					}),
					createProofReceipt("comment.delivery", owner, id, "role:"+waiting.role, "steer", apitest.TourRecipient, 1),
				}
			}),
		},
	}
}

func reportEffectCreateProofFixtures() []createProofFixture {
	const route = "PUT /api/v2/issues/{key}/runs/{run}/reports"
	rejection := report.Facts{Summary: "The review found a defect", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}", FailedTasks: []string{"join"}}
	stores := func(more map[string]int) map[string]int {
		more["workflow_run_reports"], more["workflow_run_report_acceptances"], more["handoffs"] = 1, 1, 1
		return more
	}
	change := func(_ *testing.T, request testserver.TourRequest) testserver.TourRequest {
		submission := request.Body.(report.Submission)
		submission.Summary = "Another account of the same review"
		request.Body = submission
		return request
	}
	expect := func(phase string, version int, delivery string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) createProofEventBuilder {
		return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
			return func(t *testing.T, first *httptest.ResponseRecorder, created []createProofRow) []createProofExpectedEvent {
				receipt, owner := apitest.DecodeBody[report.Receipt](t, first), "issue:"+request.Path["key"]
				expected := []createProofExpectedEvent{
					createProofEventFields("handoff.recorded", owner, map[string]any{"handoff_id": receipt.HandoffID, "phase": phase, "version": version}),
					createProofEventFields(report.Event, owner, map[string]any{"run": request.Path["run"], "receipt": receipt.ID}),
				}
				if createProofCreatedID(created, "messages") == nil {
					return expected
				}
				return append(expected, createProofNotice(created, owner, apitest.TourRecipient, delivery, map[string]any{
					"issue_key": request.Path["key"], "author.kind": "system", "author.id": "dispatch-task-workflow",
				})...)
			}
		}
	}
	names := func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) map[string]string {
		t.Helper()
		held, err := workflowstore.NewestPlan(t.Context(), tour.Database.Pool, request.Path["key"])
		if err != nil || held == nil {
			t.Fatalf("read the plan of %s: %+v, %v", request.Path["key"], held, err)
		}
		return map[string]string{"plan": held.ID, "repaired": "default/join"}
	}
	return []createProofFixture{
		{
			Route: route, Variant: "fails-a-delivered-input", Status: http.StatusOK, Change: change, ExpectEvents: expect("review", 1, ""),
			Stores: stores(map[string]int{"workflow_task_defects": 1}),
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
				f.ReportJoin(t, f.Take(t, "join", f.Team), apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
				review, reviewer := f.Take(t, "review", f.Team), f.Worker(t, "session-keyed-reviewer")
				binding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
				testserver.RecordHistoricalDefectTestDelivery(t, f, apitest.TaskWorkflowHead)
				return f.RouteTour, testserver.TourRequest{Path: map[string]string{"key": f.Issue.Key, "run": review}, As: reviewer,
					Body: report.Submission{Launch: 1, BindingID: binding, Facts: rejection}}
			},
		},
		{
			Route: route, Variant: "fails-an-open-input", Status: http.StatusOK, Change: change, ExpectEvents: expect("review", 1, "aside"), Names: names,
			Stores: stores(map[string]int{"workflow_task_attempts": 1, "workflow_task_failure_rounds": 1, "messages": 1, "message_deliveries": 1, "delivery_intents": 1}),
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"),
					map[string]any{"id": "dependent", "role": "reviewer", "needs": []string{"join"}})
				f.ReportJoin(t, f.Take(t, "join", f.Team), apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
				review, reviewer := f.Take(t, "review", f.Team), f.Worker(t, "session-keyed-reviewer")
				binding := f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead)
				f.ConfirmAt(t, f.Take(t, "dependent", f.Team), f.Worker(t, apitest.TourRecipient), apitest.TaskWorkflowHead)
				return f.RouteTour, testserver.TourRequest{Path: map[string]string{"key": f.Issue.Key, "run": review}, As: reviewer,
					Body: report.Submission{Launch: 1, BindingID: binding, Facts: rejection}}
			},
		},
		{
			Route: route, Variant: "a-finding-for-a-running-fix", Status: http.StatusOK, Change: change, ExpectEvents: expect("test", 1, "btw"), Names: names,
			Stores: stores(map[string]int{"messages": 1, "message_deliveries": 1, "delivery_intents": 1}),
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
				work, implementer := f.Take(t, "work", f.Team), f.Worker(t, "session-keyed-implementer")
				f.ReportFor(t, work, f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer, report.Facts{Summary: "Implemented work", Commit: apitest.TaskWorkflowHead, Body: "{}"})
				test, tester := f.Take(t, "test", f.Team), f.Worker(t, "session-keyed-tester")
				binding := f.ConfirmAt(t, test, tester, apitest.TaskWorkflowHead)
				f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
				failures := f.Workflow(t).CIFailures
				if len(failures) != 1 || failures[0].Source != work {
					t.Fatalf("the failed build started the fixes %+v, want one of %s", failures, work)
				}
				f.ConfirmAt(t, failures[0].Fix, f.Worker(t, apitest.TourRecipient), apitest.TaskWorkflowHead)
				return f.RouteTour, testserver.TourRequest{Path: map[string]string{"key": f.Issue.Key, "run": test}, As: tester, Body: report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
					Summary: "A case still fails", Verdict: "fail", FailedTasks: []string{"work"}, Commit: apitest.TaskWorkflowHead, Body: "{}",
				}}}
			},
		},
		{
			// The base task's report stored version 1 of the issue's implement handoff.
			Route: route, Variant: "work-whose-build-had-failed-before", Status: http.StatusOK, Change: change, ExpectEvents: expect("implement", 2, ""),
			Names: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) map[string]string {
				named := names(t, tour, request)
				named["repaired"] = "default/work"
				var input string
				if err := tour.Database.Pool.QueryRow(t.Context(), `select input_attempt::text from workflow_task_attempt_inputs where attempt = $1::uuid`, request.Path["run"]).Scan(&input); err != nil {
					t.Fatal(err)
				}
				named["input"] = input
				return named
			},
			Stores: stores(map[string]int{"workflow_task_attempts": 1, "workflow_task_attempt_inputs": 1, "workflow_task_failure_rounds": 1, "workflow_task_ci_failures": 1}),
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "base", "role": "implementer"}, map[string]any{"id": "work", "role": "implementer", "needs": []string{"base"}})
				base, first := f.Take(t, "base", f.Team), f.Worker(t, "session-keyed-base")
				f.ReportFor(t, base, f.ConfirmAt(t, base, first, apitest.LifecycleNextHead), first, report.Facts{Summary: "Implemented the base", Commit: apitest.LifecycleNextHead, Body: "{}"})
				work, implementer := f.Take(t, "work", f.Team), f.Worker(t, "session-keyed-implementer")
				binding := f.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead)
				f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
				return f.RouteTour, testserver.TourRequest{Path: map[string]string{"key": f.Issue.Key, "run": work}, As: implementer, Body: report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
					Summary: "Implemented work", Commit: apitest.TaskWorkflowHead, Body: "{}",
				}}}
			},
		},
		{
			Route: route, Variant: "report-of-a-retired-launch", Status: http.StatusOK, Change: change,
			Stores: map[string]int{"workflow_run_reports": 1, "workflow_run_report_acceptances": 1},
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask())
				join, joiner := f.Take(t, "join", f.Team), f.Worker(t, "session-keyed-joiner")
				binding := f.ConfirmAt(t, join, joiner, apitest.TaskWorkflowHead)
				apitest.WantStatus(t, "retire the launch before its report", f.Call(t, http.MethodDelete, "/runs/"+join+"/launches/1?cancel=true", f.Daemon, nil), http.StatusOK)
				return f.RouteTour, testserver.TourRequest{Path: map[string]string{"key": f.Issue.Key, "run": join}, As: joiner, Body: report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
					Summary: "Failed on the earlier checkout", Verdict: "fail", Commit: apitest.TaskWorkflowHead,
				}}}
			},
			ExpectEvents: func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
				return createProofEventList(createProofEventFields(report.TaskChangedEvent, "issue:"+request.Path["key"], map[string]any{"task": "join"}))
			},
		},
	}
}

func createProofImportedAttempt(issue, id, task, team, session string, facts map[string]any) map[string]any {
	receipt := apitest.WithFields(map[string]any{"id": uuid.NewString(), "issue": issue, "run": id, "launch": 1,
		"summary": "Worked before the import", "session": session, "status": "applied"}, facts)
	placement := map[string]any{"workspace": "issue", "place_key": "default/" + task, "revision": apitest.TaskWorkflowHead}
	if facts["pull_request"] != nil {
		placement["repository"], placement["pull_request"] = apitest.SettlementRepo, apitest.SettlementPull
		placement["repository_id"], placement["pull_id"] = apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	}
	attempt := map[string]any{"id": id, "task": task, "team_run": team, "current": true, "report": receipt,
		"launches": []map[string]any{{"number": 1, "session": session, "binding_id": uuid.NewString(), "placement": placement}}}
	if facts["verdict"] == "pass" {
		attempt["decision"] = "pass"
	}
	return attempt
}

func createProofImportedBase(t *testing.T, f testserver.TaskSettlementFixture, id, team string, joined map[string]any) map[string]any {
	t.Helper()
	joined["inputs"] = []map[string]any{{"attempt": id, "attests": false}}
	return createProofImportedAttempt(f.Issue.Key, id, "base", team, f.Worker(t, "session-keyed-base").Token,
		map[string]any{"verdict": "pass", "commit": apitest.TaskWorkflowHead})
}

func importEffectCreateProofFixtures() []createProofFixture {
	const route = "PUT /api/v2/issues/{key}/workflow/import"
	fixtures := []createProofFixture{
		{
			Route: route, Variant: "launch-with-its-report", Status: http.StatusOK,
			Stores: map[string]int{"workflow_task_imports": 1, "workflow_nodes": 1, "workflow_task_slots": 1, "workflow_task_attempts": 1,
				"workflow_run_launches": 1, "workflow_run_reports": 1},
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				rig := testserver.NewTaskWorkflowRig(t)
				worker := rig.Worker(t, "session-0123456789abcdef")
				return rig.RouteTour, testserver.TourRequest{Path: map[string]string{"key": rig.Issue.Key}, As: rig.Daemon, Body: map[string]any{
					"import_id": uuid.NewString(),
					"plan": map[string]any{"id": uuid.NewString(), "source": "default", "generation": 1,
						"tasks": []map[string]any{{"id": "published-check", "role": "tester", "merges": false}}},
					"attempts": []map[string]any{createProofImportedAttempt(rig.Issue.Key, uuid.NewString(), "published-check", uuid.NewString(), worker.Token, nil)},
				}}
			},
		},
		{
			Route: route, Variant: "wait-on-a-person", Status: http.StatusOK,
			Stores: map[string]int{"workflow_task_imports": 1, "workflow_people_waits": 1},
			Before: func(*testing.T, *testserver.RouteTour, testserver.TourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent) {
				return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow, committed []createProofEvent) {
					var stored []int64
					for _, event := range committed {
						stored = append(stored, event.ID)
					}
					if named := createProofAcknowledgement(t, first).EventIDs; !slices.Equal(named, stored) {
						t.Errorf("the answer names the events %v, want the stored %v", named, stored)
					}
				}
			},
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				f := createProofPeople(t)
				ask := f.Open(t)
				return f.Tour, testserver.TourRequest{Path: map[string]string{"key": f.Issue.Key}, As: f.Daemon, Body: map[string]any{
					"import_id": uuid.NewString(), "attempts": []any{},
					"person_wait": map[string]any{"id": uuid.NewString(), "ask_id": ask.ID, "ask_revision": testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.opened").Seq},
				}}
			},
		},
	}
	for _, input := range []struct {
		variant          string
		delivered, based bool
		imported         int
		defects, reopens int
	}{
		{variant: "report-fails-a-delivered-input", delivered: true, imported: 2, defects: 1},
		{variant: "report-fails-an-open-input", imported: 2, reopens: 1},
		{variant: "report-fails-an-open-input-that-has-an-input", based: true, imported: 3, reopens: 1},
	} {
		var base string
		inputs := input.imported - 1
		if input.based {
			inputs++
		}
		fixtures = append(fixtures, createProofFixture{
			Route: route, Variant: input.variant, Status: http.StatusOK, Names: createProofSlotsOfInput(1, &base),
			Stores: map[string]int{"workflow_task_imports": 1, "workflow_nodes": 1, "workflow_task_slots": input.imported + 2, "workflow_task_attempts": input.imported + input.reopens,
				"workflow_task_attempt_inputs": inputs, "workflow_run_launches": input.imported, "workflow_run_reports": input.imported, "workflow_task_defects": input.defects, "workflow_task_failure_rounds": input.reopens},
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				f := testserver.NewTaskSettlementFixture(t)
				if input.delivered {
					testserver.RecordHistoricalDefectTestDelivery(t, f, apitest.TaskWorkflowHead)
				}
				join, review, team := uuid.NewString(), uuid.NewString(), uuid.NewString()
				joined := createProofImportedAttempt(f.Issue.Key, join, "join", team, f.Worker(t, "session-keyed-joiner").Token,
					map[string]any{"verdict": "pass", "commit": apitest.TaskWorkflowHead, "pull_request": map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull}})
				failed := createProofImportedAttempt(f.Issue.Key, review, "review", team, f.Worker(t, "session-keyed-reviewer").Token,
					map[string]any{"verdict": "fail", "commit": apitest.TaskWorkflowHead, "failed_tasks": []string{"join"}})
				failed["inputs"] = []map[string]any{{"attempt": join, "attests": true}}
				tasks, attempts := []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("review")}, []map[string]any{joined, failed}
				if input.based {
					base = uuid.NewString()
					attempts = slices.Insert(attempts, 0, createProofImportedBase(t, f, base, team, joined))
					tasks = []map[string]any{apitest.GraphTask("base"), createProofJoinOf("base"), apitest.ReviewOfJoin("review")}
				}
				return f.RouteTour, testserver.TourRequest{Path: map[string]string{"key": f.Issue.Key}, As: f.Daemon, Body: map[string]any{
					"import_id": uuid.NewString(), "attempts": attempts,
					"plan": map[string]any{"id": uuid.NewString(), "source": "default", "generation": 1, "tasks": tasks},
				}}
			},
		})
	}
	for index := range fixtures {
		waits := fixtures[index].Stores["workflow_people_waits"] > 0
		fixtures[index].ExpectEvents = func(t *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
			changed := createProofEventFields(report.TaskChangedEvent, "issue:"+request.Path["key"], map[string]any{"task": ""})
			if !waits {
				return createProofEventList(changed)
			}
			wait := createProofObject(t, createProofObject(t, request.Body)["person_wait"])
			return createProofEventList(createProofEventFields("workflow.wait.declared", "issue:"+request.Path["key"], map[string]any{
				"wait_id": wait["id"], "ask_id": wait["ask_id"], "ask_revision": wait["ask_revision"],
			}), changed)
		}
	}
	return fixtures
}

type createProofAnswerer struct{ hits []going.Hit }

func (answerer createProofAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	if _, err := request.Bodies(ctx, answerer.hits); err != nil {
		return err
	}
	return emit(going.End(0, 0))
}

func goingSourceCreateProofFixtures() []createProofFixture {
	return []createProofFixture{{
		Route: "POST /api/v2/going-requests", Variant: "answer-reads-a-comment-and-a-message", Status: http.StatusCreated,
		Stores:       map[string]int{"going_requests": 1, "going_request_sources": 2, "going_request_posts": 2},
		EventAbsence: "going_routes.go: a command-bar request and its answer write going rows and frames, not Dispatch events",
		Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
			answerer := &createProofAnswerer{}
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: answerer})
			issue := apitest.CreateInteractionIssue(t, handler, "KEYBAR", "An issue that the command bar reads", "A spec.\n")
			comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The rollout starts on Monday."}, "alice")
			message := apitest.DecodeBody[model.Message](t, apitest.OutsidePerson("alice").Must(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
				map[string]any{"body": "The rollout needs a second look."}, http.StatusCreated))
			answerer.hits = []going.Hit{{Kind: "comment", ID: comment.ID, Snippet: comment.Body}, {Kind: "message", ID: message.ID, Snippet: message.Body}}
			return &testserver.RouteTour{Handler: handler, Database: database, Served: served}, testserver.TourRequest{Body: map[string]any{"words": "When does the rollout start?"}, As: testserver.TourPerson("alice")}
		},
		Settle: func(t *testing.T, tour *testserver.RouteTour, _ testserver.TourRequest, first *httptest.ResponseRecorder) {
			t.Helper()
			id := createProofAnswerID(t, createProofAnswer(t, first), "id")
			testwait.Until(t, "the answer of command-bar request "+id+" to end", func() (int, bool) {
				frames, _, err := api.ServerReadGoingStreamForTest(tour.Served, t.Context(), id, 0)
				if err != nil {
					t.Fatal(err)
				}
				return len(frames), len(frames) > 0 && frames[len(frames)-1].Event.Terminal()
			})
		},
	}}
}

func rewriteQuestionCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for route, body := range map[string]map[string]any{
		"POST /api/v2/asks/{id}/rewrites":            nil,
		"POST /api/v1/asks/{id}/instructed-rewrites": {"instructions": "Make it shorter."}, "POST /api/v2/asks/{id}/instructed-rewrites": {"instructions": "Make it shorter."},
	} {
		fixtures = append(fixtures, rewriteQuestionCreateProofFixture(route, body, false), rewriteQuestionCreateProofFixture(route, body, true))
	}
	return fixtures
}

// A question that stands in a document is rewritten there; here the rewrite writes the approved words back.
func rewriteQuestionCreateProofFixture(route string, body map[string]any, inDocument bool) createProofFixture {
	clock, held := clocktest.New(time.Now()), &createProofDocument{}
	variant, question := "asks-the-writers-session", apitest.RewriteBody
	stores := map[string]int{"ask_rewrites": 1, "messages": 1, "message_deliveries": 1, "delivery_intents": 1}
	if inDocument {
		variant, question = "restores-the-approved-question-block", strings.ReplaceAll(apitest.RewriteBody, "\n", " ")
		stores["doc_updates"], stores["artifact_versions"], stores["artifact_reviews"] = 1, 1, 1
	}
	return createProofFixture{
		Route: route, Variant: variant, Status: http.StatusAccepted, Stores: stores,
		Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
			var database *store.Store
			// The model answers once the question has reached the writer, so the events come in one order.
			rewritten := apitest.KeptRewrite(t)
			if body != nil {
				rewritten = strings.TrimSuffix(rewritten, "}") + `,"kept":[]}`
			}
			answers := modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: rewritten}, Match: func(modeltest.Request) bool {
				return testwait.Holds(testwait.Bounded(t, time.Minute, testwait.Margin()), testwait.Poll, func() bool {
					var sent bool
					err := database.Pool.QueryRow(context.Background(), `select exists (select 1 from ask_rewrites r
							join message_deliveries d on d.message_id = r.question_message where d.state = 'sent')`).Scan(&sent)
					return err == nil && sent
				})
			}}
			rig := testserver.NewRewriteRigWith(t, []string{"btw", "steer"}, apitest.RewriteRigOptions{Clock: clock, Rules: []modeltest.Rule{answers}})
			database = rig.Database
			tour, request := &testserver.RouteTour{Handler: rig.Handler, Database: rig.Database, Served: rig.Served}, testserver.TourRequest{As: testserver.TourPerson("alice")}
			if body != nil {
				request.Body = body
			}
			if !inDocument {
				request.Path = map[string]string{"id": rig.Ask(apitest.RewriteQuestion)}
				return tour, request
			}
			id := rig.UploadBlock("# Rollout\n\n:::ask{urgency=\"med\"}\n" + apitest.RewriteBody +
				"\n\n- Ship it: Release it today, with the failing test.\n- Do not file: Wait until the test passes.\n:::\n")
			ask, owner, _ := createProofAskState(t, tour, id)
			held.id, held.key, held.owner = *ask.BlockArtifactID, rig.Issue, owner
			held.Approve(t, tour)
			apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPatch, "/api/v2/asks/"+id, map[string]any{"question": "Ship it?"}, http.StatusOK)
			testserver.AwaitSettled(t, tour.Database, held.id)
			request.Path = map[string]string{"id": id}
			return tour, request
		},
		ExpectEvents: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
			_, owner, scope := createProofAskState(t, tour, request.Path["id"])
			var version int
			if inDocument {
				version = apitest.LatestVersion(t, tour.Database, held.id).Number + 1
			}
			return func(_ *testing.T, _ *httptest.ResponseRecorder, created []createProofRow) []createProofExpectedEvent {
				rewriting := map[string]any{"id": request.Path["id"], "scope_artifact_id": scope, "rewrite.state": model.RewriteRewriting, "rewrite.by": model.RewriteByPerson}
				edited := map[string]any{"id": request.Path["id"], "scope_artifact_id": scope, "quiet": true, "question": question, "rewrite.by": model.RewriteByPerson, "rewrite.asked_by.id": "alice"}
				if body != nil {
					rewriting["rewrite.instructions"], edited["rewrite.reason"] = body["instructions"], body["instructions"]
				}
				expected := []createProofExpectedEvent{createProofEventFields("ask.rewriting", owner, rewriting)}
				expected = append(expected, createProofNotice(created, "agent:"+apitest.AskWriter, apitest.AskWriter, "btw", map[string]any{"issue_key": nil})...)
				expected = append(expected, createProofEventFields("ask.edited", owner, edited))
				if inDocument {
					expected = append(expected, createProofCarriedEvent(held, version, createProofTextRestored), createProofEventFields("artifact.version", owner, map[string]any{
						"artifact_id": held.id, "name": "rollout.md", "version.number": version, "version.named": false,
					}))
				}
				return expected
			}
		},
		Settle: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest, _ *httptest.ResponseRecorder) {
			t.Helper()
			testwait.Until(t, "the rewrite of ask "+request.Path["id"]+" to end its first pass and send its question", func() (string, bool) {
				var state, delivery string
				if err := tour.Database.Pool.QueryRow(t.Context(), `
						select r.state, coalesce(d.state, '') from ask_rewrites r left join message_deliveries d on d.message_id = r.question_message
						where r.ask_id = $1::uuid`, request.Path["id"]).Scan(&state, &delivery); err != nil {
					t.Fatal(err)
				}
				return state + "/" + delivery, state != model.RewriteRewriting && delivery == model.DeliveryStateSent
			})
			ended := make(chan struct{})
			go func() { api.ServerDetachedForTest(tour.Served).Wait(); close(ended) }()
			testwait.Until(t, "the rewrite to stop waiting for the writer's answer", func() (time.Time, bool) {
				select {
				case <-ended:
					return clock.Now(), true
				default:
					clock.Advance(core.SideQuestionWaitForTest)
					return clock.Now(), false
				}
			})
		},
	}
}
