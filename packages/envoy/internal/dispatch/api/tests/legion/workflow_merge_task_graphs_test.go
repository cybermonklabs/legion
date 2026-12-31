//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// mergeTaskGraph drives a plan with named merge tasks through Dispatch's plan, take, launch,
// report and pull request routes, as the daemon and GitHub do.
type mergeTaskGraph struct {
	testserver.TaskSettlementFixture
	t      *testing.T
	doc    string
	planID string
}

const mergeGraphLanded = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func newMergeTaskGraph(t *testing.T, markdown string) *mergeTaskGraph {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString(),
		Settler: api.NewCheckStatesSettlerForTest(*api.ServerDepsForTest(rig.Served), nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})}
	if _, err := f.Database.Pool.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}
	f.Github.Answer(http.MethodGet, "/repos/"+apitest.SettlementRepo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{
			"ref": "refs/heads/main", "object": map[string]string{"type": "commit", "sha": apitest.LifecycleNextHead},
		})
	})
	doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", markdown)
	return &mergeTaskGraph{TaskSettlementFixture: f, t: t, doc: doc.ID, planID: uuid.NewString()}
}

func (g *mergeTaskGraph) selectPlan(version int, tasks ...map[string]any) model.PlanRecord {
	g.t.Helper()
	return apitest.DecodeBody[model.PlanRecord](g.t, apitest.WantStatus(g.t, "select the authored plan",
		g.Call(g.t, http.MethodPut, "/plans/"+g.planID, g.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": g.doc, "version": version, "merge_mode": "explicit", "tasks": tasks,
		}), http.StatusOK))
}

func (g *mergeTaskGraph) slot(id string) workflowstore.TaskSlot {
	g.t.Helper()
	return apitest.TaskSlotIn(g.t, g.Workflow(g.t), id)
}

func (g *mergeTaskGraph) request(slot workflowstore.TaskSlot) report.TaskTake {
	return report.TaskTake{TeamRun: g.Team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs}
}

func (g *mergeTaskGraph) take(slot workflowstore.TaskSlot, request report.TaskTake) *httptest.ResponseRecorder {
	return g.Call(g.t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", g.Daemon, request)
}

func (g *mergeTaskGraph) grant(slot workflowstore.TaskSlot, request report.TaskTake) report.TaskGrant {
	g.t.Helper()
	answer := apitest.DecodeBody[report.TaskGrant](g.t, apitest.WantStatus(g.t, "take "+slot.ID, g.take(slot, request), http.StatusOK))
	if answer.Attempt == "" || answer.Task != slot.Key || answer.TeamRun != g.Team {
		g.t.Fatalf("take %s returned a different grant: %+v", slot.Key, answer)
	}
	return answer
}

// start takes the ready task with the inputs Dispatch shows for it.
func (g *mergeTaskGraph) start(id string) (workflowstore.TaskSlot, report.TaskGrant) {
	g.t.Helper()
	slot := g.slot(id)
	if !slot.Ready {
		g.t.Fatalf("%s is not ready to start: %+v", id, slot)
	}
	return slot, g.grant(slot, g.request(slot))
}

// requireWaiting shows that the task has no grant and no ready inputs, and that a take is refused.
func (g *mergeTaskGraph) requireWaiting(phase string, ids ...string) {
	g.t.Helper()
	for _, id := range ids {
		slot := g.slot(id)
		if slot.Ready || slot.Attempt != "" || len(slot.DependencyInputs) != 0 {
			g.t.Fatalf("%s: %s should wait with no grant or inputs: %+v", phase, id, slot)
		}
		apitest.RequireRefused(g.t, g.take(slot, g.request(slot)), http.StatusConflict, "RUN_REPORT_CONFLICT")
	}
}

// launch confirms the first launch of the grant in a worktree and returns its binding and checkout.
func (g *mergeTaskGraph) launch(grant report.TaskGrant, worker testserver.TourCaller) (string, *report.Placement) {
	g.t.Helper()
	binding := uuid.NewString()
	confirmation := apitest.DecodeBody[report.Confirmation](g.t, apitest.WantStatus(g.t, "confirm "+grant.Task,
		g.Call(g.t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+apitest.DurableReportBind, g.Daemon, report.Binding{
			TeamRun: g.Team, Session: worker.Token, BindingID: binding, ReadinessRevision: g.LaunchRevision(g.t, grant.Attempt),
		}), http.StatusOK))
	return binding, confirmation.Placement
}

// launchOn confirms the first launch of the attempt on the pull request at head.
func (g *mergeTaskGraph) launchOn(attempt string, worker testserver.TourCaller, number int, head string) string {
	g.t.Helper()
	binding := uuid.NewString()
	apitest.WantStatus(g.t, "confirm "+attempt+" on #"+strconv.Itoa(number),
		g.Call(g.t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, g.Daemon, report.Binding{
			TeamRun: g.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding, Repository: apitest.SettlementRepo,
			PullRequest: number, Revision: head, ReadinessRevision: g.LaunchRevision(g.t, attempt),
		}), http.StatusOK)
	return binding
}

// publishPull settles check states for one pull request at head, as the check settler does.
func (g *mergeTaskGraph) publishPull(number int, head string, states ...api.CheckStateAtForTest) {
	g.t.Helper()
	set := *api.NewHeadStatesForTest(api.HeadStatesFieldsForTest{Repo: apitest.SettlementRepo, Head: head, PullRequests: []int{number}, States: states})
	for _, state := range states {
		*api.HeadStatesChecksForTest(&set) = append(*api.HeadStatesChecksForTest(&set), *api.CheckStateAtCheckForTest(&state))
	}
	if _, err := api.CheckStatesSettlerPublishForTest(g.Settler, g.t.Context(), g.Issue.Key, nil, 0, *api.NewCheckStatesComputedForTest(api.CheckStatesComputedFieldsForTest{
		Artifact: &g.Issue.Document, PullScopeOwed: g.ScopeMarks(g.t), Heads: []api.HeadStatesForTest{set},
	})); err != nil {
		g.t.Fatal(err)
	}
}

// carry records the gate's verified join: the joined pull request's head holds the receipt's commit.
func (g *mergeTaskGraph) carry(receipt string, number int, head string) {
	g.t.Helper()
	apitest.SeedExec(g.t, g.Database, "record the verified join of the receipt on the joined head", `
		insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
		values ($1, $2::uuid, $3, $4, 'main', $5, $6)`, g.Issue.Key, receipt, apitest.SettlementRepo, number, strings.Repeat("b", 40), head)
}

// retro returns the generated retro slot that serves the task key.
func (g *mergeTaskGraph) retro(serves string) (workflowstore.TaskSlot, bool) {
	g.t.Helper()
	for _, slot := range g.Workflow(g.t).Tasks {
		if slot.Role == "retro" && slot.Serves != nil && *slot.Serves == serves {
			return slot, true
		}
	}
	return workflowstore.TaskSlot{}, false
}

func (g *mergeTaskGraph) pull(number int) report.ResultPullRequest {
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)
	return report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: number, RepositoryID: repositoryID, PullID: pullID}
}

// observePull records GitHub's state of the issue's pull request at head; a merge names its commit.
func (g *mergeTaskGraph) observePull(number int, head, base, merge string) {
	g.t.Helper()
	now := time.Now()
	pull := apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.SettlementRepo, Number: number, HeadSHA: head, HeadRef: "legion/" + g.Issue.Key,
		BaseRef: base, IssueKey: &g.Issue.Key, AttributionSource: "branch", AttributionComplete: true,
		State: "open", EventAt: &now, CheckedAt: &now, VerifiedHeadRepository: apitest.SettlementRepo,
	})
	if merge != "" {
		pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &now
	}
	if err := delivery.UpsertPullRequestHead(g.t.Context(), g.Database.Pool, api.ServerDepsForTest(g.Served).Events, pull); err != nil {
		g.t.Fatal(err)
	}
}

// finalized returns the recorded protected finalization of the pull request's merge.
func (g *mergeTaskGraph) finalized(number int, head, merge string) string {
	g.t.Helper()
	var evidence string
	if err := g.Database.Pool.QueryRow(g.t.Context(), `select id::text from events where issue_key = $1 and type = $2
		and payload @> jsonb_build_object('repository', $3::text, 'number', $4::int, 'head', $5::text,
			'merge', $6::text, 'state', 'merged', 'base', 'main', 'protected', true)`,
		g.Issue.Key, delivery.FinalizedEventType, apitest.SettlementRepo, number, head, merge).Scan(&evidence); err != nil {
		g.t.Fatalf("read the protected finalization of #%d at %s: %v", number, head, err)
	}
	return evidence
}

// attempts counts the attempts and launches of the task.
func (g *mergeTaskGraph) attempts(key string) (int, int) {
	g.t.Helper()
	var attempts, launches int
	for _, attempt := range g.Workflow(g.t).Attempts {
		if attempt.TaskKey == key {
			attempts++
			launches += len(attempt.Launches)
		}
	}
	return attempts, launches
}

// Case 6 of the ordinary merge check: tester T needs the ready output of separately merging A
// and starts on A's report. A's merge task waits for T's pass. Ordinary producer N needs A's
// merge task and starts only on the protected delivery of A, once, despite a replay.
//
//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestATesterStartsOnTheReportWhileTheMergeWaitsForItsPass(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	g := newMergeTaskGraph(t, `:::plan_task{#work}
Implement the change.
:::

:::plan_task{#test}
Test the change.
:::

:::plan_task{#deliver merge_of="work"}
Merge the tested change.
:::

:::plan_task{#next workspace="worktree"}
Build on the delivered change.
:::
`)
	const head, number = apitest.TaskWorkflowHead, apitest.SettlementPull
	g.selectPlan(1,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}},
		map[string]any{"id": "deliver", "role": "merger", "merge_of": "work"},
		map[string]any{"id": "next", "role": "implementer", "needs": []string{"deliver"}},
	)
	g.requireWaiting("before the work reports", "test", "deliver", "next")

	g.observePull(number, head, "main", "")
	_, work := g.start("work")
	implementer := g.Worker(t, "session-tested-merge-work")
	pull := g.pull(number)
	reported := g.ReportFor(t, work.Attempt, g.ConfirmAt(t, work.Attempt, implementer, head), implementer,
		report.Facts{Summary: "The change is ready", Commit: head, Body: "{}", PullRequest: &pull})

	testSlot, test := g.start("test")
	if held := apitest.TaskAttemptIn(t, g.Workflow(t), test.Attempt); !slices.ContainsFunc(held.Inputs, func(input workflowstore.AttemptInput) bool {
		return input.Attempt == work.Attempt
	}) {
		t.Fatalf("the tester started without the reported work %s as its input: slot %+v, attempt %+v", work.Attempt, testSlot, held)
	}
	tester := g.Worker(t, "session-tested-merge-tester")
	testBinding := g.ConfirmAt(t, test.Attempt, tester, head)
	g.requireWaiting("while the tester runs", "deliver", "next")
	g.ReportReview(t, test.Attempt, testBinding, tester, "pass")
	if undecided := apitest.TaskAttemptIn(t, g.Workflow(t), test.Attempt); undecided.Decision != report.TaskWaiting {
		t.Fatalf("the tester's pass was decided before its checks were published: %+v", undecided)
	}
	g.requireWaiting("after the tester reports and before its pass counts", "deliver", "next")
	g.PublishAt(t, head, nil, *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "build", State: "yes", CiCase: "success", Version: 1}))
	standing := g.Workflow(t)
	if pass := apitest.TaskAttemptIn(t, standing, test.Attempt); !pass.PassStands || !slices.Contains(pass.Independent, work.Task) {
		t.Fatalf("the tester's pass does not count for the work: %+v", pass)
	}
	g.requireWaiting("after the tester passes and before delivery", "next")
	_, merge := g.start("deliver")
	merger := g.Worker(t, "session-tested-merge-merger")
	g.ConfirmAt(t, merge.Attempt, merger, head)
	g.requireWaiting("while the merge task runs", "next")

	g.observePull(number+1, head, "integration", apitest.LifecycleNextHead)
	g.requireWaiting("after a merge of the same head into a branch that is not protected", "next")
	testserver.WriteTaskCarryHead(t, g.TaskSettlementFixture, apitest.SettlementRepo, head, mergeGraphLanded)
	g.requireWaiting("with a protected pull row but no finalization record", "next")
	g.observePull(number, head, "main", mergeGraphLanded)
	evidence := g.finalized(number, head, mergeGraphLanded)
	want := report.TaskDependencyResult{Issue: g.Issue.Key, TaskKey: merge.Task, Attempt: work.Attempt,
		Repository: apitest.SettlementRepo, Revision: mergeGraphLanded, Evidence: evidence}
	ready := g.slot("next")
	if !ready.Ready || len(ready.DependencyInputs) != 1 || ready.DependencyInputs[0] != want {
		t.Fatalf("next received %+v, want the protected delivery %+v and not the report %s", ready, want, reported.ID)
	}
	request := g.request(ready)
	next := g.grant(ready, request)
	if _, place := g.launch(next, g.Worker(t, "session-tested-merge-next")); place == nil || place.Repository != apitest.SettlementRepo ||
		place.PullRequest != 0 || place.Revision != mergeGraphLanded || place.CheckoutRevision != mergeGraphLanded {
		t.Fatalf("next's checkout = %+v, want its worktree from the protected merge %s", place, mergeGraphLanded)
	}
	g.observePull(number, head, "main", mergeGraphLanded)
	if replayed := g.grant(ready, request); replayed != next {
		t.Fatalf("a replayed delivery and take changed grant %+v to %+v", next, replayed)
	}
	for _, task := range []string{work.Task, test.Task, merge.Task, next.Task} {
		if attempts, launches := g.attempts(task); attempts != 1 || launches != 1 {
			t.Fatalf("%s has %d attempts and %d launches after the replay, want one of each", task, attempts, launches)
		}
	}
}

// Case 7 of the ordinary merge check: the separately merging join N has a ready input from A, its
// own merge task and an independent review; A has its own independent review. After both reviews
// pass the retro starts and the merge task is ready, but nothing is delivered. A's CI job fails and
// A's fix reports a new commit. N joins the new input at a new head. The old reviews do not count
// there: the merge task waits for new reviews at the new heads, and the retro keeps its one attempt.
//
//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestAJoinWithAChangedInputNeedsANewReviewAndKeepsItsRetro(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	g := newMergeTaskGraph(t, `:::plan_task{#work}
Implement the input.
:::

:::plan_task{#work-review}
Review the input.
:::

:::plan_task{#join}
Join the input into the delivered change.
:::

:::plan_task{#review}
Review the joined change.
:::

:::plan_task{#deliver merge_of="join"}
Merge the reviewed join.
:::
`)
	const joinPull, workPull = apitest.SettlementPull, apitest.SettlementPull + 1
	firstWork, fixedWork := apitest.DeliveryHeadSHA(1), apitest.DeliveryHeadSHA(2)
	firstJoin, secondJoin := apitest.TaskWorkflowHead, apitest.DeliveryHeadSHA(3)
	g.selectPlan(1,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "work-review", "role": "reviewer", "attests": []string{"work"}},
		map[string]any{"id": "join", "role": "implementer", "needs": []string{"work"}},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"join"}},
		map[string]any{"id": "deliver", "role": "merger", "merge_of": "join"},
	)
	workRef, joinRef := g.pull(workPull), g.pull(joinPull)
	implementer, joiner, reviewer := g.Worker(t, "session-join-input"), g.Worker(t, "session-join-change"), g.Worker(t, "session-join-review")

	g.observePull(workPull, firstWork, "main", "")
	_, work := g.start("work")
	first := g.ReportFor(t, work.Attempt, g.launchOn(work.Attempt, implementer, workPull, firstWork), implementer,
		report.Facts{Summary: "The input is ready", Commit: firstWork, Body: "{}", PullRequest: &workRef})
	_, workReview := g.start("work-review")
	firstReview := g.ReportFor(t, workReview.Attempt, g.launchOn(workReview.Attempt, reviewer, workPull, firstWork), reviewer,
		report.Facts{Summary: "The input is correct", Verdict: "pass", Commit: firstWork, Body: "{}"})
	joinSlot, join := g.start("join")
	if len(joinSlot.DependencyInputs) != 1 || joinSlot.DependencyInputs[0].Attempt != work.Attempt || joinSlot.DependencyInputs[0].Revision != firstWork {
		t.Fatalf("the join started without the input's ready revision %s: %+v", firstWork, joinSlot)
	}
	g.observePull(joinPull, firstJoin, "main", "")
	g.ReportFor(t, join.Attempt, g.launchOn(join.Attempt, joiner, joinPull, firstJoin), joiner,
		report.Facts{Summary: "Joined the input", Commit: firstJoin, Body: "{}", PullRequest: &joinRef})
	g.carry(first.ID, joinPull, firstJoin)
	g.carry(firstReview.ID, joinPull, firstJoin)
	g.requireWaiting("before the join's review", "deliver")

	_, review := g.start("review")
	g.ReportFor(t, review.Attempt, g.launchOn(review.Attempt, reviewer, joinPull, firstJoin), reviewer,
		report.Facts{Summary: "The join is correct", Verdict: "pass", Commit: firstJoin, Body: "{}"})
	if held := g.slot("deliver"); !held.Ready || held.Attempt != "" || held.DeliveryReady == nil || *held.DeliveryReady {
		t.Fatalf("after the review the merge task should be ready and nothing delivered: %+v", held)
	}
	retroSlot, found := g.retro(join.Task)
	if !found || !retroSlot.Ready || retroSlot.Attempt != "" {
		t.Fatalf("the join's retro is not ready after its review: %+v (found %t)", retroSlot, found)
	}
	retro := g.grant(retroSlot, g.request(retroSlot))
	g.ConfirmAt(t, retro.Attempt, g.Worker(t, "session-join-retro"), firstJoin)
	requireOneRetro := func(phase string) {
		t.Helper()
		slot, found := g.retro(join.Task)
		if attempts, launches := g.attempts(retro.Task); !found || slot.Ready || slot.Attempt != retro.Attempt || attempts != 1 || launches != 1 {
			t.Fatalf("%s: the join's retro has %d attempts and %d launches, slot %+v; want its one launched attempt %s",
				phase, attempts, launches, slot, retro.Attempt)
		}
	}
	requireOneRetro("after the retro starts")

	g.publishPull(workPull, firstWork, *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{
		Check: "build", State: "no", Reason: "fail", CiCase: "failure", Version: 1}))
	failed := g.Workflow(t)
	if len(failed.CIFailures) != 1 || failed.CIFailures[0].Source != work.Attempt || failed.CIFailures[0].Head != firstWork {
		t.Fatalf("the input's failed CI job did not start one fix of the input: %+v", failed.CIFailures)
	}
	fix := failed.CIFailures[0].Fix
	if apitest.TaskSlotIn(t, failed, "work").Attempt != fix {
		t.Fatalf("the input's fix %s is not its current attempt: %+v", fix, apitest.TaskSlotIn(t, failed, "work"))
	}
	g.requireWaiting("after the input's CI job fails", "deliver")
	requireOneRetro("after the input's CI job fails")
	fixBinding := g.launchOn(fix, implementer, workPull, firstWork)
	g.observePull(workPull, fixedWork, "main", "")
	fixed := g.ReportFor(t, fix, fixBinding, implementer,
		report.Facts{Summary: "Fixed the input", Commit: fixedWork, Body: "{}", PullRequest: &workRef})
	g.requireWaiting("after the input's fix reports a new commit", "deliver")
	_, workReviewAgain := g.start("work-review")
	secondReview := g.ReportFor(t, workReviewAgain.Attempt, g.launchOn(workReviewAgain.Attempt, reviewer, workPull, fixedWork), reviewer,
		report.Facts{Summary: "The fixed input is correct", Verdict: "pass", Commit: fixedWork, Body: "{}"})

	rejoinSlot, rejoin := g.start("join")
	if rejoin.Attempt == join.Attempt || len(rejoinSlot.DependencyInputs) != 1 ||
		rejoinSlot.DependencyInputs[0].Attempt != fix || rejoinSlot.DependencyInputs[0].Revision != fixedWork {
		t.Fatalf("the join did not start again on the input's new revision %s: %+v", fixedWork, rejoinSlot)
	}
	rejoinBinding := g.launchOn(rejoin.Attempt, joiner, joinPull, firstJoin)
	g.observePull(joinPull, secondJoin, "main", "")
	g.ReportFor(t, rejoin.Attempt, rejoinBinding, joiner,
		report.Facts{Summary: "Joined the fixed input", Commit: secondJoin, Body: "{}", PullRequest: &joinRef})
	g.carry(fixed.ID, joinPull, secondJoin)
	g.carry(secondReview.ID, joinPull, secondJoin)
	if old := apitest.TaskAttemptIn(t, g.Workflow(t), review.Attempt); old.PassStands {
		t.Fatalf("the review at %s still counts for the join at %s: %+v", firstJoin, secondJoin, old)
	}
	g.requireWaiting("after the join changes and before a new review", "deliver")
	requireOneRetro("after the join changes")

	_, again := g.start("review")
	g.ReportFor(t, again.Attempt, g.launchOn(again.Attempt, reviewer, joinPull, secondJoin), reviewer,
		report.Facts{Summary: "The new join is correct", Verdict: "pass", Commit: secondJoin, Body: "{}"})
	_, merge := g.start("deliver")
	if source := apitest.TaskAttemptIn(t, g.Workflow(t), merge.Attempt); !slices.ContainsFunc(source.Inputs, func(input workflowstore.AttemptInput) bool {
		return input.Attempt == rejoin.Attempt
	}) || !slices.ContainsFunc(source.Inputs, func(input workflowstore.AttemptInput) bool { return input.Attempt == again.Attempt }) {
		t.Fatalf("the merge task started without the new join %s and its new review %s: %+v", rejoin.Attempt, again.Attempt, source)
	}
	requireOneRetro("after the merge task starts on the new join")
}

// mergeSelection is what a selected plan decides about separate delivery: the stored slots that
// merge separately, the generated duties, the visible slots that serve another task, and whether
// each producer's slot carries delivery readiness.
type mergeSelection struct {
	merging, generated, serving   []string
	sourceDelivery, otherDelivery bool
}

// Case 1 of the ordinary merge check, the merge selection. Producer B reports the same commit on
// the same pull request in four plans: with and without merge task M, and with and without an
// independent checker of B. Another independent producer reports a commit without a merge task.
// Only the plans with M deliver B separately. Adding or removing the checker selects no merge, and
// the checker starts on B's report in either plan. Without M, C needs B and starts on B's report.
//
//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestOnlyANamedMergeTaskSelectsASeparateDelivery(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	const head, otherHead, number = apitest.TaskWorkflowHead, "9999999999999999999999999999999999999999", apitest.SettlementPull
	run := func(t *testing.T, merge, checker bool) mergeSelection {
		t.Helper()
		markdown := ":::plan_task{#work}\nImplement B.\n:::\n\n:::plan_task{#other}\nImplement another change.\n:::\n\n" +
			":::plan_task{#consume}\nUse B.\n:::\n"
		need := "work"
		tasks := []map[string]any{
			{"id": "work", "role": "implementer"},
			{"id": "other", "role": "implementer"},
		}
		if checker {
			markdown += "\n:::plan_task{#check}\nCheck B.\n:::\n"
			tasks = append(tasks, map[string]any{"id": "check", "role": "reviewer", "attests": []string{"work"}})
		}
		if merge {
			markdown += "\n:::plan_task{#deliver merge_of=\"work\"}\nMerge B.\n:::\n"
			tasks = append(tasks, map[string]any{"id": "deliver", "role": "merger", "merge_of": "work"})
			need = "deliver"
		}
		tasks = append(tasks, map[string]any{"id": "consume", "role": "implementer", "needs": []string{need}})
		g := newMergeTaskGraph(t, markdown)
		g.selectPlan(1, tasks...)

		g.observePull(number, head, "main", "")
		pull := g.pull(number)
		_, work := g.start("work")
		implementer := g.Worker(t, "session-selection-work")
		reported := g.ReportFor(t, work.Attempt, g.ConfirmAt(t, work.Attempt, implementer, head), implementer,
			report.Facts{Summary: "B is ready", Commit: head, Body: "{}", PullRequest: &pull})
		_, other := g.start("other")
		producer := g.Worker(t, "session-selection-other")
		g.ReportFor(t, other.Attempt, g.launchOn(other.Attempt, producer, 0, apitest.LifecycleNextHead), producer,
			report.Facts{Summary: "The other change is ready", Commit: otherHead, Body: "{}"})
		if checker {
			_, check := g.start("check")
			if held := apitest.TaskAttemptIn(t, g.Workflow(t), check.Attempt); !slices.ContainsFunc(held.Inputs, func(input workflowstore.AttemptInput) bool {
				return input.Attempt == work.Attempt
			}) {
				t.Fatalf("the checker did not start on B's report %s: %+v", work.Attempt, held)
			}
			reviewer := g.Worker(t, "session-selection-check")
			g.ReportReview(t, check.Attempt, g.ConfirmAt(t, check.Attempt, reviewer, head), reviewer, "pass")
		}
		if merge {
			g.requireWaiting("while M has not delivered B", "consume")
		} else {
			ready, consume := g.start("consume")
			want := report.TaskDependencyResult{Issue: g.Issue.Key, TaskKey: work.Task, Attempt: work.Attempt,
				Repository: apitest.SettlementRepo, Revision: head, Evidence: reported.ID}
			if len(ready.DependencyInputs) != 1 || ready.DependencyInputs[0] != want || consume.Attempt == "" {
				t.Fatalf("without M, C should start on B's report %+v: %+v", want, ready)
			}
		}

		var selection mergeSelection
		rows, err := g.Database.Pool.Query(t.Context(), `select task_key, merges from workflow_task_slots where issue_key = $1 order by task_key`, g.Issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			var merges bool
			if err := rows.Scan(&key, &merges); err != nil {
				t.Fatal(err)
			}
			if merges {
				selection.merging = append(selection.merging, strings.TrimPrefix(key, g.Issue.Key+"/"))
			}
			if strings.HasPrefix(key, "generated/") {
				selection.generated = append(selection.generated, strings.ReplaceAll(key, g.Issue.Key+"/", ""))
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		view := g.Workflow(t)
		for _, slot := range view.Tasks {
			if slot.Serves != nil {
				selection.serving = append(selection.serving, slot.Role+"->"+strings.TrimPrefix(*slot.Serves, g.Issue.Key+"/"))
			}
		}
		slices.Sort(selection.serving)
		selection.sourceDelivery = apitest.TaskSlotIn(t, view, "work").DeliveryReady != nil
		selection.otherDelivery = apitest.TaskSlotIn(t, view, "other").DeliveryReady != nil
		return selection
	}
	key := func(id string) string { return "plan-md#" + id + "@1" }
	separate := mergeSelection{merging: []string{key("work")}, generated: []string{"generated/retro/1/" + key("work")},
		serving: []string{"merger->" + key("work")}, sourceDelivery: true}
	reviewed := separate
	reviewed.serving = []string{"merger->" + key("work"), "retro->" + key("work")}
	for _, tc := range []struct {
		name           string
		merge, checker bool
		want           mergeSelection
	}{
		{name: "M and a checker", merge: true, checker: true, want: reviewed},
		{name: "M without a checker", merge: true, want: separate},
		{name: "a checker without M", checker: true},
		{name: "neither M nor a checker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(t, tc.merge, tc.checker); !slices.Equal(got.merging, tc.want.merging) || !slices.Equal(got.generated, tc.want.generated) ||
				!slices.Equal(got.serving, tc.want.serving) || got.sourceDelivery != tc.want.sourceDelivery || got.otherDelivery {
				t.Fatalf("the plan selected separate delivery %+v, want %+v", got, tc.want)
			}
		})
	}
}

// Case 1 of the ordinary merge check, unchanged work: a merge task names a producer whose report
// has no change. One worker needs the producer and another needs the merge task. Each starts on its
// named result at the unchanged revision, and neither waits for a pull request or a protected write.
//
//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestEachConsumerOfUnchangedWorkStartsOnItsNamedResult(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	g := newMergeTaskGraph(t, `:::plan_task{#work}
Inspect the current revision.
:::

:::plan_task{#deliver merge_of="work"}
Deliver the inspected work if it changed.
:::

:::plan_task{#direct workspace="worktree"}
Use the inspected revision.
:::

:::plan_task{#consume workspace="worktree"}
Use the delivered revision.
:::
`)
	const repo, revision = apitest.SettlementRepo, apitest.LifecycleNextHead
	g.selectPlan(1,
		map[string]any{"id": "work", "role": "implementer"},
		map[string]any{"id": "deliver", "role": "merger", "merge_of": "work"},
		map[string]any{"id": "direct", "role": "implementer", "needs": []string{"work"}},
		map[string]any{"id": "consume", "role": "implementer", "needs": []string{"deliver"}},
	)
	g.requireWaiting("before the work reports", "direct", "consume")
	_, work := g.start("work")
	implementer := g.Worker(t, "session-unchanged-work")
	unchanged := g.ReportFor(t, work.Attempt, g.launchOn(work.Attempt, implementer, 0, revision), implementer,
		report.Facts{Summary: "The current revision needs no change", Body: "{}"})
	if unchanged.Commit != "" || unchanged.PullRequest != nil {
		t.Fatalf("the unchanged report acquired a commit or pull request: %+v", unchanged)
	}
	startOn := func(id string, want report.TaskDependencyResult) report.TaskGrant {
		t.Helper()
		ready, grant := g.start(id)
		if len(ready.DependencyInputs) != 1 || ready.DependencyInputs[0] != want {
			t.Fatalf("%s should start on %+v: %+v", id, want, ready)
		}
		if _, place := g.launch(grant, g.Worker(t, "session-unchanged-"+id)); place == nil || place.Repository != repo ||
			place.PullRequest != 0 || place.Revision != revision || place.CheckoutRevision != revision {
			t.Fatalf("%s's checkout = %+v, want its worktree at the unchanged revision %s", id, place, revision)
		}
		return grant
	}
	direct := startOn("direct", report.TaskDependencyResult{Issue: g.Issue.Key, TaskKey: work.Task, Attempt: work.Attempt,
		Repository: repo, Revision: revision, Evidence: unchanged.ID})
	g.requireWaiting("before the merge task reports", "consume")

	_, merge := g.start("deliver")
	merger := g.Worker(t, "session-unchanged-merger")
	g.ReportFor(t, merge.Attempt, g.launchOn(merge.Attempt, merger, 0, revision), merger,
		report.Facts{Summary: "The inspected revision has no change to merge"})
	consume := startOn("consume", report.TaskDependencyResult{Issue: g.Issue.Key, TaskKey: merge.Task, Attempt: work.Attempt,
		Repository: repo, Revision: revision})

	view := g.Workflow(t)
	var finalized int
	if err := g.Database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = $2`,
		g.Issue.Key, delivery.FinalizedEventType).Scan(&finalized); err != nil {
		t.Fatal(err)
	}
	if len(view.PullRequests) != 0 || finalized != 0 {
		t.Fatalf("unchanged work used %d pull requests and %d protected writes, want none: %+v", len(view.PullRequests), finalized, view.PullRequests)
	}
	for _, task := range []string{work.Task, merge.Task, direct.Task, consume.Task} {
		if attempts, launches := g.attempts(task); attempts != 1 || launches != 1 {
			t.Fatalf("%s has %d attempts and %d launches, want one of each", task, attempts, launches)
		}
	}
}

// Case 1 of the ordinary merge check, the joins: A and B produce, B has an independent checker and
// merge task M, C needs M and F needs B. D joins A and C, and E joins D and F with its own merge
// task. Every implementation has its own independent review. F starts on B's report while C waits
// for M and D is not done. E starts only on its joined inputs and opens its own pull request, which
// its merge task delivers apart from B's.
//
//nolint:paralleltest // The document fixture enables staged attribute authoring.
func TestAJoinOfDeliveredAndReportedWorkHasItsOwnPullRequest(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	ids := []string{"a", "a-review", "b", "b-check", "deliver-b", "c", "c-review", "f", "f-review", "d", "d-review", "e", "e-review", "deliver-e"}
	var markdown string
	for _, id := range ids {
		attributes := "#" + id
		if source, merge := strings.CutPrefix(id, "deliver-"); merge {
			attributes += ` merge_of="` + source + `"`
		}
		markdown += ":::plan_task{" + attributes + "}\nComplete " + id + ".\n:::\n\n"
	}
	g := newMergeTaskGraph(t, markdown)
	g.selectPlan(1,
		map[string]any{"id": "a", "role": "implementer"},
		map[string]any{"id": "a-review", "role": "reviewer", "attests": []string{"a"}},
		map[string]any{"id": "b", "role": "implementer"},
		map[string]any{"id": "b-check", "role": "reviewer", "attests": []string{"b"}},
		map[string]any{"id": "deliver-b", "role": "merger", "merge_of": "b"},
		map[string]any{"id": "c", "role": "implementer", "needs": []string{"deliver-b"}},
		map[string]any{"id": "c-review", "role": "reviewer", "attests": []string{"c"}},
		map[string]any{"id": "f", "role": "implementer", "needs": []string{"b"}},
		map[string]any{"id": "f-review", "role": "reviewer", "attests": []string{"f"}},
		map[string]any{"id": "d", "role": "implementer", "needs": []string{"a", "c"}},
		map[string]any{"id": "d-review", "role": "reviewer", "attests": []string{"d"}},
		map[string]any{"id": "e", "role": "implementer", "needs": []string{"d", "f"}},
		map[string]any{"id": "e-review", "role": "reviewer", "attests": []string{"e"}},
		map[string]any{"id": "deliver-e", "role": "merger", "merge_of": "e"},
	)
	const bPull, ePull = apitest.SettlementPull, apitest.SettlementPull + 2
	heads := map[string]string{"a": apitest.DeliveryHeadSHA(11), "b": apitest.TaskWorkflowHead, "c": apitest.DeliveryHeadSHA(13),
		"f": apitest.DeliveryHeadSHA(14), "d": apitest.DeliveryHeadSHA(15), "e": apitest.DeliveryHeadSHA(16)}
	pulls := map[string]int{"b": bPull, "e": ePull}
	reviewer := g.Worker(t, "session-joins-reviewer")
	receipts := make(map[string]report.Receipt)
	grants := make(map[string]report.TaskGrant)
	// produce starts the ready task and reports its commit, on its pull request where it has one.
	produce := func(id string) workflowstore.TaskSlot {
		t.Helper()
		slot, grant := g.start(id)
		grants[id] = grant
		worker := g.Worker(t, "session-joins-"+id)
		facts := report.Facts{Summary: "Completed " + id, Commit: heads[id], Body: "{}"}
		if number := pulls[id]; number != 0 {
			g.observePull(number, heads[id], "main", "")
			pull := g.pull(number)
			facts.PullRequest = &pull
		}
		// A task with one input revision starts there; a join starts where its worker joins.
		start := heads[id]
		if len(slot.DependencyInputs) == 1 && pulls[id] == 0 {
			start = slot.DependencyInputs[0].Revision
		}
		receipts[id] = g.ReportFor(t, grant.Attempt, g.launchOn(grant.Attempt, worker, pulls[id], start), worker, facts)
		return slot
	}
	check := func(id, of string) {
		t.Helper()
		_, grant := g.start(id)
		receipts[id] = g.ReportFor(t, grant.Attempt, g.launchOn(grant.Attempt, reviewer, pulls[of], heads[of]), reviewer,
			report.Facts{Summary: "Reviewed " + of, Verdict: "pass", Commit: heads[of], Body: "{}"})
	}
	inputs := func(slot workflowstore.TaskSlot) []string {
		var got []string
		for _, input := range slot.DependencyInputs {
			got = append(got, strings.TrimPrefix(input.TaskKey, g.Issue.Key+"/")+"@"+input.Revision)
		}
		slices.Sort(got)
		return got
	}

	produce("a")
	check("a-review", "a")
	produce("b")
	check("b-check", "b")
	fSlot := produce("f")
	if got, want := inputs(fSlot), []string{"plan-md#b@1@" + heads["b"]}; !slices.Equal(got, want) {
		t.Fatalf("F started on %v, want B's report %v", got, want)
	}
	g.requireWaiting("when F starts on B's report", "c", "d", "e")
	if d := g.slot("d"); d.Attempt != "" || d.DeliveryReady != nil {
		t.Fatalf("D is done or started when F starts: %+v", d)
	}

	_, mergeB := g.start("deliver-b")
	g.ConfirmAt(t, mergeB.Attempt, g.Worker(t, "session-joins-deliver-b"), heads["b"])
	testserver.WriteTaskCarryHead(t, g.TaskSettlementFixture, apitest.SettlementRepo, heads["b"], mergeGraphLanded)
	g.observePull(bPull, heads["b"], "main", mergeGraphLanded)
	cSlot := produce("c")
	if got, want := inputs(cSlot), []string{"plan-md#deliver-b@1@" + mergeGraphLanded}; !slices.Equal(got, want) {
		t.Fatalf("C started on %v, want M's protected delivery %v", got, want)
	}
	check("c-review", "c")
	check("f-review", "f")
	dSlot := produce("d")
	if got, want := inputs(dSlot), []string{"plan-md#a@1@" + heads["a"], "plan-md#c@1@" + heads["c"]}; !slices.Equal(got, want) {
		t.Fatalf("D started on %v, want the reports of A and C %v", got, want)
	}
	check("d-review", "d")
	g.requireWaiting("before E reports its own pull request", "deliver-e")
	eSlot := produce("e")
	if got, want := inputs(eSlot), []string{"plan-md#d@1@" + heads["d"], "plan-md#f@1@" + heads["f"]}; !slices.Equal(got, want) {
		t.Fatalf("E started on %v, want the reports of D and F %v", got, want)
	}
	for _, joined := range []string{"a", "a-review", "c", "c-review", "d", "d-review", "f", "f-review"} {
		g.carry(receipts[joined].ID, ePull, heads["e"])
	}
	g.requireWaiting("before E's review", "deliver-e")
	check("e-review", "e")
	_, mergeE := g.start("deliver-e")
	g.launchOn(mergeE.Attempt, g.Worker(t, "session-joins-deliver-e"), ePull, heads["e"])

	view := g.Workflow(t)
	byNumber := make(map[int]workflowstore.TaskPull)
	for _, pull := range view.PullRequests {
		byNumber[pull.Number] = pull
	}
	if b, e := byNumber[bPull], byNumber[ePull]; len(byNumber) != 2 || b.Head != heads["b"] || b.State != "merged" || b.Merge != mergeGraphLanded ||
		e.Head != heads["e"] || e.State != "open" || e.Merge != "" {
		t.Fatalf("pull requests %+v, want B's #%d merged at %s and E's own #%d open at its join %s",
			view.PullRequests, bPull, mergeGraphLanded, ePull, heads["e"])
	}
	if b, e := apitest.TaskSlotIn(t, view, "deliver-b"), apitest.TaskSlotIn(t, view, "deliver-e"); b.Serves == nil || *b.Serves != grants["b"].Task ||
		e.Serves == nil || *e.Serves != grants["e"].Task || e.Attempt != mergeE.Attempt {
		t.Fatalf("the merge tasks do not serve B and E: %+v, %+v", b, e)
	}
}
