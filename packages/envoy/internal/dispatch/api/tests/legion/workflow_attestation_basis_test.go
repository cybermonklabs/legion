//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func attestationCommits(t *testing.T, r joinedInputRig) (left, right, joined string) {
	t.Helper()
	left = r.Commit(t, r.base, "Left work", map[string]string{"left.txt": "left\n"})
	right = r.Commit(t, r.base, "Right work", map[string]string{"right.txt": "right\n"})
	joined = r.Commit(t, left, "Join left and right", map[string]string{"right.txt": "right\n"})
	return
}

func attestationPlan(checks ...map[string]any) []map[string]any {
	return append([]map[string]any{
		{"id": "left", "role": "implementer", "merges": false},
		{"id": "right", "role": "implementer", "merges": false},
		{"id": "join", "role": "joiner", "needs": []string{"left", "right"}, "merges": false},
	}, checks...)
}

type joinedAttestationAttempt struct {
	report.TaskAttempt
	JoinedInputAttempt string `json:"joined_input_attempt"`
}

func readJoinedAttestationAttempt(t *testing.T, r joinedInputRig, attempt string, caller testserver.TourCaller) joinedAttestationAttempt {
	t.Helper()
	response := apitest.WantStatus(t, "read the exact attempt's checkout in the workflow",
		r.Call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK)
	view := apitest.DecodeBody[struct {
		Attempts []joinedAttestationAttempt `json:"attempts"`
	}](t, response)
	for _, row := range view.Attempts {
		if row.ID == attempt {
			return row
		}
	}
	t.Fatalf("the workflow omits attempt %s", attempt)
	return joinedAttestationAttempt{}
}

func publishJoinedAttestationProof(t *testing.T, r joinedInputRig, settler *apiDelivery.CheckStatesSettlerForTest, head string, pull int) {
	t.Helper()
	pass := *apiDelivery.NewCheckStateAtForTest(apiDelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
	set := *apiDelivery.NewHeadStatesForTest(apiDelivery.HeadStatesFieldsForTest{
		Repo: mergewindowtest.Repo, Head: head, PullRequests: []int{pull}, Checks: []string{"proof"},
		States: []apiDelivery.CheckStateAtForTest{pass},
	})
	computed := *apiDelivery.NewCheckStatesComputedForTest(apiDelivery.CheckStatesComputedFieldsForTest{
		Artifact: &r.Issue.Document, PullScopeOwed: r.ScopeMarks(t), Heads: []apiDelivery.HeadStatesForTest{set},
	})
	if _, err := apiDelivery.CheckStatesSettlerPublishForTest(settler, t.Context(), r.Issue.Key, nil, 0, computed); err != nil {
		t.Fatalf("publish passing checks for pull %d at %s: %v", pull, head, err)
	}
}

func TestFreshJoinedTesterRefusesMovedPullWhenNumberIsOmitted(t *testing.T) {
	r := newJoinedInputRig(t)
	const pull, branch = 70, "joined"
	left, right, joined := attestationCommits(t, r)
	moved := r.Commit(t, joined, "Update the joining pull", map[string]string{"later.txt": "later\n"})
	r.Open(t, pull, branch, joined)
	r.SetPlan(t, attestationPlan(
		map[string]any{"id": "before", "role": "tester", "attests": []string{"left", "right"}, "needs": []string{"join"}},
		map[string]any{"id": "after", "role": "tester", "attests": []string{"left", "right"}, "needs": []string{"join"}},
	)...)
	r.Run(t, "left", "session-moved-pull-left", left, 0, "{}")
	r.Run(t, "right", "session-moved-pull-right", right, 0, "{}")
	join := r.Run(t, "join", "session-moved-pull-join", joined, pull, "{}")
	before := r.Take(t, "before", r.Team)
	beforeWorker := r.Worker(t, "session-moved-pull-control")
	control := report.Binding{
		Session: beforeWorker.Token, AgentKey: beforeWorker.Token, TeamRun: r.Team, BindingID: uuid.NewString(),
		Repository: mergewindowtest.Repo, Revision: left, ReadinessRevision: r.LaunchRevision(t, before),
	}
	path := "/runs/" + before + "/launches/1" + apitest.DurableReportBind
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "bind to the unchanged joining pull with its number omitted",
		r.Call(t, http.MethodPut, path, r.Daemon, control), http.StatusOK))
	if p := confirmed.Placement; p == nil || p.Repository != mergewindowtest.Repo || p.Revision != joined || p.PullRequest != pull ||
		p.RepositoryID != mergewindowtest.RepositoryID || p.PullID != mergewindowtest.PullRequestID(pull) {
		t.Fatalf("the unchanged pull control did not bind the original input revision to the join: %+v", p)
	}

	after := r.Take(t, "after", r.Team)
	worker := r.Worker(t, "session-moved-pull-tester")
	r.git(t, "push", "--quiet", "origin", moved+":refs/heads/"+branch)
	r.writeFact(t, pull, branch, moved, "open", "")
	snapshot := r.Workflow(t)
	if !slices.ContainsFunc(snapshot.PullRequests, func(p report.TaskPull) bool {
		return p.Repository == mergewindowtest.Repo && p.Number == pull && p.Head == moved && p.State == "open"
	}) {
		t.Fatalf("the workflow did not observe the same pull at its new head: %+v", snapshot.PullRequests)
	}
	if got := readJoinedAttestationAttempt(t, r, after, r.Daemon); got.LatestLaunch() != nil || got.JoinedInputAttempt != join.Run {
		t.Fatalf("the unlaunched attempt did not still select the original joining report: %+v", got)
	}
	path = "/runs/" + after + "/launches/1" + apitest.DurableReportBind
	request := report.Binding{Session: worker.Token, AgentKey: worker.Token, TeamRun: r.Team, BindingID: uuid.NewString(),
		Repository: mergewindowtest.Repo, Revision: joined, PullRequest: pull, ReadinessRevision: r.LaunchRevision(t, after)}
	apitest.RequireRefused(t, r.Call(t, http.MethodPut, path, r.Daemon, request), http.StatusConflict, "RUN_REPORT_CONFLICT")
	request.PullRequest = 0
	response := r.Call(t, http.MethodPut, path, r.Daemon, request)
	if got := apitest.TaskAttemptIn(t, r.Workflow(t), after); got.LatestLaunch() != nil {
		t.Fatalf("omitting the pull number returned HTTP %d and saved a launch after %s moved to %s: %+v", response.Code, joined, moved, got.LatestLaunch())
	}
	apitest.RequireRefused(t, response, http.StatusConflict, "RUN_REPORT_CONFLICT")

	settler := apiDelivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	publishJoinedAttestationProof(t, r, settler, moved, pull)
	receipt := r.ReportFor(t, before, control.BindingID, beforeWorker, report.Facts{Summary: "Ran the checks at the bound join", Body: "{}"})
	got := readJoinedAttestationAttempt(t, r, before, r.Daemon)
	if got.Report == nil || got.Report.ID != receipt.ID || got.Decision != report.TaskWaiting || got.PassStands || got.TestedCommit != joined {
		t.Fatalf("report %s with no commit was decided %s at %s (pass stands: %t); want waiting at the bound join %s, not the untested head %s",
			receipt.ID, got.Decision, got.TestedCommit, got.PassStands, joined, moved)
	}
	if got.JoinedInputAttempt != "" {
		t.Fatalf("an already joined waiting report exposed a replacement join: %+v", got)
	}
}

func TestReviewSelectsTheCoveringJoinNamedInNeeds(t *testing.T) {
	r := newJoinedInputRig(t)
	const inputPull, joinedPull = 70, 71
	left := r.Commit(t, r.base, "First input", map[string]string{"left.txt": "left\n"})
	right := r.Commit(t, left, "Second input takes the first", map[string]string{"right.txt": "right\n"})
	joined := r.Commit(t, right, "Join the two inputs", map[string]string{"join.txt": "joined\n"})
	r.Open(t, inputPull, "right", right)
	r.Open(t, joinedPull, "joined", joined)
	tasks := attestationPlan(map[string]any{"id": "review", "role": "reviewer", "attests": []string{"left", "right"}, "needs": []string{"join"}})
	tasks[1]["needs"] = []string{"left"}
	r.SetPlan(t, tasks...)
	r.Run(t, "left", "session-covers-left", left, 0, "{}")
	r.Run(t, "right", "session-covers-right", right, inputPull, "{}")
	join := r.Run(t, "join", "session-covers-join", joined, joinedPull, "{}")
	attempt := r.Take(t, "review", r.Team)
	if view := readJoinedAttestationAttempt(t, r, attempt, r.Daemon); view.JoinedInputAttempt != join.Run {
		t.Fatalf("review selected input %q, want join %q named in needs", view.JoinedInputAttempt, join.Run)
	}
	ci := cieventstest.New(t, r.Database.Pool)
	ci.Suite(cieventstest.Suite{Repo: mergewindowtest.Repo, SHA: joined, ID: 9300, Count: 0})
	worker := r.Worker(t, "session-covers-review")
	binding := report.Binding{Session: worker.Token, AgentKey: worker.Token, TeamRun: r.Team, BindingID: uuid.NewString(),
		ReadinessRevision: r.LaunchRevision(t, attempt), Repository: mergewindowtest.Repo, Revision: joined, PullRequest: joinedPull}
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the review on the explicit join",
		r.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, r.Daemon, binding), http.StatusOK))
	if p := confirmed.Placement; p == nil || p.PullRequest != joinedPull || p.Revision != joined {
		t.Fatalf("review placement = %+v, want join pull %d at %s", p, joinedPull, joined)
	}
}

func TestReviewWaitsForChecksOnTheJoinListedInNeeds(t *testing.T) {
	t.Run("only the selected joining pull", func(t *testing.T) { checkReviewOnJoiningPull(t, false) })
	t.Run("another pull merges one input", func(t *testing.T) { checkReviewOnJoiningPull(t, true) })
}

func checkReviewOnJoiningPull(t *testing.T, partialMerge bool) {
	t.Helper()
	r := newJoinedInputRig(t)
	const joinedPull, partialPull = 70, 71
	const ciRun, ciSuite = int64(9401), int64(9400)
	left, right, joined := attestationCommits(t, r)
	r.Open(t, joinedPull, "joined", joined)
	tasks := attestationPlan(map[string]any{"id": "review", "role": "reviewer", "attests": []string{"left", "right"}, "needs": []string{"join"}})
	if partialMerge {
		tasks = append(tasks, map[string]any{"id": "partial", "role": "joiner", "needs": []string{"left"}, "merges": true})
	}
	r.SetPlan(t, tasks...)
	leftReceipt := r.Run(t, "left", "session-basis-left", left, 0, "{}")
	rightReceipt := r.Run(t, "right", "session-basis-right", right, 0, "{}")
	join := r.Run(t, "join", "session-basis-join", joined, joinedPull, "{}")
	if partialMerge {
		partial := r.Commit(t, left, "Join only the left input", map[string]string{"partial.txt": "partial\n"})
		r.Open(t, partialPull, "partial", partial)
		result := r.Run(t, "partial", "session-basis-partial", partial, partialPull, "{}")
		producer := apitest.TaskAttemptIn(t, r.Workflow(t), result.Run)
		if launch := producer.LatestLaunch(); launch == nil || launch.Placement == nil ||
			launch.Placement.PullRequest != partialPull || producer.Report == nil || producer.Report.ID != result.ID || !producer.PassStands {
			t.Fatalf("the other pull must bind the separately merging partial task: %+v", producer)
		}
	}
	ci := cieventstest.New(t, r.Database.Pool)
	ci.Suite(cieventstest.Suite{Repo: mergewindowtest.Repo, SHA: joined, ID: 9300, Count: 0})
	attempt := r.Take(t, "review", r.Team)
	before := readJoinedAttestationAttempt(t, r, attempt, r.Daemon)
	wantInputs := []report.AttemptInput{{Attempt: leftReceipt.Run, Attests: true}, {Attempt: rightReceipt.Run, Attests: true}, {Attempt: join.Run}}
	if before.Definition.Role != "reviewer" || before.JoinedInputAttempt != join.Run || len(before.Inputs) != len(wantInputs) {
		t.Fatalf("the review did not capture the selected join and its attestation targets: %+v", before)
	}
	for _, want := range wantInputs {
		if !slices.Contains(before.Inputs, want) {
			t.Fatalf("the review must use the join's checkout without attesting the join task; want input %+v in %+v", want, before.Inputs)
		}
	}
	worker := r.Worker(t, "session-basis-review")
	binding := report.Binding{Session: worker.Token, AgentKey: worker.Token, TeamRun: r.Team, BindingID: uuid.NewString(),
		ReadinessRevision: r.LaunchRevision(t, attempt), Repository: mergewindowtest.Repo, Revision: joined}
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "bind the review to the selected joining pull",
		r.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, r.Daemon, binding), http.StatusOK))
	if p := confirmed.Placement; p == nil || p.Repository != mergewindowtest.Repo || p.Revision != joined || p.PullRequest != joinedPull ||
		p.RepositoryID != mergewindowtest.RepositoryID || p.PullID != mergewindowtest.PullRequestID(joinedPull) {
		t.Fatalf("review placement = %+v, want the selected joining pull %d at %s", p, joinedPull, joined)
	}
	ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: joined, Name: "ci-ok", ID: ciRun, SuiteID: ciSuite, Status: "in_progress"})
	receipt := r.ReportFor(t, attempt, binding.BindingID, worker,
		report.Facts{Summary: "Reviewed the original tasks on their join", Commit: joined, Verdict: "pass", Body: "{}"})
	after := apitest.TaskAttemptIn(t, r.Workflow(t), attempt)
	if after.Report == nil || after.Report.ID != receipt.ID || after.Decision != report.TaskWaiting || after.PassStands ||
		len(after.ReviewChecks) != 1 || after.ReviewChecks[0].Repository != mergewindowtest.Repo ||
		after.ReviewChecks[0].Number != joinedPull || after.ReviewChecks[0].Head != joined {
		t.Fatalf("the review must wait on its joining pull %d at %s: %+v", joinedPull, joined, after)
	}
	ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: joined, Name: "ci-ok", ID: ciRun, SuiteID: ciSuite, Conclusion: "success"})
	settler := apiDelivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	for round := range 5 {
		more, err := apiDelivery.CheckStatesSettlerSettleRoundForTest(settler, t.Context(), r.Issue.Key)
		if err != nil {
			t.Fatalf("settle the joining pull's CI in round %d: %v", round+1, err)
		}
		if !more {
			break
		}
		if round == 4 {
			t.Fatal("the joining pull still owed check-state work after five rounds")
		}
	}
	settled := apitest.TaskAttemptIn(t, r.Workflow(t), attempt)
	if settled.Report == nil || settled.Report.ID != receipt.ID || settled.Decision != report.TaskPass || !settled.PassStands ||
		len(settled.ReviewChecks) != 1 || settled.ReviewChecks[0].Repository != mergewindowtest.Repo ||
		settled.ReviewChecks[0].Number != joinedPull || settled.ReviewChecks[0].Head != joined || settled.ReviewChecks[0].Reason != "checks_complete" {
		t.Fatalf("the existing review did not settle on its joining pull: %+v", settled)
	}
}

func TestLegacyBoundCheckTakesItsJoinedPullAfterOrdinaryRetirement(t *testing.T) {
	t.Parallel()
	const pull = 70
	t.Run("recorded join", func(t *testing.T) {
		t.Parallel()
		testLegacyBoundCheckSucceedsAtJoin(t, pull, "", false, "")
	})
	t.Run("explicit joined pull number", func(t *testing.T) {
		t.Parallel()
		testLegacyBoundCheckSucceedsAtJoin(t, pull, "", false, "explicit joined pull number")
	})
	t.Run("report after successor binding", func(t *testing.T) {
		t.Parallel()
		testLegacyBoundCheckSucceedsAtJoin(t, pull, "", false, "report after successor binding")
	})
	for _, invalid := range []string{"moved", "closed", "unproven"} {
		t.Run(invalid+" joining pull", func(t *testing.T) {
			t.Parallel()
			testLegacyBoundCheckSucceedsAtJoin(t, pull, invalid, false, "")
		})
		t.Run("report before "+invalid+" joining pull", func(t *testing.T) {
			t.Parallel()
			testLegacyBoundCheckSucceedsAtJoin(t, pull, invalid, true, "")
		})
		t.Run("prepared before "+invalid+" joining pull", func(t *testing.T) {
			t.Parallel()
			testLegacyBoundCheckSucceedsAtJoin(t, pull, "", false, "prepared "+invalid)
		})
	}
	t.Run("report before retirement", func(t *testing.T) {
		t.Parallel()
		testLegacyBoundCheckSucceedsAtJoin(t, pull, "", true, "")
	})
	t.Run("earlier daemon after retirement", func(t *testing.T) {
		t.Parallel()
		testLegacyBoundCheckSucceedsAtJoin(t, pull, "", false, "earlier daemon")
	})
	for _, fence := range []string{"failure round", "released team", "applied waiting receipt"} {
		t.Run(fence, func(t *testing.T) {
			t.Parallel()
			testLegacyBoundCheckSucceedsAtJoin(t, pull, "", true, fence)
		})
	}
	t.Run("join without a pull", func(t *testing.T) {
		t.Parallel()
		testLegacyBoundCheckSucceedsAtJoin(t, 0, "", false, "")
	})
	t.Run("report before retirement without a pull", func(t *testing.T) {
		t.Parallel()
		testLegacyBoundCheckSucceedsAtJoin(t, 0, "", true, "")
	})
	t.Run("unstarted launch", func(t *testing.T) {
		t.Parallel()
		testLegacyBoundCheckSucceedsAtJoin(t, pull, "", false, "unstarted launch")
	})
}

func testLegacyBoundCheckSucceedsAtJoin(t *testing.T, pull int, invalidPull string, reportFirst bool, fence string) {
	t.Helper()
	r := newJoinedInputRig(t)
	const otherPull = 71
	left, right, joined := attestationCommits(t, r)
	if pull != 0 {
		r.Open(t, pull, "joined", joined)
	}
	r.Open(t, otherPull, "unrelated", joined)
	tasks := attestationPlan(
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}, "needs": []string{"join"}, "workspace": "worktree"},
		map[string]any{"id": "consume", "role": "implementer", "needs": []string{"test"}, "merges": false},
	)
	if fence == "failure round" {
		tasks[2]["needs"] = []string{"left", "right", "sibling"}
		tasks = append(tasks,
			map[string]any{"id": "sibling", "role": "implementer", "merges": false},
			map[string]any{"id": "failing", "role": "reviewer", "attests": []string{"sibling"},
				"repository": mergewindowtest.Repo, "pull_request": otherPull},
			map[string]any{"id": "owed", "role": "reviewer", "attests": []string{"sibling"}},
		)
	}
	planAttempt := ""
	if fence == "released team" {
		tasks = append(tasks,
			map[string]any{"id": "review-join", "role": "reviewer", "attests": []string{"join"}},
			map[string]any{"id": "review-consume", "role": "reviewer", "attests": []string{"consume"}},
		)
		testserver.ActivateTaskTeamRun(t, r.TaskWorkflowRig, r.Team)
		custody := r.Workflow(t).PlanCustody
		if custody == nil || custody.Attempt == "" || custody.TeamRun != r.Team {
			t.Fatalf("the fixture team has no active planning grant: %+v", custody)
		}
		planAttempt = custody.Attempt
		apitest.WantStatus(t, "select the plan under its local team's custody",
			r.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), r.Daemon, map[string]any{
				"source": "default", "generation": 1, "plan_attempt": planAttempt, "architect_session": "session-architect", "tasks": tasks,
			}), http.StatusOK)
	} else {
		r.SetPlan(t, tasks...)
	}
	a := r.Run(t, "left", "session-legacy-join-left", left, 0, "{}")
	b := r.Run(t, "right", "session-legacy-join-right", right, 0, "{}")
	var sibling report.Receipt
	if fence == "failure round" {
		sibling = r.Run(t, "sibling", "session-legacy-join-sibling", joined, 0, "{}")
	}
	join := r.Run(t, "join", "session-legacy-join-producer", joined, pull, "{}")
	firstHead, lastHead := left, right
	if a.Run > b.Run {
		a, b = b, a
		firstHead, lastHead = lastHead, firstHead
	}
	attempt := r.Take(t, "test", r.Team)
	unstarted := fence == "unstarted launch"
	path := "/runs/" + attempt + "/launches/"
	worker := r.Worker(t, "session-legacy-check")
	first := report.Binding{TeamRun: r.Team, BindingID: uuid.NewString(), Session: worker.Token, AgentKey: worker.Token,
		Repository: mergewindowtest.Repo, Revision: lastHead, ReadinessRevision: r.LaunchRevision(t, attempt)}
	if unstarted {
		first.Session = ""
	}

	setEarlierInputCommit := func(commit string) {
		t.Helper()
		apitest.SeedExec(t, r.Database, "set the earlier component report's commit",
			`update workflow_run_reports set commit_id = $3 where issue_key = $1 and id = $2`, r.Issue.Key, a.ID, commit)
	}
	setEarlierInputCommit(lastHead)
	confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "bind the old worker at the last input",
		r.Call(t, http.MethodPut, path+"1"+apitest.DurableReportBind, r.Daemon, first), http.StatusOK))
	setEarlierInputCommit(firstHead)
	requireOwnLaunchBindingsOmitted := func(label string, count int) {
		t.Helper()
		response := apitest.WantStatus(t, label, r.Call(t, http.MethodGet, "/workflow", r.Daemon, nil), http.StatusOK)
		body := apitest.DecodeBody[struct {
			Attempts []struct {
				ID       string                       `json:"id"`
				Launches []map[string]json.RawMessage `json:"launches"`
			} `json:"attempts"`
		}](t, response)
		for _, row := range body.Attempts {
			if row.ID != attempt {
				continue
			}
			if len(row.Launches) != count {
				t.Fatalf("%s: own-team workflow has %d launches for %s, want %d", label, len(row.Launches), attempt, count)
			}
			for _, launch := range row.Launches {
				if _, present := launch["binding_id"]; present {
					t.Fatalf("%s: own-team workflow exposes binding_id on launch %s", label, launch["number"])
				}
			}
			return
		}
		t.Fatalf("%s: own-team workflow omits attempt %s", label, attempt)
	}
	requireOwnLaunchBindingsOmitted("read the original launch before retiring it", 1)
	before := readJoinedAttestationAttempt(t, r, attempt, r.Daemon)
	if p := confirmation.Placement; p == nil || p.Repository != mergewindowtest.Repo || p.Revision != lastHead ||
		p.PullRequest != 0 || p.PullID != 0 || p.Workspace != "worktree" || p.PlaceKey != r.Issue.Key+"/"+before.TaskKey {
		t.Fatalf("legacy placement = %+v, want the tester's worktree, no pull, and component revision %s", p, lastHead)
	}
	wantInputs := []report.AttemptInput{{Attempt: a.Run, Attests: true}, {Attempt: b.Run, Attests: true}, {Attempt: join.Run}}
	for _, input := range wantInputs {
		if !slices.Contains(before.Inputs, input) {
			t.Fatalf("the old attempt did not capture input %+v: %+v", input, before.Inputs)
		}
	}
	if len(before.Inputs) != len(wantInputs) || before.JoinedInputAttempt != join.Run || before.Definition.Role != "tester" || before.Definition.PullRequest != 0 ||
		!before.Current || before.Report != nil || len(before.Launches) != 1 || before.Launches[0].Number != 1 ||
		before.Launches[0].Session != first.Session || before.Launches[0].Retired ||
		before.Launches[0].EndedAt != nil || before.Launches[0].ScopeEndedAt != nil ||
		!reflect.DeepEqual(before.Launches[0].Placement, confirmation.Placement) {
		t.Fatalf("the unreported legacy launch did not stay live with the exact joined input available: %+v", before)
	}

	mismatch := r.RequestFor(t, http.MethodDelete, path+"1?result="+report.CheckoutMismatch, r.Daemon, nil)
	mismatch.Header.Set("X-Dispatch-Task-Binding", first.BindingID)
	if unstarted {
		apitest.WantStatus(t, "record the checkout mismatch before the checker attaches", r.Serve(mismatch), http.StatusOK)
		second := report.Binding{TeamRun: r.Team, BindingID: uuid.NewString(),
			Repository: mergewindowtest.Repo, Revision: joined, ReadinessRevision: r.LaunchRevision(t, attempt)}
		after := readJoinedAttestationAttempt(t, r, attempt, r.Daemon)
		if len(after.Launches) != 1 || !after.Launches[0].Retired || after.Launches[0].EndResult != report.CheckoutMismatch ||
			after.JoinedInputAttempt != join.Run || after.Report != nil {
			t.Fatalf("the unstarted component did not retire and select the exact joining attempt: %+v", after)
		}
		confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the projected joined successor",
			r.Call(t, http.MethodPut, path+"2"+apitest.DurableReportBind, r.Daemon, second), http.StatusOK))
		if p := confirmed.Placement; p == nil || p.Repository != mergewindowtest.Repo || p.Revision != joined ||
			p.PullRequest != pull || p.RepositoryID != mergewindowtest.RepositoryID || p.PullID != mergewindowtest.PullRequestID(pull) {
			t.Fatalf("the projected successor did not get the exact joined pull and revision: %+v", confirmed)
		}
		return
	}
	apitest.RequireRefused(t, r.Serve(mismatch), http.StatusConflict, "RUN_REPORT_CONFLICT")
	second := report.Binding{TeamRun: r.Team, BindingID: uuid.NewString(),
		Repository: mergewindowtest.Repo, Revision: joined, ReadinessRevision: r.LaunchRevision(t, attempt)}
	if fence == "explicit joined pull number" {
		second.PullRequest = pull
	}
	next := path + "2" + apitest.DurableReportBind
	apitest.RequireRefused(t, r.Call(t, http.MethodPut, next, r.Daemon, second), http.StatusConflict, "RUN_REPORT_CONFLICT")
	legacyRow := func() (fields string, retired bool) {
		t.Helper()
		if err := r.Database.Pool.QueryRow(t.Context(), `
			select (to_jsonb(l) - 'retired')::text, retired from workflow_run_launches l
			where issue_key = $1 and run_id = $2::uuid and launch = 1`, r.Issue.Key, attempt).Scan(&fields, &retired); err != nil {
			t.Fatal(err)
		}
		return fields, retired
	}
	original, retired := legacyRow()
	if retired {
		t.Fatal("the original launch retired before ordinary retirement")
	}
	facts := report.Facts{Summary: "Checked the last input before retirement", Commit: lastHead, Body: "{}"}
	oldReport := report.Submission{Launch: 1, BindingID: first.BindingID, Facts: facts}
	oldKey := uuid.NewString()
	submitOld := func() report.Receipt {
		t.Helper()
		return apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "submit the exact component report",
			r.Serve(r.ReportRequest(t, attempt, worker, oldReport, oldKey)), http.StatusOK))
	}
	var oldReceipt report.Receipt
	submitHistorical := func() {
		t.Helper()
		oldReceipt = submitOld()
		if oldReceipt.ID == "" || oldReceipt.Status != report.Historical ||
			!oldReceipt.ForLaunch(r.Issue.Key, attempt, 1, worker.Token) || !oldReceipt.Facts.SameAs(facts) {
			t.Fatalf("the retired worker's report lost its original launch or did not enter history: %+v", oldReceipt)
		}
	}
	readOld := func() report.Receipt {
		t.Helper()
		return apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "read the original component receipt",
			r.Call(t, http.MethodGet, "/runs/"+attempt+"/reports/"+oldReceipt.ID, worker, nil), http.StatusOK))
	}
	requireOldHistory := func() {
		t.Helper()
		if stored := readOld(); stored.ID != oldReceipt.ID || stored.Status != report.Historical ||
			!stored.ForLaunch(r.Issue.Key, attempt, 1, worker.Token) || !stored.Facts.SameAs(facts) {
			t.Fatalf("the original component receipt lost its identity or entered current standing: %+v", stored)
		}
		if replay := submitOld(); !reflect.DeepEqual(replay, oldReceipt) {
			t.Fatalf("replay changed the original reply from %+v to %+v", oldReceipt, replay)
		}
	}
	invalidatePull := func() {
		t.Helper()
		head, state, headRepository := joined, "open", mergewindowtest.Repo
		switch invalidPull {
		case "moved":
			head = r.Commit(t, joined, "Move the joining pull", map[string]string{"later.txt": "later\n"})
			r.git(t, "push", "--quiet", "origin", head+":refs/heads/joined")
			r.writeFact(t, pull, "joined", head, state, "")
		case "closed":
			state = "closed"
			r.writeFact(t, pull, "joined", head, state, "")
		case "unproven":
			headRepository = ""
			apitest.SeedExec(t, r.Database, "remove the exact joining pull's repository proof",
				`update pull_request_heads set verified_head_repository = null, checked_at = null,
					verified_repository_head_sha = null, verified_repository_event_at = null,
					verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null
				 where repo = $1 and number = $2`, mergewindowtest.Repo, pull)
		}
		snapshot := r.Workflow(t)
		if p := snapshot.Pull(mergewindowtest.Repo, pull); p == nil || p.State != state || p.HeadRepository != headRepository ||
			p.Head != head && (invalidPull != "unproven" || p.Head != "") {
			t.Fatalf("the workflow did not expose the %s pull observation: %+v", invalidPull, p)
		}
	}
	wantStatus := report.Accepted
	if reportFirst {
		oldReceipt = submitOld()
		snapshot := r.Workflow(t)
		held := apitest.TaskAttemptIn(t, snapshot, attempt)
		if oldReceipt.Status != report.Accepted || !oldReceipt.ForLaunch(r.Issue.Key, attempt, 1, worker.Token) ||
			held.Report == nil || held.Report.ID != oldReceipt.ID || held.Decision != report.TaskWaiting || held.PassStands ||
			held.TestedCommit != lastHead || apitest.TaskSlotIn(t, snapshot, "consume").Ready {
			t.Fatalf("the original report must wait at the component revision before retirement: receipt=%+v attempt=%+v", oldReceipt, held)
		}
		downgrade := apitest.DecodeBody[report.Retirement](t, apitest.WantStatus(t, "downgrade preserves the standing task receipt",
			r.Call(t, http.MethodDelete, path+"1?downgrade=true", r.Daemon, nil), http.StatusOK))
		if downgrade.Retired || downgrade.Receipt == nil || downgrade.Receipt.ID != oldReceipt.ID {
			t.Fatalf("downgrade changed the waiting task receipt: %+v", downgrade)
		}
		if invalidPull != "" {
			invalidatePull()
		}
		switch fence {
		case "failure round":
			owed := r.Take(t, "owed", r.Team)
			confirm := func(run, session string, number int) (testserver.TourCaller, string) {
				t.Helper()
				worker := r.Worker(t, session)
				binding := report.Binding{TeamRun: r.Team, BindingID: uuid.NewString(), Session: worker.Token, AgentKey: worker.Token,
					Repository: mergewindowtest.Repo, Revision: joined, PullRequest: number, ReadinessRevision: r.LaunchRevision(t, run)}
				apitest.WantStatus(t, "confirm the sibling check", r.Call(t, http.MethodPut,
					"/runs/"+run+"/launches/1"+apitest.DurableReportBind, r.Daemon, binding), http.StatusOK)
				return worker, binding.BindingID
			}
			confirm(owed, "session-legacy-join-owed", 0)
			failing := r.Take(t, "failing", r.Team)
			reviewer, binding := confirm(failing, "session-legacy-join-failing", otherPull)
			r.ReportFor(t, failing, binding, reviewer, report.Facts{
				Summary: "Only the sibling work failed", Verdict: "fail", Commit: joined, FailedTasks: []string{"sibling"}, Body: "{}",
			})
			snapshot := r.Workflow(t)
			rounds := snapshot.FailureRounds
			joinedAttempt := apitest.TaskAttemptIn(t, snapshot, join.Run)
			if !slices.Contains(joinedAttempt.Inputs, report.AttemptInput{Attempt: sibling.Run}) ||
				len(rounds) != 1 || !slices.Equal(rounds[0].Failed, []string{sibling.Run}) ||
				!slices.Equal(rounds[0].Inputs, []string{sibling.Run}) ||
				!slices.Contains(rounds[0].Members, owed) || slices.Contains(rounds[0].Members, attempt) {
				t.Fatalf("the sibling failure did not fence the join without enlisting the waiting checker: round=%+v join inputs=%+v", rounds, joinedAttempt.Inputs)
			}
		case "released team":
			if held.TeamIssue != r.Issue.Key {
				t.Fatalf("the waiting check did not take the local plan team's grant: %+v", held)
			}
			closed := apitest.DecodeBody[report.TaskRelease](t, apitest.WantStatus(t, "close the local team's planning grant",
				r.Call(t, http.MethodPost, "/tasks/@plan/release/close", r.Daemon, map[string]any{
					"team_run": r.Team, "attempt": planAttempt,
				}), http.StatusOK))
			apitest.WantStatus(t, "release the plan grant with no planner launch to end",
				r.Call(t, http.MethodPost, "/tasks/@plan/release/open", r.Daemon, map[string]any{
					"team_run": r.Team, "release_id": closed.ReleaseID, "ended": []any{},
				}), http.StatusOK)
		case "applied waiting receipt":
			application := "/runs/" + attempt + "/report-applications/" + oldReceipt.ID
			for range 2 {
				applied := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "apply the waiting receipt explicitly",
					r.Call(t, http.MethodPut, application, r.Daemon, nil), http.StatusOK))
				if applied.ID != oldReceipt.ID || applied.Status != report.Applied || !applied.ForLaunch(r.Issue.Key, attempt, 1, worker.Token) {
					t.Fatalf("explicit application did not preserve the receipt's identity: %+v", applied)
				}
			}
			wantStatus = report.Applied
		}
		current := readJoinedAttestationAttempt(t, r, attempt, r.Daemon)
		wantJoin := join.Run
		if invalidPull != "" || fence != "" {
			wantJoin = ""
		}
		latest := current.LatestLaunch()
		if !current.Current || current.Report == nil || current.Report.ID != oldReceipt.ID || current.Report.Status != wantStatus ||
			current.Decision != report.TaskWaiting || current.PassStands || latest == nil || latest.Number != 1 || latest.Retired ||
			latest.Session != worker.Token || !reflect.DeepEqual(latest.Placement, confirmation.Placement) {
			t.Fatalf("the daemon no longer sees the original waiting report and launch: %+v", current)
		}
		if current.JoinedInputAttempt != wantJoin {
			t.Errorf("the daemon's waiting launch projects joined input %q, want %q", current.JoinedInputAttempt, wantJoin)
		}
	}
	ended := apitest.DecodeBody[report.Retirement](t, apitest.WantStatus(t, "ordinarily retire the bound launch",
		r.Call(t, http.MethodDelete, path+"1", r.Daemon, nil), http.StatusOK))
	if reportFirst && (invalidPull != "" || fence != "") {
		if ended.Retired || ended.Receipt == nil || ended.Receipt.ID != oldReceipt.ID || ended.Receipt.Status != wantStatus {
			t.Fatalf("ordinary retirement cleared the standing receipt of a check with no authorized successor: %+v", ended)
		}
		if saved, retired := legacyRow(); retired || saved != original {
			t.Fatalf("ordinary retirement modified a fenced launch: retired=%t old=%s saved=%s", retired, original, saved)
		}
		second.ReadinessRevision = r.LaunchRevision(t, attempt)
		apitest.RequireRefused(t, r.Call(t, http.MethodPut, next, r.Daemon, second), http.StatusConflict, "RUN_REPORT_CONFLICT")
		snapshot := r.Workflow(t)
		after := apitest.TaskAttemptIn(t, snapshot, attempt)
		if after.Report == nil || after.Report.ID != oldReceipt.ID || after.Report.Status != wantStatus || after.Decision != report.TaskWaiting ||
			after.PassStands || len(after.Launches) != 1 || after.Launches[0].Retired || apitest.TaskSlotIn(t, snapshot, "consume").Ready {
			t.Fatalf("the original receipt and launch must still stand without giving credit: %+v", after)
		}
		if replay := submitOld(); !reflect.DeepEqual(replay, oldReceipt) {
			t.Fatalf("replay changed the original reply from %+v to %+v", oldReceipt, replay)
		}
		return
	}
	if ended.Result != "" || ended.Receipt != nil {
		t.Fatalf("ordinary retirement returned %+v, want no checkout mismatch or standing report", ended)
	}
	apitest.RequireRefused(t, r.Call(t, http.MethodGet, path+"1?task=test", worker, nil), http.StatusConflict, "RUN_REPORT_CONFLICT")
	first.ReadinessRevision = r.LaunchRevision(t, attempt)
	apitest.RequireRefused(t, r.Call(t, http.MethodPut, path+"1"+apitest.DurableReportBind, r.Daemon, first),
		http.StatusConflict, "RUN_REPORT_CONFLICT")

	second.ReadinessRevision = r.LaunchRevision(t, attempt)
	wrongPull := second
	wrongPull.PullRequest = otherPull
	apitest.RequireRefused(t, r.Call(t, http.MethodPut, next, r.Daemon, wrongPull), http.StatusConflict, "RUN_REPORT_CONFLICT")
	if !reportFirst && fence != "report after successor binding" {
		submitHistorical()
	}
	if invalidPull != "" {
		invalidatePull()
		if current := readJoinedAttestationAttempt(t, r, attempt, r.Daemon); current.JoinedInputAttempt != join.Run {
			t.Fatalf("the invalid pull discarded the captured joining report: %+v", current)
		}
	}
	second.ReadinessRevision = r.LaunchRevision(t, attempt)
	stale := second
	stale.Revision, stale.PullRequest = lastHead, 0
	if invalidPull != "" {
		for _, binding := range []report.Binding{second, stale} {
			response := r.Call(t, http.MethodPut, next, r.Daemon, binding)
			if row := apitest.TaskAttemptIn(t, r.Workflow(t), attempt); len(row.Launches) != 1 || !row.Launches[0].Retired || row.Report != nil || row.PassStands {
				t.Fatalf("confirmation HTTP %d after the joining pull became %s changed the retired attempt: %+v", response.Code, invalidPull, row)
			}
			apitest.RequireRefused(t, response, http.StatusConflict, "RUN_REPORT_CONFLICT")
		}
		requireOldHistory()
		return
	}
	wrongComponent := stale
	wrongComponent.Revision = firstHead
	apitest.RequireRefused(t, r.Call(t, http.MethodPut, next, r.Daemon, wrongComponent), http.StatusConflict, "RUN_REPORT_CONFLICT")
	prepare := second
	if fence == "earlier daemon" {
		prepare = stale
	}
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "prepare the successor at the joined revision without a session",
		r.Call(t, http.MethodPut, next, r.Daemon, prepare), http.StatusOK))
	repositoryID, pullID := confirmation.Placement.RepositoryID, int64(0)
	if pull != 0 {
		repositoryID, pullID = mergewindowtest.RepositoryID, mergewindowtest.PullRequestID(pull)
	}
	if p := confirmed.Placement; p == nil || p.Repository != mergewindowtest.Repo || p.Revision != joined || p.PullRequest != pull ||
		p.RepositoryID != repositoryID || p.PullID != pullID ||
		p.Workspace != confirmation.Placement.Workspace || p.PlaceKey != confirmation.Placement.PlaceKey {
		t.Fatalf("successor placement = %+v, want the original worktree at join %s on pull %d with IDs %d/%d", p, joined, pull, repositoryID, pullID)
	}
	requireOwnLaunchBindingsOmitted("read the successor before the worker attaches", 2)
	prepared := apitest.TaskAttemptIn(t, r.Workflow(t), attempt)
	if launch := prepared.LatestLaunch(); launch == nil || launch.Number != 2 || launch.Session != "" ||
		!reflect.DeepEqual(launch.Placement, confirmed.Placement) {
		t.Fatalf("successor preparation did not keep the joined placement with no worker: %+v", launch)
	}
	replacement := r.Worker(t, "session-joined-successor")
	second = prepare
	second.Session = replacement.Token
	if state, afterPrepare := strings.CutPrefix(fence, "prepared "); afterPrepare {
		invalidPull = state
		invalidatePull()
		second.ReadinessRevision = r.LaunchRevision(t, attempt)
		response := r.Call(t, http.MethodPut, next, r.Daemon, second)
		readback := apitest.TaskAttemptIn(t, r.Workflow(t), attempt)
		latest := readback.LatestLaunch()
		if latest == nil || !reflect.DeepEqual(latest, prepared.LatestLaunch()) {
			t.Fatalf("confirmation HTTP %d changed the prepared launch after the pull became %s: %+v", response.Code, state, latest)
		}
		apitest.RequireRefused(t, response, http.StatusConflict, "RUN_REPORT_CONFLICT")
		return
	}
	if fence == "report after successor binding" {
		if total := apitest.CountRows(t, r.Database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`,
			r.Issue.Key, attempt); total != 0 {
			t.Fatalf("the legacy attempt already holds %d reports before the successor binds", total)
		}
	}
	second.ReadinessRevision = r.LaunchRevision(t, attempt)
	bound := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "bind the replacement worker on the prepared join",
		r.Call(t, http.MethodPut, next, r.Daemon, second), http.StatusOK))
	if !reflect.DeepEqual(bound.Placement, confirmed.Placement) {
		t.Fatalf("binding the replacement changed its prepared joined placement: %+v", bound.Placement)
	}
	if fence == "report after successor binding" {
		submitHistorical()
	}
	requireOwnLaunchBindingsOmitted("read the successor after the worker attaches", 2)
	var basisAttempt, basisRepository string
	var basisPull int
	if err := r.Database.Pool.QueryRow(t.Context(), `
		select task#>>'{joined_launches,2,attempt}', coalesce(task#>>'{joined_launches,2,pull,repository}', ''),
			coalesce((task#>>'{joined_launches,2,pull,number}')::int, 0)
		from workflow_task_attempts where issue_key = $1 and id = $2::uuid`, r.Issue.Key, attempt).
		Scan(&basisAttempt, &basisRepository, &basisPull); err != nil {
		t.Fatalf("read the persisted basis for replacement launch 2: %v", err)
	}
	wantRepository := ""
	if pull != 0 {
		wantRepository = mergewindowtest.Repo
	}
	if basisAttempt != join.Run || basisRepository != wantRepository || basisPull != pull {
		t.Fatalf("successor basis = %s on %s#%d, want the exact joining attempt %s on %s#%d",
			basisAttempt, basisRepository, basisPull, join.Run, wantRepository, pull)
	}

	requireOldHistory()
	changed := facts
	changed.Summary = "Reopen the old result"
	apitest.RequireRefused(t, r.Submit(t, attempt, first.BindingID, worker, changed), http.StatusConflict, "RUN_REPORT_CONFLICT")
	snapshot := r.Workflow(t)
	after := readJoinedAttestationAttempt(t, r, attempt, r.Daemon)
	if !after.Current || after.Report != nil || after.JoinedInputAttempt != join.Run || !slices.Equal(after.Inputs, before.Inputs) ||
		apitest.TaskSlotIn(t, snapshot, "consume").Ready ||
		len(after.Launches) != 2 || after.Launches[1].Number != 2 || after.Launches[1].Session != replacement.Token ||
		!reflect.DeepEqual(after.Launches[1].Placement, confirmed.Placement) {
		t.Fatalf("the successor lost its basis or the retired worker changed the attempt: %+v", after)
	}
	if saved, retired := legacyRow(); !retired || saved != original {
		t.Fatalf("the old row was overwritten or reopened: retired=%t original=%s saved=%s", retired, original, saved)
	}

	apitest.WantStatus(t, "record the original worker's delayed execution end",
		r.Call(t, http.MethodPut, path+"1/execution", r.Daemon, report.LaunchExecution{TeamRun: r.Team, BindingID: first.BindingID,
			ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: worker.Token, Generation: 1, At: apitest.StepEnd}}), http.StatusOK)
	observed := apitest.TaskAttemptIn(t, r.Workflow(t), attempt)
	if len(observed.Launches) != 2 || observed.Launches[0].ScopeEndedAt == nil || !reflect.DeepEqual(observed.Launches[1], after.Launches[1]) {
		t.Fatalf("the delayed execution end did not stay on the original launch: %+v", observed.Launches)
	}
	if pull == 0 {
		return
	}

	settler := apiDelivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	newFacts := report.Facts{Summary: "Checked the joined inputs", Commit: joined, Body: "{}"}
	submitReplacement := func(facts report.Facts, key string) *http.Request {
		t.Helper()
		return r.ReportRequest(t, attempt, replacement, report.Submission{Launch: 2, BindingID: second.BindingID, Facts: facts}, key)
	}
	wrongRevision := newFacts
	wrongRevision.Commit = lastHead
	apitest.RequireRefused(t, r.Serve(submitReplacement(wrongRevision, uuid.NewString())), http.StatusConflict, "RUN_REPORT_CONFLICT")
	publishJoinedAttestationProof(t, r, settler, joined, otherPull)
	newKey := uuid.NewString()
	finish := func() report.Receipt {
		t.Helper()
		return apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "report the exact joined checkout",
			r.Serve(submitReplacement(newFacts, newKey)), http.StatusOK))
	}
	replacementReceipt := finish()
	waiting := r.Workflow(t)
	check := apitest.TaskAttemptIn(t, waiting, attempt)
	if replacementReceipt.Status != report.Accepted || !replacementReceipt.ForLaunch(r.Issue.Key, attempt, 2, replacement.Token) ||
		check.Report == nil || check.Report.ID != replacementReceipt.ID || check.Decision != report.TaskWaiting ||
		check.PassStands || apitest.TaskSlotIn(t, waiting, "consume").Ready {
		t.Fatalf("a different pull's passing checks settled the replacement: receipt=%+v attempt=%+v", replacementReceipt, check)
	}
	publishJoinedAttestationProof(t, r, settler, joined, pull)
	completed := r.Workflow(t)
	check = apitest.TaskAttemptIn(t, completed, attempt)
	if check.Report == nil || check.Report.ID != replacementReceipt.ID || check.Decision != report.TaskPass || !check.PassStands ||
		check.TestedCommit != joined || !apitest.TaskSlotIn(t, completed, "consume").Ready {
		t.Fatalf("checks at the exact joined pull did not advance the dependent task: %+v", check)
	}
	if replay := finish(); !reflect.DeepEqual(replay, replacementReceipt) {
		t.Fatalf("replacement replay changed the original reply from %+v to %+v", replacementReceipt, replay)
	}
	if total := apitest.CountRows(t, r.Database, `select count(*) from workflow_run_reports where issue_key = $1 and run_id = $2`,
		r.Issue.Key, attempt); total != 2 {
		t.Fatalf("the attempt holds %d receipts, want one historical and one completed", total)
	}
	if stored := readOld(); stored.ID != oldReceipt.ID || stored.Status != report.Historical {
		t.Fatalf("completion lost the old receipt's historical disposition: %+v", stored)
	}
}
