//go:build testhooks

package legion_test

import (
	"maps"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestAConvertedMergerLaunchesAgainAtItsPullRequestsPresentHead imports a converted merger with
// launch 1 in an imported worktree on acme/widgets#73 at HeadCommit. The daemon ends launch 1 at a
// handoff, and the pull request's head moves to LifecycleNextHead. Launch 2 at the old head or on
// another pull request is refused. Launch 2 at the present head is placed there, with launch 1's
// workspace and place key, when the converted plan's implementer reported that head on the pull
// request. That holds also when the import recorded launch 1's worktree at a place of the older
// workflow (a legacy place), whose worktree an ordinary task keeps whole. With no implementer's
// report on the pull request, nothing approved that head, and launch 2 there is refused too.
func TestAConvertedMergerLaunchesAgainAtItsPullRequestsPresentHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		producer    bool
		legacyPlace int
		want        int
	}{
		{name: "the implementer reported the present head", producer: true, want: http.StatusOK},
		{name: "the implementer reported the present head, after a launch 1 at a legacy place", producer: true, legacyPlace: 1, want: http.StatusOK},
		{name: "no implementer reported on the pull request", want: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			issue := rig.Issue.Key
			const repo, pull, producer = "acme/widgets", 73, "converted-work"
			task := "converted-" + uuid.NewString()
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(issue), repo)
			apitest.WriteHead(t, rig.Database, repo, pull, apitest.HeadCommit, "open", issue)
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
			team, attempt := uuid.NewString(), uuid.NewString()
			var tasks, attempts []map[string]any
			if tc.producer {
				work, session := uuid.NewString(), rig.Worker(t, "session-converted-implementer").Token
				tasks = append(tasks, map[string]any{"id": producer, "role": "implementer", "merges": true})
				attempts = append(attempts, map[string]any{"id": work, "task": producer, "team_run": team, "current": true,
					"legacy_task": "default", "decision": "pass",
					"launches": []map[string]any{{"number": 1, "session": session, "retired": true, "binding_id": uuid.NewString(),
						"agent_key": "legion-converted-implementer",
						"placement": map[string]any{"workspace": "issue", "place_key": issue, "repository": repo, "pull_request": pull,
							"revision": apitest.LifecycleNextHead}}},
					"report": map[string]any{"id": uuid.NewString(), "issue": issue, "run": work, "launch": 1, "session": session,
						"status": report.Applied, "summary": "Converted the work", "verdict": "pass", "commit": apitest.LifecycleNextHead,
						"pull_request": map[string]any{"repository": repo, "number": pull}}})
			}
			tasks = append(tasks, map[string]any{"id": task, "role": "merger", "merges": false, "repository": repo, "pull_request": pull})
			worktree := report.Placement{Workspace: "worktree", PlaceKey: "legion/" + issue + ".default", Repository: repo,
				PullRequest: pull, Revision: apitest.HeadCommit}
			merger := map[string]any{"id": attempt, "task": task, "team_run": team, "current": true, "legacy_task": "default",
				"launches": []map[string]any{{"number": 1, "session": rig.Worker(t, "session-converted-merger").Token,
					"binding_id": uuid.NewString(), "agent_key": "legion-converted-merger", "placement": worktree}}}
			if tc.legacyPlace > 0 {
				merger["legacy_place"] = tc.legacyPlace
			}
			attempts = append(attempts, merger)
			importConvertedPlan(t, rig, team, tasks, attempts)
			apitest.WantStatus(t, "the daemon ends the converted merger's launch 1 at a handoff", rig.Call(t, http.MethodDelete,
				"/runs/"+attempt+"/launches/1", rig.Daemon, nil), http.StatusOK)

			apitest.WriteHead(t, rig.Database, repo, pull, apitest.LifecycleNextHead, "open", issue)
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
			launch := func(stage string, at int, head string, want int) *report.Confirmation {
				t.Helper()
				worker := rig.Worker(t, "session-converted-merger-"+head[:8])
				response := apitest.WantStatus(t, stage, rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/2"+apitest.DurableReportBind,
					rig.Daemon, report.Binding{
						TeamRun: team, Session: worker.Token, AgentKey: worker.Token, BindingID: uuid.NewString(),
						Repository: repo, PullRequest: at, Revision: head, ReadinessRevision: rig.LaunchRevision(t, attempt),
					}), want)
				if want != http.StatusOK {
					return nil
				}
				confirmed := apitest.DecodeBody[report.Confirmation](t, response)
				return &confirmed
			}
			launch("launch 2 at the head that launch 1 had", pull, apitest.HeadCommit, http.StatusConflict)
			launch("launch 2 on another pull request at the present head", pull+1, apitest.LifecycleNextHead, http.StatusConflict)
			confirmed := launch("launch 2 at the pull request's present head", pull, apitest.LifecycleNextHead, tc.want)
			if tc.want != http.StatusOK {
				return
			}
			if p := confirmed.Placement; p == nil || p.Workspace != worktree.Workspace || p.PlaceKey != worktree.PlaceKey ||
				p.Revision != apitest.LifecycleNextHead || p.PullRequest != pull || p.Repository != repo {
				t.Fatalf("the converted merger's launch 2 is placed at %+v, want launch 1's workspace and place key %s on %s#%d at %s",
					p, worktree.PlaceKey, repo, pull, apitest.LifecycleNextHead)
			}
		})
	}
}

// TestAConvertedMergersNextAttemptLaunchesAsItsImportedAttempt imports a converted merger of
// acme/widgets#73 with launch 1 at HeadCommit, beside an implementer whose pass at
// LifecycleNextHead binds the pull request. In the rows of the next attempt, the merger's task is
// closed and opened again, so the task has a new attempt, whose Previous is the imported one, and
// that attempt launches at HeadCommit; in the rows under a new plan version, a plan that names the
// same tasks is written first, so the new attempt has that plan's id. A launch then ends, at a
// handoff or at a checkout_mismatch, and the pull request's head moves. The next launch at the head
// that the implementer reported is placed; at a head that no producer reported it is refused after
// a checkout_mismatch. The next attempt answers as the imported attempt does, as on main: a
// converted merger keeps its rules across a release and a plan version.
func TestAConvertedMergersNextAttemptLaunchesAsItsImportedAttempt(t *testing.T) {
	t.Parallel()
	unapproved := strings.Repeat("c", 40)
	for _, tc := range []struct {
		name, end, next string
		again, newPlan  bool
		want            int
	}{
		{"first attempt, handoff, approved head", "", apitest.LifecycleNextHead, false, false, http.StatusOK},
		{"next attempt, handoff, approved head", "", apitest.LifecycleNextHead, true, false, http.StatusOK},
		{"next attempt under a new plan version, handoff, approved head", "", apitest.LifecycleNextHead, true, true, http.StatusOK},
		{"first attempt, checkout_mismatch, unapproved head", report.CheckoutMismatch, unapproved, false, false, http.StatusConflict},
		{"next attempt, checkout_mismatch, unapproved head", report.CheckoutMismatch, unapproved, true, false, http.StatusConflict},
		{"next attempt under a new plan version, checkout_mismatch, unapproved head", report.CheckoutMismatch, unapproved, true, true, http.StatusConflict},
		{"first attempt, checkout_mismatch, approved head", report.CheckoutMismatch, apitest.LifecycleNextHead, false, false, http.StatusOK},
		{"next attempt, checkout_mismatch, approved head", report.CheckoutMismatch, apitest.LifecycleNextHead, true, false, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			issue := rig.Issue.Key
			const repo, pull = "acme/widgets", 73
			task := "converted-" + uuid.NewString()
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(issue), repo)
			apitest.WriteHead(t, rig.Database, repo, pull, apitest.HeadCommit, "open", issue)
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
			team, work, attempt, binding := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			session := rig.Worker(t, "session-next-attempt-work").Token
			place := func(head string) report.Placement {
				return report.Placement{Workspace: "issue", PlaceKey: issue, Repository: repo, PullRequest: pull, Revision: head}
			}
			importID, planID := uuid.NewString(), uuid.NewString()
			tasks := []map[string]any{
				{"id": "work", "role": "implementer", "merges": true},
				{"id": task, "role": "merger", "merges": false, "repository": repo, "pull_request": pull}}
			apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{"import_id": importID, "team_run": team,
				"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": tasks},
				"attempts": []map[string]any{
					{"id": work, "task": "work", "team_run": team, "current": true, "legacy_task": "default", "decision": "pass",
						"launches": []map[string]any{{"number": 1, "session": session, "retired": true, "binding_id": uuid.NewString(),
							"agent_key": "legion-next-attempt-work", "placement": place(apitest.LifecycleNextHead)}},
						"report": map[string]any{"id": uuid.NewString(), "issue": issue, "run": work, "launch": 1, "session": session, "status": report.Applied,
							"summary": "Converted the work", "verdict": "pass", "commit": apitest.LifecycleNextHead,
							"pull_request": map[string]any{"repository": repo, "number": pull}}},
					{"id": attempt, "task": task, "team_run": team, "current": true, "legacy_task": "default",
						"launches": []map[string]any{{"number": 1, "session": rig.Worker(t, "session-next-attempt-merger").Token,
							"binding_id": binding, "agent_key": "legion-next-attempt-merger", "placement": place(apitest.HeadCommit)}}}}}), importID, planID, 1)
			launch := func(number, head string, prepared bool) int {
				t.Helper()
				session := ""
				if !prepared {
					session = rig.Worker(t, "session-next-attempt-merger-"+number+"-"+head[:6]).Token
				}
				binding = uuid.NewString()
				return rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/"+number+apitest.DurableReportBind, rig.Daemon, report.Binding{
					TeamRun: team, Session: session, AgentKey: session, BindingID: binding, Repository: repo, PullRequest: pull,
					Revision: head, ReadinessRevision: rig.LaunchRevision(t, attempt)}).Code
			}
			if tc.again {
				if tc.newPlan {
					rig.SetPlan(t, tasks...)
				}
				path := "/tasks/" + url.PathEscape("default/"+task) + "/release/"
				closed := apitest.WantStatus(t, "close the converted merger's task", rig.Call(t, http.MethodPost, path+"close", rig.Daemon,
					report.TaskCloseInput{TeamRun: team, Attempt: attempt}), http.StatusOK)
				apitest.WantStatus(t, "open the converted merger's task again", rig.Call(t, http.MethodPost, path+"open", rig.Daemon, report.TaskOpenInput{TeamRun: team,
					ReleaseID: apitest.DecodeBody[report.TaskRelease](t, closed).ReleaseID,
					Ended:     []report.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}}), http.StatusOK)
				imported := attempt
				if attempt = rig.Take(t, task, team); attempt == imported {
					t.Fatalf("the converted merger's task opened again has attempt %s, the imported one; want a new attempt", attempt)
				}
				next := apitest.TaskAttemptIn(t, testserver.TaskSettlementFixture{TaskWorkflowRig: rig}.Workflow(t), attempt)
				if next.Previous != imported {
					t.Fatalf("the next attempt %s follows %q, want the imported attempt %s", attempt, next.Previous, imported)
				}
				if tc.newPlan == (next.PlanID == planID) {
					t.Fatalf("the next attempt %s has plan %s and the imported plan is %s; want another plan exactly in the rows under a new plan version",
						attempt, next.PlanID, planID)
				}
				if code := launch("1", apitest.HeadCommit, tc.end != ""); code != http.StatusOK {
					t.Fatalf("launch 1 of the next attempt at %s answers %d, want %d", apitest.HeadCommit, code, http.StatusOK)
				}
			}
			stop := func(number, result string) {
				t.Helper()
				path := "/runs/" + attempt + "/launches/" + number
				if result != "" {
					path += "?result=" + result
				}
				end := rig.RequestFor(t, http.MethodDelete, path, rig.Daemon, nil)
				end.Header.Set("X-Dispatch-Task-Binding", binding)
				if ended := rig.Serve(end); ended.Code != http.StatusOK {
					t.Fatalf("the end of launch %s with result %q answers %d %s, want %d", number, result, ended.Code, ended.Body, http.StatusOK)
				}
			}
			last := "2"
			if tc.end != "" && !tc.again {
				stop("1", "")
				if code := launch("2", apitest.HeadCommit, true); code != http.StatusOK {
					t.Fatalf("a launch 2 with no session at %s answers %d, want %d", apitest.HeadCommit, code, http.StatusOK)
				}
				stop("2", tc.end)
				last = "3"
			} else {
				stop("1", tc.end)
			}
			apitest.WriteHead(t, rig.Database, repo, pull, tc.next, "open", issue)
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
			if code := launch(last, tc.next, false); code != tc.want {
				t.Fatalf("launch %s at %.8s answers %d, want %d as on main", last, tc.next, code, tc.want)
			}
		})
	}
}

// TestAConvertedMergerLaunchesAgainOnlyAtAHeadThatHoldsItsProducersReport imports a converted plan
// on o/r#73: an implementer whose pass at the commit approved binds the pull request, a reviewer of
// another agent and session whose pass at approved is the implementer's independent pass, and an
// open converted merger with launch 1 in an imported worktree on the pull request at approved. At
// approved the merge gate (GateReader.ResultsAt) passes, and the merge bot (mergebot.Ready, on a
// pull request whose GitHub facts all pass) takes the pull request: the control. The daemon ends
// the merger's launch 1 at a handoff.
//
// While the head stays at approved, the merger's launch 2 is placed at approved with launch 1's
// workspace and place key.
//
// When the head moves to an ordinary commit on approved that no delivery reported and nobody
// approved, the merger's launch 2 there is refused: the gate sends the implementer back to that
// head (GateReader.returnUncarriedTaskHeads), and two writers must not work on one branch. The gate
// at that head answers task_delivery_head (it holds no approved report, and it is no merge of main
// alone), and the bot leaves the pull request out.
//
// When the head moves to a merge of a newer main into approved, the gate passes there and carries
// the implementer's report to that head, and the merger's launch 2 is placed at that head with
// launch 1's workspace and place key.
func TestAConvertedMergerLaunchesAgainOnlyAtAHeadThatHoldsItsProducersReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, next string }{
		{name: "the head that launch 1 had", next: "unchanged"},
		{name: "an ordinary commit that nobody approved", next: "ordinary"},
		{name: "a merge of a newer main into the approved head", next: "forward"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			issue := rig.Issue.Key
			const repo, pull = mergewindowtest.Repo, 73
			const producer, reviewer = "converted-work", "converted-review"
			merger := "converted-" + uuid.NewString()
			rig.ServeTaskPullIdentity(repo, pull)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(issue), repo)
			h := mergewindowtest.NewHarness(t, rig.Database)
			clone := h.Origin.Clone(t)
			base := h.Origin.SHA("main")
			approved := h.Origin.Commit(t, clone, base, "The converted work", map[string]string{"converted.txt": "work\n"})
			h.Open(pull, issue, approved, "legion/"+issue+"-converted", "main")
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)

			transport := &apitest.JoinedContentGitTransport{Dir: clone, Env: h.Origin.Environment(), Compared: make(map[[2]string]int)}
			deps := (*api.ServerDepsForTest(rig.Served))
			deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
			owner, name, _ := strings.Cut(repo, "/")
			token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, name)
			if err != nil {
				t.Fatal(err)
			}
			transport.ContentsToken = token
			gate := delivery.NewGateReader(deps, h.Evaluator.Worker)
			read := func(stage, head, base string) (mergebot.IssueResults, mergebot.Readiness) {
				t.Helper()
				results, err := gate.ResultsAt(t.Context(), issue, head, repo, base, pull)
				if err != nil {
					t.Fatalf("%s: the gate's answer at %s: %v", stage, head, err)
				}
				readiness := mergeBotReadiness(issue, head, pull, results)
				t.Logf("%s: the gate at %s answers %+v; the merge bot reads %+v", stage, head, results, readiness)
				return results, readiness
			}

			team, work, review, attempt := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			workReceipt := uuid.NewString()
			worktree := report.Placement{Workspace: "worktree", PlaceKey: "legion/" + issue + ".default", Repository: repo,
				PullRequest: pull, Revision: approved}
			passed := func(id, receiptID, task, session, agent string, output bool, inputs ...map[string]any) map[string]any {
				receipt := map[string]any{"id": receiptID, "issue": issue, "run": id, "launch": 1, "session": session,
					"status": report.Applied, "summary": "Converted " + task, "verdict": "pass", "commit": approved}
				if output {
					receipt["pull_request"] = map[string]any{"repository": repo, "number": pull}
				}
				converted := map[string]any{"id": id, "task": task, "team_run": team, "current": true, "legacy_task": "default", "decision": "pass",
					"launches": []map[string]any{{"number": 1, "session": session, "retired": true, "binding_id": uuid.NewString(), "agent_key": agent,
						"placement": map[string]any{"workspace": "issue", "place_key": issue, "repository": repo, "pull_request": pull, "revision": approved}}},
					"report": receipt}
				if len(inputs) > 0 {
					converted["inputs"] = inputs
				}
				return converted
			}
			importConvertedPlan(t, rig, team, []map[string]any{
				{"id": producer, "role": "implementer", "merges": true},
				{"id": reviewer, "role": "reviewer", "merges": false, "needs": []string{producer}, "attests": []string{producer}},
				{"id": merger, "role": "merger", "merges": false, "repository": repo, "pull_request": pull},
			}, []map[string]any{
				passed(work, workReceipt, producer, rig.Worker(t, "session-converted-implementer").Token, "legion-converted-implementer", true),
				passed(review, uuid.NewString(), reviewer, rig.Worker(t, "session-converted-reviewer").Token, "legion-converted-reviewer", false,
					map[string]any{"attempt": work, "attests": true}),
				{"id": attempt, "task": merger, "team_run": team, "current": true, "legacy_task": "default",
					"launches": []map[string]any{{"number": 1, "session": rig.Worker(t, "session-converted-merger").Token,
						"binding_id": uuid.NewString(), "agent_key": "legion-converted-merger", "placement": worktree}}},
			})
			if results, readiness := read("control, at the approved head", approved, base); !results.Read || !results.AcceptancePassed ||
				len(results.Failing) != 0 || !readiness.Ready {
				t.Fatalf("at the approved head %s the gate answers %+v and the bot reads %+v; want acceptance passed, no failure, and ready",
					approved, results, readiness)
			}

			apitest.WantStatus(t, "the daemon ends the converted merger's launch 1 at a handoff", rig.Call(t, http.MethodDelete,
				"/runs/"+attempt+"/launches/1", rig.Daemon, nil), http.StatusOK)
			launch := func(stage, head string, want int) *httptest.ResponseRecorder {
				t.Helper()
				worker := rig.Worker(t, "session-converted-merger-2-"+head[:8])
				return apitest.WantStatus(t, stage, rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/2"+apitest.DurableReportBind,
					rig.Daemon, report.Binding{
						TeamRun: team, Session: worker.Token, AgentKey: worker.Token, BindingID: uuid.NewString(),
						Repository: repo, PullRequest: pull, Revision: head, ReadinessRevision: rig.LaunchRevision(t, attempt),
					}), want)
			}
			launchInWorktree := func(stage, head string) {
				t.Helper()
				confirmed := apitest.DecodeBody[report.Confirmation](t, launch(stage, head, http.StatusOK))
				if p := confirmed.Placement; p == nil || p.Workspace != worktree.Workspace || p.PlaceKey != worktree.PlaceKey ||
					p.Revision != head || p.PullRequest != pull || p.Repository != repo {
					t.Fatalf("%s: the converted merger's launch 2 is placed at %+v, want launch 1's workspace and place key %s on %s#%d at %s",
						stage, p, worktree.PlaceKey, repo, pull, head)
				}
			}

			switch tc.next {
			case "unchanged":
				launchInWorktree("the converted merger's launch 2 at the head that launch 1 had", approved)
			case "ordinary":
				ordinary := h.Origin.Commit(t, clone, approved, "A commit that no delivery reported and nobody approved",
					map[string]string{"unapproved.txt": "unapproved\n"})
				h.Push(pull, ordinary)
				apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
				apitest.RequireRefused(t, launch("the converted merger's launch 2 at the unapproved head", ordinary, http.StatusConflict),
					http.StatusConflict, "RUN_REPORT_CONFLICT")

				results, readiness := read("at the unapproved head", ordinary, base)
				missing := results.MissingEvidence
				if !results.Read || results.AcceptancePassed || len(results.Failing) != 1 || results.Failing[0] != "task_delivery_head" ||
					len(missing) != 1 || missing[0].Kind != workflowstore.MissingDeliveryHead || missing[0].Expected != ordinary || missing[0].Found != approved {
					t.Fatalf("at the unapproved head %s the gate answers %+v; want task_delivery_head alone, expected %s, found the approved %s",
						ordinary, results, ordinary, approved)
				}
				if readiness.Ready || readiness.Reason != mergebot.LeftOutIssueAcceptanceNotPassed {
					t.Fatalf("at the unapproved head %s the bot reads %+v; want it left out for %s", ordinary, readiness, mergebot.LeftOutIssueAcceptanceNotPassed)
				}
			case "forward":
				newer := h.Origin.Commit(t, clone, base, "A newer main", map[string]string{"main.txt": "newer main\n"})
				h.Origin.Git(t, clone, "push", "--quiet", "origin", newer+":refs/heads/main")
				h.PushMain(base, newer)
				h.Origin.Git(t, clone, "checkout", "--quiet", "--detach", approved)
				h.Origin.Git(t, clone, "merge", "--quiet", "--no-ff", "--no-edit", newer)
				forward := h.Origin.Git(t, clone, "rev-parse", "HEAD")
				h.Origin.Push(t, clone, forward)
				h.Push(pull, forward)
				apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
				h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, newer, repo)
				if results, _ := read("at the merge of main", forward, newer); !results.Read || !results.AcceptancePassed || len(results.Failing) != 0 {
					t.Fatalf("at the merge of main %s the gate answers %+v; want acceptance passed and no failure", forward, results)
				}
				if carried := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_carried_heads
					where issue_key = $1 and receipt_id = $2::uuid and head_sha = $3 and base_sha = $4`, issue, workReceipt, forward, newer); carried != 1 {
					t.Fatalf("the gate carried the implementer's report %s to the merge of main %s %d times, want once", workReceipt, forward, carried)
				}
				launchInWorktree("the converted merger's launch 2 at the merge of main", forward)
			}
		})
	}
}

// TestAPlansMergerTakesANewPlaceAfterACheckoutMismatch sets a plan that was not imported,
// with one task on acme/widgets#73: a merger, or a checker as the control, in the issue workspace
// or in a worktree. No task of the plan reports on the pull request. Launch 1 is placed at
// HeadCommit and ends with checkout_mismatch or at a handoff, and the head moves to
// LifecycleNextHead. After the checkout mismatch, launch 2 at the present head takes a new place
// there, for the merger as for the checker: the converted merger's rule
// (ConvertedMergerHeadApproved) is only for a merger that the import converted. That holds also
// for a merger that the plan itself names converted-merge, or converted- and a UUID as the import
// names a converted task: Dispatch knows a converted merger by the stored import, not by its id.
// After a handoff, launch 2 keeps launch 1's place, so launch 2 at the moved head is refused.
func TestAPlansMergerTakesANewPlaceAfterACheckoutMismatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		id, role, end, workspace string
		want                     int
	}{
		{role: "merger", end: "mismatch", workspace: "issue", want: http.StatusOK},
		{role: "merger", end: "mismatch", workspace: "worktree", want: http.StatusOK},
		{role: "merger", end: "handoff", workspace: "issue", want: http.StatusConflict},
		{id: "converted-merge", role: "merger", end: "mismatch", workspace: "issue", want: http.StatusOK},
		{id: "converted-6f1d2c3e-4b5a-4c6d-8e7f-9a0b1c2d3e4f", role: "merger", end: "mismatch", workspace: "issue", want: http.StatusOK},
		{role: "checker", end: "mismatch", workspace: "issue", want: http.StatusOK},
		{role: "checker", end: "handoff", workspace: "issue", want: http.StatusConflict},
	} {
		name := tc.role + "/" + tc.end + "/" + tc.workspace
		id := "merge"
		if tc.id != "" {
			id = tc.id
			name += "/" + id
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			issue := rig.Issue.Key
			const repo, pull = "acme/widgets", 73
			rig.ServeTaskPullIdentity(repo, pull)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(issue), repo)
			see := func(head string) {
				t.Helper()
				apitest.WriteHead(t, rig.Database, repo, pull, head, "open", issue)
				apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
			}
			see(apitest.HeadCommit)
			rig.SetPlan(t, map[string]any{"id": id, "role": tc.role, "merges": false, "repository": repo, "pull_request": pull,
				"workspace": tc.workspace})
			team := uuid.NewString()
			attempt := rig.Take(t, id, team)
			launch := func(number, session, head string) (*httptest.ResponseRecorder, string) {
				t.Helper()
				binding := uuid.NewString()
				return rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/"+number+apitest.DurableReportBind, rig.Daemon, report.Binding{
					TeamRun: team, Session: session, BindingID: binding, Repository: repo, PullRequest: pull,
					Revision: head, ReadinessRevision: rig.LaunchRevision(t, attempt),
				}), binding
			}
			session := ""
			if tc.end == "handoff" {
				session = rig.Worker(t, "session-planned-"+tc.role+"-1").Token
			}
			first, binding := launch("1", session, apitest.HeadCommit)
			apitest.WantStatus(t, "launch 1 at the pull request's head", first, http.StatusOK)
			path := "/runs/" + attempt + "/launches/1"
			if tc.end == "mismatch" {
				path += "?result=" + report.CheckoutMismatch
			}
			end := rig.RequestFor(t, http.MethodDelete, path, rig.Daemon, nil)
			end.Header.Set("X-Dispatch-Task-Binding", binding)
			apitest.WantStatus(t, "the daemon ends launch 1", rig.Serve(end), http.StatusOK)

			see(apitest.LifecycleNextHead)
			second, _ := launch("2", rig.Worker(t, "session-planned-"+tc.role+"-2").Token, apitest.LifecycleNextHead)
			response := apitest.WantStatus(t, "launch 2 at the pull request's present head", second, tc.want)
			if tc.want != http.StatusOK {
				return
			}
			if p := apitest.DecodeBody[report.Confirmation](t, response).Placement; p == nil || p.Revision != apitest.LifecycleNextHead ||
				p.PullRequest != pull || p.Repository != repo || p.Workspace != tc.workspace {
				t.Fatalf("launch 2 is placed at %+v, want a %s place on %s#%d at %s", p, tc.workspace, repo, pull, apitest.LifecycleNextHead)
			}
		})
	}
}

// TestAPlansMergerWhoseIDAnImportedReviewerHadKeepsTheRulesOfAnOrdinaryTask imports a plan whose
// reviewer has an attempt. A later plan removes the reviewer, and the next names its id again as a
// merger of acme/widgets#73, so the merger's attempt follows the imported reviewer's attempt. Launch
// 1 at HeadCommit ends with checkout_mismatch, the head moves, and launch 2 at the present head takes
// a new place there, as on main: only an attempt that follows an imported merger's attempt keeps the
// converted merger's rules (ConvertedMerger).
func TestAPlansMergerWhoseIDAnImportedReviewerHadKeepsTheRulesOfAnOrdinaryTask(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	issue := rig.Issue.Key
	const repo, pull, task = "acme/widgets", 73, "review-widgets"
	rig.ServeTaskPullIdentity(repo, pull)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(issue), repo)
	see := func(head string) {
		t.Helper()
		apitest.WriteHead(t, rig.Database, repo, pull, head, "open", issue)
		apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
	}
	see(apitest.HeadCommit)
	team, reviewed := uuid.NewString(), uuid.NewString()
	work := map[string]any{"id": "work", "role": "implementer", "merges": false}
	importID, planID := uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{work,
			{"id": task, "role": "reviewer", "merges": false, "attests": []string{"work"}}}},
		"attempts": []map[string]any{{"id": reviewed, "task": task, "team_run": team, "current": true, "legacy_task": "default"}}}), importID, planID, 1)
	apitest.WantStatus(t, "a plan removes the imported reviewer", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "default", "generation": 1, "tasks": []map[string]any{work},
		"cancellations": []map[string]string{{"task": task, "reason": "The review moves to the merge of the pull request."}}}), http.StatusOK)
	rig.SetPlan(t, work, map[string]any{"id": task, "role": "merger", "merges": false, "repository": repo, "pull_request": pull})
	attempt := rig.Take(t, task, team)
	if a := apitest.TaskAttemptIn(t, testserver.TaskSettlementFixture{TaskWorkflowRig: rig}.Workflow(t), attempt); attempt == reviewed || a.Previous != reviewed {
		t.Fatalf("the merger's attempt %s follows %q, want a new attempt that follows the imported reviewer's attempt %s, or the test measures nothing",
			attempt, a.Previous, reviewed)
	}
	launch := func(number, session, head string) (*httptest.ResponseRecorder, string) {
		t.Helper()
		binding := uuid.NewString()
		return rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/"+number+apitest.DurableReportBind, rig.Daemon, report.Binding{
			TeamRun: team, Session: session, BindingID: binding, Repository: repo, PullRequest: pull,
			Revision: head, ReadinessRevision: rig.LaunchRevision(t, attempt),
		}), binding
	}
	first, binding := launch("1", "", apitest.HeadCommit)
	apitest.WantStatus(t, "launch 1 at the pull request's head", first, http.StatusOK)
	end := rig.RequestFor(t, http.MethodDelete, "/runs/"+attempt+"/launches/1?result="+report.CheckoutMismatch, rig.Daemon, nil)
	end.Header.Set("X-Dispatch-Task-Binding", binding)
	apitest.WantStatus(t, "the daemon ends launch 1 with checkout_mismatch", rig.Serve(end), http.StatusOK)
	see(apitest.LifecycleNextHead)
	second, _ := launch("2", rig.Worker(t, "session-merger-named-as-an-imported-reviewer").Token, apitest.LifecycleNextHead)
	placed := apitest.WantStatus(t, "launch 2 at the pull request's present head", second, http.StatusOK)
	if p := apitest.DecodeBody[report.Confirmation](t, placed).Placement; p == nil || p.Revision != apitest.LifecycleNextHead ||
		p.PullRequest != pull || p.Repository != repo {
		t.Fatalf("launch 2 is placed at %+v, want a place on %s#%d at %s", p, repo, pull, apitest.LifecycleNextHead)
	}
}

// TestAnImportThatHoldsNoAttemptsLeavesItsPlanAsOnMain imports a plan with "attempts": null, as the
// import route allows, and drives its merger on acme/widgets#73 in a worktree, as
// TestAPlansMergerTakesANewPlaceAfterACheckoutMismatch drives a plan that was not imported:
// launch 1 ends with checkout_mismatch, the head moves, and launch 2 at the present head takes a new
// place there. The daemon then reports launch 2's work on acme/widgets#77, a side review that no
// import holds. Each step answers as for the same plan set without an import: an import that holds
// no attempts makes no attempt imported, and no read of the import's attempts fails on its null.
func TestAnImportThatHoldsNoAttemptsLeavesItsPlanAsOnMain(t *testing.T) {
	t.Parallel()
	drive := func(t *testing.T, imported bool) (status int, code string) {
		t.Helper()
		rig := testserver.NewTaskWorkflowRig(t)
		issue := rig.Issue.Key
		const repo, pull = "acme/widgets", 73
		rig.ServeTaskPullIdentity(repo, pull)
		testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(issue), repo)
		see := func(head string) {
			t.Helper()
			apitest.WriteHead(t, rig.Database, repo, pull, head, "open", issue)
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
		}
		see(apitest.HeadCommit)
		task := map[string]any{"id": "merge", "role": "merger", "merges": false, "repository": repo, "pull_request": pull,
			"workspace": "worktree"}
		if imported {
			importID, planID := uuid.NewString(), uuid.NewString()
			apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
				"import_id": importID,
				"plan":      map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{task}},
				"attempts":  nil,
			}), importID, planID, 1)
		} else {
			rig.SetPlan(t, task)
		}
		team := uuid.NewString()
		attempt := rig.Take(t, "merge", team)
		launch := func(number, session, head string) (*httptest.ResponseRecorder, string) {
			t.Helper()
			binding := uuid.NewString()
			return rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/"+number+apitest.DurableReportBind, rig.Daemon, report.Binding{
				TeamRun: team, Session: session, BindingID: binding, Repository: repo, PullRequest: pull,
				Revision: head, ReadinessRevision: rig.LaunchRevision(t, attempt),
			}), binding
		}
		first, binding := launch("1", "", apitest.HeadCommit)
		apitest.WantStatus(t, "launch 1 at the pull request's head", first, http.StatusOK)
		end := rig.RequestFor(t, http.MethodDelete, "/runs/"+attempt+"/launches/1?result="+report.CheckoutMismatch, rig.Daemon, nil)
		end.Header.Set("X-Dispatch-Task-Binding", binding)
		apitest.WantStatus(t, "the daemon ends launch 1 with checkout_mismatch", rig.Serve(end), http.StatusOK)

		see(apitest.LifecycleNextHead)
		worker := rig.Worker(t, "session-merger-of-an-import-without-attempts")
		second, binding := launch("2", worker.Token, apitest.LifecycleNextHead)
		placed := apitest.WantStatus(t, "launch 2 at the pull request's present head", second, http.StatusOK)
		if p := apitest.DecodeBody[report.Confirmation](t, placed).Placement; p == nil || p.Revision != apitest.LifecycleNextHead ||
			p.PullRequest != pull || p.Repository != repo || p.Workspace != "worktree" {
			t.Fatalf("launch 2 is placed at %+v, want a worktree place on %s#%d at %s", p, repo, pull, apitest.LifecycleNextHead)
		}
		rig.Snapshot(t)
		side := rig.Serve(rig.ReportRequest(t, attempt, rig.Daemon, report.Submission{Launch: 2, BindingID: binding, Session: worker.Token,
			Facts: report.Facts{Summary: "Reviewed the assigned pull.", Verdict: "pass", Commit: apitest.LifecycleNextHead,
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: 77}}}, uuid.NewString()))
		code, _ = testserver.RefusalOf(t, side)
		return side.Code, code
	}
	wantStatus, wantCode := drive(t, false)
	status, code := drive(t, true)
	if wantStatus >= http.StatusInternalServerError || status != wantStatus || code != wantCode {
		t.Fatalf("after an import that holds no attempts, the daemon's report of launch 2 on #77 answers %d %q; want %d %q, as with no import",
			status, code, wantStatus, wantCode)
	}
}

// TestAConvertedMergerWaitsWhileItsProducersPassIsStale imports a converted plan on
// acme/widgets#73: an implementer whose pass at LifecycleNextHead binds the pull request, and a
// converted merger with launch 1, which the daemon ends at a handoff. Launch 1 was at HeadCommit,
// and the head moved since to LifecycleNextHead, the commit that the implementer reported; or
// launch 1 was at LifecycleNextHead, and the head did not move. While the implementer's pass
// stands (the control), the merger's launch 2 there is placed. When that pass is stale, the
// implementer's task is offered again, and the merger's launch 2 is refused, also at the head that
// did not move: two writers must not work on one branch (launchAllowed asks PassStands at each
// launch, as MergeEvidence does). That holds also when the daemon confirms launch 2 with no
// session while the pass stands, and adds the session to that confirmed launch after the pass went
// stale; when the implementer's team has taken its task again, so that no attempt of that task has
// a pass; and for a merger that the import recorded with no launch, at its launch 1. A later head
// pushed to the pull request writes the stale decision (returnTaskHead); the row is the state after
// the head came back to the reported commit. In each row the merger's slot says what the launch
// gets (launch_ready): the daemon launches on it, and it waits on a refusal only when it is false.
//
// The merger waits only for the producer whose result binds the pull request (MergeProducer). A
// second implementer that does not merge separately and reported no pull request does not bind it,
// although its launch was on the pull request; its task taken again does not hold the merger. With
// no producer, or with two, the merger's launch at the head that did not move, and its first
// launch, are placed.
func TestAConvertedMergerWaitsWhileItsProducersPassIsStale(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, decision, launch1, producers       string
		sessionLater, retaken, unlaunched, other bool
		want                                     int
	}{
		{name: "moved/pass", decision: "pass", launch1: apitest.HeadCommit, want: http.StatusOK},
		{name: "moved/stale", decision: "stale", launch1: apitest.HeadCommit, want: http.StatusConflict},
		{name: "unchanged/pass", decision: "pass", launch1: apitest.LifecycleNextHead, want: http.StatusOK},
		{name: "unchanged/stale", decision: "stale", launch1: apitest.LifecycleNextHead, want: http.StatusConflict},
		{name: "unchanged/retaken", decision: "stale", launch1: apitest.LifecycleNextHead, retaken: true, want: http.StatusConflict},
		{name: "unchanged/another task retaken", decision: "pass", launch1: apitest.LifecycleNextHead, other: true, want: http.StatusOK},
		{name: "unchanged/no producer", decision: "pass", launch1: apitest.LifecycleNextHead, producers: "none", want: http.StatusOK},
		{name: "unchanged/two producers", decision: "pass", launch1: apitest.LifecycleNextHead, producers: "two", want: http.StatusOK},
		{name: "session added/pass", decision: "pass", launch1: apitest.HeadCommit, sessionLater: true, want: http.StatusOK},
		{name: "session added/stale", decision: "stale", launch1: apitest.HeadCommit, sessionLater: true, want: http.StatusConflict},
		{name: "no launch/pass", decision: "pass", launch1: apitest.LifecycleNextHead, unlaunched: true, want: http.StatusOK},
		{name: "no launch/stale", decision: "stale", launch1: apitest.LifecycleNextHead, unlaunched: true, want: http.StatusConflict},
		{name: "no launch/no producer", decision: "pass", launch1: apitest.LifecycleNextHead, producers: "none", unlaunched: true, want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			issue := rig.Issue.Key
			const repo, pull = "acme/widgets", 73
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(issue), repo)
			apitest.WriteHead(t, rig.Database, repo, pull, tc.launch1, "open", issue)
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
			team, attempt, work, prep, merger := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), "converted-"+uuid.NewString()
			var tasks, attempts []map[string]any
			implementer := func(task, id, name string, merges, names bool) {
				session := rig.Worker(t, "session-"+name).Token
				result := map[string]any{"id": uuid.NewString(), "issue": issue, "run": id, "launch": 1, "session": session,
					"status": report.Applied, "summary": "Converted the work", "verdict": "pass", "commit": apitest.LifecycleNextHead}
				if names {
					result["pull_request"] = map[string]any{"repository": repo, "number": pull}
				}
				tasks = append(tasks, map[string]any{"id": task, "role": "implementer", "merges": merges})
				attempts = append(attempts, map[string]any{"id": id, "task": task, "team_run": team, "current": true,
					"legacy_task": "default", "decision": "pass",
					"launches": []map[string]any{{"number": 1, "session": session, "retired": true, "binding_id": uuid.NewString(),
						"agent_key": "legion-" + name, "placement": map[string]any{"workspace": "issue", "place_key": issue,
							"repository": repo, "pull_request": pull, "revision": apitest.LifecycleNextHead}}},
					"report": result})
			}
			if tc.producers != "none" {
				implementer("converted-work", work, "stale-implementer", true, true)
			}
			if tc.producers == "two" {
				implementer("converted-work-2", uuid.NewString(), "stale-implementer-2", true, true)
			}
			if tc.other {
				implementer("converted-prep", prep, "stale-prep", false, false)
			}
			converted := map[string]any{"id": attempt, "task": merger, "team_run": team, "current": true, "legacy_task": "default"}
			number := "2"
			if tc.unlaunched {
				number = "1"
			} else {
				converted["launches"] = []map[string]any{{"number": 1, "session": rig.Worker(t, "session-stale-merger").Token,
					"binding_id": uuid.NewString(), "agent_key": "legion-stale-merger", "placement": report.Placement{Workspace: "issue",
						PlaceKey: issue, Repository: repo, PullRequest: pull, Revision: tc.launch1}}}
			}
			tasks = append(tasks, map[string]any{"id": merger, "role": "merger", "merges": false, "repository": repo, "pull_request": pull})
			importConvertedPlan(t, rig, team, tasks, append(attempts, converted))
			if !tc.unlaunched {
				apitest.WantStatus(t, "the daemon ends the converted merger's launch 1 at a handoff", rig.Call(t, http.MethodDelete,
					"/runs/"+attempt+"/launches/1", rig.Daemon, nil), http.StatusOK)
			}
			var retaken string
			decide := func() {
				t.Helper()
				if tc.other {
					apitest.SeedExec(t, rig.Database, "the other implementer's pass goes stale",
						`update workflow_run_reports set task_decision = 'stale' where issue_key = $1 and run_id = $2::uuid`, issue, prep)
					rig.Take(t, "converted-prep", team)
					return
				}
				apitest.SeedExec(t, rig.Database, "set the implementer's decision",
					`update workflow_run_reports set task_decision = $2 where issue_key = $1 and task_decision = 'pass'`, issue, tc.decision)
				if tc.retaken {
					retaken = rig.Take(t, "converted-work", team)
				}
			}
			if !tc.sessionLater {
				decide()
			}
			apitest.WriteHead(t, rig.Database, repo, pull, apitest.LifecycleNextHead, "open", issue)
			apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)

			worker, binding := rig.Worker(t, "session-stale-merger-2"), uuid.NewString()
			confirm := func(stage, session string, want int) {
				t.Helper()
				apitest.WantStatus(t, stage, rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/"+number+apitest.DurableReportBind, rig.Daemon,
					report.Binding{
						TeamRun: team, Session: session, AgentKey: worker.Token, BindingID: binding, Repository: repo, PullRequest: pull,
						Revision: apitest.LifecycleNextHead, ReadinessRevision: rig.LaunchRevision(t, attempt),
					}), want)
			}
			if tc.sessionLater {
				confirm("the converted merger's launch 2 with no session, while the implementer's pass stands", "", http.StatusOK)
				decide()
			}
			rig.RequireLaunchReady(t, attempt, tc.want == http.StatusOK)
			confirm("the converted merger's launch "+number+" at the reported commit", worker.Token, tc.want)
			if tc.decision != "stale" {
				return
			}
			workflow := testserver.ReadDependencyWorkflow(t, rig).TaskWorkflow
			if slot := apitest.TaskSlotIn(t, *workflow, "converted-work"); tc.retaken && (slot.Attempt == work || slot.Attempt != retaken) {
				t.Fatalf("the implementer's slot after the retake is %+v, want its new attempt %s in place of %s", slot, retaken, work)
			} else if !tc.retaken && !slot.Ready {
				t.Fatalf("the implementer's slot with a stale pass is %+v, want it offered again", slot)
			}
		})
	}
}

// TestALiveConvertedMergerHoldsItsProducersWork imports a converted plan on the settlement pull
// request at TaskWorkflowHead: an implementer whose pass at that head binds the pull request, and
// a converted merger with launch 1 there. The verification's required check "CI / Startup" then
// fails at that head. While the merger's launch is live, the failure starts no separate fix of the
// implementer's work, as for a generated merger (mergerHolds): the merger reads the failure, and
// two workers must not write to one branch. When the daemon ends the merger's launch, the held
// failure starts that fix (SettleHeldCI). The same holds when the daemon closes the merger's task
// and opens it with the exact end proof of its launch: no fix starts before the open, and the open
// retires the launch. When the merger instead returns the work with its own failing report, as its
// role prompt says, Dispatch returns the implementer's task once from that report, as for a
// generated merger (startMergerReturn). A failing report that names the pull request is not a
// return: Dispatch refuses it with the generated merger's 400, and the work stays held. The
// control is a merger whose launch the daemon ended before the check failed: it holds nothing, and
// the failure starts the fix at once.
func TestALiveConvertedMergerHoldsItsProducersWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, end string }{
		{name: "the merger's launch is live", end: "retire"},
		{name: "the merger's task is closed and opened", end: "release"},
		{name: "the live merger returns the work", end: "return"},
		{name: "the live merger's failing report names its pull request", end: "named"},
		{name: "the merger's launch ended before the failure", end: "before"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, _ := heldConvertedMerger(t, nil)
			end := func() {
				t.Helper()
				apitest.WantStatus(t, "the daemon ends the converted merger's launch 1", m.Call(t, http.MethodDelete,
					"/runs/"+m.merger+"/launches/1", m.Daemon, nil), http.StatusOK)
			}
			if tc.end == "before" {
				end()
			}
			m.publish("no", "fail", "failure")
			if tc.end != "before" {
				m.requireHeldFailure(t)
			}
			if tc.end == "return" {
				receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the converted merger's own return",
					m.Submit(t, m.merger, m.binding, m.mergerWorker, m.returnFacts(t)), http.StatusOK))
				m.requireOneReturn(t, receipt.ID)
				return
			}
			if tc.end == "named" {
				facts := m.returnFacts(t)
				facts.PullRequest = &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}
				apitest.RequireRefused(t, m.Submit(t, m.merger, m.binding, m.mergerWorker, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
				m.requireHeldFailure(t)
				return
			}
			switch tc.end {
			case "retire":
				end()
			case "release":
				closed := m.closeTask(t, m.merger)
				m.requireHeldFailure(t)
				m.openTask(t, closed)
			}
			m.requireOneFixStarted(t)
		})
	}
}

// TestAnImportedFailingReportOfALiveConvertedMergerReturnsWorkOnlyForAFailedCheck imports a
// converted plan on the settlement pull request at TaskWorkflowHead: an implementer whose pass at
// that head binds the pull request, and a converted merger whose live launch 1 there filed a
// failing report that the older workflow did not decide. The import decides that report by the
// merger's return rule, as Dispatch decides a live merger's report (ValidateMergerReturn). With no
// failed required check, the report returns no work: only the merger's own attempt fails, and the
// implementer's pass stands. The control records the failure of the required check "CI / Startup"
// at that head before the import: the report then returns the implementer's work once, as the fix
// of that check (startMergerReturn).
//
// With that failed check, the rule refuses the return of a report that names another commit than
// the head, or no commit, or that names the pull request, as a live merger's report of that shape
// gets a 400. It refuses a report that names the merger's own task too. The import takes each of
// these reports whole: only the merger's own attempt fails, and the implementer's pass stands.
func TestAnImportedFailingReportOfALiveConvertedMergerReturnsWorkOnlyForAFailedCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		failed, returns bool
		change          func(facts map[string]any, merger string)
	}{
		{name: "no failed check"},
		{name: "a failed check", failed: true, returns: true},
		{name: "a failed check, the report at another commit", failed: true, change: func(facts map[string]any, _ string) {
			facts["commit"] = apitest.LifecycleNextHead
		}},
		{name: "a failed check, the report with no commit", failed: true, change: func(facts map[string]any, _ string) {
			delete(facts, "commit")
		}},
		{name: "a failed check, the report names the pull request", failed: true, change: func(facts map[string]any, _ string) {
			facts["pull_request"] = map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull}
		}},
		{name: "a failed check, the report names the merger's own task", failed: true, change: func(facts map[string]any, merger string) {
			facts["failed_tasks"] = []string{merger}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			receipt := uuid.NewString()
			m, _ := heldConvertedMerger(t, func(m boundMergerFixture, tasks, attempts []map[string]any) {
				if tc.failed {
					m.publish("no", "fail", "failure")
				}
				facts := map[string]any{"id": receipt, "issue": m.Issue.Key, "run": m.merger, "launch": 1,
					"session": m.mergerWorker.Token, "status": report.Applied, "verdict": "fail", "commit": apitest.TaskWorkflowHead,
					"summary": "Required check CI / Startup failed at this head on the change alone."}
				if tc.change != nil {
					tc.change(facts, tasks[1]["id"].(string))
				}
				attempts[1]["report"] = facts
			})
			if tc.returns {
				m.requireOneReturn(t, receipt)
				return
			}
			w := m.Workflow(t)
			if merger := apitest.TaskAttemptIn(t, w, m.merger); merger.Report == nil || merger.Report.ID != receipt || merger.Decision != report.TaskFail {
				t.Fatalf("the import left the converted merger %+v; want its failing report %s decided as its own failure", merger, receipt)
			}
			if work := apitest.TaskAttemptIn(t, w, m.work); apitest.TaskSlotIn(t, w, "work").Attempt != m.work || !work.Current || !work.PassStands ||
				len(w.CIFailures) != 0 || slices.ContainsFunc(w.Attempts, func(a workflowstore.TaskAttempt) bool { return a.Previous == m.work }) ||
				slices.ContainsFunc(w.FailureRounds, func(round workflowstore.TaskFailureRound) bool { return slices.Contains(round.Failed, m.work) }) {
				t.Fatalf("the merger's failing report that the rule refuses returned the implementer's work %+v: failures=%+v rounds=%+v",
					work, w.CIFailures, w.FailureRounds)
			}
		})
	}
}

// TestAConvertedMergersNextAttemptIsAConvertedMergerToo imports a converted plan on the settlement
// pull request at TaskWorkflowHead, as TestALiveConvertedMergerHoldsItsProducersWork does. The
// merger's team then takes the merger's task again. The new attempt follows the imported attempt
// through Previous, and it keeps the rules of a converted merger (ConvertedMerger).
//
// After a return: the required check "CI / Startup" fails, the live merger returns the
// implementer's work, and the daemon ends the merger's launch. While the implementer's fix has a
// live launch, the second merger's launch is refused, and its slot says so (launch_ready false):
// two workers must not write to one branch. The fix then reports at a new head, where the check
// passes, and the second merger launches there.
//
// After a release: the daemon closes the merger's task and opens it with the end proof of its
// launch, and the second merger launches at the same head.
//
// In both, GitHub merges the pull request on its protected base, and Dispatch accepts the second
// merger's report with the merge commit, as it accepts the first merger's.
func TestAConvertedMergersNextAttemptIsAConvertedMergerToo(t *testing.T) {
	t.Parallel()
	const merge = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, returned := range []bool{true, false} {
		name := "after a release"
		if returned {
			name = "after a return"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, task := heldConvertedMerger(t, nil)
			apitest.SeedExec(t, m.Database, "the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`,
				apitest.SettlementRepo, strings.Repeat("b", 40))
			head, merged := apitest.TaskWorkflowHead, m.work
			var fix workflowstore.TaskAttempt
			var fixBinding string
			implementer := m.Worker(t, "session-converted-fix")
			if returned {
				m.publish("no", "fail", "failure")
				m.requireHeldFailure(t)
				receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the converted merger's own return",
					m.Submit(t, m.merger, m.binding, m.mergerWorker, m.returnFacts(t)), http.StatusOK))
				fix = m.requireOneReturn(t, receipt.ID)
				apitest.WantStatus(t, "the daemon ends the merger's launch 1 after its return", m.Call(t, http.MethodDelete,
					"/runs/"+m.merger+"/launches/1", m.Daemon, nil), http.StatusOK)
				head, merged = apitest.LifecycleNextHead, fix.ID
				m.observeHead(t, head)
				fixBinding = m.ConfirmAt(t, fix.ID, implementer, head)
			} else {
				m.closeAndOpenTask(t)
			}
			second := m.Take(t, task, m.Team)
			if row := apitest.TaskAttemptIn(t, m.Workflow(t), second); row.Previous != m.merger {
				t.Fatalf("the merger's second attempt %+v does not follow its imported attempt %s", row, m.merger)
			}
			worker := m.Worker(t, "session-second-merger")
			if returned {
				response, _ := m.LaunchAt(t, second, worker, head)
				apitest.WantStatus(t, "the second merger's launch while the implementer's fix has a live launch", response, http.StatusConflict)
				m.RequireLaunchReady(t, second, false)
				m.ReportFor(t, fix.ID, fixBinding, implementer, report.Facts{Summary: "Repaired the startup banner", Commit: head, Body: "{}"})
				m.publishHead(head, "yes", "", "success")
			}
			m.RequireLaunchReady(t, second, true)
			binding := m.ConfirmAt(t, second, worker, head)
			mergeTaskPull(t, m.TaskSettlementFixture, apitest.SettlementPull, head, merge)
			receipt := m.ReportFor(t, second, binding, worker, report.Facts{Summary: "GitHub merged the converted work.", Commit: head,
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, MergeCommit: merge}})
			w := m.Workflow(t)
			if kept := apitest.TaskAttemptIn(t, w, second); kept.Report == nil || kept.Report.ID != receipt.ID || !kept.PassStands ||
				!apitest.TaskAttemptIn(t, w, merged).Delivered {
				t.Fatalf("the second merger's report %s left it %+v and the merged work %+v; want its pass standing and the work delivered",
					receipt.ID, kept, apitest.TaskAttemptIn(t, w, merged))
			}
		})
	}
}

// TestAConvertedMergerReportsTheMergeCommitOfItsPullRequest imports a converted plan on the
// settlement pull request at TaskWorkflowHead: an implementer whose pass at that head binds the
// pull request, and a converted merger with live launch 1 there. GitHub merges the pull request on
// its protected base. The merger reports the merge with the pull request's merge commit, as its
// role prompt says, and Dispatch accepts the report as a generated merger's: the merger's pass
// stands, and the implementer's work is delivered. The control is the same report with no merge
// commit, which Dispatch accepts too.
//
// The daemon's import writes no GitHub ids into a placement (legacyTaskWorkflow.placement). When
// the implementer's launch holds none, no observation delivers its work (R34), and the merger's
// report with the merge commit is accepted when the merged head holds the implementer's report:
// the merger's pass stands, and the work stays undelivered. When the implementer reported another
// commit than the merged head, that report is refused.
func TestAConvertedMergerReportsTheMergeCommitOfItsPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		merge, unanchored bool
		reported          string
		want              int
	}{
		{name: "with the merge commit", merge: true, want: http.StatusOK},
		{name: "with no merge commit", want: http.StatusOK},
		{name: "with the merge commit, from an implementer whose launch holds no GitHub ids", merge: true, unanchored: true, want: http.StatusOK},
		{name: "with no merge commit, from an implementer whose launch holds no GitHub ids", unanchored: true, want: http.StatusOK},
		{name: "with the merge commit of a head without the report of an implementer whose launch holds no GitHub ids", merge: true,
			unanchored: true, reported: apitest.LifecycleNextHead, want: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t)
			apitest.SeedExec(t, f.Database, "the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`,
				apitest.SettlementRepo, strings.Repeat("b", 40))
			work, merger, binding := uuid.NewString(), uuid.NewString(), uuid.NewString()
			worker := f.Worker(t, "session-merged-merger")
			tasks, attempts := convertedSettlement(f, work, merger, binding, f.Worker(t, "session-merged-implementer"), worker)
			if tc.unanchored {
				placement := attempts[0]["launches"].([]map[string]any)[0]["placement"].(map[string]any)
				delete(placement, "repository_id")
				delete(placement, "pull_id")
			}
			if tc.reported != "" {
				attempts[0]["report"].(map[string]any)["commit"] = tc.reported
			}
			importConvertedPlan(t, f.TaskWorkflowRig, f.Team, tasks, attempts)
			const merge = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			mergeTaskPull(t, f, apitest.SettlementPull, apitest.TaskWorkflowHead, merge)
			pull := &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}
			if tc.merge {
				pull.MergeCommit = merge
			}
			facts := report.Facts{Summary: "GitHub merged the converted work.", Commit: apitest.TaskWorkflowHead, PullRequest: pull}
			if tc.want != http.StatusOK {
				apitest.WantStatus(t, "the merger's report with the merge commit of a head without the implementer's report",
					f.Submit(t, merger, binding, worker, facts), tc.want)
				return
			}
			receipt := f.ReportFor(t, merger, binding, worker, facts)
			w := f.Workflow(t)
			if kept := apitest.TaskAttemptIn(t, w, merger); kept.Report == nil || kept.Report.ID != receipt.ID || !kept.PassStands ||
				apitest.TaskAttemptIn(t, w, work).Delivered == tc.unanchored {
				t.Fatalf("the converted merger's report %s left the merger %+v and the implementer's work %+v; want the merger's pass "+
					"standing and the work delivered only when its launch holds GitHub ids (%t)", receipt.ID, kept, apitest.TaskAttemptIn(t, w, work), !tc.unanchored)
			}
		})
	}
}

// TestAConvertedMergerWithNoProducerSaysSoForAFailingReport imports a converted merger with live
// launch 1 on the settlement pull request at TaskWorkflowHead, and no task whose result binds that
// pull request. A failing report of the merger would return the work it merges, but it merges
// none: Dispatch refuses the report, and the refusal says that no single producer's result binds
// the pull request.
func TestAConvertedMergerWithNoProducerSaysSoForAFailingReport(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t)
	merger, binding := uuid.NewString(), uuid.NewString()
	worker := f.Worker(t, "session-lone-merger")
	tasks, attempts := convertedSettlement(f, uuid.NewString(), merger, binding, f.Worker(t, "session-lone-implementer"), worker)
	importConvertedPlan(t, f.TaskWorkflowRig, f.Team, tasks[1:], attempts[1:])
	refused := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, apitest.WantStatus(t, "the converted merger's failing report with no producer", f.Submit(t, merger, binding, worker,
		report.Facts{Summary: "Required check CI / Startup failed at this head.", Commit: apitest.TaskWorkflowHead, Verdict: "fail"}),
		http.StatusConflict))
	if refused.Code != "RUN_REPORT_CONFLICT" || refused.Error != "no single producer's result binds this merger's pull request, so it has no work to return" {
		t.Fatalf("the converted merger's failing report with no producer was refused with %+v", refused)
	}
}

func importConvertedPlan(t *testing.T, rig testserver.TaskWorkflowRig, team string, tasks, attempts []map[string]any) {
	t.Helper()
	importID, planID := uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID, "team_run": team,
		"plan":     map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": tasks},
		"attempts": attempts,
	}), importID, planID, 1)
}

func convertedSettlement(f testserver.TaskSettlementFixture, work, merger, binding string, implementer, worker testserver.TourCaller) (tasks, attempts []map[string]any) {
	task := "converted-" + uuid.NewString()
	placement := map[string]any{"workspace": "issue", "place_key": f.Issue.Key, "repository": apitest.SettlementRepo,
		"pull_request": apitest.SettlementPull, "revision": apitest.TaskWorkflowHead}
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
	anchored := maps.Clone(placement)
	anchored["repository_id"], anchored["pull_id"] = repositoryID, pullID
	tasks = []map[string]any{
		{"id": "work", "role": "implementer", "merges": true},
		{"id": task, "role": "merger", "merges": false, "repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull},
	}
	attempts = []map[string]any{
		{"id": work, "task": "work", "team_run": f.Team, "current": true, "legacy_task": "default", "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": implementer.Token, "retired": true, "binding_id": uuid.NewString(),
				"agent_key": "legion-converted-implementer", "placement": anchored}},
			"report": map[string]any{"id": uuid.NewString(), "issue": f.Issue.Key, "run": work, "launch": 1, "session": implementer.Token,
				"status": report.Applied, "summary": "Converted the work", "verdict": "pass", "commit": apitest.TaskWorkflowHead,
				"pull_request": map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull}}},
		{"id": merger, "task": task, "team_run": f.Team, "current": true, "legacy_task": "default",
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": binding,
				"agent_key": "legion-converted-merger", "placement": placement}}},
	}
	return tasks, attempts
}

func heldConvertedMerger(t *testing.T, beforeImport func(m boundMergerFixture, tasks, attempts []map[string]any)) (boundMergerFixture, string) {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t)
	m := checkedSettlement(t, f)
	m.work, m.merger, m.binding = uuid.NewString(), uuid.NewString(), uuid.NewString()
	m.mergerWorker = f.Worker(t, "session-held-merger")
	tasks, attempts := convertedSettlement(f, m.work, m.merger, m.binding, f.Worker(t, "session-held-implementer"), m.mergerWorker)
	if beforeImport != nil {
		beforeImport(m, tasks, attempts)
	}
	importConvertedPlan(t, f.TaskWorkflowRig, f.Team, tasks, attempts)
	return m, tasks[len(tasks)-1]["id"].(string)
}

// TestAConvertedMergerThatAPlanRemovesReleasesTheHeldFailure imports a converted plan on the
// settlement pull request at TaskWorkflowHead, as TestALiveConvertedMergerHoldsItsProducersWork
// does, and the required check "CI / Startup" fails at that head while the converted merger's
// launch is live, so the merger holds the implementer's work. A plan then removes the merger: the
// merger holds nothing more, and the held failure starts its one fix in that plan's write. The
// daemon records the end of the merger's launch, a plan adds the merger again, and the daemon ends
// the launch: the one fix stays, and no other fix starts.
func TestAConvertedMergerThatAPlanRemovesReleasesTheHeldFailure(t *testing.T) {
	t.Parallel()
	m, task := heldConvertedMerger(t, nil)
	m.publish("no", "fail", "failure")
	m.requireHeldFailure(t)
	work := map[string]any{"id": "work", "role": "implementer", "merges": true}
	m.SetPlan(t, work)
	m.requireOneFixStarted(t)
	fix := apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt
	apitest.WantStatus(t, "the daemon records the end of the removed merger's launch 1", m.Call(t, http.MethodPut,
		"/runs/"+m.merger+"/launches/1/execution", m.Daemon,
		report.LaunchExecution{BindingID: m.binding, TeamRun: m.Team, EndedAt: new(time.Now().UTC())}), http.StatusOK)
	m.SetPlan(t, work, map[string]any{"id": task, "role": "merger", "merges": false,
		"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull})
	apitest.WantStatus(t, "the daemon ends the merger's launch 1", m.Call(t, http.MethodDelete,
		"/runs/"+m.merger+"/launches/1", m.Daemon, nil), http.StatusOK)
	m.requireOneFixStarted(t)
	if again := apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt; again != fix {
		t.Fatalf("the merger's return to the plan or its launch's end replaced the fix %s with %s", fix, again)
	}
}

// TestAPlanThatRemovesAConvertedMergerSettlesItsHeldFailure imports a converted plan on the
// settlement pull request at TaskWorkflowHead, and the required check "CI / Startup" fails at that
// head while the converted merger's launch is live, so the merger holds the implementer's work.
// One plan write then removes the merger, and the same failed check settles again after it.
//
// When the plan removes the merger alone, the work still merges by itself, and the held failure
// starts its one fix in the plan's write. When the same write also stops the work from merging by
// itself and adds an implementer's task that needs the work and merges, the failure still starts
// the one fix: the work's team holds its task, and no merger holds the work any more. When the
// write adds a reviewer's task that attests the work and merges instead, the failure goes to that
// checker, and no fix of the work starts. The second settlement starts no other fix.
func TestAPlanThatRemovesAConvertedMergerSettlesItsHeldFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		tasks []map[string]any
		fix   bool
	}{
		{name: "the plan removes the merger alone", fix: true,
			tasks: []map[string]any{{"id": "work", "role": "implementer", "merges": true}}},
		{name: "the plan also adds an implementer's task that needs the work and merges", fix: true,
			tasks: []map[string]any{{"id": "work", "role": "implementer", "merges": false},
				{"id": "next", "role": "implementer", "needs": []string{"work"}, "merges": true}}},
		{name: "the plan also adds a reviewer's task that attests the work and merges",
			tasks: []map[string]any{{"id": "work", "role": "implementer", "merges": false},
				{"id": "check", "role": "reviewer", "attests": []string{"work"}, "merges": true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, _ := heldConvertedMerger(t, nil)
			m.publish("no", "fail", "failure")
			m.requireHeldFailure(t)
			m.SetPlan(t, tc.tasks...)
			if !tc.fix {
				m.requireNoFix(t, "after the plan gave the work to its checker")
				m.publish("no", "fail", "failure")
				m.requireNoFix(t, "when the failed check settled again")
				return
			}
			m.requireOneFixStarted(t)
			fix := apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt
			m.publish("no", "fail", "failure")
			m.requireOneFixStarted(t)
			if again := apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt; again != fix {
				t.Fatalf("the second settlement replaced the fix %s with %s", fix, again)
			}
		})
	}
}

func (m boundMergerFixture) requireOneFixStarted(t *testing.T) {
	t.Helper()
	w := m.Workflow(t)
	fix := apitest.TaskSlotIn(t, w, "work").Attempt
	if returned := apitest.TaskAttemptIn(t, w, fix); fix == m.work || returned.Previous != m.work || returned.FixCheck != "startup" ||
		len(w.CIFailures) != 1 || w.CIFailures[0].Source != m.work || w.CIFailures[0].Fix != fix || w.CIFailures[0].Check != "startup" ||
		w.CIFailures[0].Head != apitest.TaskWorkflowHead {
		t.Fatalf("the failed check returned the merged work as %+v with CI failures %+v; want one fix of startup at %s from %s",
			returned, w.CIFailures, apitest.TaskWorkflowHead, m.work)
	}
}

func (m boundMergerFixture) closeAndOpenTask(t *testing.T) {
	t.Helper()
	m.openTask(t, m.closeTask(t, m.merger))
}

func (m boundMergerFixture) closeTask(t *testing.T, attempt string) workflowstore.TaskRelease {
	t.Helper()
	task := "/tasks/" + url.PathEscape(apitest.TaskAttemptIn(t, m.Workflow(t), attempt).TaskKey)
	return apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "the daemon closes the task of attempt "+attempt,
		m.Call(t, http.MethodPost, task+"/release/close", m.Daemon, report.TaskCloseInput{TeamRun: m.Team, Attempt: attempt}), http.StatusOK))
}

func (m boundMergerFixture) openTask(t *testing.T, closed workflowstore.TaskRelease) {
	t.Helper()
	bindings := map[string]string{m.work: m.workBinding, m.merger: m.binding}
	ended := []report.LaunchEnd{}
	for _, launch := range closed.Launches {
		ended = append(ended, report.LaunchEnd{Attempt: launch.Attempt, Number: launch.Number, BindingID: bindings[launch.Attempt]})
	}
	apitest.WantStatus(t, "the daemon opens the task "+closed.Task+" with the end proof of its launches", m.Call(t, http.MethodPost,
		"/tasks/"+url.PathEscape(closed.Task)+"/release/open", m.Daemon,
		report.TaskOpenInput{TeamRun: m.Team, ReleaseID: closed.ReleaseID, Ended: ended}), http.StatusOK)
}
