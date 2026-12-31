//go:build testhooks

package legion_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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

func TestReviewWaitsForChecksOnTheJoinListedInNeeds(t *testing.T) {
	r := newJoinedInputRig(t)
	const joinedPull = 70
	const ciRun, ciSuite = int64(9201), int64(9200)
	left := r.Commit(t, r.base, "Left work", map[string]string{"left.txt": "left\n"})
	right := r.Commit(t, r.base, "Right work", map[string]string{"right.txt": "right\n"})
	joined := r.Commit(t, left, "Join left and right", map[string]string{"right.txt": "right\n"})
	r.Open(t, joinedPull, "joined", joined)
	r.SetPlan(t,
		map[string]any{"id": "left", "role": "implementer", "merges": false},
		map[string]any{"id": "right", "role": "implementer", "merges": false},
		map[string]any{"id": "join", "role": "joiner", "needs": []string{"left", "right"}, "merges": false},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"left", "right"}, "needs": []string{"join"}})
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
