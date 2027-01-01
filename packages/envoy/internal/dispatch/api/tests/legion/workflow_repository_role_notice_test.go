//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestRepositoryLaunchTellsTheArchitectAboutMissingAttestationOnce(t *testing.T) {
	for _, tc := range []struct {
		name, task, role, kind string
		moveTo                 string
		checker, warn          bool
	}{
		{name: "implementation without a checker", task: "work", role: "builder", kind: "implementation", warn: true},
		{name: "authored retro without a checker", task: "work", role: "retro", kind: "implementation", warn: true},
		{name: "join without a checker after transfer", task: "work", role: "builder", kind: "joining", moveTo: "joined-work", warn: true},
		{name: "only checker implements", task: "check", role: "repository-check", kind: "implementation", checker: true, warn: true},
		{name: "repository reviewer", task: "check", role: "repository-check", kind: "review", checker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t)
			work := map[string]any{"id": "work", "role": tc.role, "merges": false}
			check := map[string]any{"id": "check", "role": tc.role, "attests": []string{"work"}, "merges": false}
			review := map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}}
			const workText = ":::plan_task{#work}\nBuild the widget.\n:::\n"
			const checkText = "\n:::plan_task{#check}\nCheck the widget.\n:::\n"
			const reviewText = "\n:::plan_task{#review}\nReview the widget.\n:::\n"
			first := workText
			tasks := []map[string]any{work}
			if tc.checker {
				work["role"] = "implementer"
				first += checkText
				tasks = append(tasks, check)
			}
			if tc.checker && tc.warn {
				first += "\n:::plan_task{#verify-check}\nReview the checker's work.\n:::\n"
				tasks = append(tasks, map[string]any{"id": "verify-check", "role": "reviewer", "attests": []string{"check"}})
			}
			versions := []string{first}
			amended := first
			if tc.moveTo != "" {
				amended = strings.Replace(first, "#work", "#"+tc.moveTo, 1)
				versions = append(versions, amended, amended+"\nContinue with the selected scope.\n")
			}
			versions = append(versions, amended+reviewText)
			artifact := apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md", versions...)
			testserver.ActivateTaskTeamRun(t, f.TaskWorkflowRig, f.Team)
			architect := f.Worker(t, "session-architect")
			plan := "/plans/" + uuid.NewString()
			selectPlan := func(version int, tasks []map[string]any, extra map[string]any) {
				t.Helper()
				apitest.WantStatus(t, "select plan version", f.Call(t, http.MethodPut, plan, architect, apitest.WithFields(map[string]any{
					"source": "owner", "generation": 1, "artifact_id": artifact, "version": version, "tasks": tasks,
				}, extra)), http.StatusOK)
			}
			selectPlan(1, tasks, nil)
			if tc.checker {
				workRun := testserver.TakeDispositionTask(t, f.TaskWorkflowRig, apitest.TaskSlotIn(t, f.Workflow(t), "work"), f.Team)
				worker := f.Worker(t, "session-working-build")
				binding := f.ConfirmAt(t, workRun, worker, apitest.TaskWorkflowHead)
				f.ReportFor(t, workRun, binding, worker, report.Facts{Summary: "The widget is ready", Commit: apitest.TaskWorkflowHead, Body: "{}",
					PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}})
			}
			attempt := testserver.TakeDispositionTask(t, f.TaskWorkflowRig, apitest.TaskSlotIn(t, f.Workflow(t), tc.task), f.Team)
			path := "/runs/" + attempt + "/launches/"
			binding := func(kind, session, id string) report.Binding {
				return report.Binding{TeamRun: f.Team, Session: session, BindingID: id, RoleType: kind,
					Repository: apitest.SettlementRepo, PullRequest: apitest.SettlementPull, Revision: apitest.TaskWorkflowHead,
					ReadinessRevision: f.LaunchRevision(t, attempt)}
			}
			confirm := func(handler http.Handler, number int, input report.Binding) {
				t.Helper()
				launchPath := fmt.Sprintf("%s%d%s", path, number, apitest.DurableReportBind)
				request := f.RequestFor(t, http.MethodPut, launchPath, f.Daemon, input)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				apitest.WantStatus(t, "confirm the worker without refusing the launch", response, http.StatusOK)
			}
			selectedTask, attestedTask := tc.task, "work"
			notices := func(want int) {
				t.Helper()
				rows, err := f.Database.Pool.Query(t.Context(), `select m.id::text, m.target, m.body, d.target
					from messages m left join delivery_intents d on d.post_kind = 'message' and d.post_id = m.id
					where m.issue_key = $1 and m.author ->> 'id' = 'dispatch-task-workflow' order by m.created_at`, f.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var ids []string
				for rows.Next() {
					var id, target, body string
					var intent *string
					if err := rows.Scan(&id, &target, &body, &intent); err != nil {
						t.Fatal(err)
					}
					ids = append(ids, id)
					role := "role:" + legionkit.LegionRoleTokenOfForTest(f.Issue.Key, "architect")
					if target != role || intent == nil || *intent != role {
						t.Errorf("notice %q targets %q with intent %v, want the issue's architect %q", body, target, intent, role)
					}
					for _, words := range []string{fmt.Sprintf("Task %q", selectedTask), tc.role, tc.kind, "Add", "attests", fmt.Sprintf("%q", attestedTask)} {
						if !strings.Contains(body, words) {
							t.Errorf("notice %q is missing %q", body, words)
						}
					}
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				if len(ids) != want {
					t.Fatalf("architect has %d durable notices, want %d", len(ids), want)
				}
				snapshot := testserver.ReadPeopleSnapshot(t, f.RouteTour, f.Issue, architect)
				for _, id := range ids {
					seen := false
					for _, notice := range snapshot.People.Notices {
						seen = seen || notice.ID == id
					}
					if !seen {
						t.Fatalf("the issue's architect does not see notice %s in the workflow", id)
					}
				}
			}
			worker := f.Worker(t, "session-repository-role")
			firstBind := binding("", worker.Token, uuid.NewString())
			confirm(f.Handler, 1, firstBind)
			notices(0)
			if tc.moveTo != "" {
				selectedTask, attestedTask = tc.moveTo, tc.moveTo
				work["id"] = tc.moveTo
				review["attests"] = []string{tc.moveTo}
				selectPlan(2, tasks, map[string]any{
					"transfers": []map[string]string{{"task": tc.task, "binding": tc.moveTo}},
				})
				if moved := apitest.TaskSlotIn(t, f.Workflow(t), tc.moveTo); moved.Attempt != attempt {
					t.Fatalf("transferred task has attempt %s, want %s", moved.Attempt, attempt)
				}
				firstBind.ReadinessRevision = f.LaunchRevision(t, attempt)
			}
			firstBind.RoleType = tc.kind
			confirm(f.Handler, 1, firstBind)
			recorded := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
			observed := recorded.LatestLaunch()
			if observed == nil || observed.RoleType != tc.kind || observed.Session != worker.Token || observed.Retired {
				t.Fatalf("the confirmed launch is %+v, want the running worker with role kind %s", observed, tc.kind)
			}
			want := 0
			if tc.warn {
				want = 1
			}
			notices(want)
			restarted, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
				Store: storetest.SecondProcess(t, f.Database), BrokerTokens: apitest.StubBrokerTokens(t, f.BrokerTokens),
			})
			confirm(restarted, 1, firstBind)
			notices(want)
			retire := func(number int) {
				t.Helper()
				apitest.WantStatus(t, "retire the launch", f.Call(t, http.MethodDelete,
					fmt.Sprintf("%s%d?cancel=true", path, number), f.Daemon, nil), http.StatusOK)
			}
			retire(1)
			launch := 2
			second := f.Worker(t, "session-repository-role-retry")
			secondBind := binding(tc.kind, second.Token, uuid.NewString())
			confirm(restarted, launch, secondBind)
			notices(want)
			if tc.moveTo != "" {
				slot := apitest.TaskSlotIn(t, f.Workflow(t), selectedTask)
				releasePath := "/tasks/" + url.PathEscape(slot.Key) + "/release/"
				closed := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "close the attempt before retaking the selected task",
					f.Call(t, http.MethodPost, releasePath+"close", f.Daemon, report.TaskCloseInput{TeamRun: f.Team, Attempt: attempt}), http.StatusOK))
				apitest.WantStatus(t, "release the exact attempt", f.Call(t, http.MethodPost, releasePath+"open", f.Daemon,
					report.TaskOpenInput{TeamRun: f.Team, ReleaseID: closed.ReleaseID,
						Ended: []report.LaunchEnd{{Attempt: attempt, Number: int64(launch), BindingID: secondBind.BindingID}}}), http.StatusOK)
				replacement := testserver.TakeDispositionTask(t, f.TaskWorkflowRig, apitest.TaskSlotIn(t, f.Workflow(t), selectedTask), f.Team)
				if replacement == attempt {
					t.Fatal("retaking the released task must create a different attempt")
				}
				attempt, path, launch = replacement, "/runs/"+replacement+"/launches/", 1
				worker := f.Worker(t, "session-repository-role-replacement")
				confirm(restarted, launch, binding(tc.kind, worker.Token, uuid.NewString()))
				notices(want)

				retire(launch)
				selectPlan(3, tasks, nil)
				launch++
				revised := f.Worker(t, "session-repository-role-new-version")
				confirm(restarted, launch, binding(tc.kind, revised.Token, uuid.NewString()))
				want++
				notices(want)
			}
			if tc.warn {
				retire(launch)
				selectPlan(len(versions), append(tasks, review), nil)
				worker := f.Worker(t, "session-repository-role-corrected")
				confirm(restarted, launch+1, binding(tc.kind, worker.Token, uuid.NewString()))
				notices(want)
			}
		})
	}
}
