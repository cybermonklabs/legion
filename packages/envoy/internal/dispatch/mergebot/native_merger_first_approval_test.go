//go:build testhooks

package mergebot_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestCarriedPullWaitsForTheFirstApprovalInTheProtectedGroup(t *testing.T) {
	assertPullWaitsForFirstApprovalInTheProtectedGroup(t, "fix/carried", true)
}

func TestExistingPullWaitsForTheFirstApprovalInTheProtectedGroup(t *testing.T) {
	assertPullWaitsForFirstApprovalInTheProtectedGroup(t, "deps/existing", false)
}

func assertPullWaitsForFirstApprovalInTheProtectedGroup(t *testing.T, branch string, carried bool) {
	t.Helper()
	t.Parallel()
	const number = 2
	r := newStagingRig(t)
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: len(r.group.Members)}
	ctx := t.Context()
	db := &store.Store{Pool: r.p}
	fixture := testserver.NewTaskWorkflowRigOnStore(t, db)
	issue, document := fixture.Issue.Key, fixture.Issue.Document
	project := core.LegionProjectOfForTest(issue)
	fixture.ServeTaskPullIdentity(stagingRepo, number)
	testserver.SetDefaultRepository(t, fixture.Handler, project, stagingRepo)
	apitest.WantStatus(t, "require the first Spec approval", apitest.DispatchRequest(t, fixture.Handler,
		http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"gated_steps": []string{"spec"}}, "alice"), http.StatusOK)
	t.Log("native approval fixture: project configured")

	head := strings.Repeat("a", 40)
	observe := func(pullNumber int, branch string) report.ResultPullRequest {
		t.Helper()
		pulls := r.readiness.Snapshot.PullRequests
		pr := &pulls[slices.IndexFunc(pulls, func(pr mergewindow.PullRequest) bool { return pr.Number == pullNumber })]
		pr.Head, pr.FactsHead, pr.ChecksHead = head, head, head
		pr.HeadRef, pr.StoredHeadRef = branch, branch
		pr.Rank.HasIssue, pr.Rank.IssueKey = true, issue
		setStagingGitHubInputs(pr, r.readiness.Snapshot.BaseSHA)
		for i := range r.readiness.Evaluation.Admissions {
			if r.readiness.Evaluation.Admissions[i].Number == pullNumber {
				r.readiness.Evaluation.Admissions[i].Head = head
			}
		}
		repositoryID, pullID := apitest.TestPullIDs(stagingRepo, pullNumber)
		if err := delivery.UpsertPullRequestHead(ctx, r.p, nil, delivery.PullRequestHead{
			Repo: stagingRepo, Number: pullNumber, HeadRef: branch, HeadSHA: head, BaseRef: pr.BaseRef, State: "open",
			PullRepositoryID: repositoryID, PullRequestID: pullID, VerifiedHeadRepository: stagingRepo,
			IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
		}); err != nil {
			t.Fatal(err)
		}
		apitest.VerifyFixturePullRepository(t, db, stagingRepo, pullNumber)
		return report.ResultPullRequest{Repository: stagingRepo, Number: pullNumber, RepositoryID: repositoryID, PullID: pullID}
	}
	pull := observe(number, branch)
	t.Log("native approval fixture: pull observed")
	var attempt string
	if carried {
		testserver.ActivateTaskTeamIssue(t, fixture)
		t.Log("native approval fixture: issue active")
		attempt = importReviewForFirstApproval(t, fixture, pull, head)
	} else {
		attempt = submitReviewForFirstApproval(t, fixture, pull, head)
	}
	t.Log("native approval fixture: review saved")
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, r.p, issue)
	if err != nil {
		t.Fatal(err)
	}
	observed := workflow.Pull(stagingRepo, number)
	if observed == nil || observed.RepositoryID != pull.RepositoryID || observed.PullID != pull.PullID || observed.Head != head {
		t.Fatalf("observed pull = %+v, want #%d with its provider identity at %s", observed, number, head)
	}
	t.Log("native approval fixture: exact observation read")
	owned := workflow.MergeProducer(stagingRepo, number)
	if owned == nil || owned.ID != attempt || !owned.PassStands || owned.Report == nil || owned.Report.Commit != head ||
		slices.ContainsFunc(workflow.Plan.Tasks, workflowstore.PlanTask.ProducesWork) || !workflow.OwnsMergeDuty(owned, observed) {
		t.Fatalf("native merge binding = %+v, want standing review %s of #%d at %s without implementation", owned, attempt, number, head)
	}
	t.Log("native approval fixture: exact merge binding read")
	r.b.Results = apidelivery.NewGateReader(*api.ServerDepsForTest(fixture.Served), nil).ResultsAt
	checks, err := r.b.Results(ctx, issue, head, stagingRepo, r.readiness.Snapshot.BaseSHA, number)
	if err == nil {
		t.Log("native approval fixture: results read")
	}
	if err != nil || !checks.Read || !checks.AcceptancePassed || len(checks.Failing) != 0 {
		t.Fatalf("merge results before the design gate = %+v, %v; the selected check's exact head must otherwise be eligible", checks, err)
	}
	t.Log("native approval fixture: exact head otherwise eligible")
	readGroup := func() mergebot.Group {
		t.Helper()
		r.judgeWindow(t)
		recheckGroup(t, r)
		group, found, err := r.s.LastGroup(ctx, stagingRepo)
		if err != nil || !found {
			t.Fatalf("protected group's read: found=%t, err=%v", found, err)
		}
		return group
	}
	before := readGroup()
	denied := slices.ContainsFunc(before.LeftOut, func(left mergebot.LeftOut) bool {
		return left.Number == number && left.Head == head && left.Reason == mergebot.LeftOutDesignGateNotOpen
	})
	if !denied || slices.ContainsFunc(before.Members, func(member mergebot.Member) bool { return member.Number == number }) {
		t.Errorf("unapproved native pull must be held for design before admission: %+v", before)
	} else {
		t.Log("native approval decision: refused before first approval")
	}
	if got := apitest.ReviewDocument(t, fixture.Handler, document, "alice", "approved", ""); got.Version != 1 || got.State != "approved" {
		t.Fatalf("the first approval did not commit as version 1: %+v", got)
	}
	after := readGroup()
	if !slices.ContainsFunc(after.Members, func(member mergebot.Member) bool { return member.Number == number && member.Head == head }) {
		t.Fatalf("the approved native pull must join the protected group at its original head: %+v", after)
	}
	t.Log("native approval decision: admitted after first approval")
	sameMember := func(a, b mergebot.Member) bool { return a.Number == b.Number && a.Head == b.Head }
	r.step(t)
	staging, _, staged, err := r.s.InFlightStaging(ctx, stagingRepo)
	if err != nil || !staged || !slices.EqualFunc(staging.Members, after.Members, sameMember) {
		t.Fatalf("the approved group did not start staging: staging=%+v found=%t error=%v", staging, staged, err)
	}
	draft := testserver.EditSpec(t, fixture.Handler, issue, []map[string]any{{
		"op": "insert", "after": "end", "markdown": "Background for the person reading the Done question.",
	}})
	if draft.Number != 2 {
		t.Fatalf("the unrelated edit wrote version %d, want a new draft numbered 2", draft.Number)
	}
	withDraft := readGroup()
	if !slices.EqualFunc(after.Members, withDraft.Members, sameMember) {
		t.Fatalf("unrelated draft changed the protected group's ordered subjects: before=%+v after=%+v", after.Members, withDraft.Members)
	}
	r.step(t)
	still, _, inFlight, err := r.s.InFlightStaging(ctx, stagingRepo)
	if err != nil || !inFlight || still.ID != staging.ID || !slices.EqualFunc(still.Members, staging.Members, sameMember) {
		t.Fatalf("unrelated draft changed the live staging: before=%+v after=%+v found=%t error=%v", staging, still, inFlight, err)
	}
	t.Log("native approval decision: same staging after unrelated draft")

	const replacementNumber = 3
	replacement := observe(replacementNumber, "fix/unbound-at-same-commit")
	replaced := readGroup()
	if !slices.ContainsFunc(replaced.LeftOut, func(left mergebot.LeftOut) bool {
		return left.Number == replacement.Number && left.Head == head && left.Reason == mergebot.LeftOutIssueAcceptanceNotPassed
	}) || slices.ContainsFunc(replaced.Members, func(member mergebot.Member) bool {
		return member.Number == replacement.Number
	}) {
		t.Fatalf("the issue link and identical head did not establish acceptance of the replacement pull: %+v", replaced)
	}
	t.Log("native approval decision: refused a different pull at the approved commit")

	const check = "manual-proof"
	verification := apitest.UploadDocument(t, fixture.Handler, "/api/v1/issues/"+issue, "verification.md",
		`:::check{#`+check+` when="before_merge" branches="`+branch+`" surface="api" run="Read the pull request at the reviewed commit." negative_control="Move the pull request to a different commit."}`+
			"\nThe pull request retains the reviewed commit.\n:::\n")
	apitest.ApproveVersion(t, fixture.Handler, verification.Artifact.ID, "alice", 1)
	withoutResult := readGroup()
	if !slices.ContainsFunc(withoutResult.LeftOut, func(left mergebot.LeftOut) bool {
		return left.Number == number && left.Head == head && left.Reason == mergebot.LeftOutIssueResultsNotPassed
	}) || slices.ContainsFunc(withoutResult.Members, func(member mergebot.Member) bool {
		return member.Number == number
	}) {
		t.Fatalf("the first design approval must not supply the missing manual check at the original head: %+v", withoutResult)
	}
	t.Log("native approval decision: refused an otherwise approved pull without its required result")
}

func submitReviewForFirstApproval(t *testing.T, fixture testserver.TaskWorkflowRig, pull report.ResultPullRequest, head string) string {
	t.Helper()
	observed, err := workflowstore.ReadTaskPullHead(t.Context(), fixture.Database.Pool, pull.Repository, pull.Number)
	if err != nil || observed.Head != head || observed.Issue != fixture.Issue.Key || observed.InRepository == nil ||
		!*observed.InRepository || observed.RepositoryID != pull.RepositoryID || observed.PullRequestID != pull.PullID {
		t.Fatalf("the existing pull is not ready to bind: head=%+v error=%v", observed, err)
	}
	t.Log("native approval fixture: bindable existing pull")
	team := testserver.ActivateTaskTeam(t, fixture)
	t.Log("native approval fixture: issue active")
	worker := fixture.Worker(t, "session-architect")
	planID := uuid.NewString()
	artifact := apitest.UploadVersionsTo(t, fixture.Handler, fixture.Issue.Key, "plan.md",
		fmt.Sprintf(":::plan_task{#accept role=\"acceptance\" merges=\"true\" pull_request=%q}\nAccept the existing change.\n:::\n",
			fmt.Sprintf("https://github.com/%s/pull/%d", pull.Repository, pull.Number)))
	apitest.WantStatus(t, "select the authored acceptance plan as the issue's architect",
		fixture.Call(t, http.MethodPut, "/plans/"+planID, worker, map[string]any{
			"source": "owner", "generation": 1, "plan_group": "owner", "artifact_id": artifact, "version": 1,
			"tasks": []map[string]any{{
				"id": "accept", "role": "acceptance", "merges": true,
				"repository": pull.Repository, "pull_request": pull.Number,
			}},
		}), http.StatusOK)
	snapshot := testserver.ReadDependencyWorkflow(t, fixture)
	if selected := snapshot.TaskWorkflow.Plan; selected == nil || selected.ID != planID || selected.Source != "owner" ||
		selected.Document == nil || selected.Document.ArtifactID != artifact || selected.Document.Version != 1 {
		t.Fatalf("selected plan = %+v, want the architect's version 1 of the acceptance document", selected)
	}
	t.Log("native approval fixture: authored plan selected")
	attempt := testserver.TakeDispositionTask(t, fixture, apitest.TaskSlotIn(t, *snapshot.TaskWorkflow, "accept"), team)
	t.Log("native approval fixture: attempt taken")
	binding := uuid.NewString()
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm acceptance on the bound existing pull",
		fixture.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, fixture.Daemon, report.Binding{
			TeamRun: team, BindingID: binding, Session: worker.Token, AgentKey: worker.Token,
			Repository: pull.Repository, PullRequest: pull.Number, Revision: head,
			ReadinessRevision: fixture.LaunchRevision(t, attempt),
		}), http.StatusOK))
	if place := confirmed.Placement; place == nil || place.Repository != pull.Repository || place.PullRequest != pull.Number ||
		place.RepositoryID != pull.RepositoryID || place.PullID != pull.PullID || place.Revision != head {
		t.Fatalf("confirmed placement = %+v, want the exact existing pull at %s", place, head)
	}
	t.Log("native approval fixture: launch confirmed")
	submission := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
		Summary: "Accepted the existing change.", Verdict: "pass", Commit: head,
	}}
	key := uuid.NewString()
	submit := func() report.Receipt {
		t.Helper()
		return apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record the acceptance of the existing pull",
			fixture.Serve(fixture.ReportRequest(t, attempt, worker, submission, key)), http.StatusOK))
	}
	first := submit()
	if replay := submit(); !first.ForLaunch(fixture.Issue.Key, attempt, 1, worker.Token) || replay.ID != first.ID {
		t.Fatalf("acceptance replay changed the receipt: first=%+v replay=%+v", first, replay)
	}
	t.Log("native approval fixture: exact acceptance replay kept one receipt")
	return attempt
}

func importReviewForFirstApproval(t *testing.T, fixture testserver.TaskWorkflowRig, pull report.ResultPullRequest, head string) string {
	t.Helper()
	worker := fixture.Worker(t, "carried-reviewer")
	team, importID, plan, attempt := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	input := map[string]any{
		"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": plan, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "review", "role": "reviewer", "type": "review", "merges": true},
		}},
		"attempts": []map[string]any{{
			"id": attempt, "task": "review", "team_run": team, "current": true, "decision": "pass",
			"launches": []map[string]any{{"number": 1, "session": worker.Token, "retired": true, "binding_id": uuid.NewString(),
				"agent_key": "legion-reviewer", "placement": map[string]any{"workspace": "issue", "place_key": "legion/" + fixture.Issue.Key,
					"repository": pull.Repository, "pull_request": pull.Number, "revision": head, "repository_id": pull.RepositoryID, "pull_id": pull.PullID}}},
			"report": report.Receipt{ID: uuid.NewString(), Issue: fixture.Issue.Key, Run: attempt, Launch: 1, Session: worker.Token,
				Status: report.Applied, Facts: report.Facts{Summary: "Reviewed the carried change.", Verdict: "pass", Commit: head, PullRequest: &pull}},
		}},
	}
	apitest.CheckImportReceipt(t, fixture.Call(t, http.MethodPut, "/workflow/import", fixture.Daemon, input), importID, plan, 1)
	apitest.CheckImportReceipt(t, fixture.Call(t, http.MethodPut, "/workflow/import", fixture.Daemon, input), importID, plan, 0)
	t.Log("native approval fixture: exact import replay kept one receipt")
	return attempt
}
