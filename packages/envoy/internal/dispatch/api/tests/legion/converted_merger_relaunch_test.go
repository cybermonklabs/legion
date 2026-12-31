//go:build testhooks

package legion_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestAConvertedMergerLaunchesAgainAtItsPullRequestsPresentHead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	issue := rig.Issue.Key
	const repo, pull, task = "acme/widgets", 73, "converted-merge"
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(issue), repo)
	apitest.WriteHead(t, rig.Database, repo, pull, apitest.HeadCommit, "open", issue)
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
	team, attempt := uuid.NewString(), uuid.NewString()
	importID, planID := uuid.NewString(), uuid.NewString()
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": task, "role": "merger", "merges": false, "repository": repo, "pull_request": pull},
		}},
		"attempts": []map[string]any{{"id": attempt, "task": task, "team_run": team, "current": true, "legacy_task": "default",
			"launches": []map[string]any{{"number": 1, "session": rig.Worker(t, "session-converted-merger").Token,
				"binding_id": uuid.NewString(), "agent_key": "legion-converted-merger",
				"placement": map[string]any{"workspace": "issue", "place_key": "legion/work", "repository": repo, "pull_request": pull}}}}},
	}), importID, planID, 1)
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
	confirmed := launch("launch 2 at the pull request's present head", pull, apitest.LifecycleNextHead, http.StatusOK)
	if p := confirmed.Placement; p == nil || p.Revision != apitest.LifecycleNextHead || p.PullRequest != pull || p.Repository != repo {
		t.Fatalf("the converted merger's launch 2 is placed at %+v, want %s#%d at %s", p, repo, pull, apitest.LifecycleNextHead)
	}
}

// TestTheMergeGateRefusesTheUnapprovedHeadAConvertedMergerLaunchesAgainAt imports a converted plan
// on o/r#73: an implementer whose pass at the commit approved binds the pull request, a reviewer of
// another agent and session whose pass at approved is the implementer's independent pass, and an
// open converted merger with launch 1 on the pull request. At approved the merge gate
// (GateReader.ResultsAt) passes, and the merge bot (mergebot.Ready, on a pull request whose GitHub
// facts all pass) takes the pull request: the control. The daemon ends the merger's launch 1 at a
// handoff, and the pull request's head moves to an ordinary commit on approved that no delivery
// reported and nobody approved. The merger's launch 2 is placed at that commit
// (mayTakeNewTaskPlace). The gate at that head answers task_delivery_head (it holds no approved
// report, and it is no merge of main alone), acceptance does not pass, and the bot leaves the pull
// request out. The new place lets the converted merger work at an unapproved head, and the merge
// gate still keeps that head from merging.
func TestTheMergeGateRefusesTheUnapprovedHeadAConvertedMergerLaunchesAgainAt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	issue := rig.Issue.Key
	const repo, pull = mergewindowtest.Repo, 73
	const producer, reviewer, merger = "converted-work", "converted-review", "converted-merge"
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
	read := func(stage, head string) (mergebot.IssueResults, mergebot.Readiness) {
		t.Helper()
		results, err := gate.ResultsAt(t.Context(), issue, head, repo, base, pull)
		if err != nil {
			t.Fatalf("%s: the gate's answer at %s: %v", stage, head, err)
		}
		readiness := convertedGateReadiness(issue, head, pull, results)
		t.Logf("%s: the gate at %s answers %+v; the merge bot reads %+v", stage, head, results, readiness)
		return results, readiness
	}

	team, work, review, attempt := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	importID, planID := uuid.NewString(), uuid.NewString()
	passed := func(id, task, session, agent string, output bool, inputs ...map[string]any) map[string]any {
		receipt := map[string]any{"id": uuid.NewString(), "issue": issue, "run": id, "launch": 1, "session": session,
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
	apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
		"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": producer, "role": "implementer", "merges": true},
			{"id": reviewer, "role": "reviewer", "merges": false, "needs": []string{producer}, "attests": []string{producer}},
			{"id": merger, "role": "merger", "merges": false, "repository": repo, "pull_request": pull},
		}},
		"attempts": []map[string]any{
			passed(work, producer, rig.Worker(t, "session-converted-implementer").Token, "legion-converted-implementer", true),
			passed(review, reviewer, rig.Worker(t, "session-converted-reviewer").Token, "legion-converted-reviewer", false,
				map[string]any{"attempt": work, "attests": true}),
			{"id": attempt, "task": merger, "team_run": team, "current": true, "legacy_task": "default",
				"launches": []map[string]any{{"number": 1, "session": rig.Worker(t, "session-converted-merger").Token,
					"binding_id": uuid.NewString(), "agent_key": "legion-converted-merger",
					"placement": map[string]any{"workspace": "issue", "place_key": "legion/work", "repository": repo, "pull_request": pull, "revision": approved}}}},
		},
	}), importID, planID, 1)
	if results, readiness := read("control, at the approved head", approved); !results.Read || !results.AcceptancePassed ||
		len(results.Failing) != 0 || !readiness.Ready {
		t.Fatalf("at the approved head %s the gate answers %+v and the bot reads %+v; want acceptance passed, no failure, and ready",
			approved, results, readiness)
	}

	apitest.WantStatus(t, "the daemon ends the converted merger's launch 1 at a handoff", rig.Call(t, http.MethodDelete,
		"/runs/"+attempt+"/launches/1", rig.Daemon, nil), http.StatusOK)
	ordinary := h.Origin.Commit(t, clone, approved, "A commit that no delivery reported and nobody approved",
		map[string]string{"unapproved.txt": "unapproved\n"})
	h.Push(pull, ordinary)
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
	worker := rig.Worker(t, "session-converted-merger-2")
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "the converted merger's launch 2 at the unapproved head",
		rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/2"+apitest.DurableReportBind, rig.Daemon, report.Binding{
			TeamRun: team, Session: worker.Token, AgentKey: worker.Token, BindingID: uuid.NewString(),
			Repository: repo, PullRequest: pull, Revision: ordinary, ReadinessRevision: rig.LaunchRevision(t, attempt),
		}), http.StatusOK))
	if p := confirmed.Placement; p == nil || p.Revision != ordinary || p.PullRequest != pull || p.Repository != repo {
		t.Fatalf("the converted merger's launch 2 is placed at %+v, want %s#%d at %s", p, repo, pull, ordinary)
	}

	results, readiness := read("at the head the converted merger's launch 2 took", ordinary)
	missing := results.MissingEvidence
	if !results.Read || results.AcceptancePassed || len(results.Failing) != 1 || results.Failing[0] != "task_delivery_head" ||
		len(missing) != 1 || missing[0].Kind != workflowstore.MissingDeliveryHead || missing[0].Expected != ordinary || missing[0].Found != approved {
		t.Fatalf("at the unapproved head %s the gate answers %+v; want task_delivery_head alone, expected %s, found the approved %s",
			ordinary, results, ordinary, approved)
	}
	if readiness.Ready || readiness.Reason != mergebot.LeftOutIssueAcceptanceNotPassed {
		t.Fatalf("at the unapproved head %s the bot reads %+v; want it left out for %s", ordinary, readiness, mergebot.LeftOutIssueAcceptanceNotPassed)
	}
}

// convertedGateReadiness is the merge bot's readiness (mergebot.Ready) of pull request number at
// head from the gate's results, where every GitHub fact of the pull request passes: an approval
// at head, the required checks passed there, mergeable, a known rank and a free admission. Only
// the issue's results can leave it out.
func convertedGateReadiness(issue, head string, number int, results mergebot.IssueResults) mergebot.Readiness {
	priority := 1
	project := core.LegionProjectOfForTest(issue)
	own := deliveryrank.Base{Issue: issue, Project: project, Board: "a"}
	pr := mergewindow.PullRequest{Number: number, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "legion/" + issue + "-converted",
		BaseRef: "main", Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: head}}, PassedChecks: []string{mergebot.CIOKCheck},
		SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names"}, Mergeable: mergewindow.MergeableYes,
		Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: issue, Project: project, Priority: &priority, BoardRank: "a",
			Ranked: deliveryrank.Ranked{Own: own, Effective: own}}}
	return mergebot.Ready(pr, mergewindow.Admission{Number: number, Head: head, Kind: mergewindow.Free}, results, nil, nil, "main",
		mergewindow.ApprovalCheck{})
}
