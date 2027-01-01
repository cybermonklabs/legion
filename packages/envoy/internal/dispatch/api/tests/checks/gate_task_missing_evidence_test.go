//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	apiMoveDelivery "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// evidenceFailingView reports a gate answer whose task words are not the Failing view of its
// typed list, and returns the answer's typed items.
func evidenceFailingView(t *testing.T, got mergebot.IssueResults, head string) []workflowstore.MissingEvidence {
	t.Helper()
	if got.EvidenceHead != head {
		t.Errorf("the gate names the decision's head %q; want %s", got.EvidenceHead, head)
	}
	if view := workflowstore.FailingNames(got.MissingEvidence); !slices.Equal(got.Failing, view) {
		t.Errorf("the gate's Failing %v is not the view %v of its typed list %+v", got.Failing, view, got.MissingEvidence)
	}
	return got.MissingEvidence
}

// TestMergeEvidenceNamesEachMissingItemWithItsRevisions reads the merge gate's typed list for one
// joined delivery and its one review. Each item names its task and the revision the evidence must
// be for and the revision it was for, and the task words of Failing are the list's Failing view.
func TestMergeEvidenceNamesEachMissingItemWithItsRevisions(t *testing.T) {
	for _, tc := range []string{"missing_pass", "stale_standing_pass", "wrong_delivery_head", "failed_check", "unknown_binding"} {
		t.Run(tc, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
			h := mergewindowtest.NewHarness(t, f.Database)
			const repo, pull = mergewindowtest.Repo, 70
			f.ServeTaskPullIdentity(repo, pull)
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
			work := h.Origin.Clone(t)
			earlier := h.Origin.Commit(t, work, h.Origin.SHA("main"), "First revision of the joined work", map[string]string{"evidence.txt": "first\n"})
			current := h.Origin.Commit(t, work, earlier, "Second revision of the joined work", map[string]string{"evidence.txt": "second\n"})
			h.Origin.Push(t, work, current)
			firstHead := current
			if tc == "wrong_delivery_head" {
				firstHead = earlier
			}
			h.Open(pull, f.Issue.Key, firstHead, "joined", "main")
			apitest.VerifyFixturePullRepository(t, f.Database, repo, pull)
			// finish binds task at commit and reports. A number of 0 binds the task to the repository
			// alone. Dispatch binds a launch to the pull request only at the pull request's head and,
			// for a check, only at the reported commit of the work it checks on that pull request.
			finish := func(task, session, commit, verdict, body string, number int) {
				t.Helper()
				attempt := f.Take(t, task, f.Team)
				worker := f.Worker(t, session)
				binding := uuid.NewString()
				apitest.WantStatus(t, "bind "+task+" at its revision", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
					"team_run": f.Team, "session": session, "agent_key": session, "binding_id": binding,
					"repository": repo, "pull_request": number, "revision": commit, "readiness_revision": f.LaunchRevision(t, attempt),
				}), http.StatusOK)
				f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Completed " + task, Verdict: verdict, Commit: commit, Body: body})
			}
			switch tc {
			case "missing_pass":
				finish("join", "session-joiner", current, "pass", "", pull)
			case "stale_standing_pass":
				finish("join", "session-joiner", current, "pass", "", pull)
				// The review passed the earlier revision. The plan gives the review no pull request,
				// so it binds to the repository alone, as the daemon binds such a check: on the pull
				// request it could bind only at the head, current.
				finish("review", "session-reviewer", earlier, "pass", "{}", 0)
			case "wrong_delivery_head":
				finish("join", "session-joiner", earlier, "pass", "", pull)
				h.Push(pull, current)
				apitest.VerifyFixturePullRepository(t, f.Database, repo, pull)
			case "failed_check":
				finish("join", "session-joiner", current, "pass", "", pull)
				finish("review", "session-reviewer", current, "fail", "{}", pull)
			}
			snapshot := f.Workflow(t)
			join, review := apitest.TaskSlotIn(t, snapshot, "join").Key, apitest.TaskSlotIn(t, snapshot, "review").Key
			deps := (*api.ServerDepsForTest(f.Served))
			deps.GitHub = h.GitHubClient()
			gate := apiMoveDelivery.NewGateReader(deps, h.Evaluator.Worker)
			got, err := gate.ResultsAt(t.Context(), f.Issue.Key, current, repo, h.Origin.SHA("main"), pull)
			if err != nil {
				t.Fatalf("the gate's answer at %s: %v", current, err)
			}
			items := evidenceFailingView(t, got, current)
			var want []workflowstore.MissingEvidence
			switch tc {
			case "missing_pass":
				want = []workflowstore.MissingEvidence{
					{Kind: workflowstore.MissingTaskCheck, Task: review, Slug: "review", Expected: current},
					{Kind: workflowstore.MissingIndependentPass, Task: join, Input: join, Slug: "join", Expected: current},
				}
			case "stale_standing_pass":
				want = []workflowstore.MissingEvidence{
					{Kind: workflowstore.MissingTaskCheck, Task: review, Slug: "review", Expected: current, Found: earlier},
					{Kind: workflowstore.MissingIndependentPass, Task: join, Input: join, Slug: "join", Expected: current, Found: earlier},
				}
			case "wrong_delivery_head":
				want = []workflowstore.MissingEvidence{{Kind: workflowstore.MissingDeliveryHead, Task: join, Expected: current, Found: earlier}}
			case "unknown_binding":
				want = []workflowstore.MissingEvidence{{Kind: workflowstore.MissingPullRequestBinding}}
			case "failed_check":
				if len(items) == 0 {
					t.Fatalf("a failed check left the typed list empty: %+v", got)
				}
				for _, item := range apitest.EvidenceOfKind(items, workflowstore.MissingIndependentPass) {
					if item.Found != "" {
						t.Errorf("the failed check counts as a found independent pass: %+v", item)
					}
				}
				if r := botReadiness(f.Issue.Key, current, pull, got); r.Ready {
					t.Errorf("the bot takes the head whose only check failed: %+v", got)
				}
				return
			}
			if !slices.Equal(items, want) {
				t.Fatalf("the gate's typed list at %s is %+v; want %+v", current, items, want)
			}
			if r := botReadiness(f.Issue.Key, current, pull, got); r.Ready {
				t.Errorf("the bot takes the head that lacks %+v", want)
			}
			if tc != "stale_standing_pass" {
				return
			}
			if !slices.Contains(got.Failing, "independent_pass:join") {
				t.Errorf("the gate's Failing %v lacks independent_pass:join", got.Failing)
			}
			old := mergebot.IssueResults{Read: got.Read, AcceptanceRequired: got.AcceptanceRequired, AcceptancePassed: got.AcceptancePassed, Failing: got.Failing}
			if r := botReadiness(f.Issue.Key, current, pull, old); r.Reason != mergebot.LeftOutIssueResultsNotPassed {
				t.Errorf("the Failing words alone read %+v; want %s", r, mergebot.LeftOutIssueResultsNotPassed)
			}
		})
	}
}

// TestMergeEvidenceNeverAsksTheOwnerAloneGroupForAnIndependentPass reads the gate for R19's third
// group, where the architect implements and accepts alone: its work needs no independent pass.
func TestMergeEvidenceNeverAsksTheOwnerAloneGroupForAnIndependentPass(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t)
	apitest.WantStatus(t, "record the owner-alone plan", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
		"source": "default", "generation": 1, "plan_group": "owner-alone", "tasks": []map[string]any{
			{"id": "implementer", "role": "implementer", "type": "implementation", "agent": "owner"},
			{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"implementer"}},
		},
	}), http.StatusOK)
	h := mergewindowtest.NewHarness(t, f.Database)
	const repo, pull = mergewindowtest.Repo, 70
	f.ServeTaskPullIdentity(repo, pull)
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
	work := h.Origin.Clone(t)
	head := h.Origin.Commit(t, work, h.Origin.SHA("main"), "Implement alone", map[string]string{"alone.txt": "alone\n"})
	h.Origin.Push(t, work, head)
	h.Open(pull, f.Issue.Key, head, "owner-work", "main")
	apitest.VerifyFixturePullRepository(t, f.Database, repo, pull)
	// The owner's tasks run in the architect's session, which the daemon publishes as the issue's
	// architect. Only that session may work a task whose agent is the owner.
	worker := f.Worker(t, "session-owner")
	apitest.WantStatus(t, "the daemon names the owner's session as the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: worker.Token}}}), http.StatusOK)
	attempt := f.Take(t, "implementer", f.Team)
	binding := uuid.NewString()
	apitest.WantStatus(t, "bind the owner's work to the pull request", f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
		"team_run": f.Team, "session": "session-owner", "agent_key": "owner", "binding_id": binding,
		"repository": repo, "pull_request": pull, "revision": head, "readiness_revision": f.LaunchRevision(t, attempt),
	}), http.StatusOK)
	f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Implemented alone", Commit: head, Body: "{}"})
	deps := (*api.ServerDepsForTest(f.Served))
	deps.GitHub = h.GitHubClient()
	got, err := apiMoveDelivery.NewGateReader(deps, h.Evaluator.Worker).ResultsAt(t.Context(), f.Issue.Key, head, repo, h.Origin.SHA("main"), pull)
	if err != nil {
		t.Fatalf("the gate's answer at %s: %v", head, err)
	}
	if items := evidenceFailingView(t, got, head); len(items) != 0 {
		t.Fatalf("the owner-alone delivery lacks %+v; want no item, and no independent pass above all", items)
	}
	if slices.ContainsFunc(got.Failing, func(word string) bool { return strings.HasPrefix(word, "independent_pass:") }) {
		t.Fatalf("the gate asks the owner-alone group for an independent pass: %v", got.Failing)
	}
}

// TestEachFixedGroupDeliversItsAcceptedRevisionOnce follows a change in each fixed group of the plan
// experiment through the owner's acceptance to its merge. The gate admits the revision the owner
// accepted, and the merge of that revision is the delivery of one task, the group's merge task. A
// merge of a later revision delivers nothing.
func TestEachFixedGroupDeliversItsAcceptedRevisionOnce(t *testing.T) {
	t.Parallel()
	plans := map[string][]map[string]any{
		"default": {
			{"id": "planner", "role": "planner"},
			{"id": "implementer", "role": "implementer", "type": "implementation", "needs": []string{"planner"}},
			{"id": "tester", "role": "tester", "type": "testing", "needs": []string{"implementer"}, "attests": []string{"implementer"}},
			{"id": "reviewer", "role": "reviewer", "type": "review", "needs": []string{"implementer"}, "attests": []string{"implementer"}},
			{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"tester", "reviewer"}},
		},
		"owner-alone": {
			{"id": "implementer", "role": "implementer", "type": "implementation", "agent": "owner"},
			{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"implementer"}},
		},
	}
	for _, group := range []string{"default", "owner-alone"} {
		for _, later := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/later revision merged=%t", group, later), func(t *testing.T) {
				t.Parallel()
				f := testserver.NewTaskSettlementFixture(t)
				apitest.WantStatus(t, "record the "+group+" group's plan", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
					"source": "default", "generation": 1, "plan_group": group, "tasks": plans[group],
				}), http.StatusOK)
				h := mergewindowtest.NewHarness(t, f.Database)
				const repo, pull = mergewindowtest.Repo, 70
				f.ServeTaskPullIdentity(repo, pull)
				testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
				work := h.Origin.Clone(t)
				base := h.Origin.SHA("main")
				accepted := h.Origin.Commit(t, work, base, "Change the widget", map[string]string{"widget.txt": "changed\n"})
				h.Origin.Push(t, work, accepted)
				h.Open(pull, f.Issue.Key, accepted, "widget", "main")
				apitest.VerifyFixturePullRepository(t, f.Database, repo, pull)
				owner := f.Worker(t, "session-owner")
				apitest.WantStatus(t, "the daemon names the owner's session as the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
					map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
				workers := map[string]testserver.TourCaller{owner.Token: owner}
				run := func(task, session string, number int, commit, verdict string) string {
					t.Helper()
					body := "{}"
					if task == "acceptance" {
						body = ""
					}
					attempt := f.Take(t, task, f.Team)
					worker, ok := workers[session]
					if !ok {
						worker = f.Worker(t, session)
						workers[session] = worker
					}
					binding := uuid.NewString()
					apitest.WantStatus(t, "bind "+task, f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, map[string]any{
						"team_run": f.Team, "session": session, "agent_key": session, "binding_id": binding,
						"repository": repo, "pull_request": number, "revision": commit, "readiness_revision": f.LaunchRevision(t, attempt),
					}), http.StatusOK)
					f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Finished " + task, Verdict: verdict, Commit: commit, Body: body})
					return attempt
				}
				implementer := "session-owner"
				if group == "default" {
					implementer = "session-implementer"
					run("planner", "session-planner", 0, base, "")
				}
				produced := run("implementer", implementer, pull, accepted, "")
				if group == "default" {
					run("tester", "session-tester", pull, accepted, "pass")
					run("reviewer", "session-reviewer", pull, accepted, "pass")
					checked := *apiMoveDelivery.NewHeadStatesForTest(apiMoveDelivery.HeadStatesFieldsForTest{Repo: repo, Head: accepted, PullRequests: []int{pull}})
					if _, err := apiMoveDelivery.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0, *apiMoveDelivery.NewCheckStatesComputedForTest(apiMoveDelivery.CheckStatesComputedFieldsForTest{
						Artifact: &f.Issue.Document, PullScopeOwed: f.ScopeMarks(t), Heads: []apiMoveDelivery.HeadStatesForTest{checked},
					})); err != nil {
						t.Fatalf("settle the checks' reports at the accepted revision: %v", err)
					}
				}
				acceptance := run("acceptance", "session-owner", pull, accepted, "pass")
				deps := (*api.ServerDepsForTest(f.Served))
				deps.GitHub = h.GitHubClient()
				gate := apiMoveDelivery.NewGateReader(deps, h.Evaluator.Worker)
				got, err := gate.ResultsAt(t.Context(), f.Issue.Key, accepted, repo, base, pull)
				if err != nil {
					t.Fatalf("the gate's answer at the accepted revision %s: %v", accepted, err)
				}
				if items := evidenceFailingView(t, got, accepted); len(items) != 0 || !got.AcceptancePassed || len(got.Failing) != 0 {
					t.Fatalf("the gate at the accepted revision lacks %+v, acceptance passed %t, failing %v; want it admitted", items, got.AcceptancePassed, got.Failing)
				}
				landed := accepted
				if later {
					landed = h.Origin.Commit(t, work, accepted, "Change the widget again", map[string]string{"widget.txt": "changed again\n"})
					h.Origin.Push(t, work, landed)
					h.Push(pull, landed)
					apitest.VerifyFixturePullRepository(t, f.Database, repo, pull)
					refused, err := gate.ResultsAt(t.Context(), f.Issue.Key, landed, repo, base, pull)
					if err != nil {
						t.Fatalf("the gate's answer at the later revision %s: %v", landed, err)
					}
					if r := botReadiness(f.Issue.Key, landed, pull, refused); r.Ready || refused.AcceptancePassed {
						t.Fatalf("the bot takes the revision after the accepted one: %+v, %+v", r, refused)
					}
				}
				h.Origin.Git(t, work, "checkout", "--quiet", "--detach", base)
				h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", landed)
				merge := h.Origin.Git(t, work, "rev-parse", "HEAD")
				when := time.Now()
				repositoryID, pullID := apitest.TestPullIDs(repo, pull)
				if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, nil, delivery.PullRequestHead{
					Repo: repo, Number: pull, HeadSHA: landed, HeadRef: "widget", BaseRef: "main",
					PullRepositoryID: repositoryID, PullRequestID: pullID,
					IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true, State: "merged", MergeCommitSHA: merge,
					MergedAt: &when, EventAt: &when, CheckedAt: &when, VerifiedHeadRepository: repo,
				}); err != nil {
					t.Fatal(err)
				}
				snapshot := f.Workflow(t)
				var delivered []string
				for _, attempt := range snapshot.Attempts {
					if attempt.Delivered {
						delivered = append(delivered, attempt.ID)
					}
				}
				want := []string{produced}
				if later {
					want = nil
				}
				if !slices.Equal(delivered, want) {
					t.Fatalf("the merge of %s delivered the attempts %v, want %v: the merge task's attempt at the accepted revision %s, and only it", landed, delivered, want, accepted)
				}
				if a := apitest.TaskAttemptIn(t, snapshot, acceptance); a.Report == nil || a.Report.Commit != accepted ||
					apitest.TaskAttemptIn(t, snapshot, produced).Report.Commit != accepted {
					t.Fatalf("the acceptance %+v and the merge task's report do not name the accepted revision %s", a.Report, accepted)
				}
			})
		}
	}
}

// joinedEvidenceRun binds and reports one task of a joined delivery. A pull request of 0 binds
// the task to the repository alone.
type joinedEvidenceRun func(task, agent, session, commit, verdict string, pull int)

func newJoinedEvidenceRun(t *testing.T, rig testserver.TaskWorkflowRig, repo, team string) joinedEvidenceRun {
	return func(task, agent, session, commit, verdict string, pull int) {
		t.Helper()
		attempt := rig.Take(t, task, team)
		worker := rig.Worker(t, session)
		binding := uuid.NewString()
		apitest.WantStatus(t, "confirm "+task, rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
			"team_run": team, "session": session, "agent_key": agent, "binding_id": binding,
			"repository": repo, "revision": commit, "pull_request": pull,
			"readiness_revision": rig.LaunchRevision(t, attempt),
		}), http.StatusOK)
		body := "{}"
		if task == "joined" {
			body = ""
		}
		apitest.WantStatus(t, "report "+task, rig.Submit(t, attempt, binding, worker,
			report.Facts{Summary: "Finished " + task, Commit: commit, Verdict: verdict, Body: body}), http.StatusOK)
	}
}

// TestMergeEvidenceFollowsTheAuthorRule reads the gate for a joined delivery as its checks report.
// The pass of an input's own author never satisfies that input, a pass from the author alone is
// refused, and a joiner who wrote none of the inputs may attest all of them. Each joined input
// that lacks its pass is named with the delivery task, the input and the input's revision.
func TestMergeEvidenceFollowsTheAuthorRule(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	const repo, pull = mergewindowtest.Repo, 70
	rig.ServeTaskPullIdentity(repo, pull)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	h := mergewindowtest.NewHarness(t, rig.Database)
	work := h.Origin.Clone(t)
	base := h.Origin.SHA("main")
	a := h.Origin.Commit(t, work, base, "Contribute a", map[string]string{"a.txt": "a\n"})
	b := h.Origin.Commit(t, work, base, "Contribute b", map[string]string{"b.txt": "b\n"})
	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", a)
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "-m", "Join the two contributions", b)
	head := h.Origin.Git(t, work, "rev-parse", "HEAD")
	h.Origin.Git(t, work, "push", "--quiet", "origin", head+":refs/heads/joined")
	h.Open(pull, rig.Issue.Key, head, "joined", "main")
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
	transport := &apitest.JoinedContentGitTransport{Dir: work, Env: h.Origin.Environment(), Compared: make(map[[2]string]int)}
	deps := (*api.ServerDepsForTest(rig.Served))
	deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	owner, repository, _ := strings.Cut(repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, repository)
	if err != nil {
		t.Fatal(err)
	}
	transport.ContentsToken = token
	check := func(id string, targets ...string) map[string]any {
		return map[string]any{"id": id, "role": "reviewer", "needs": []string{"joined"}, "attests": targets}
	}
	rig.SetPlan(t, map[string]any{"id": "a", "role": "implementer"}, map[string]any{"id": "b", "role": "implementer"},
		map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a", "b"}, "merges": true},
		check("a-own", "a"), check("by-joiner", "a", "b"), check("joined-reviewed", "joined"))
	run := newJoinedEvidenceRun(t, rig, repo, uuid.NewString())
	run("a", "owner", "session-a", a, "", 0)
	run("b", "author-b", "session-b", b, "", 0)
	run("joined", "author-j", "session-j", head, "pass", pull)
	run("joined-reviewed", "reviewer-j", "session-review-j", head, "pass", pull)
	// The plan gives neither a-own nor by-joiner a pull request, and the inputs they attest name none,
	// so each binds to the repository alone, as the daemon binds such a check.
	run("a-own", "owner", "session-a-again", head, "pass", 0)
	snapshot := apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the joined workflow",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	keyA, keyB, keyJoined := apitest.TaskSlotIn(t, snapshot, "a").Key, apitest.TaskSlotIn(t, snapshot, "b").Key, apitest.TaskSlotIn(t, snapshot, "joined").Key
	gate := apiMoveDelivery.NewGateReader(deps, h.Evaluator.Worker)
	before, err := gate.ResultsAt(t.Context(), rig.Issue.Key, head, repo, base, pull)
	if err != nil {
		t.Fatalf("the gate's answer before the joiner's check: %v", err)
	}
	wantPasses := []workflowstore.MissingEvidence{
		{Kind: workflowstore.MissingIndependentPass, Task: keyJoined, Input: keyA, Slug: "a", Expected: a},
		{Kind: workflowstore.MissingIndependentPass, Task: keyJoined, Input: keyB, Slug: "b", Expected: b},
	}
	if got := apitest.EvidenceOfKind(evidenceFailingView(t, before, head), workflowstore.MissingIndependentPass); !slices.Equal(got, wantPasses) {
		t.Fatalf("with A's pass from its own author alone the gate names the missing passes %+v; want %+v", got, wantPasses)
	}
	run("by-joiner", "author-j", "session-j-review", head, "pass", 0)
	after, err := gate.ResultsAt(t.Context(), rig.Issue.Key, head, repo, base, pull)
	if err != nil {
		t.Fatalf("the gate's answer after the joiner's check: %v", err)
	}
	if items := evidenceFailingView(t, after, head); len(items) != 0 || !after.Read {
		t.Fatalf("the joiner who wrote neither input attested both, yet the gate answers %+v", after)
	}
}

// TestMergeEvidenceNamesAJoinedInputPassedAtAnEarlierRevision reads the gate for a joined delivery
// whose input A has a standing independent pass for an earlier revision of A's work. The typed
// item names the delivery task, the input, A's current revision and the revision that passed;
// the Failing word stays independent_pass:a.
func TestMergeEvidenceNamesAJoinedInputPassedAtAnEarlierRevision(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	const repo, pull = mergewindowtest.Repo, 70
	rig.ServeTaskPullIdentity(repo, pull)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	h := mergewindowtest.NewHarness(t, rig.Database)
	work := h.Origin.Clone(t)
	base := h.Origin.SHA("main")
	passedA := h.Origin.Commit(t, work, base, "First revision of a", map[string]string{"a.txt": "first a\n"})
	currentA := h.Origin.Commit(t, work, passedA, "Second revision of a", map[string]string{"a.txt": "second a\n"})
	b := h.Origin.Commit(t, work, base, "Contribute b", map[string]string{"b.txt": "b\n"})
	h.Origin.Git(t, work, "checkout", "--quiet", "--detach", currentA)
	h.Origin.Git(t, work, "merge", "--quiet", "--no-ff", "-m", "Join the two contributions", b)
	head := h.Origin.Git(t, work, "rev-parse", "HEAD")
	h.Origin.Git(t, work, "push", "--quiet", "origin", head+":refs/heads/joined")
	h.Open(pull, rig.Issue.Key, head, "joined", "main")
	apitest.VerifyFixturePullRepository(t, rig.Database, repo, pull)
	transport := &apitest.JoinedContentGitTransport{Dir: work, Env: h.Origin.Environment(), Compared: make(map[[2]string]int)}
	deps := (*api.ServerDepsForTest(rig.Served))
	deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	owner, repository, _ := strings.Cut(repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, repository)
	if err != nil {
		t.Fatal(err)
	}
	transport.ContentsToken = token
	check := func(id string, targets ...string) map[string]any {
		return map[string]any{"id": id, "role": "reviewer", "needs": []string{"joined"}, "attests": targets}
	}
	rig.SetPlan(t, map[string]any{"id": "a", "role": "implementer"}, map[string]any{"id": "b", "role": "implementer"},
		map[string]any{"id": "joined", "role": "joiner", "needs": []string{"a", "b"}, "merges": true},
		check("a-review", "a"), check("b-joined-review", "b", "joined"))
	run := newJoinedEvidenceRun(t, rig, repo, uuid.NewString())
	run("a", "owner", "session-a", currentA, "", 0)
	run("b", "author-b", "session-b", b, "", 0)
	run("joined", "author-j", "session-j", head, "pass", pull)
	run("b-joined-review", "reviewer-b", "session-review-b", head, "pass", pull)
	// a-review passed A's earlier revision. The plan gives it no pull request, so it binds to the
	// repository alone, as the daemon binds such a check: on the pull request it could bind only at
	// the head.
	run("a-review", "reviewer-a", "session-review-a", passedA, "pass", 0)
	snapshot := apitest.DecodeBody[workflowstore.TaskWorkflow](t, apitest.WantStatus(t, "read the joined workflow",
		rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	keyA, keyJoined, keyReview := apitest.TaskSlotIn(t, snapshot, "a").Key, apitest.TaskSlotIn(t, snapshot, "joined").Key, apitest.TaskSlotIn(t, snapshot, "a-review").Key
	got, err := apiMoveDelivery.NewGateReader(deps, h.Evaluator.Worker).ResultsAt(t.Context(), rig.Issue.Key, head, repo, base, pull)
	if err != nil {
		t.Fatalf("the gate's answer at %s: %v", head, err)
	}
	want := []workflowstore.MissingEvidence{
		{Kind: workflowstore.MissingTaskCheck, Task: keyReview, Slug: "a-review", Expected: head, Found: passedA},
		{Kind: workflowstore.MissingIndependentPass, Task: keyJoined, Input: keyA, Slug: "a", Expected: currentA, Found: passedA},
	}
	if items := evidenceFailingView(t, got, head); !slices.Equal(items, want) {
		t.Fatalf("the gate's typed list is %+v; want %+v", items, want)
	}
	if !slices.Equal(got.Failing, []string{"task_check:a-review", "independent_pass:a"}) {
		t.Fatalf("the gate's Failing is %v; want the unchanged words task_check:a-review and independent_pass:a", got.Failing)
	}
}
