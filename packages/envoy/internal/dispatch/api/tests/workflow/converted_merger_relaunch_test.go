//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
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
	pulldelivery "github.com/sjawhar/envoy/internal/dispatch/delivery"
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
			launches := pullLaunches{rig: rig, repo: repo, pull: pull}
			branch := "legion/" + issue + ".default"
			launches.seeConverted(t, apitest.HeadCommit, branch)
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
				reviewTask, reviewAttempt := convertedRelaunchReview(t, launches, team, producer, work)
				tasks, attempts = append(tasks, reviewTask), append(attempts, reviewAttempt)
			}
			tasks = append(tasks, map[string]any{"id": task, "role": "merger", "merges": false, "repository": repo, "pull_request": pull})
			worktree := report.Placement{Workspace: "worktree", PlaceKey: branch, Repository: repo,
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

			launches.seeConverted(t, apitest.LifecycleNextHead, branch)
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
// a checkout_mismatch. The next attempt answers as the imported attempt does: a converted merger
// keeps its rules across a release and a plan version.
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
			p := pullLaunches{rig: rig, repo: repo, pull: pull}
			branch := "legion/" + issue
			p.seeConverted(t, apitest.HeadCommit, branch)
			team, work, attempt, binding := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			session := rig.Worker(t, "session-next-attempt-work").Token
			place := func(head string) report.Placement {
				return report.Placement{Workspace: "issue", PlaceKey: issue, Repository: repo, PullRequest: pull, Revision: head}
			}
			importID, planID := uuid.NewString(), uuid.NewString()
			reviewTask, reviewAttempt := convertedRelaunchReview(t, p, team, "work", work)
			tasks := []map[string]any{
				{"id": "work", "role": "implementer", "merges": true},
				reviewTask,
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
					reviewAttempt,
					{"id": attempt, "task": task, "team_run": team, "current": true, "legacy_task": "default",
						"launches": []map[string]any{{"number": 1, "session": rig.Worker(t, "session-next-attempt-merger").Token,
							"binding_id": binding, "agent_key": "legion-next-attempt-merger", "placement": place(apitest.HeadCommit)}}}}}), importID, planID, 1)
			launch := func(number, head string, prepared bool) int {
				t.Helper()
				session := ""
				if !prepared {
					session = rig.Worker(t, "session-next-attempt-merger-"+number+"-"+head[:6]).Token
				}
				launched, bound := p.launch(t, attempt, team, number, session, head)
				binding = bound
				return launched.Code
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
			last := "2"
			if tc.end != "" && !tc.again {
				p.end(t, attempt, "1", binding, "")
				if code := launch("2", apitest.HeadCommit, true); code != http.StatusOK {
					t.Fatalf("a launch 2 with no session at %s answers %d, want %d", apitest.HeadCommit, code, http.StatusOK)
				}
				p.end(t, attempt, "2", binding, tc.end)
				last = "3"
			} else {
				p.end(t, attempt, "1", binding, tc.end)
			}
			p.seeConverted(t, tc.next, branch)
			if code := launch(last, tc.next, false); code != tc.want {
				t.Fatalf("launch %s at %.8s answers %d, want %d as the imported attempt answers", last, tc.next, code, tc.want)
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
			h.Open(pull, issue, approved, "legion/"+issue+".default", "main")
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
			p := newPullLaunches(t)
			p.rig.SetPlan(t, map[string]any{"id": id, "role": tc.role, "merges": false, "repository": p.repo, "pull_request": p.pull,
				"workspace": tc.workspace})
			team := uuid.NewString()
			attempt := p.rig.Take(t, id, team)
			session, result := "", report.CheckoutMismatch
			if tc.end == "handoff" {
				session, result = p.rig.Worker(t, "session-planned-"+tc.role+"-1").Token, ""
			}
			p.endFirstLaunchAndMoveHead(t, attempt, team, session, result)
			second, _ := p.launch(t, attempt, team, "2", p.rig.Worker(t, "session-planned-"+tc.role+"-2").Token, apitest.LifecycleNextHead)
			p.wantPlacedAtMovedHead(t, second, tc.want, tc.workspace)
		})
	}
}

// TestAPlansMergerWhoseIDAnImportedReviewerHadKeepsTheRulesOfAnOrdinaryTask imports a plan whose
// reviewer of acme/widgets#73 has an attempt, so only its role tells that attempt from a converted
// merger's. A later plan removes the reviewer, and the next names its id again as a merger of
// acme/widgets#73, so the merger's attempt follows the imported reviewer's attempt. Launch 1 at
// HeadCommit ends with checkout_mismatch, the head moves, and launch 2 at the present head takes a
// new place there, as for a merger of a plan that was not imported: only an attempt that follows an
// imported merger's attempt keeps the converted merger's rules (TaskWorkflow.ConvertedMerger).
func TestAPlansMergerWhoseIDAnImportedReviewerHadKeepsTheRulesOfAnOrdinaryTask(t *testing.T) {
	t.Parallel()
	p := newPullLaunches(t)
	rig, repo, pull := p.rig, p.repo, p.pull
	const task = "review-widgets"
	team, reviewed := uuid.NewString(), uuid.NewString()
	work := map[string]any{"id": "work", "role": "implementer", "merges": false}
	importID, planID := uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{work,
			{"id": task, "role": "reviewer", "merges": false, "attests": []string{"work"}, "repository": repo, "pull_request": pull}}},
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
	p.endFirstLaunchAndMoveHead(t, attempt, team, "", report.CheckoutMismatch)
	second, _ := p.launch(t, attempt, team, "2", rig.Worker(t, "session-merger-named-as-an-imported-reviewer").Token, apitest.LifecycleNextHead)
	p.wantPlacedAtMovedHead(t, second, http.StatusOK, "")
}

// TestAMergerAttemptThatAnImportContinuationHoldsIsAConvertedMerger imports a converted plan whose
// merger of acme/widgets#73 has no attempt. The older daemon's merge step then continues as the
// merger's attempt (PUT /workflow/import/continuation), with launch 1 in the issue's workspace at
// HeadCommit. The daemon ends launch 1 at a handoff; launch 2 at HeadCommit is placed and ends with
// checkout_mismatch, and the pull request's head moves to LifecycleNextHead. When no producer
// reported that head, launch 3 there is refused: the continuation holds the attempt, so it keeps a
// converted merger's rules (TaskWorkflow.ConvertedMerger), where a merger that a plan names takes a
// new place (TestAPlansMergerTakesANewPlaceAfterACheckoutMismatch). When the import also holds an
// implementer whose pass at LifecycleNextHead binds the pull request (the control), launch 3 there
// is placed at launch 1's place, with its workspace and its place key: the refusal is for the head
// that no producer approved, not for the launch's binding or place. A new place would have the
// workspace issue too, but not launch 1's place key.
func TestAMergerAttemptThatAnImportContinuationHoldsIsAConvertedMerger(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		producer bool
		want     int
	}{
		{"no producer reported the moved head", false, http.StatusConflict},
		{"the producer reported the moved head", true, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newPullLaunches(t)
			rig, repo, pull, issue := p.rig, p.repo, p.pull, p.rig.Issue.Key
			importID, planID, team := uuid.NewString(), uuid.NewString(), uuid.NewString()
			place := report.Placement{Workspace: "issue", PlaceKey: "legion/" + issue, Repository: repo, PullRequest: pull, Revision: apitest.HeadCommit}
			p.seeConverted(t, apitest.HeadCommit, place.PlaceKey)
			tasks := []map[string]any{{"id": "default", "role": "merger", "merges": false, "repository": repo, "pull_request": pull}}
			attempts := []map[string]any{}
			if tc.producer {
				work, session := uuid.NewString(), rig.Worker(t, "session-continued-work").Token
				reported := place
				reported.Revision = apitest.LifecycleNextHead
				tasks = append([]map[string]any{{"id": "work", "role": "implementer", "merges": true}}, tasks...)
				attempts = append(attempts, map[string]any{"id": work, "task": "work", "team_run": team, "current": true, "legacy_task": "default", "decision": "pass",
					"launches": []map[string]any{{"number": 1, "session": session, "retired": true, "binding_id": uuid.NewString(),
						"agent_key": "legion-continued-work", "placement": reported}},
					"report": map[string]any{"id": uuid.NewString(), "issue": issue, "run": work, "launch": 1, "session": session, "status": report.Applied,
						"summary": "Converted the work", "verdict": "pass", "commit": apitest.LifecycleNextHead,
						"pull_request": map[string]any{"repository": repo, "number": pull}}})
				reviewTask, reviewAttempt := convertedRelaunchReview(t, p, team, "work", work)
				tasks, attempts = append(tasks, reviewTask), append(attempts, reviewAttempt)
			}
			apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
				"import_id": importID, "team_run": team, "attempts": attempts,
				"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": tasks},
			}), importID, planID, 1)
			run := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte(issue+"/1/default/step/2/1"))
			step := apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue))), map[string]any{
				"role": "merger", "type": "", "agent": "legion-leg-leg-1-merger"})
			rig.WriteStep(t, rig.Issue, run.String(), step)
			apitest.WantStatus(t, "record the older daemon's checkout", rig.Send(t,
				rig.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set"}),
				testserver.StepWriteOf(rig.Issue, run.String(), map[string]any{"start_commit": apitest.HeadCommit}), ""), http.StatusOK)
			attempt := run.String()
			apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import/continuation", rig.Daemon, map[string]any{
				"import_id": importID, "plan_id": planID, "generation": 1, "start": 1,
				"attempt": map[string]any{"id": attempt, "task": "default", "team_run": team, "current": true,
					"role": "merger", "legacy_task": "default", "legacy_place": 2, "started_at": apitest.StepStart,
					"launches": []map[string]any{{"number": 1, "binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(),
						"agent_key": step["agent"], "session": rig.Worker(t, "session-continued-merger").Token, "placement": place}}},
			}), importID, planID, 1)
			apitest.WantStatus(t, "the daemon ends the continued launch 1 at a handoff",
				rig.Call(t, http.MethodDelete, "/runs/"+attempt+"/launches/1", rig.Daemon, nil), http.StatusOK)
			second, binding := p.launch(t, attempt, team, "2", "", apitest.HeadCommit)
			apitest.WantStatus(t, "launch 2 at launch 1's head", second, http.StatusOK)
			p.end(t, attempt, "2", binding, report.CheckoutMismatch)
			p.seeConverted(t, apitest.LifecycleNextHead, place.PlaceKey)
			third, _ := p.launch(t, attempt, team, "3", rig.Worker(t, "session-continued-merger-3").Token, apitest.LifecycleNextHead)
			if placed := p.wantPlacedAtMovedHead(t, third, tc.want, "issue"); placed != nil && placed.PlaceKey != place.PlaceKey {
				t.Fatalf("launch 3 is placed at %+v, want launch 1's place key %q, as a converted merger keeps its place", placed, place.PlaceKey)
			}
		})
	}
}

// TestAnImportThatHoldsNoAttemptsAnswersAsNoImport imports a plan with "attempts": null, as the
// import route allows, and drives its merger on acme/widgets#73 in a worktree, as
// TestAPlansMergerTakesANewPlaceAfterACheckoutMismatch drives a plan that was not imported:
// launch 1 ends with checkout_mismatch, the head moves, and launch 2 at the present head takes a new
// place there. The daemon then reports launch 2's work on acme/widgets#77, a side review that no
// import holds. For the same plan set without an import, Dispatch accepts the report and keeps
// launch 2's receipt, accepted with the decision pass (the control). After the import, the report
// answers with the same status and refusal code, and the attempt's receipts end in the same states
// with the same decisions: an import that holds no attempts makes no attempt imported, and no read
// of the import's attempts fails on its null.
func TestAnImportThatHoldsNoAttemptsAnswersAsNoImport(t *testing.T) {
	t.Parallel()
	drive := func(t *testing.T, imported bool) (status int, code, receipts string) {
		t.Helper()
		p := newPullLaunches(t)
		rig, repo, pull := p.rig, p.repo, p.pull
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
		p.endFirstLaunchAndMoveHead(t, attempt, team, "", report.CheckoutMismatch)
		worker := rig.Worker(t, "session-merger-of-an-import-without-attempts")
		second, binding := p.launch(t, attempt, team, "2", worker.Token, apitest.LifecycleNextHead)
		p.wantPlacedAtMovedHead(t, second, http.StatusOK, "worktree")
		rig.Snapshot(t)
		side := rig.Serve(rig.ReportRequest(t, attempt, rig.Daemon, report.Submission{Launch: 2, BindingID: binding, Session: worker.Token,
			Facts: report.Facts{Summary: "Reviewed the assigned pull.", Verdict: "pass", Commit: apitest.LifecycleNextHead,
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: 77}}}, uuid.NewString()))
		code, _ = testserver.RefusalOf(t, side)
		if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(launch || ' ' || state || ' ' || coalesce(task_decision, ''), ', ' order by seq), '')
			from workflow_run_reports where issue_key = $1 and run_id = $2::uuid`, rig.Issue.Key, attempt).Scan(&receipts); err != nil {
			t.Fatal(err)
		}
		return side.Code, code, receipts
	}
	const accepted = "2 accepted pass"
	wantStatus, wantCode, wantReceipts := drive(t, false)
	if wantStatus/100 != 2 || wantCode != "" || wantReceipts != accepted {
		t.Fatalf("with no import, the daemon's report of launch 2 on #77 answers %d %q and leaves receipts %q; want the report accepted with launch 2's receipt %q, or the comparison measures nothing",
			wantStatus, wantCode, wantReceipts, accepted)
	}
	status, code, receipts := drive(t, true)
	if status != wantStatus || code != wantCode || receipts != wantReceipts {
		t.Fatalf("after an import that holds no attempts, the daemon's report of launch 2 on #77 answers %d %q and leaves receipts %q; want %d %q and %q, as with no import",
			status, code, receipts, wantStatus, wantCode, wantReceipts)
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
			p := pullLaunches{rig: rig, repo: repo, pull: pull}
			branch := "legion/" + issue
			p.seeConverted(t, tc.launch1, branch)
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
				if tc.launch1 != apitest.LifecycleNextHead {
					reviewTask, reviewAttempt := convertedRelaunchReview(t, p, team, "converted-work", work)
					tasks, attempts = append(tasks, reviewTask), append(attempts, reviewAttempt)
				}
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
			p.seeConverted(t, apitest.LifecycleNextHead, branch)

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

func importConvertedPlan(t *testing.T, rig testserver.TaskWorkflowRig, team string, tasks, attempts []map[string]any) {
	t.Helper()
	importID, planID := uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID, "team_run": team,
		"plan":     map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": tasks},
		"attempts": attempts,
	}), importID, planID, 1)
}

func convertedRelaunchReview(t *testing.T, pull pullLaunches, team, producer, work string) (map[string]any, map[string]any) {
	t.Helper()
	const task = "independent-review"
	rig := pull.rig
	issue := rig.Issue.Key
	attempt, session := uuid.NewString(), rig.Worker(t, "session-independent-review").Token
	return map[string]any{"id": task, "role": "reviewer", "merges": false, "needs": []string{producer}, "attests": []string{producer}},
		map[string]any{
			"id": attempt, "task": task, "team_run": team, "current": true, "legacy_task": "default", "decision": "pass",
			"inputs": []map[string]any{{"attempt": work, "attests": true}},
			"launches": []map[string]any{{"number": 1, "session": session, "retired": true, "binding_id": uuid.NewString(),
				"agent_key": "legion-independent-review", "placement": report.Placement{
					Workspace: "issue", PlaceKey: issue, Repository: pull.repo, PullRequest: pull.pull, Revision: apitest.LifecycleNextHead}}},
			"report": map[string]any{"id": uuid.NewString(), "issue": issue, "run": attempt, "launch": 1, "session": session,
				"status": report.Applied, "summary": "Independently approved the moved head", "verdict": "pass", "commit": apitest.LifecycleNextHead},
		}
}

func (p pullLaunches) seeConverted(t *testing.T, head, branch string) {
	t.Helper()
	issue, now := p.rig.Issue.Key, time.Now().UTC()
	if err := pulldelivery.UpsertPullRequestHead(t.Context(), p.rig.Database.Pool, api.ServerDepsForTest(p.rig.Served).Events,
		apitest.WithTestPullIDs(pulldelivery.PullRequestHead{
			Repo: p.repo, Number: p.pull, HeadSHA: head, HeadRef: branch, BaseRef: "main",
			State: "open", IssueKey: &issue, AttributionSource: "branch", AttributionComplete: true,
			EventAt: &now, CheckedAt: &now, VerifiedHeadRepository: p.repo,
		})); err != nil {
		t.Fatal(err)
	}
	apitest.VerifyFixturePullRepository(t, p.rig.Database, p.repo, p.pull)
}

type pullLaunches struct {
	rig  testserver.TaskWorkflowRig
	repo string
	pull int
}

func newPullLaunches(t *testing.T) pullLaunches {
	t.Helper()
	p := pullLaunches{rig: testserver.NewTaskWorkflowRig(t), repo: "acme/widgets", pull: 73}
	p.rig.ServeTaskPullIdentity(p.repo, p.pull)
	testserver.SetDefaultRepository(t, p.rig.Handler, core.LegionProjectOfForTest(p.rig.Issue.Key), p.repo)
	p.see(t, apitest.HeadCommit)
	return p
}

func (p pullLaunches) see(t *testing.T, head string) {
	t.Helper()
	apitest.WriteHead(t, p.rig.Database, p.repo, p.pull, head, "open", p.rig.Issue.Key)
	apitest.VerifyFixturePullRepository(t, p.rig.Database, p.repo, p.pull)
}

func (p pullLaunches) launch(t *testing.T, attempt, team, number, session, head string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	binding := uuid.NewString()
	return p.rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/"+number+apitest.DurableReportBind, p.rig.Daemon, report.Binding{
		TeamRun: team, Session: session, BindingID: binding, Repository: p.repo, PullRequest: p.pull,
		Revision: head, ReadinessRevision: p.rig.LaunchRevision(t, attempt),
	}), binding
}

func (p pullLaunches) end(t *testing.T, attempt, number, binding, result string) {
	t.Helper()
	path := "/runs/" + attempt + "/launches/" + number
	if result != "" {
		path += "?result=" + result
	}
	end := p.rig.RequestFor(t, http.MethodDelete, path, p.rig.Daemon, nil)
	end.Header.Set("X-Dispatch-Task-Binding", binding)
	apitest.WantStatus(t, "the daemon ends launch "+number+" with result "+result, p.rig.Serve(end), http.StatusOK)
}

func (p pullLaunches) endFirstLaunchAndMoveHead(t *testing.T, attempt, team, session, result string) {
	t.Helper()
	first, binding := p.launch(t, attempt, team, "1", session, apitest.HeadCommit)
	apitest.WantStatus(t, "launch 1 at the pull request's head", first, http.StatusOK)
	p.end(t, attempt, "1", binding, result)
	p.see(t, apitest.LifecycleNextHead)
}

func (p pullLaunches) wantPlacedAtMovedHead(t *testing.T, launched *httptest.ResponseRecorder, want int, workspace string) *report.Placement {
	t.Helper()
	response := apitest.WantStatus(t, "the launch at the pull request's present head", launched, want)
	if want != http.StatusOK {
		return nil
	}
	placed := apitest.DecodeBody[report.Confirmation](t, response).Placement
	if placed == nil || placed.Revision != apitest.LifecycleNextHead ||
		placed.PullRequest != p.pull || placed.Repository != p.repo || workspace != "" && placed.Workspace != workspace {
		t.Fatalf("the launch at the present head is placed at %+v, want a place %q on %s#%d at %s", placed, workspace, p.repo, p.pull, apitest.LifecycleNextHead)
	}
	return placed
}
