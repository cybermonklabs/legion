//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apiDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestJoinedCheckKeepsItsLaunchBasis(t *testing.T) {
	const otherRepository = "acme/other"
	for _, check := range []struct {
		name string
		edit func(*report.Binding)
	}{
		{name: "unrelated pull at the joined commit", edit: func(b *report.Binding) { b.PullRequest = apitest.SettlementPull }},
		{name: "repository without the captured producers", edit: func(b *report.Binding) { b.Repository = otherRepository }},
	} {
		t.Run(check.name, func(t *testing.T) {
			f, joined := pullFreeJoin(t, false, map[string]any{"id": "pull-test", "role": "tester"})
			const head = apitest.TaskWorkflowHead
			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, head, "open", f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			apitest.SeedExec(t, f.Database, "attribute the unrelated pull at the exact joined head",
				`update pull_request_heads set attribution_complete = true, head_ref = 'unrelated'
				where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			unrelated := f.Take(t, "pull-test", f.Team)
			f.ConfirmAt(t, unrelated, f.Worker(t, "session-unrelated-same-head"), head)
			observed := false
			for _, pull := range f.Workflow(t).PullRequests {
				observed = observed || pull.Repository == apitest.SettlementRepo && pull.Number == apitest.SettlementPull && pull.Head == head
			}
			if !observed {
				t.Fatal("the workflow did not observe the unrelated pull at the joined commit")
			}
			attempt := f.Take(t, "test", f.Team)
			if actual := apitest.TaskAttemptIn(t, f.Workflow(t), attempt).JoinedInputAttempt; actual != joined {
				t.Fatalf("the captured inputs selected %q, want the pull-free join %q", actual, joined)
			}
			worker := f.Worker(t, "session-exact-join-scope")
			binding := report.Binding{
				Session: worker.Token, TeamRun: f.Team, BindingID: uuid.NewString(), ReadinessRevision: f.LaunchRevision(t, attempt),
				Repository: apitest.SettlementRepo, Revision: head,
			}
			path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
			wrong := binding
			check.edit(&wrong)
			apitest.RequireRefused(t, f.Call(t, http.MethodPut, path, f.Daemon, wrong), http.StatusConflict, "RUN_REPORT_CONFLICT")
			refused := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
			if saved := refused.LatestLaunch(); saved != nil {
				t.Fatalf("the refused request stored a launch: %+v", saved)
			}
			response := f.Call(t, http.MethodPut, path, f.Daemon, binding)
			confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the unassigned join", response, http.StatusOK))
			if p := confirmed.Placement; p == nil || p.Repository != apitest.SettlementRepo || p.Revision != head || p.PullRequest != 0 {
				t.Fatalf("the exact join did not retain its revision-only scope: %+v", p)
			}
		})
	}
}

func TestJoinedCheckUsesTheRepositoryOfItsCapturedProducers(t *testing.T) {
	const joinedRepo = "acme/other"
	r := newJoinedInputRig(t)
	r.ServeRepositoryRead(joinedRepo)
	r.SetPlan(t,
		map[string]any{"id": "left", "role": "implementer", "repository": joinedRepo, "merges": false},
		map[string]any{"id": "right", "role": "implementer", "repository": joinedRepo, "merges": false},
		map[string]any{"id": "join", "role": "joiner", "repository": joinedRepo, "needs": []string{"left", "right"}, "merges": false},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"left", "right"}, "needs": []string{"join"}})

	for _, task := range []struct{ name, head string }{
		{"left", apitest.LifecycleNextHead},
		{"right", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
		{"join", apitest.TaskWorkflowHead},
	} {
		attempt := r.Take(t, task.name, r.Team)
		worker := r.Worker(t, "session-alternate-"+task.name)
		binding := report.Binding{Session: worker.Token, TeamRun: r.Team, BindingID: uuid.NewString(),
			ReadinessRevision: r.LaunchRevision(t, attempt), Repository: joinedRepo, Revision: task.head}
		apitest.WantStatus(t, "confirm "+task.name+" in its assigned repository", r.Call(t, http.MethodPut,
			"/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, r.Daemon, binding), http.StatusOK)
		r.ReportFor(t, attempt, binding.BindingID, worker, report.Facts{Summary: "Finished " + task.name, Commit: task.head, Body: "{}"})
	}

	attempt := r.Take(t, "review", r.Team)
	worker := r.Worker(t, "session-alternate-review")
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	binding := report.Binding{Session: worker.Token, TeamRun: r.Team, BindingID: uuid.NewString(),
		ReadinessRevision: r.LaunchRevision(t, attempt), Repository: mergewindowtest.Repo, Revision: apitest.LifecycleNextHead}
	apitest.RequireRefused(t, r.Call(t, http.MethodPut, path, r.Daemon, binding), http.StatusConflict, "RUN_REPORT_CONFLICT")
	refused := apitest.TaskAttemptIn(t, r.Workflow(t), attempt)
	if launch := refused.LatestLaunch(); launch != nil {
		t.Fatalf("the issue repository substituted for the captured producers: %+v", launch)
	}
	snapshot := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the launch inputs as the daemon",
		r.Call(t, http.MethodGet, "/workflow", r.Daemon, nil), http.StatusOK))
	if snapshot.TaskWorkflow == nil || snapshot.Plan == nil {
		t.Fatal("the daemon must read both the workflow and its authored plan")
	}
	for _, task := range snapshot.Plan.Tasks {
		if task.ID == "review" && task.Repository != "" {
			t.Fatalf("the launch repository leaked into the authored plan: %+v", task)
		}
	}
	projected := apitest.TaskAttemptIn(t, *snapshot.TaskWorkflow, attempt)
	if projected.JoinedInputAttempt == "" || projected.Definition.Repository != joinedRepo {
		t.Errorf("the daemon cannot select the captured join's repository from the attempt: %+v", projected)
	}
	binding.Repository = projected.Definition.Repository
	if binding.Repository == "" && snapshot.Repository != nil {
		binding.Repository = *snapshot.Repository
	}
	response := r.Call(t, http.MethodPut, path, r.Daemon, binding)
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm on the captured join", response, http.StatusOK))
	if p := confirmed.Placement; p == nil || p.Repository != joinedRepo || p.Revision != apitest.TaskWorkflowHead {
		t.Fatalf("the confirmation did not bind the captured join: %+v", p)
	}
}

func TestFreshJoinedTesterRefusesMovedPullWhenNumberIsOmitted(t *testing.T) {
	r := newJoinedInputRig(t)
	const pull, branch = 70, "joined"
	left := r.Commit(t, r.base, "Left work", map[string]string{"left.txt": "left\n"})
	right := r.Commit(t, r.base, "Right work", map[string]string{"right.txt": "right\n"})
	joined := r.Commit(t, left, "Join left and right", map[string]string{"right.txt": "right\n"})
	moved := r.Commit(t, joined, "Update the joining pull", map[string]string{"later.txt": "later\n"})
	r.Open(t, pull, branch, joined)
	r.SetPlan(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "join", "role": "joiner", "needs": []string{"left", "right"}, "merges": false},
		map[string]any{"id": "before", "role": "tester", "attests": []string{"left", "right"}, "needs": []string{"join"}},
		map[string]any{"id": "after", "role": "tester", "attests": []string{"left", "right"}, "needs": []string{"join"}},
	)
	r.Run(t, "left", "session-moved-pull-left", left, 0, "{}")
	r.Run(t, "right", "session-moved-pull-right", right, 0, "{}")
	join := r.Run(t, "join", "session-moved-pull-join", joined, pull, "{}")
	before := r.Take(t, "before", r.Team)
	beforeWorker := r.Worker(t, "session-moved-pull-control")
	control := report.Binding{
		Session: beforeWorker.Token, TeamRun: r.Team, BindingID: uuid.NewString(),
		Repository: mergewindowtest.Repo, Revision: left, ReadinessRevision: r.LaunchRevision(t, before),
	}
	path := "/runs/" + before + "/launches/1" + apitest.DurableReportBind
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "bind to the unchanged joining pull with its number omitted",
		r.Call(t, http.MethodPut, path, r.Daemon, control), http.StatusOK))
	if p := confirmed.Placement; p == nil || p.Revision != joined || p.PullRequest != pull ||
		p.RepositoryID != mergewindowtest.RepositoryID || p.PullID != mergewindowtest.PullRequestID(pull) {
		t.Fatalf("the unchanged pull control did not normalize the original input revision to the join: %+v", p)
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
	if got := apitest.TaskAttemptIn(t, snapshot, after); got.LatestLaunch() != nil || got.JoinedInputAttempt != join.Run {
		t.Fatalf("the fresh attempt did not still select the original joining report: %+v", got)
	}
	path = "/runs/" + after + "/launches/1" + apitest.DurableReportBind
	request := report.Binding{Session: worker.Token, TeamRun: r.Team, BindingID: uuid.NewString(),
		Repository: mergewindowtest.Repo, Revision: joined, PullRequest: pull, ReadinessRevision: r.LaunchRevision(t, after)}
	apitest.RequireRefused(t, r.Call(t, http.MethodPut, path, r.Daemon, request), http.StatusConflict, "RUN_REPORT_CONFLICT")
	request.PullRequest = 0
	reply := r.Call(t, http.MethodPut, path, r.Daemon, request)
	if got := apitest.TaskAttemptIn(t, r.Workflow(t), after); got.LatestLaunch() != nil {
		t.Fatalf("the request with pull_request omitted returned HTTP %d and persisted a launch at the old head %s while the pull was at %s: %+v",
			reply.Code, joined, moved, got.LatestLaunch())
	}
	apitest.RequireRefused(t, reply, http.StatusConflict, "RUN_REPORT_CONFLICT")

	r.Settler = apiDelivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	pass := *apiDelivery.NewCheckStateAtForTest(apiDelivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
	set := *apiDelivery.NewHeadStatesForTest(apiDelivery.HeadStatesFieldsForTest{
		Repo: mergewindowtest.Repo, Head: moved, PullRequests: []int{pull}, States: []apiDelivery.CheckStateAtForTest{pass},
	})
	*apiDelivery.HeadStatesChecksForTest(&set) = []string{"proof"}
	publishTesterHeads(t, r.TaskSettlementFixture, set)
	receipt := r.ReportFor(t, before, control.BindingID, beforeWorker, report.Facts{Summary: "Ran the checks at the bound join", Body: "{}"})
	got := apitest.TaskAttemptIn(t, r.Workflow(t), before)
	if got.Report == nil || got.Report.ID != receipt.ID || got.Decision != report.TaskWaiting || got.PassStands || got.TestedCommit != joined {
		t.Fatalf("an omitted commit on the joined pull gave report %s a %s decision at %s (pass stands: %t); want waiting at the bound join %s before untested head %s",
			receipt.ID, got.Decision, got.TestedCommit, got.PassStands, joined, moved)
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
	const ciRun, ciSuite = int64(9201), int64(9200)
	left := r.Commit(t, r.base, "Left work", map[string]string{"left.txt": "left\n"})
	right := r.Commit(t, r.base, "Right work", map[string]string{"right.txt": "right\n"})
	joined := r.Commit(t, left, "Join left and right", map[string]string{"right.txt": "right\n"})
	r.Open(t, joinedPull, "joined", joined)
	tasks := []map[string]any{
		{"id": "left", "role": "implementer", "merges": false},
		{"id": "right", "role": "implementer", "merges": false},
		{"id": "join", "role": "joiner", "needs": []string{"left", "right"}, "merges": false},
		{"id": "review", "role": "reviewer", "attests": []string{"left", "right"}, "needs": []string{"join"}},
	}
	if partialMerge {
		tasks = append(tasks, map[string]any{"id": "partial", "role": "joiner", "needs": []string{"left"}, "merges": true})
	}
	r.SetPlan(t, tasks...)
	bindRevision := func(attempt string, worker testserver.TourCaller, commit string) string {
		t.Helper()
		binding := report.Binding{
			Session: worker.Token, TeamRun: r.Team, BindingID: uuid.NewString(), ReadinessRevision: r.LaunchRevision(t, attempt),
			Repository: mergewindowtest.Repo, Revision: commit,
		}
		apitest.WantStatus(t, "confirm the recorded revision", r.Call(t, http.MethodPut,
			"/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, r.Daemon, binding), http.StatusOK)
		return binding.BindingID
	}
	for _, input := range []struct{ task, commit string }{{"left", left}, {"right", right}} {
		attempt := r.Take(t, input.task, r.Team)
		worker := r.Worker(t, "session-basis-"+input.task)
		r.ReportFor(t, attempt, bindRevision(attempt, worker, input.commit), worker,
			report.Facts{Summary: "Reported " + input.task, Commit: input.commit, Body: "{}"})
	}
	join := r.Run(t, "join", "session-basis-join", joined, joinedPull, "{}")
	if partialMerge {
		partial := r.Commit(t, left, "Join only the left input", map[string]string{"partial.txt": "partial\n"})
		r.Open(t, partialPull, "partial", partial)
		result := r.Run(t, "partial", "session-basis-partial", partial, partialPull, "{}")
		producer := apitest.TaskAttemptIn(t, r.Workflow(t), result.Run)
		if launch := producer.LatestLaunch(); launch == nil || launch.Placement == nil ||
			launch.Placement.PullRequest != partialPull || producer.Report == nil || !producer.PassStands {
			t.Fatalf("the other pull must bind the separately merging partial task: %+v", producer)
		}
	}
	ci := cieventstest.New(t, r.Database.Pool)
	ci.Runs(cieventstest.Run{Repo: mergewindowtest.Repo, SHA: joined, Name: "ci-ok", ID: ciRun, SuiteID: ciSuite, Status: "in_progress"})
	attempt := r.Take(t, "review", r.Team)
	before := apitest.TaskAttemptIn(t, r.Workflow(t), attempt)
	if before.JoinedInputAttempt != join.Run || !slices.ContainsFunc(before.Inputs, func(edge report.AttemptInput) bool { return edge.Attempt == join.Run && !edge.Attests }) {
		t.Fatalf("the review must use the join's revision without attesting the join task: %+v", before)
	}
	worker := r.Worker(t, "session-basis-review")
	r.ReportFor(t, attempt, bindRevision(attempt, worker, joined), worker,
		report.Facts{Summary: "Reviewed the original tasks on their join", Commit: joined, Verdict: "pass", Body: "{}"})
	after := apitest.TaskAttemptIn(t, r.Workflow(t), attempt)
	if after.Decision != report.TaskWaiting || after.PassStands || len(after.ReviewChecks) != 1 ||
		after.ReviewChecks[0].Number != joinedPull || after.ReviewChecks[0].Head != joined {
		t.Fatalf("the review must still wait on its joining pull at %s: decision %q, waits %+v", joined, after.Decision, after.ReviewChecks)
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
	if settled.Report == nil || after.Report == nil || settled.Report.ID != after.Report.ID ||
		settled.Decision != report.TaskPass || !settled.PassStands || len(settled.ReviewChecks) != 1 ||
		settled.ReviewChecks[0].Number != joinedPull || settled.ReviewChecks[0].Reason != "checks_complete" {
		t.Fatalf("the existing review did not settle on its joining pull: decision %q, waits %+v", settled.Decision, settled.ReviewChecks)
	}
}

func TestJoinedCheckReplaysOnlyItsOriginalNormalizedRequest(t *testing.T) {
	f, _ := pullFreeJoin(t, false)
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-replay-join-scope")
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	request := report.Binding{
		Session: worker.Token, TeamRun: f.Team, BindingID: uuid.NewString(), ReadinessRevision: f.LaunchRevision(t, attempt),
		Repository: apitest.SettlementRepo, Revision: apitest.LifecycleNextHead,
	}
	first := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the older daemon's original request",
		f.Call(t, http.MethodPut, path, f.Daemon, request), http.StatusOK))
	if first.Placement == nil || first.Placement.Revision != apitest.TaskWorkflowHead || first.Placement.PullRequest != 0 {
		t.Fatalf("the first request did not normalize to the joined revision: %+v", first.Placement)
	}
	changed := request
	changed.Revision = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	apitest.RequireRefused(t, f.Call(t, http.MethodPut, path, f.Daemon, changed), http.StatusConflict, "RUN_REPORT_CONFLICT")
	replay := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "replay the exact original request after normalization",
		f.Call(t, http.MethodPut, path, f.Daemon, request), http.StatusOK))
	if !reflect.DeepEqual(first, replay) {
		t.Fatalf("the exact launch replay changed its original answer: first %+v, replay %+v", first, replay)
	}
}

func TestJoinedCheckKeepsItsBasisOnOrdinaryRelaunch(t *testing.T) {
	t.Run("next launch", func(t *testing.T) { testJoinedCheckRelaunch(t, 2) })
	t.Run("after a sealed launch", func(t *testing.T) { testJoinedCheckRelaunch(t, 3) })
}

func testJoinedCheckRelaunch(t *testing.T, number int64) {
	t.Helper()
	f, join := pullFreeJoin(t, false)
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-first-normalized-launch")
	path := "/runs/" + attempt + "/launches/"
	request := report.Binding{Session: worker.Token, TeamRun: f.Team, BindingID: uuid.NewString(),
		ReadinessRevision: f.LaunchRevision(t, attempt), Repository: apitest.SettlementRepo, Revision: apitest.LifecycleNextHead}
	first := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the first joined checkout",
		f.Call(t, http.MethodPut, path+"1"+apitest.DurableReportBind, f.Daemon, request), http.StatusOK))
	if first.Placement == nil || first.Placement.Revision != apitest.TaskWorkflowHead {
		t.Fatalf("the first launch did not normalize its selected revision: %+v", first.Placement)
	}
	retire := f.RequestFor(t, http.MethodDelete, path+"1", f.Daemon, nil)
	retire.Header.Set("X-Dispatch-Task-Binding", request.BindingID)
	apitest.WantStatus(t, "retire the launch after ordinary exit", f.Serve(retire), http.StatusOK)
	if number == 3 {
		apitest.WantStatus(t, "seal the number Dispatch never launched", f.Call(t, http.MethodDelete, path+"2?downgrade=true", f.Daemon, nil), http.StatusOK)
	}

	next := request
	next.Session = f.Worker(t, "session-second-normalized-launch").Token
	next.BindingID = uuid.NewString()
	next.ReadinessRevision = f.LaunchRevision(t, attempt)
	changed := next
	changed.Revision = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	nextPath := fmt.Sprintf("%s%d%s", path, number, apitest.DurableReportBind)
	apitest.RequireRefused(t, f.Call(t, http.MethodPut, nextPath, f.Daemon, changed), http.StatusConflict, "RUN_REPORT_CONFLICT")
	second := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm a new worker on the same joined checkout",
		f.Call(t, http.MethodPut, nextPath, f.Daemon, next), http.StatusOK))
	confirmed := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if !reflect.DeepEqual(first.Placement, second.Placement) || confirmed.JoinedInputAttempt != join ||
		len(confirmed.Launches) != 2 || !confirmed.Launches[0].Retired || confirmed.Launches[1].Session != next.Session ||
		confirmed.Launches[1].Number != number {
		t.Fatalf("launch %d did not retain the captured join and start the new worker: %+v", number, confirmed)
	}
}

func TestLegacyBoundCheckTakesItsJoinedPullAfterOrdinaryRetirement(t *testing.T) {
	r := newJoinedInputRig(t)
	const pull, otherPull = 70, 71
	left := r.Commit(t, r.base, "Left work", map[string]string{"left.txt": "left\n"})
	right := r.Commit(t, r.base, "Right work", map[string]string{"right.txt": "right\n"})
	joined := r.Commit(t, left, "Join left and right", map[string]string{"right.txt": "right\n"})
	r.Open(t, pull, "joined", joined)
	r.Open(t, otherPull, "unrelated", joined)
	r.SetPlan(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "join", "role": "joiner", "needs": []string{"left", "right"}, "merges": false},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"left", "right"}, "needs": []string{"join"}, "workspace": "worktree"},
	)
	a := r.Run(t, "left", "session-legacy-join-left", left, 0, "{}")
	b := r.Run(t, "right", "session-legacy-join-right", right, 0, "{}")
	j := r.Run(t, "join", "session-legacy-join-producer", joined, pull, "{}")
	firstHead, lastHead := left, right
	if a.Run > b.Run {
		a, b = b, a
		firstHead, lastHead = lastHead, firstHead
	}
	attempt := r.Take(t, "test", r.Team)
	path := "/runs/" + attempt + "/launches/"
	worker := r.Worker(t, "session-legacy-check")
	first := report.Binding{TeamRun: r.Team, BindingID: uuid.NewString(), Session: worker.Token,
		Repository: mergewindowtest.Repo, Revision: lastHead, ReadinessRevision: r.LaunchRevision(t, attempt)}

	setEarlierInputCommit := func(commit string) {
		t.Helper()
		apitest.SeedExec(t, r.Database, "fixture only: present one distinct input revision while binding the pre-join launch",
			`update workflow_run_reports set commit_id = $3 where issue_key = $1 and id = $2`, r.Issue.Key, a.ID, commit)
	}
	setEarlierInputCommit(lastHead)
	confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "bind the old worker at the last input",
		r.Call(t, http.MethodPut, path+"1"+apitest.DurableReportBind, r.Daemon, first), http.StatusOK))
	if p := confirmation.Placement; p == nil || p.Repository != mergewindowtest.Repo || p.Revision != lastHead || p.PullRequest != 0 {
		t.Fatalf("legacy confirmation = %+v, want a pull-free checkout of the last input %s", p, lastHead)
	}
	setEarlierInputCommit(firstHead)
	before := apitest.TaskAttemptIn(t, r.Workflow(t), attempt)
	wantInputs := []report.AttemptInput{{Attempt: a.Run, Attests: true}, {Attempt: b.Run, Attests: true}, {Attempt: j.Run}}
	for _, input := range wantInputs {
		if !slices.Contains(before.Inputs, input) {
			t.Fatalf("the old attempt did not capture input %+v: %+v", input, before.Inputs)
		}
	}
	if len(before.Inputs) != len(wantInputs) || before.JoinedInputAttempt != j.Run || before.Definition.PullRequest != 0 ||
		!before.Current || before.Report != nil || len(before.Launches) != 1 ||
		before.Launches[0].Session != worker.Token || before.Launches[0].Retired ||
		before.Launches[0].EndedAt != nil || before.Launches[0].ScopeEndedAt != nil ||
		!reflect.DeepEqual(before.Launches[0].Placement, confirmation.Placement) {
		t.Fatalf("the fixture did not retain the unreported legacy binding with the exact joined input now available: %+v", before)
	}

	mismatch := r.RequestFor(t, http.MethodDelete, path+"1?result="+report.CheckoutMismatch, r.Daemon, nil)
	mismatch.Header.Set("X-Dispatch-Task-Binding", first.BindingID)
	apitest.RequireRefused(t, r.Serve(mismatch), http.StatusConflict, "RUN_REPORT_CONFLICT")
	second := report.Binding{TeamRun: r.Team, BindingID: uuid.NewString(),
		Repository: mergewindowtest.Repo, Revision: joined, PullRequest: pull, ReadinessRevision: r.LaunchRevision(t, attempt)}
	apitest.RequireRefused(t, r.Call(t, http.MethodPut, path+"2"+apitest.DurableReportBind, r.Daemon, second),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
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
	ended := apitest.DecodeBody[report.Retirement](t, apitest.WantStatus(t, "ordinarily retire the bound launch",
		r.Call(t, http.MethodDelete, path+"1", r.Daemon, nil), http.StatusOK))
	if ended.Result != "" || ended.Receipt != nil {
		t.Fatalf("ordinary retirement returned %+v, want no checkout mismatch or report", ended)
	}
	apitest.RequireRefused(t, r.Call(t, http.MethodGet, path+"1?task=test", worker, nil),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	first.ReadinessRevision = r.LaunchRevision(t, attempt)
	apitest.RequireRefused(t, r.Call(t, http.MethodPut, path+"1"+apitest.DurableReportBind, r.Daemon, first),
		http.StatusConflict, "RUN_REPORT_CONFLICT")

	second.ReadinessRevision = r.LaunchRevision(t, attempt)
	wrongPull := second
	wrongPull.PullRequest = otherPull
	next := path + "2" + apitest.DurableReportBind
	apitest.RequireRefused(t, r.Call(t, http.MethodPut, next, r.Daemon, wrongPull), http.StatusConflict, "RUN_REPORT_CONFLICT")
	stale := second
	stale.Revision, stale.PullRequest = lastHead, 0
	apitest.RequireRefused(t, r.Call(t, http.MethodPut, next, r.Daemon, stale), http.StatusConflict, "RUN_REPORT_CONFLICT")
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "prepare the successor at the exact joined pull without a session",
		r.Call(t, http.MethodPut, next, r.Daemon, second), http.StatusOK))
	if p := confirmed.Placement; p == nil || p.Repository != mergewindowtest.Repo || p.Revision != joined || p.PullRequest != pull ||
		p.RepositoryID != mergewindowtest.RepositoryID || p.PullID != mergewindowtest.PullRequestID(pull) ||
		p.Workspace != confirmation.Placement.Workspace || p.PlaceKey != confirmation.Placement.PlaceKey {
		t.Fatalf("successor placement = %+v, want the original location at the joined revision %s on pull %d with its IDs", p, joined, pull)
	}
	prepared := apitest.TaskAttemptIn(t, r.Workflow(t), attempt)
	if launch := prepared.LatestLaunch(); launch == nil || launch.Number != 2 || launch.Session != "" ||
		!reflect.DeepEqual(launch.Placement, confirmed.Placement) {
		t.Fatalf("successor preparation did not keep the joined placement with no worker: %+v", launch)
	}
	second.Session = r.Worker(t, "session-joined-successor").Token
	second.ReadinessRevision = r.LaunchRevision(t, attempt)
	bound := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "bind the replacement worker on the prepared join",
		r.Call(t, http.MethodPut, next, r.Daemon, second), http.StatusOK))
	if !reflect.DeepEqual(bound.Placement, confirmed.Placement) {
		t.Fatalf("binding the replacement changed its prepared joined placement: %+v", bound.Placement)
	}
	var basisAttempt, basisRepository string
	var basisPull int
	if err := r.Database.Pool.QueryRow(t.Context(), `
		select task#>>'{joined_launches,2,attempt}', task#>>'{joined_launches,2,pull,repository}',
			(task#>>'{joined_launches,2,pull,number}')::int
		from workflow_task_attempts where issue_key = $1 and id = $2::uuid`, r.Issue.Key, attempt).
		Scan(&basisAttempt, &basisRepository, &basisPull); err != nil {
		t.Fatal(err)
	}
	if basisAttempt != j.Run || basisRepository != mergewindowtest.Repo || basisPull != pull {
		t.Fatalf("successor basis = %s on %s#%d, want the exact joining attempt %s on %s#%d",
			basisAttempt, basisRepository, basisPull, j.Run, mergewindowtest.Repo, pull)
	}

	facts := report.Facts{Summary: "Checked the last input before retirement", Commit: lastHead, Body: "{}"}
	late := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "keep the original actor's late report as history",
		r.Submit(t, attempt, first.BindingID, worker, facts), http.StatusOK))
	if late.ID == "" || late.Status != report.Historical || !late.ForLaunch(r.Issue.Key, attempt, 1, worker.Token) || !late.Facts.SameAs(facts) {
		t.Fatalf("late report acquired current standing or lost its original identity: %+v", late)
	}
	changed := facts
	changed.Summary = "Reopen the old result"
	apitest.RequireRefused(t, r.Submit(t, attempt, first.BindingID, worker, changed), http.StatusConflict, "RUN_REPORT_CONFLICT")
	after := apitest.TaskAttemptIn(t, r.Workflow(t), attempt)
	if !after.Current || after.Report != nil || after.JoinedInputAttempt != j.Run || !slices.Equal(after.Inputs, before.Inputs) ||
		len(after.Launches) != 2 || after.Launches[1].Number != 2 || after.Launches[1].Session != second.Session ||
		!reflect.DeepEqual(after.Launches[1].Placement, confirmed.Placement) {
		t.Fatalf("the successor lost its basis or the retired worker changed the attempt: %+v", after)
	}
	if saved, retired := legacyRow(); !retired || saved != original {
		t.Fatalf("the old row was overwritten or reopened: retired=%t original=%s saved=%s", retired, original, saved)
	}
}

func TestCommonAssignedPullDoesNotCoverDifferentInputRevisions(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t)
	f.SetPlan(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"left", "right"},
			"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull})

	inputs := make([]report.AttemptInput, 0, 2)
	for _, task := range []struct{ name, revision string }{
		{"left", apitest.TaskWorkflowHead},
		{"right", apitest.LifecycleNextHead},
	} {
		attempt := f.Take(t, task.name, f.Team)
		worker := f.Worker(t, "session-common-pull-"+task.name)
		binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
		f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Reported " + task.name, Commit: task.revision, Body: "{}"})
		source := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
		launch := source.LatestLaunch()
		if launch == nil || launch.Placement == nil || launch.Placement.PullRequest != apitest.SettlementPull ||
			source.Report == nil || source.Report.Commit != task.revision {
			t.Fatalf("the fixture did not report %s at %s on the common pull: %+v", task.name, task.revision, source)
		}
		inputs = append(inputs, report.AttemptInput{Attempt: attempt, Attests: true})
	}
	attempt := f.Take(t, "review", f.Team)
	before := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if len(before.Inputs) != len(inputs) || !slices.Contains(before.Inputs, inputs[0]) || !slices.Contains(before.Inputs, inputs[1]) {
		t.Fatalf("the reviewer did not capture both different revisions: %+v", before.Inputs)
	}
	worker := f.Worker(t, "session-common-pull-review")
	response, _ := f.LaunchAt(t, attempt, worker, apitest.TaskWorkflowHead)
	apitest.RequireRefused(t, response, http.StatusConflict, "RUN_REPORT_CONFLICT")
	after := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
	if after.LatestLaunch() != nil || after.Report != nil {
		t.Fatalf("assigning a common pull let a review start without the second input: %+v", after)
	}
}
