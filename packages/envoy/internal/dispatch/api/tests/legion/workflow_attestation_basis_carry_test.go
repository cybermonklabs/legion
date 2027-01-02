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
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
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
			f, joined := pullFreeAttestationJoin(t, map[string]any{"id": "pull-test", "role": "tester"})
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

func TestJoinedCheckReplaysOnlyItsOriginalNormalizedRequest(t *testing.T) {
	f, _ := pullFreeAttestationJoin(t)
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
	f, join := pullFreeAttestationJoin(t)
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

func TestBindingAStandaloneJoinedTesterOwesCheckSettlementOnce(t *testing.T) {
	f, _ := pullFreeAttestationJoin(t)
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-joined-tester-settlement-mark")
	binding := report.Binding{
		Session: worker.Token, AgentKey: worker.Token, TeamRun: f.Team, BindingID: uuid.NewString(),
		ReadinessRevision: f.LaunchRevision(t, attempt), Repository: apitest.SettlementRepo, Revision: apitest.LifecycleNextHead,
	}
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	before := apitest.MarksOf(t, f.Database, f.Issue.Key)
	for _, action := range []string{"bind the joined tester", "replay the joined tester's binding"} {
		confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, action,
			f.Call(t, http.MethodPut, path, f.Daemon, binding), http.StatusOK))
		if p := confirmed.Placement; p == nil || p.Repository != apitest.SettlementRepo || p.Revision != apitest.TaskWorkflowHead || p.PullRequest != 0 {
			t.Fatalf("%s confirmed %+v, want the pull-free joined revision", action, p)
		}
		if got := apitest.MarksOf(t, f.Database, f.Issue.Key); got != before+1 {
			t.Fatalf("%s left %d check settlement marks, want %d", action, got, before+1)
		}
	}
}

func pullFreeAttestationJoin(t *testing.T, additional ...map[string]any) (testserver.TaskSettlementFixture, string) {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	parts := []string{"left", "right"}
	f.SetPlan(t, append(attestationPlan(map[string]any{"id": "test", "role": "tester", "attests": parts, "needs": []string{"join"}}), additional...)...)
	for i, head := range []string{apitest.LifecycleNextHead, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"} {
		attempt := f.Take(t, parts[i], f.Team)
		worker := f.Worker(t, "session-pull-free-"+parts[i])
		f.ReportFor(t, attempt, f.ConfirmRevision(t, attempt, worker, head), worker,
			report.Facts{Summary: "Completed " + parts[i], Commit: head, Body: "{}"})
	}
	joined := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-pull-free-joiner")
	head := apitest.TaskWorkflowHead
	f.ReportFor(t, joined, f.ConfirmRevision(t, joined, joiner, head), joiner,
		report.Facts{Summary: "Joined the work", Commit: head, Body: "{}"})
	return f, joined
}
