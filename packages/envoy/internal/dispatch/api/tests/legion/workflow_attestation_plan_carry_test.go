//go:build testhooks

package legion_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskPlanAcceptsAttestationsOfProducersWithoutRepositories(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	id := uuid.NewString()
	tasks := []map[string]any{
		{"id": "build-a", "role": "implementer"},
		{"id": "build-b", "role": "implementer"},
		{"id": "check", "role": "tester", "attests": []string{"build-a", "build-b"}},
	}
	apitest.WantStatus(t, "select a plan that checks two producers without repositories",
		rig.Call(t, http.MethodPut, "/plans/"+id, rig.Daemon, map[string]any{
			"source": "default", "generation": 1, "tasks": tasks,
		}), http.StatusOK)
	if selected := testserver.ReadDependencyWorkflow(t, rig).Plan; selected == nil || selected.ID != id {
		t.Fatalf("selected plan = %+v, want plan %s", selected, id)
	}
}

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
				mergers := f.Workflow(t).Tasks
				for _, merger := range mergers {
					if strings.HasPrefix(merger.Key, "generated/merger/") && !merger.Cancelled && merger.Ready {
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
