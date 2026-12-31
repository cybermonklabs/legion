//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskPlanRequiresAJoinedRevisionForSameRepositoryAttestations(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	const repo, pull = "acme/widgets", 73
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
	for i, tc := range []struct {
		name, role, inputRepo string
		join, namedPull       bool
		needJoin              bool
		replay, delegated     bool
		want                  int
	}{
		{name: "independent tester inputs", role: "tester", inputRepo: "ACME/Widgets", want: http.StatusBadRequest},
		{name: "independent reviewer inputs", role: "reviewer", want: http.StatusBadRequest},
		{name: "transitive join", role: "tester", join: true, want: http.StatusOK},
		{name: "join is a normal dependency", role: "tester", join: true, needJoin: true, want: http.StatusOK},
		{name: "independent repositories", role: "reviewer", inputRepo: "acme/other", replay: true, want: http.StatusOK},
		{name: "assigned pull request", role: "tester", namedPull: true, want: http.StatusOK},
		{name: "delegated input evidence", role: "reviewer", delegated: true, want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := map[string]any{"id": "build-b", "role": "implementer"}
			if tc.inputRepo != "" {
				b["repository"] = tc.inputRepo
			}
			if tc.delegated {
				b["child_issue"] = apitest.CreateAtCutIssue(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key),
					"Deliver the second input in a child issue", map[string]any{"parent": rig.Issue.Key})
			}
			tasks := []map[string]any{{"id": "build-a", "role": "implementer"}, b}
			attests := []string{"build-a", "build-b"}
			if tc.join {
				tasks = append(tasks,
					map[string]any{"id": "bridge", "role": "implementer", "needs": []string{"build-b"}},
					map[string]any{"id": "join", "role": "joiner", "needs": []string{"bridge", "build-a"}},
				)
				if !tc.needJoin {
					attests = append(attests, "join")
				}
			}
			check := map[string]any{"id": "check", "role": tc.role, "attests": attests}
			if tc.needJoin {
				check["needs"] = []string{"join"}
			}
			if tc.namedPull {
				check["repository"], check["pull_request"] = repo, pull
			}
			id := uuid.NewString()
			path := "/plans/" + id
			body := map[string]any{"source": "default", "generation": i + 1, "tasks": append(tasks, check)}
			response := rig.Call(t, http.MethodPut, path, rig.Daemon, body)
			apitest.WantStatus(t, "register the attestation plan", response, tc.want)
			if tc.want == http.StatusBadRequest {
				code, diagnostic := testserver.RefusalOf(t, response)
				if code != "PLAN_INPUT" || !strings.Contains(diagnostic, "task check") ||
					!strings.Contains(diagnostic, "build-a") || !strings.Contains(diagnostic, "build-b") ||
					!strings.Contains(diagnostic, "Add a join") {
					t.Fatalf("refusal = %s %q, want PLAN_INPUT naming the tasks and asking for a join", code, diagnostic)
				}
				if plan, found, err := workflowstore.PlanOfIssue(t.Context(), rig.Database.Pool, rig.Issue.Key, id); err != nil || found {
					t.Fatalf("refused plan was stored: found=%t plan=%+v err=%v", found, plan, err)
				}
			}
			if tc.replay {
				apitest.SeedExec(t, rig.Database, "move the issue to the second repository", `update issues set repo = $2 where key = $1`, rig.Issue.Key, tc.inputRepo)
				apitest.WantStatus(t, "replay the registered plan after both inputs resolve to the same repository",
					rig.Call(t, http.MethodPut, path, rig.Daemon, body), http.StatusOK)
				apitest.SeedExec(t, rig.Database, "restore repository inheritance", `update issues set repo = null where key = $1`, rig.Issue.Key)
			}
		})
	}
}

func TestTaskPlanAcceptsAJoinThroughAnotherIssue(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	source := testserver.NewDependencyPlanIssue(t, tour, "a", "join", "test")
	bridge := testserver.NewDependencyPlanIssue(t, tour, "bridge")
	const repo = "acme/widgets"
	a := apitest.WithFields(apitest.GraphTask("a"), map[string]any{"repository": repo, "merges": false})
	b := apitest.WithFields(apitest.GraphTask("bridge", source.Need("a")), map[string]any{"repository": repo, "merges": false})
	apitest.WantStatus(t, "register the bridge needing A", tour.Serve(bridge.Selection(t, uuid.NewString(), 2, b)), http.StatusOK)
	check := map[string]any{"id": "test", "role": "tester", "repository": repo, "attests": []string{"a", "join"}}
	join := map[string]any{"id": "join", "role": "joiner", "repository": repo, "merges": false}
	apitest.WantStatus(t, "refuse without any path from the join to A",
		tour.Serve(source.Selection(t, uuid.NewString(), 2, a, join, check)), http.StatusBadRequest)
	join["needs"] = []string{bridge.Need("bridge")}
	apitest.WantStatus(t, "register the join through the other issue",
		tour.Serve(source.Selection(t, uuid.NewString(), 2, a, join, check)), http.StatusOK)

	team := uuid.NewString()
	take := func(rig testserver.DependencyPlanIssue, task string) string {
		t.Helper()
		slot := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, rig.TaskWorkflowRig).TaskWorkflow, task)
		body := apitest.TakeTaskBody(team, uuid.NewString(), slot.ReadinessRevision)
		body["dependency_inputs"] = slot.DependencyInputs
		path := "/tasks/" + testserver.SelectedDependencyTaskPath(t, rig, task) + "/take"
		return apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take "+task,
			rig.Call(t, http.MethodPost, path, rig.Daemon, body), http.StatusOK)).Attempt
	}
	publish := func(rig testserver.DependencyPlanIssue, task, commit string) string {
		t.Helper()
		attempt := take(rig, task)
		worker := rig.Worker(t, "session-"+task)
		binding := rig.Confirm(t, attempt, team, worker)
		apitest.WantStatus(t, "record "+task, rig.Submit(t, attempt, binding, worker,
			report.Facts{Summary: "Completed " + task, Commit: commit, Body: "{}"}), http.StatusOK)
		return attempt
	}
	const headA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const headBridge = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const headJoin = "cccccccccccccccccccccccccccccccccccccccc"
	publish(source, "a", headA)
	publish(bridge, "bridge", headBridge)
	joined := publish(source, "join", headJoin)
	attempt := take(source, "test")
	snapshot := testserver.ReadDependencyWorkflow(t, source.TaskWorkflowRig)
	if got := apitest.TaskAttemptIn(t, *snapshot.TaskWorkflow, attempt).JoinedInputAttempt; got != joined {
		t.Fatalf("joined input attempt = %q, want %q", got, joined)
	}
	worker := source.Worker(t, "session-check")
	binding := uuid.NewString()
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the launch requested by a daemon that uses A",
		source.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, source.Daemon, report.Binding{
			Session: worker.Token, TeamRun: team, BindingID: binding, ReadinessRevision: source.LaunchRevision(t, attempt),
			Repository: repo, Revision: headA, AgentKey: "tester",
		}), http.StatusOK))
	if confirmed.Placement == nil || confirmed.Placement.PullRequest != 0 || confirmed.Placement.Revision != headJoin {
		t.Fatalf("old daemon's requested placement = %+v, want bound to the reported join %s", confirmed.Placement, headJoin)
	}
	apitest.WantStatus(t, "refuse a report that used A instead of the confirmed join", source.Submit(t, attempt, binding, worker,
		report.Facts{Summary: "Checked only A", Commit: headA, Verdict: "pass", Body: "{}"}), http.StatusConflict)
}

func TestLegacyPlanWriteCannotReplaceSelectedTaskPlan(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	path := "/plans/" + uuid.NewString()
	legacy := map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "legacy", "steps": []string{"implementer"}}}}
	original := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "record a step plan",
		rig.Call(t, http.MethodPut, path, rig.Daemon, legacy), http.StatusOK))

	taskID := uuid.NewString()
	apitest.WantStatus(t, "select a structured task plan before claiming plan custody",
		rig.Call(t, http.MethodPut, "/plans/"+taskID, rig.Daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": []map[string]any{{"id": "work", "role": "implementer"}},
		}), http.StatusOK)
	snapshot := apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected plan and custody",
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
	after := apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the plan after legacy requests",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if after.Plan == nil || after.Plan.ID != taskID || after.Revision != snapshot.Revision {
		t.Fatalf("legacy requests replaced selected work: %+v", after)
	}
}

func TestDaemonPlanRelayRequiresTheCurrentArchitectSession(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	testserver.ActivateTaskTeam(t, rig)
	before := apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read current plan custody",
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
		"tasks": []map[string]any{{"id": "work", "role": "implementer"}}}
	apitest.WantStatus(t, "the daemon's plan attempt alone does not authorize the relay",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, body), http.StatusForbidden)
	apitest.WantStatus(t, "the daemon cannot relay a replaced architect's plan",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon,
			apitest.WithFields(body, map[string]any{"architect_session": oldSession})), http.StatusForbidden)
	refused := apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read after both refused relays",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if refused.Plan != nil || len(refused.Tasks) != 0 {
		t.Fatalf("refused relays selected work: %+v", refused)
	}
	id := uuid.NewString()
	apitest.WantStatus(t, "relay the current architect's plan for the same attempt", rig.Call(t, http.MethodPut, "/plans/"+id,
		rig.Daemon, apitest.WithFields(body, map[string]any{"architect_session": newSession})), http.StatusOK)
	after := apitest.DecodeBody[core.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the selected plan and its original custody",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if after.Plan == nil || after.Plan.ID != id || after.PlanCustody == nil || after.PlanCustody.Attempt != before.PlanCustody.Attempt {
		t.Fatalf("the accepted relay did not keep the plan attempt: %+v", after)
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
			apitest.WantStatus(t, "acceptance text is not the default work", writeDoc("wrong.md", "", "Accept without evidence.", tasks), http.StatusBadRequest)
			structural := []map[string]any{apitest.WithFields(tasks[0], map[string]any{"merges": false}), tasks[1]}
			apitest.WantStatus(t, "the assigned plan structure cannot change", writeDoc("graph.md", "Refine implementation.", "", structural), http.StatusBadRequest)
			if after := read(); after.Document != nil || after.Tasks[0].TaskKey() != held.Tasks[0].TaskKey() {
				t.Fatalf("a refused edit replaced selected work: %+v", after)
			}
			apitest.WantStatus(t, "revise the default work's text", writeDoc("work.md", "Refine implementation.", "", tasks), http.StatusOK)
			after := read()
			if after.Document == nil || after.Tasks[0].Text != "Refine implementation." || after.Tasks[1].Text != "" ||
				after.Tasks[0].TaskKey() != held.Tasks[0].TaskKey() || after.Tasks[1].TaskKey() != held.Tasks[1].TaskKey() {
				t.Fatalf("reloading the edit did not keep the fixed task identities: %+v", after)
			}
		})
	}
}
