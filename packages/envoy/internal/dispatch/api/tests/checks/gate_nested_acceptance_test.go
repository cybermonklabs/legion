//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// TestAChildJoinMergesOnlyAfterTheChildArchitectAcceptsIt builds a parent issue whose task f is
// bound to an existing child issue, with h needing f and g independent. Each issue has its own
// architect. The child's architect joins f1 and f2 in f3 on the child's own pull request and
// requires its own acceptance of that join in the child's plan. The parent's architect cannot
// launch the child's acceptance. Until the child's architect accepts, the merge gate finds no
// acceptance and no other missing evidence, and the merge bot leaves the pull request out for that
// reason alone. After it, Dispatch holds the acceptance with the child's pull request, its head and
// the child's architect as its author, the bot reads the pull request ready, the parent runs no
// acceptance of its own, and h still waits for the child's verified close.
func TestAChildJoinMergesOnlyAfterTheChildArchitectAcceptsIt(t *testing.T) {
	child := testserver.NewTaskWorkflowRig(t)
	tour := child.RouteTour
	parentIssue := tour.Issue(t)
	parent := testserver.TaskWorkflowRig{RouteTour: tour, Issue: parentIssue,
		Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(parentIssue.Key), nil).As}
	apitest.WantStatus(t, "attach the existing child to the parent", child.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
		map[string]string{"parent": parentIssue.Key}), http.StatusOK)
	delegate := apitest.GraphTask("f")
	delegate["child_issue"] = child.Issue.Key
	parent.SetPlan(t, delegate, apitest.GraphTask("h", "f"), apitest.GraphTask("g"))

	parentArchitect := parent.Worker(t, "session-parent-architect")
	apitest.WantStatus(t, "the parent's daemon names the parent's architect", parent.Call(t, http.MethodPut, "/role-holder-session-set", parent.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: parentArchitect.Token}}}), http.StatusOK)
	childArchitect := child.Worker(t, "session-child-architect")
	apitest.WantStatus(t, "the child's daemon names the child's own architect", child.Call(t, http.MethodPut, "/role-holder-session-set", child.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: childArchitect.Token}}}), http.StatusOK)

	const repo, pull = mergewindowtest.Repo, 70
	child.ServeTaskPullIdentity(repo, pull)
	testserver.SetDefaultRepository(t, child.Handler, core.LegionProjectOfForTest(child.Issue.Key), repo)
	h := mergewindowtest.NewHarness(t, child.Database)
	work := h.Origin.Clone(t)
	base := h.Origin.SHA("main")
	f1 := h.Origin.Commit(t, work, base, "Contribute f1", map[string]string{"f1.txt": "f1\n"})
	f2 := h.Origin.Commit(t, work, base, "Contribute f2", map[string]string{"f2.txt": "f2\n"})
	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", f1)
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "-m", "Join f1 and f2", f2)
	head := h.Origin.Git(t, work, "rev-parse", "HEAD")
	h.Origin.Git(t, work, "push", "--quiet", "origin", head+":refs/heads/child-join")
	h.Open(pull, child.Issue.Key, head, "child-join", "main")
	apitest.VerifyFixturePullRepository(t, child.Database, repo, pull)
	transport := &apitest.JoinedContentGitTransport{Dir: work, Env: h.Origin.Environment(), Compared: make(map[[2]string]int)}
	deps := (*api.ServerDepsForTest(child.Served))
	deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	owner, repository, _ := strings.Cut(repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, repository)
	if err != nil {
		t.Fatal(err)
	}
	transport.ContentsToken = token

	child.SetPlan(t, map[string]any{"id": "f1", "role": "implementer"}, map[string]any{"id": "f2", "role": "implementer"},
		map[string]any{"id": "f3", "role": "joiner", "needs": []string{"f1", "f2"}, "merges": true},
		map[string]any{"id": "inputs-review", "role": "reviewer", "needs": []string{"f3"}, "attests": []string{"f1", "f2"}},
		map[string]any{"id": "f3-review", "role": "reviewer", "needs": []string{"f3"}, "attests": []string{"f3"}},
		map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"f3-review"}})
	team := uuid.NewString()
	launch := func(attempt, session, commit string, number int) (*httptest.ResponseRecorder, string) {
		t.Helper()
		binding := uuid.NewString()
		return child.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, child.Daemon, map[string]any{
			"team_run": team, "session": session, "agent_key": session, "binding_id": binding,
			"repository": repo, "revision": commit, "pull_request": number, "readiness_revision": child.LaunchRevision(t, attempt),
		}), binding
	}
	run := func(task, session, commit, verdict string, number int, body string) {
		t.Helper()
		attempt := child.Take(t, task, team)
		worker := child.Worker(t, session)
		confirmed, binding := launch(attempt, session, commit, number)
		apitest.WantStatus(t, "confirm "+task, confirmed, http.StatusOK)
		apitest.WantStatus(t, "report "+task, child.Submit(t, attempt, binding, worker,
			report.Facts{Summary: "Finished " + task, Commit: commit, Verdict: verdict, Body: body}), http.StatusOK)
	}
	run("f1", "session-f1", f1, "", 0, "{}")
	run("f2", "session-f2", f2, "", 0, "{}")
	run("f3", "session-f3", head, "pass", pull, "")
	run("inputs-review", "session-inputs-review", head, "pass", 0, "{}")
	run("f3-review", "session-f3-review", head, "pass", pull, "{}")

	gate := delivery.NewGateReader(deps, h.Evaluator.Worker)
	requireHeld := func(stage string) {
		t.Helper()
		held, err := gate.ResultsAt(t.Context(), child.Issue.Key, head, repo, base, pull)
		if err != nil || !held.Read || !held.AcceptanceRequired || held.AcceptancePassed {
			t.Fatalf("%s: the child's merge gate = %+v, err=%v; want a read gate that requires the child's acceptance and finds none", stage, held, err)
		}
		if items := evidenceFailingView(t, held, head); len(items) != 0 || len(held.Failing) != 0 {
			t.Fatalf("%s: the gate also lacks %+v (failing %v); want the acceptance to be the only missing evidence", stage, items, held.Failing)
		}
		if readiness := botReadiness(child.Issue.Key, head, pull, held); readiness.Ready || readiness.Reason != mergebot.LeftOutIssueAcceptanceNotPassed {
			t.Fatalf("%s: the bot reads the child's pull request as %+v; want it left out for %s", stage, readiness, mergebot.LeftOutIssueAcceptanceNotPassed)
		}
	}
	requireHeld("with every review and no acceptance")

	accept := child.Take(t, "accept", team)
	refused, _ := launch(accept, parentArchitect.Token, head, pull)
	type refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if got := apitest.DecodeBody[refusal](t, refused); refused.Code != http.StatusForbidden ||
		got != (refusal{Code: "RUN_REPORT_FORBIDDEN", Error: "this task belongs to the issue's assigned architect"}) {
		t.Fatalf("the parent's architect launching the child's acceptance answered HTTP %d %+v; want 403 RUN_REPORT_FORBIDDEN naming the issue's assigned architect",
			refused.Code, got)
	}
	if attempt := apitest.TaskAttemptIn(t, childWorkflow(t, child), accept); attempt.Report != nil || attempt.PassStands || attempt.LatestLaunch() != nil {
		t.Fatalf("the refused launch changed the child's acceptance attempt: %+v", attempt)
	}
	requireHeld("after the parent's architect was refused the child's acceptance")

	confirmed, binding := launch(accept, childArchitect.Token, head, pull)
	apitest.WantStatus(t, "the child's architect launches its own acceptance on the child's pull request", confirmed, http.StatusOK)
	apitest.WantStatus(t, "the child's architect reports its acceptance of the child's pull request", child.Submit(t, accept, binding, childArchitect,
		report.Facts{Summary: "Accepted the joined work", Verdict: "pass", Commit: head}), http.StatusOK)
	accepted := apitest.TaskAttemptIn(t, childWorkflow(t, child), accept)
	authored := accepted.LatestLaunch()
	if !accepted.PassStands || accepted.Report == nil || accepted.Report.Commit != head || authored == nil ||
		authored.Session != childArchitect.Token || authored.Placement == nil || authored.Placement.PullRequest != pull ||
		!strings.EqualFold(authored.Placement.Repository, repo) || authored.Placement.Revision != head {
		t.Fatalf("Dispatch holds the child's acceptance as %+v launched as %+v; want a standing pass at %s on %s#%d by %s",
			accepted, authored, head, repo, pull, childArchitect.Token)
	}
	after, err := gate.ResultsAt(t.Context(), child.Issue.Key, head, repo, base, pull)
	if err != nil || !after.Read || !after.AcceptanceRequired || !after.AcceptancePassed || len(after.Failing) != 0 {
		t.Fatalf("after the child's acceptance the gate = %+v, err=%v; want the acceptance passed and nothing failing", after, err)
	}
	if readiness := botReadiness(child.Issue.Key, head, pull, after); !readiness.Ready {
		t.Fatalf("after the child's acceptance the bot reads the child's pull request as %+v; want it ready to merge", readiness)
	}

	for _, issue := range []testserver.TaskWorkflowRig{parent, child} {
		for _, attempt := range childWorkflow(t, issue).Attempts {
			if attempt.Definition.Role == workflowstore.RoleAcceptance && issue.Issue.Key == parentIssue.Key {
				t.Fatalf("the parent ran an acceptance of its own: %+v", attempt)
			}
			for _, made := range attempt.Launches {
				if made.Session == parentArchitect.Token {
					t.Fatalf("%s holds a launch by the parent's architect: %+v", issue.Issue.Key, attempt)
				}
			}
		}
	}
	waiting := testserver.ReadDependencyWorkflow(t, parent)
	ready := make(map[string]bool, len(waiting.Tasks))
	for _, slot := range waiting.Tasks {
		ready[slot.ID] = slot.Ready
		if slot.ID == "h" && len(slot.DependencyInputs) != 0 {
			t.Fatalf("h received inputs before the child's verified close: %+v", slot)
		}
	}
	if ready["f"] || ready["h"] || !ready["g"] {
		t.Fatalf("parent readiness after the child's acceptance = %v; want g ready and f and h waiting for the child's verified close", ready)
	}
}

func childWorkflow(t *testing.T, rig testserver.TaskWorkflowRig) workflowstore.TaskWorkflow {
	t.Helper()
	return apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read "+rig.Issue.Key+"'s workflow",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
}
