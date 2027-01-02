//go:build testhooks

package mergebot_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestCarriedPullWaitsForTheFirstApprovalInTheProtectedGroup(t *testing.T) {
	assertPullWaitsForFirstApprovalInTheProtectedGroup(t, "fix/carried", "carried")
}

func TestExistingPullWaitsForTheFirstApprovalInTheProtectedGroup(t *testing.T) {
	assertPullWaitsForFirstApprovalInTheProtectedGroup(t, "deps/existing", "existing")
}

func TestOpeningPullWaitsForTheFirstApprovalInTheProtectedGroup(t *testing.T) {
	assertPullWaitsForFirstApprovalInTheProtectedGroup(t, "deps/opening", "opening")
}

func TestProducerPullWaitsForTheFirstApprovalInTheProtectedGroup(t *testing.T) {
	assertPullWaitsForFirstApprovalInTheProtectedGroup(t, "legion/producer", "producer")
}

func assertPullWaitsForFirstApprovalInTheProtectedGroup(t *testing.T, branch, source string) {
	t.Helper()
	t.Parallel()
	const number = 2
	r := newStagingRig(t)
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: len(r.group.Members)}
	ctx := t.Context()
	db := &store.Store{Pool: r.p}
	fixture := testserver.NewTaskWorkflowRigOnStore(t, db)
	fixture.ServeTaskPullIdentity(stagingRepo, number)
	project := core.LegionProjectOfForTest(fixture.Issue.Key)
	testserver.SetDefaultRepository(t, fixture.Handler, project, stagingRepo)
	head := strings.Repeat("a", 40)
	if source == "opening" {
		repositoryID, pullID := apitest.TestPullIDs(stagingRepo, number)
		fixture.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", stagingRepo, number), func(w http.ResponseWriter, _ *http.Request) {
			repo := map[string]any{"id": repositoryID, "full_name": stagingRepo}
			core.WriteJSON(w, http.StatusOK, map[string]any{
				"id": pullID, "number": number, "state": "open",
				"head": map[string]any{"ref": branch, "sha": head, "repo": repo},
				"base": map[string]any{"ref": "main", "repo": repo},
			})
		})
		opened := apitest.DecodeBody[struct {
			Key      string `json:"key"`
			Document string `json:"primary_artifact_id"`
		}](t, apitest.WantStatus(t, "open an issue from this exact pull request",
			apitest.KeyedRequest(t, fixture.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
				"project": project, "title": "Accept the opening pull",
				"spec":     "The existing change needs the project's design review.",
				"external": fmt.Sprintf("https://github.com/%s/pull/%d", stagingRepo, number), "force": true,
			}, "alice", uuid.NewString()), http.StatusCreated))
		if opened.Key == "" || opened.Document == "" {
			t.Fatal("the issue opened from the pull has no key or primary document")
		}
		fixture.Issue.Key, fixture.Issue.Document = opened.Key, opened.Document
	}
	issue, document := fixture.Issue.Key, fixture.Issue.Document
	if source == "producer" {
		branch = "legion/" + issue + ".work"
	}
	requireFirstApproval := func() {
		t.Helper()
		if source == "existing" {
			verification := apitest.UploadDocument(t, fixture.Handler, "/api/v1/issues/"+issue, "verification.md", "Review the evidence for this change.")
			apitest.ApproveVersion(t, fixture.Handler, verification.Artifact.ID, "alice", 1)
			apitest.WantStatus(t, "require Verification approval at the project level", apitest.DispatchRequest(t, fixture.Handler,
				http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"gated_steps": []string{"criteria"}}, "alice"), http.StatusOK)
			apitest.WantStatus(t, "publish the issue's Spec hold as its project daemon", fixture.Call(t, http.MethodPatch, "", fixture.Daemon, map[string]any{
				"design_gates": []map[string]any{{"step": "spec", "artifact_id": document, "holds": true}},
			}), http.StatusOK)
			return
		}
		apitest.WantStatus(t, "require the first Spec approval", apitest.DispatchRequest(t, fixture.Handler,
			http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"gated_steps": []string{"spec"}}, "alice"), http.StatusOK)
		t.Log("native approval fixture: project configured")
	}
	if source != "producer" {
		requireFirstApproval()
	}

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
	switch source {
	case "carried":
		testserver.ActivateTaskTeamIssue(t, fixture)
		t.Log("native approval fixture: issue active")
		attempt = importReviewForFirstApproval(t, fixture, pull, head)
	case "producer":
		attempt = submitProducerForFirstApproval(t, fixture, pull, head, requireFirstApproval)
	default:
		attempt = submitReviewForFirstApproval(t, fixture, pull, head, source == "opening")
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
	if source == "opening" {
		origin := workflow.OpeningGitHubReference.PullRequest()
		if origin == nil || origin.Repository != pull.Repository || origin.Number != pull.Number ||
			origin.RepositoryID != pull.RepositoryID || origin.PullID != pull.PullID {
			t.Fatalf("opening pull = %+v, want the provider identity of %+v", origin, pull)
		}
	}
	owned := workflow.MergeProducer(stagingRepo, number)
	produces := slices.ContainsFunc(workflow.Plan.Tasks, workflowstore.PlanTask.ProducesWork)
	if owned == nil || owned.ID != attempt || !owned.PassStands || owned.Report == nil || owned.Report.Commit != head ||
		produces != (source == "producer") || !workflow.OwnsMergeDuty(owned, observed) {
		t.Fatalf("native merge binding = %+v, want standing work %s of #%d at %s (producer=%t)", owned, attempt, number, head, produces)
	}

	t.Log("native approval fixture: exact merge binding read")
	r.b.Results = fixture.MergeGateReader().ResultsAt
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
		return left.Number == number && left.Head == head && left.Reason == "design_gate_not_open"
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
	if len(before.Members) == 0 {
		t.Fatal("the unapproved issue held the unrelated members too")
	}
	for _, member := range before.Members {
		if !slices.ContainsFunc(after.Members, func(kept mergebot.Member) bool { return sameMember(kept, member) }) {
			t.Fatalf("first approval displaced the unrelated member %+v", member)
		}
	}
	r.g.noRuns = true
	r.step(t)
	staging, _, staged, err := r.s.InFlightStaging(ctx, stagingRepo)
	if err != nil || !staged || !slices.EqualFunc(staging.Members, after.Members, sameMember) {
		history := r.all(t)
		verdicts := make([]mergebot.StagingVerdict, len(history))
		for i, recorded := range history {
			verdicts[i] = recorded.Verdict
		}
		t.Fatalf("the approved group did not keep staging while CI was pending: found=%t members=%d want=%d error=%v recorded verdicts=%v",
			staged, len(staging.Members), len(after.Members), err, verdicts)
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
		return left.Number == replacement.Number && left.Head == head && left.Reason == "issue_acceptance_not_passed"
	}) || slices.ContainsFunc(replaced.Members, func(member mergebot.Member) bool {
		return member.Number == replacement.Number
	}) {
		t.Fatalf("the issue link and identical head did not establish acceptance of the replacement pull: %+v", replaced)
	}
	t.Log("native approval decision: refused a different pull at the approved commit")

	const check = "manual-proof"
	const claim = "The pull request retains the reviewed commit."
	verification := apitest.UploadDocument(t, fixture.Handler, "/api/v1/issues/"+issue, "verification.md",
		`:::check{#`+check+` when="before_merge" branches="`+branch+`" surface="api" run="Read the pull request at the reviewed commit." negative_control="Move the pull request to a different commit."}`+
			"\n"+claim+"\n:::\n")
	checkVersion := 1
	if source == "existing" {
		checkVersion = 2
	}
	apitest.ApproveVersion(t, fixture.Handler, verification.Artifact.ID, "alice", checkVersion)
	withoutResult := readGroup()
	if !slices.ContainsFunc(withoutResult.LeftOut, func(left mergebot.LeftOut) bool {
		return left.Number == number && left.Head == head && left.Reason == "issue_results_not_passed"
	}) || slices.ContainsFunc(withoutResult.Members, func(member mergebot.Member) bool {
		return member.Number == number
	}) {
		t.Fatalf("the first design approval must not supply the missing manual check at the original head: %+v", withoutResult)
	}
	t.Log("native approval decision: refused an otherwise approved pull without its required result")

	if source == "existing" {
		apitest.RecordBranchResultAsPerson(t, fixture.Handler, issue, "alice",
			apitest.ResultBody(check, "pass", head, map[string]any{"run_branch": branch}))
		hasPull := func(group mergebot.Group) bool {
			return slices.ContainsFunc(group.Members, func(member mergebot.Member) bool {
				return member.Number == number && member.Head == head
			})
		}
		if passed := readGroup(); !hasPull(passed) {
			t.Fatalf("the recorded pass must qualify its pull at the reviewed commit: %+v", passed)
		}
		apitest.EditToVersion(t, fixture.Handler, verification.Artifact.ID, checkVersion+1, map[string]any{
			"op": "replace", "find": claim, "with": claim + " Its base branch must also match the approved branch.",
		})
		apitest.ApproveVersion(t, fixture.Handler, verification.Artifact.ID, "alice", checkVersion+1)
		changed := readGroup()
		if hasPull(changed) || !slices.ContainsFunc(changed.LeftOut, func(left mergebot.LeftOut) bool {
			return left.Number == number && left.Head == head && left.Reason == "issue_results_not_passed"
		}) {
			t.Fatalf("the old result must stop qualifying the same pull at the same commit when its check changes: %+v", changed)
		}
		t.Log("native approval decision: refused an obsolete pass after its required check changed at the same head")
	}

	if source == "carried" {
		repositoryID, pullID := apitest.TestPullIDs("another/repository", number)
		if repositoryID == pull.RepositoryID || pullID == pull.PullID {
			t.Fatal("the replacement fixture must differ in both immutable IDs")
		}
		at := time.Now().UTC()
		if err := delivery.UpsertPullRequestHead(ctx, r.p, nil, delivery.PullRequestHead{
			Repo: stagingRepo, Number: number, HeadRef: branch, HeadSHA: head, BaseRef: "main", State: "open",
			PullRepositoryID: repositoryID, PullRequestID: pullID,
			IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
			EventAt: &at, CheckedAt: &at, FromEvent: true,
		}); err != nil {
			t.Fatal(err)
		}
		apitest.VerifyFixturePullRepository(t, db, stagingRepo, number)
		observation, err := workflowstore.ReadTaskPullHead(ctx, r.p, stagingRepo, number)
		if err != nil || observation.Head != head || observation.RepositoryID != repositoryID || observation.PullRequestID != pullID ||
			observation.InRepository == nil || !*observation.InRepository {
			t.Fatalf("the replacement did not retain the name, number and head with new provider IDs: %+v, %v", observation, err)
		}
		results, err := r.b.Results(ctx, issue, head, stagingRepo, r.readiness.Snapshot.BaseSHA, number)
		if err != nil || !results.Read || results.AcceptancePassed {
			t.Fatalf("the replacement with the same name, number and head cannot use the original acceptance: %+v, %v", results, err)
		}
		group := readGroup()
		if !slices.ContainsFunc(group.LeftOut, func(left mergebot.LeftOut) bool {
			return left.Number == number && left.Head == head && left.Reason == "issue_acceptance_not_passed"
		}) || slices.ContainsFunc(group.Members, func(member mergebot.Member) bool { return member.Number == number }) {
			t.Fatalf("the protected group did not refuse the replacement for missing acceptance: %+v", group)
		}
		t.Log("native approval decision: refused new provider IDs at the same pull name and head")
	}
}

func submitProducerForFirstApproval(t *testing.T, fixture testserver.TaskWorkflowRig, pull report.ResultPullRequest, head string, requireFirstApproval func()) string {
	t.Helper()
	artifact := apitest.UploadVersionsTo(t, fixture.Handler, fixture.Issue.Key, "plan.md",
		":::plan_task{#work role=\"implementer\" merges=\"true\"}\nImplement the change.\n:::\n\n"+
			fmt.Sprintf(":::plan_task{#review role=\"reviewer\" attests=%q}\nReview the produced change.\n:::\n",
				"dispatch://"+fixture.Issue.Key+"/artifact/plan-md#b-work"))
	team := testserver.ActivateTaskTeam(t, fixture)
	architect := fixture.Worker(t, "session-architect")
	apitest.WantStatus(t, "select the authored producer and independent review",
		fixture.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), architect, map[string]any{
			"source": "owner", "plan_group": "owner", "generation": 1, "artifact_id": artifact, "version": 1,
			"tasks": []map[string]any{
				{"id": "work", "role": "implementer", "merges": true},
				{"id": "review", "role": "reviewer", "attests": []string{"work"}},
			},
		}), http.StatusOK)
	read := func() workflowstore.TaskWorkflow {
		return *testserver.ReadDependencyWorkflow(t, fixture).TaskWorkflow
	}
	implementation := testserver.TakeDispositionTask(t, fixture, apitest.TaskSlotIn(t, read(), "work"), team)
	worker := fixture.Worker(t, "session-implementation")
	binding := fixture.Confirm(t, implementation, team, worker)
	requireFirstApproval()
	apitest.WantStatus(t, "record the producer's result at the pull head",
		fixture.Submit(t, implementation, binding, worker, report.Facts{
			Summary: "Implemented the change.", Commit: head, PullRequest: &pull,
		}), http.StatusOK)
	check := testserver.TakeDispositionTask(t, fixture, apitest.TaskSlotIn(t, read(), "review"), team)
	reviewer := fixture.Worker(t, "session-independent-review")
	binding = fixture.Confirm(t, check, team, reviewer)
	apitest.WantStatus(t, "record the independent review at the produced head",
		fixture.Submit(t, check, binding, reviewer, report.Facts{
			Summary: "Reviewed the produced change.", Commit: head, Verdict: "pass",
		}), http.StatusOK)
	return implementation
}

func submitReviewForFirstApproval(t *testing.T, fixture testserver.TaskWorkflowRig, pull report.ResultPullRequest, head string, opening bool) string {
	t.Helper()
	observed, err := workflowstore.ReadTaskPullHead(t.Context(), fixture.Database.Pool, pull.Repository, pull.Number)
	if err != nil || observed.Head != head || observed.Issue != fixture.Issue.Key || observed.InRepository == nil ||
		!*observed.InRepository || observed.RepositoryID != pull.RepositoryID || observed.PullRequestID != pull.PullID {
		t.Fatalf("the existing pull is not ready to bind: head=%+v error=%v", observed, err)
	}
	t.Log("native approval fixture: bindable existing pull")
	var artifact string
	if !opening {
		artifact = apitest.UploadVersionsTo(t, fixture.Handler, fixture.Issue.Key, "plan.md",
			fmt.Sprintf(":::plan_task{#accept role=\"acceptance\" merges=\"true\" pull_request=%q}\nAccept the existing change.\n:::\n",
				fmt.Sprintf("https://github.com/%s/pull/%d", pull.Repository, pull.Number)))
	}
	team := testserver.ActivateTaskTeam(t, fixture)
	t.Log("native approval fixture: issue active")
	worker := fixture.Worker(t, "session-architect")
	if opening {
		startDefaultOpeningReview(t, fixture, team, pull, head)
	} else {
		planID := uuid.NewString()
		apitest.WantStatus(t, "select the authored acceptance plan as the issue's architect",
			fixture.Call(t, http.MethodPut, "/plans/"+planID, worker, map[string]any{
				"source": "owner", "generation": 1, "plan_group": "owner", "artifact_id": artifact, "version": 1,
				"tasks": []map[string]any{{
					"id": "accept", "role": "acceptance", "merges": true,
					"repository": pull.Repository, "pull_request": pull.Number,
				}},
			}), http.StatusOK)
		if selected := testserver.ReadDependencyWorkflow(t, fixture).Plan; selected == nil || selected.ID != planID || selected.Source != "owner" ||
			selected.ArtifactID == nil || *selected.ArtifactID != artifact || selected.Version == nil || *selected.Version != 1 {
			t.Fatalf("selected plan = %+v, want the architect's version 1 of the acceptance document", selected)
		}
		t.Log("native approval fixture: authored plan selected")
	}
	snapshot := testserver.ReadDependencyWorkflow(t, fixture)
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

func startDefaultOpeningReview(t *testing.T, fixture testserver.TaskWorkflowRig, team string, pull report.ResultPullRequest, head string) {
	t.Helper()
	custody := testserver.ReadDependencyWorkflow(t, fixture).PlanCustody
	if custody == nil || custody.Attempt == "" {
		t.Fatalf("the opening team's plan task is not held: %+v", custody)
	}
	id := uuid.NewString()
	apitest.WantStatus(t, "select the check-only opening default",
		fixture.Call(t, http.MethodPut, "/plans/"+id, fixture.Daemon, map[string]any{
			"source": "default", "plan_group": "default", "generation": 1,
			"plan_attempt": custody.Attempt, "architect_session": "session-architect",
			"tasks": []map[string]any{
				{"id": "review", "role": "reviewer"},
				{"id": "accept", "role": "acceptance", "needs": []string{"review"}, "merges": true,
					"repository": pull.Repository, "pull_request": pull.Number},
			},
		}), http.StatusOK)
	selected := testserver.ReadDependencyWorkflow(t, fixture)
	if selected.Plan == nil || selected.Plan.ID != id || selected.Plan.Source != "default" {
		t.Fatalf("selected plan = %+v, want the check-only default", selected.Plan)
	}
	attempt := testserver.TakeDispositionTask(t, fixture, apitest.TaskSlotIn(t, *selected.TaskWorkflow, "review"), team)
	worker := fixture.Worker(t, "session-opening-review")
	binding := uuid.NewString()
	confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the default review without naming a pull",
		fixture.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, fixture.Daemon, report.Binding{
			TeamRun: team, BindingID: binding, Session: worker.Token, AgentKey: worker.Token, ReadinessRevision: fixture.LaunchRevision(t, attempt),
		}), http.StatusOK))
	if place := confirmed.Placement; place == nil || place.Repository != pull.Repository || place.PullRequest != pull.Number ||
		place.RepositoryID != pull.RepositoryID || place.PullID != pull.PullID || place.Revision != head {
		t.Fatalf("default review placement = %+v, want the exact opening pull at %s", place, head)
	}
	apitest.WantStatus(t, "record the default review at its implicit pull",
		fixture.Submit(t, attempt, binding, worker, report.Facts{Summary: "Reviewed the opening change.", Verdict: "pass", Commit: head}), http.StatusOK)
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
					"repository": pull.Repository, "pull_request": pull.Number, "revision": head}}},
			"report": report.Receipt{ID: uuid.NewString(), Issue: fixture.Issue.Key, Run: attempt, Launch: 1, Session: worker.Token,
				Status: report.Applied, Facts: report.Facts{Summary: "Reviewed the carried change.", Verdict: "pass", Commit: head, PullRequest: &pull}},
		}},
	}
	apitest.CheckImportReceipt(t, fixture.Call(t, http.MethodPut, "/workflow/import", fixture.Daemon, input), importID, plan, 1)
	apitest.CheckImportReceipt(t, fixture.Call(t, http.MethodPut, "/workflow/import", fixture.Daemon, input), importID, plan, 0)
	t.Log("native approval fixture: exact import replay kept one receipt")
	return attempt
}
