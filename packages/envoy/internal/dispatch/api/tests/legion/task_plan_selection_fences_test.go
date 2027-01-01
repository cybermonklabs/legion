//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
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
		name, role, inputRepo          string
		join, namedPull                bool
		needJoin                       bool
		falseJoin                      string
		replay, delegated, childBridge bool
		want                           int
	}{
		{name: "independent tester inputs", role: "tester", inputRepo: "ACME/Widgets", want: http.StatusBadRequest},
		{name: "independent reviewer inputs", role: "reviewer", want: http.StatusBadRequest},
		{name: "planner cannot join work", role: "reviewer", falseJoin: "planner", want: http.StatusBadRequest},
		{name: "review cannot join work", role: "reviewer", falseJoin: "reviewer", want: http.StatusBadRequest},
		{name: "transitive join", role: "tester", join: true, want: http.StatusOK},
		{name: "join is a normal dependency", role: "tester", join: true, needJoin: true, want: http.StatusOK},
		{name: "child readiness cannot prove joined work", role: "tester", childBridge: true, want: http.StatusBadRequest},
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
			if tc.childBridge {
				tasks[0]["merges"], b["merges"] = false, false
				child := apitest.CreateAtCutIssue(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key),
					"Wait for both inputs in a delegated child", map[string]any{"parent": rig.Issue.Key})
				tasks = append(tasks,
					map[string]any{"id": "bridge", "role": "implementer", "child_issue": child, "needs": attests, "merges": false},
					map[string]any{"id": "join", "role": "joiner", "needs": []string{"bridge"}},
				)
				check["needs"] = []string{"join"}
			}
			if tc.falseJoin != "" {
				tasks[0]["merges"], b["merges"] = false, false
				notAJoin := map[string]any{"id": "prerequisite", "role": tc.falseJoin, "needs": attests}
				if tc.falseJoin == "reviewer" {
					notAJoin["attests"] = []string{"build-a"}
				}
				tasks = append(tasks, notAJoin)
				check["needs"] = []string{"prerequisite"}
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

func TestTaskJoinedCheckSelectsTheRevisionItAttests(t *testing.T) {
	for _, tc := range []struct {
		name, extra                  string
		single, same, later, reverse bool
	}{
		{name: "planner before the join", extra: "audit"},
		{name: "planner before the join in reversed order", extra: "audit", reverse: true},
		{name: "planner after the join", extra: "survey", reverse: true},
		{name: "planner after the join in forward order", extra: "survey"},
		{name: "single input and earlier prerequisite", extra: "docs", single: true},
		{name: "single input and earlier prerequisite in reversed order", extra: "docs", single: true, reverse: true},
		{name: "single input and later prerequisite", extra: "zdocs", single: true, reverse: true},
		{name: "single input and later prerequisite in forward order", extra: "zdocs", single: true},
		{name: "two needed joins with later result first", extra: "final", later: true},
		{name: "two needed joins with later result first in reversed order", extra: "final", later: true, reverse: true},
		{name: "two needed joins with later result last", extra: "zfinal", later: true, reverse: true},
		{name: "two needed joins with later result last in forward order", extra: "zfinal", later: true},
		{name: "two reports of one commit", extra: "join", same: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t)
			const head, other, joinedHead = apitest.TaskWorkflowHead, apitest.LifecycleNextHead, "3333333333333333333333333333333333333333"
			review := map[string]any{"id": "review", "role": "reviewer"}
			task := func(id, role string, needs ...string) map[string]any {
				out := map[string]any{"id": id, "role": role, "merges": false}
				if len(needs) != 0 {
					out["needs"] = needs
				}
				return out
			}
			publish := func(id, sha string, pull bool) string {
				t.Helper()
				attempt := f.Take(t, id, f.Team)
				worker := f.Worker(t, "session-join-regression-"+id)
				facts := report.Facts{Summary: "Completed " + id, Commit: sha, Body: "{}"}
				var binding string
				if pull {
					binding = f.ConfirmAt(t, attempt, worker, sha)
					facts.PullRequest = &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}
				} else {
					binding = f.ConfirmRevision(t, attempt, worker, sha)
				}
				f.ReportFor(t, attempt, binding, worker, facts)
				return attempt
			}
			want := joinedHead
			var wantID, initial string
			if tc.single {
				impl := task("impl", "implementer")
				impl["merges"] = true
				review["attests"], review["needs"] = []string{"impl"}, []string{tc.extra}
				tasks := []map[string]any{impl, task(tc.extra, "joiner", "impl")}
				if tc.reverse {
					tasks[0], tasks[1] = tasks[1], tasks[0]
				}
				f.SetPlan(t, append(tasks, review)...)
				apitest.SeedExec(t, f.Database, "identify the original pull for the issue", `
					update pull_request_heads set attribution_complete = true where issue_key = $1`, f.Issue.Key)
				publish("impl", head, true)
				publish(tc.extra, other, false)
				want, initial = head, head
			} else {
				parts := []string{"left", "right"}
				if tc.reverse {
					parts[0], parts[1] = parts[1], parts[0]
				}
				tasks := []map[string]any{task(parts[0], "implementer"), task(parts[1], "implementer"), task("join", "joiner", parts...)}
				review["attests"] = parts
				switch {
				case tc.later:
					tasks = append(tasks, task(tc.extra, "joiner", "join"))
					needs := []string{"join", tc.extra}
					if tc.reverse {
						needs[0], needs[1] = needs[1], needs[0]
					}
					review["needs"] = needs
				case tc.same:
					review["needs"] = []string{"join"}
				default:
					tasks = append(tasks, task(tc.extra, "planner", "join"))
					review["needs"] = []string{tc.extra}
					review["attests"] = append([]string{"join"}, parts...)
				}
				f.SetPlan(t, append(tasks, review)...)
				publish("left", head, false)
				if tc.same {
					publish("right", head, false)
				} else {
					publish("right", other, false)
				}
				wantID = publish("join", joinedHead, false)
				initial = joinedHead
				switch {
				case tc.later:
					want = "4444444444444444444444444444444444444444"
					wantID = publish(tc.extra, want, false)
				case tc.same:
					want, initial, wantID = head, head, ""
				default:
					publish(tc.extra, "4444444444444444444444444444444444444444", false)
				}
			}
			check := f.Take(t, "review", f.Team)
			before := apitest.TaskAttemptIn(t, f.Workflow(t), check)
			if before.JoinedInputAttempt != wantID {
				t.Errorf("snapshot chose %q, want joined input %q", before.JoinedInputAttempt, wantID)
			}
			worker := f.Worker(t, "session-check-joined-input")
			binding := f.ConfirmRevision(t, check, worker, initial)
			bound := apitest.TaskAttemptIn(t, f.Workflow(t), check)
			got := bound.LatestLaunch()
			if got == nil || got.Placement == nil {
				t.Fatalf("review has no confirmed placement: %+v", got)
			}
			place := got.Placement
			var pull int
			if tc.single {
				pull = apitest.SettlementPull
			}
			if place.Revision != want || place.PullRequest != pull {
				t.Errorf("confirmed review at %s pull %d, want %s pull %d", place.Revision, place.PullRequest, want, pull)
			}
			f.ReportFor(t, check, binding, worker, report.Facts{
				Summary: "Reviewed the confirmed revision", Commit: place.Revision, Verdict: "pass", Body: "{}",
			})
			if tc.single {
				after := f.Workflow(t)
				mergers := generatedRoleSlots(after, "impl", tc.extra, "review")
				for _, merger := range mergers {
					if strings.HasPrefix(merger.Key, "generated/merger/") && merger.Ready {
						return
					}
				}
				t.Fatalf("the single review left its producer's merger held: %+v", mergers)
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

	testserver.MakeDependencyNoticeProjectPrivate(t, tour, core.LegionProjectOfForTest(bridge.Issue.Key))
	public := testserver.TourPerson("bob")
	apitest.WantStatus(t, "the reader cannot see the intervening issue", bridge.Call(t, http.MethodGet, "", public, nil), http.StatusNotFound)
	response := apitest.WantStatus(t, "read the workflow with the hidden dependency", source.Call(t, http.MethodGet, "/workflow", public, nil), http.StatusOK)
	if strings.Contains(response.Body.String(), bridge.Issue.Key) {
		t.Fatalf("workflow disclosed the intervening private issue: %s", response.Body)
	}
	view := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, response)
	if got := apitest.TaskAttemptIn(t, *view.TaskWorkflow, attempt).JoinedInputAttempt; got != joined {
		t.Fatalf("filtered projection chose %q, want the public join attempt %q", got, joined)
	}
}

func TestTaskJoinedCheckRefusesAJoinThatPredatesItsNewNeed(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t)
	const content = ":::plan_task{#left}\nPrepare left.\n:::\n\n:::plan_task{#right}\nPrepare right.\n:::\n\n" +
		":::plan_task{#join}\nJoin left.\n:::\n\n:::plan_task{#review}\nReview the work.\n:::\n"
	doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", content)
	id := uuid.NewString()
	selectPlan := func(version int, needs, attests []string) {
		t.Helper()
		apitest.WantStatus(t, "select this version of the task plan", f.Call(t, http.MethodPut, "/plans/"+id, f.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": version,
			"tasks": []map[string]any{
				{"id": "left", "role": "implementer", "merges": false},
				{"id": "right", "role": "implementer", "merges": false},
				{"id": "join", "role": "joiner", "needs": needs, "merges": false},
				{"id": "review", "role": "reviewer", "needs": []string{"join"}, "attests": attests},
			},
		}), http.StatusOK)
	}
	publish := func(id, sha string) string {
		t.Helper()
		attempt := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), id))
		worker := f.Worker(t, "session-edited-join-"+id)
		f.ReportFor(t, attempt, f.ConfirmRevision(t, attempt, worker, sha), worker,
			report.Facts{Summary: "Completed " + id, Commit: sha, Body: "{}"})
		return attempt
	}
	selectPlan(1, []string{"left"}, []string{"left"})
	left := publish("left", apitest.TaskWorkflowHead)
	const oldHead = "cccccccccccccccccccccccccccccccccccccccc"
	join := publish("join", oldHead)
	apitest.EditToVersion(t, f.Handler, doc.ID, 2, map[string]any{"op": "replace", "find": "Join left.", "with": "Join left and right."})
	selectPlan(2, []string{"left", "right"}, []string{"left", "right"})
	publish("right", apitest.LifecycleNextHead)
	check := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "review"))
	before := f.Workflow(t)
	original := apitest.TaskAttemptIn(t, before, join)
	if original.Report == nil || original.Report.Commit != oldHead || len(original.Inputs) != 1 || original.Inputs[0].Attempt != left {
		t.Fatalf("original join did not capture just the left attempt: %+v", original)
	}
	if candidate := apitest.TaskAttemptIn(t, before, check).JoinedInputAttempt; candidate != "" {
		t.Errorf("snapshot advertises %s as the join of work it never took", candidate)
	}
	worker := f.Worker(t, "session-review-edited-join")
	refused := f.Call(t, http.MethodPut, "/runs/"+check+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
		Session: worker.Token, TeamRun: f.Team, BindingID: uuid.NewString(), ReadinessRevision: f.LaunchRevision(t, check),
		Repository: apitest.SettlementRepo, Revision: oldHead, AgentKey: "reviewer",
	})
	apitest.RequireRefused(t, refused, http.StatusBadRequest, "RUN_REPORT_INPUT")
	if after := apitest.TaskAttemptIn(t, f.Workflow(t), check); len(after.Launches) != 0 {
		t.Fatalf("the refused review stored a launch: %+v", after)
	}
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
		"tasks": []map[string]any{{"id": "work", "role": "implementer"}}}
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
	apitest.WantStatus(t, "the parent's architect selects its plan", relay(parent, parentAttempt, parentArchitect, 1, f, g, h), http.StatusOK)
	apitest.WantStatus(t, "the child's architect selects its plan", relay(child, childAttempt, childArchitect, 1, f1, f2), http.StatusOK)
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
			relay(parent, parentAttempt, childArchitect, 2, f, g, changedH)},
		{"the parent's architect removes task f1 of the child's plan", refusal + ", so this version cannot change or remove task f1 of " + child.Issue.Key,
			relay(child, childAttempt, parentArchitect, 2, f2)},
		{"the child's architect gives the parent's plan unchanged", refusal, relay(parent, parentAttempt, childArchitect, 2, f, g, h)},
	} {
		apitest.RequireRefused(t, tc.response, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
		if _, text := testserver.RefusalOf(t, tc.response); text != tc.want {
			t.Fatalf("%s: the refusal says %q, want %q", tc.name, text, tc.want)
		}
	}
	if selected(parent) != parentPlan || selected(child) != childPlan {
		t.Fatal("a refused version replaced a selected plan")
	}
	apitest.WantStatus(t, "the parent's own architect changes task h", relay(parent, parentAttempt, parentArchitect, 2, f, g, changedH), http.StatusOK)
	apitest.WantStatus(t, "the child's own architect removes task f1", relay(child, childAttempt, childArchitect, 2, f2), http.StatusOK)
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
