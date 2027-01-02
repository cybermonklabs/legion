//go:build testhooks

package checks_test

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const taskVerificationHead = apitest.TaskWorkflowHead

// refusedAcceptance is the missing item of an acceptance report the merge gate counted and the
// decision refuses, for the reason it gives.
func refusedAcceptance(task, receipt, reason string) verificationMissing {
	return verificationMissing{Kind: "acceptance", Detail: "task " + task + " (acceptance): report " + receipt + " " + reason}
}

var namesPull71 = "names " + apitest.SettlementRepo + "#71, not #70"

const tookNoWork = "names no pull request, and its attempt took no attempt of the work that binds #70"

var noTaskAcceptance = verificationMissing{Kind: "acceptance",
	Detail: "no acceptance names #70: no standing report of an acceptance task accepts it at " + taskVerificationHead[:10]}

var gateNeedsAcceptance = verificationMissing{Kind: "acceptance",
	Detail: "an acceptance task the merge gate needs has no standing pass for #70 at " + taskVerificationHead[:10]}

type taskVerificationRig struct {
	testserver.TaskSettlementFixture
	gate *delivery.GateReader
}

func newTaskVerificationRig(t *testing.T, selectPlan func(testserver.TaskSettlementFixture)) taskVerificationRig {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t)
	selectPlan(f)
	if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2 and issue_key = $3`, apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Database.Pool.Exec(t.Context(), `insert into design_gate_publications(issue, published_at, open, open_present)
		values ($1, now(), true, true)`, f.Issue.Key); err != nil {
		t.Fatal(err)
	}
	api.ServerDepsForTest(f.Served).Verification = true
	return taskVerificationRig{TaskSettlementFixture: f, gate: delivery.NewGateReader(*api.ServerDepsForTest(f.Served), nil)}
}

func ownerTaskPlan(t *testing.T, tasks ...map[string]any) func(testserver.TaskSettlementFixture) {
	return func(f testserver.TaskSettlementFixture) {
		t.Helper()
		var text strings.Builder
		for _, task := range tasks {
			id := task["id"].(string)
			text.WriteString(":::plan_task{#" + id + "}\nDo the work of " + id + ".\n:::\n\n")
		}
		doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", text.String())
		apitest.WantStatus(t, "select the owner plan", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1, "tasks": tasks,
		}), http.StatusOK)
	}
}

func reviewTask(id string) map[string]any {
	review := apitest.ReviewOfJoin(id)
	review["merges"] = false
	return review
}

func acceptTask() map[string]any {
	return map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"review"}}
}

func (r taskVerificationRig) gated(t *testing.T) mergebot.IssueResults {
	t.Helper()
	results, err := r.gate.ResultsAt(t.Context(), r.Issue.Key, taskVerificationHead, apitest.SettlementRepo, "", apitest.SettlementPull)
	if err != nil {
		t.Fatalf("the merge gate at %s: %v", taskVerificationHead, err)
	}
	return results
}

func (r taskVerificationRig) decided(t *testing.T) verificationAnswer {
	t.Helper()
	return readVerification(t, r.Handler, "alice", apitest.SettlementRepo, apitest.SettlementPull)
}

func gatePasses(results mergebot.IssueResults) bool {
	return results.Read && results.AcceptancePassed && len(results.Failing) == 0
}

func (r taskVerificationRig) join(t *testing.T) {
	t.Helper()
	join := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "join"))
	r.ReportJoin(t, join, taskVerificationHead, taskVerificationHead)
}

func (r taskVerificationRig) review(t *testing.T, task string) (string, report.Receipt, testserver.TourCaller) {
	t.Helper()
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), task))
	reviewer := r.Worker(t, "session-"+task)
	return attempt, r.ReportReview(t, attempt, r.ConfirmAt(t, attempt, reviewer, taskVerificationHead), reviewer, "pass"), reviewer
}

func (r taskVerificationRig) architect(t *testing.T, name string) testserver.TourCaller {
	t.Helper()
	owner := r.Worker(t, name)
	apitest.WantStatus(t, "the daemon names the architect", r.Call(t, http.MethodPut, "/role-holder-session-set", r.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
	return owner
}

func (r taskVerificationRig) accept(t *testing.T) (string, report.Receipt, testserver.TourCaller) {
	t.Helper()
	owner := r.architect(t, "session-task-architect")
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "accept"))
	return attempt, r.ReportFor(t, attempt, r.ConfirmAt(t, attempt, owner, taskVerificationHead), owner,
		report.Facts{Summary: "Accepted the work", Verdict: "pass", Commit: taskVerificationHead}), owner
}

func (r taskVerificationRig) launchOnPull71(t *testing.T, attempt string) {
	t.Helper()
	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, 71, taskVerificationHead, "open", r.Issue.Key)
	_, pullID := apitest.TestPullIDs(apitest.SettlementRepo, 71)
	if _, err := r.Database.Pool.Exec(t.Context(), `update workflow_run_launches
		set placement = placement || jsonb_build_object('pull_request', 71, 'pull_id', $3::bigint)
		where issue_key = $1 and run_id::text = $2`, r.Issue.Key, attempt, pullID); err != nil {
		t.Fatalf("place the launch of %s on #71: %v", attempt, err)
	}
}

func countedKinds(answer verificationAnswer, kind string) []verificationCounted {
	var out []verificationCounted
	for _, record := range answer.Counted {
		if record.Kind == kind {
			out = append(out, record)
		}
	}
	return out
}

// TestTheVerificationDecisionReadsTheTaskEvidenceTheGateReads decides acme/widgets#70 under a task
// plan with no acceptance task, at one head beside the merge gate. #70's head names no Legion
// branch and no step record names it: its task attempts' launches do. As a control, the assignee
// accepts #70 before any task run names it: #70 is not a Legion pull request, and the decision
// counts the assignee's acceptance. Before review reports, both fail on review's missing check.
// Once review passes, the gate passes and the decision counts review's report as join's
// attestation, with its session, attempt and report, and fails on the acceptance alone: on a Legion
// pull request the architect's acceptance run must accept it (spec R25 (3)), where the gate reads a
// plan with no acceptance task as accepted. Then the assignee's acceptance of #70 counts for
// nothing, as #70 is a Legion pull request.
func TestTheVerificationDecisionReadsTheTaskEvidenceTheGateReads(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review")))
	if _, err := r.Database.Pool.Exec(t.Context(), `update issues set assignee = 'alice' where key = $1`, r.Issue.Key); err != nil {
		t.Fatal(err)
	}
	id := workflowstore.AcceptanceStepID(r.Issue.Key, apitest.SettlementRepo, apitest.SettlementPull, taskVerificationHead)
	apitest.WantStatus(t, "the assignee accepts #70", apitest.DispatchRequest(t, r.Handler, http.MethodPut, "/api/v2/issues/"+r.Issue.Key+"/steps/"+id, map[string]any{
		"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1, "result": "passed",
		"ended_at": apitest.At(15), "repo": apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "end_commit": taskVerificationHead,
	}, "alice"), http.StatusOK)
	decided := r.decided(t)
	if accepted := countedKinds(decided, "acceptance"); decided.LegionPR || len(accepted) != 1 || accepted[0].ID != id || accepted[0].Commit != taskVerificationHead {
		t.Fatalf("with no task run that names #70: the decision %+v; want #70 off Legion, counting the assignee's acceptance %s at %s", decided, id, taskVerificationHead)
	}

	r.join(t)
	review := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "review"))
	reviewer := r.Worker(t, "session-review")
	binding := r.ConfirmAt(t, review, reviewer, taskVerificationHead)

	gated := r.gated(t)
	decided = r.decided(t)
	missingReview := slices.ContainsFunc(decided.Missing, func(m verificationMissing) bool {
		return m.Kind == "attestation" && strings.HasPrefix(m.Detail, "task_check:") && strings.Contains(m.Detail, "task review")
	})
	if !slices.Contains(gated.Failing, "task_check:review") || decided.Pass || !decided.LegionPR || !missingReview {
		t.Fatalf("before review reports: the gate answers %+v and the decision %+v; want both failing on review's check, the decision for a Legion pull request", gated, decided)
	}

	reviewed := r.ReportReview(t, review, binding, reviewer, "pass")
	gated, decided = r.gated(t), r.decided(t)
	wantAttestation := []verificationCounted{{Kind: "attestation", ID: reviewed.ID, Commit: taskVerificationHead,
		Source: "session " + reviewer.Token + " (attempt " + review + ", report " + reviewed.ID + ")", Detail: "task review (reviewer) attests join: pass"}}
	if !gatePasses(gated) || decided.Pass || !decided.LegionPR || !slices.Equal(decided.Missing, []verificationMissing{noTaskAcceptance}) ||
		!slices.Equal(countedKinds(decided, "attestation"), wantAttestation) || len(countedKinds(decided, "acceptance")) != 0 {
		t.Fatalf("after review passes: the gate answers %+v and the decision %+v; want the gate passing, and the decision counting %+v, no acceptance, and missing %+v",
			gated, decided, wantAttestation, noTaskAcceptance)
	}
}

// TestTheVerificationDecisionCountsTheAcceptanceTasksReport decides #70 under a task plan whose
// accept task accepts the reviewed work. Once accept's report at the head stands, the merge gate
// and the decision both pass at that head, and the decision counts accept's report as the
// acceptance with the architect's session. Then #70's head moves to a new commit: the decision
// carries no report there, so it fails and counts no report of a task, until the conflict
// worker's carry is read (spec R41).
func TestTheVerificationDecisionCountsTheAcceptanceTasksReport(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), acceptTask()))
	r.join(t)
	r.review(t, "review")
	if decided := r.decided(t); decided.Pass || !slices.Contains(decided.Missing, noTaskAcceptance) {
		t.Fatalf("before accept reports: the decision %+v; want the acceptance missing", decided)
	}

	accept, accepted, owner := r.accept(t)
	gated, decided := r.gated(t), r.decided(t)
	want := []verificationCounted{{Kind: "acceptance", ID: accepted.ID, Commit: taskVerificationHead,
		Source: "session " + owner.Token + " (attempt " + accept + ", report " + accepted.ID + ")", Detail: "task accept (acceptance): pass"}}
	if !gatePasses(gated) || !decided.Pass || !decided.LegionPR || len(decided.Missing) != 0 || !slices.Equal(countedKinds(decided, "acceptance"), want) {
		t.Fatalf("after accept passes: the gate answers %+v and the decision %+v; want both passing, with %+v counted", gated, decided, want)
	}

	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.NewHeadCommit, "open", r.Issue.Key)
	decided = r.decided(t)
	if decided.Head != apitest.NewHeadCommit || decided.Pass || !decided.LegionPR ||
		len(countedKinds(decided, "attestation")) != 0 || len(countedKinds(decided, "acceptance")) != 0 {
		t.Fatalf("at the new head %s: the decision %+v; want a failure that counts no report made at %s", apitest.NewHeadCommit, decided, taskVerificationHead)
	}
}

// TestTheVerificationDecisionCountsNoReportLaunchedOnAnotherPullRequest decides #70 where #71 is open
// at the same head. Every task of the plan passes at that head, and then accept's launch is placed
// on #71: the merge gate still counts accept's report, but the decision counts no acceptance of
// #70, as the architect's acceptance run must name #70 (spec R25 (3)). Then review's launch is
// placed on #71 too: the decision refuses review's report for #70 and names the pull request it
// names, as a run that names another pull request decides nothing for #70 (spec R25).
func TestTheVerificationDecisionCountsNoReportLaunchedOnAnotherPullRequest(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), acceptTask()))
	r.join(t)
	review, reviewed, _ := r.review(t, "review")
	accept, accepted, _ := r.accept(t)
	if decided := r.decided(t); !decided.Pass {
		t.Fatalf("with every report launched on #70: the decision %+v; want a pass", decided)
	}

	r.launchOnPull71(t, accept)
	gated, decided := r.gated(t), r.decided(t)
	want := []verificationMissing{refusedAcceptance("accept", accepted.ID, namesPull71), noTaskAcceptance}
	if !gatePasses(gated) || decided.Pass || !slices.Equal(decided.Missing, want) {
		t.Fatalf("with accept launched on #71: the gate answers %+v and the decision %+v; want the gate passing and the decision missing %+v",
			gated, decided, want)
	}

	r.launchOnPull71(t, review)
	want = []verificationMissing{{Kind: "attestation", Detail: "task review (reviewer): report " + reviewed.ID + " names " +
		apitest.SettlementRepo + "#71, not #70"}, refusedAcceptance("accept", accepted.ID, namesPull71), noTaskAcceptance}
	if decided = r.decided(t); decided.Pass || !slices.Equal(decided.Missing, want) || len(countedKinds(decided, "attestation")) != 0 {
		t.Fatalf("with review launched on #71 too: the decision %+v; want it missing %+v and counting no attestation", decided, want)
	}
}

// TestTheVerificationDecisionCountsAReportOnlyForTheRoleItWasMadeFor decides #70 under a plan whose
// second review, which attests join, passed at the head, and whose next version makes that task
// the acceptance task under the same key. The merge gate counts the review it kept as the
// acceptance; the decision counts no acceptance, as that report was made for a reviewer, not by
// the architect's acceptance run (spec R25 (3)).
func TestTheVerificationDecisionCountsAReportOnlyForTheRoleItWasMadeFor(t *testing.T) {
	t.Parallel()
	const first = ":::plan_task{#join}\nJoin the work.\n:::\n\n:::plan_task{#review}\nReview the work.\n:::\n\n" +
		":::plan_task{#second}\nReview the work again.\n:::\n"
	plan, document := uuid.NewString(), ""
	selectPlan := func(t *testing.T, f testserver.TaskSettlementFixture, version int, second map[string]any) {
		t.Helper()
		apitest.WantStatus(t, "select the owner plan", f.Call(t, http.MethodPut, "/plans/"+plan, f.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document, "version": version,
			"tasks": []map[string]any{apitest.JoinedTask(), reviewTask("review"), second},
		}), http.StatusOK)
	}
	r := newTaskVerificationRig(t, func(f testserver.TaskSettlementFixture) {
		document = apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md", first, strings.Replace(first, "Review the work again.", "Accept the work.", 1))
		selectPlan(t, f, 1, reviewTask("second"))
	})
	r.join(t)
	r.review(t, "review")
	_, second, _ := r.review(t, "second")
	if decided := r.decided(t); decided.Pass || !slices.Equal(decided.Missing, []verificationMissing{noTaskAcceptance}) {
		t.Fatalf("with two reviews and no acceptance task: the decision %+v; want it missing %+v", decided, noTaskAcceptance)
	}

	selectPlan(t, r.TaskSettlementFixture, 2, map[string]any{"id": "second", "role": "acceptance", "needs": []string{"review"}})
	gated, decided := r.gated(t), r.decided(t)
	want := []verificationMissing{refusedAcceptance("second", second.ID, "was made for role reviewer, type none"), noTaskAcceptance}
	if !gatePasses(gated) || decided.Pass || !slices.Equal(decided.Missing, want) ||
		len(countedKinds(decided, "acceptance")) != 0 {
		t.Fatalf("with second made the acceptance task: the gate answers %+v and the decision %+v; want the gate passing, and the decision counting no acceptance and missing %+v",
			gated, decided, want)
	}
}

// TestTheVerificationDecisionRefusesWorkThatNoTaskAttestsInAnOwnerAlonePlan decides #70 under the
// owner-alone plan, where the architect implements and accepts alone and no testing or review
// task attests the work, whether or not the acceptance task names the work in its attests, and
// whether or not its type is testing. The merge gate passes, as the group needs no independent
// pass; the decision fails and names the task, as a Legion pull request whose plan records no
// attesters must read failure (Verification v-legion-pr-live), and an acceptance task attests
// nothing for it.
func TestTheVerificationDecisionRefusesWorkThatNoTaskAttestsInAnOwnerAlonePlan(t *testing.T) {
	t.Parallel()
	for name, extra := range map[string]map[string]any{
		"no attests":                                     {},
		"the acceptance attests the work":                {"attests": []string{"implementer"}},
		"an acceptance of type testing attests the work": {"type": "testing", "attests": []string{"implementer"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			acceptance := map[string]any{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"implementer"}}
			maps.Copy(acceptance, extra)
			r := newTaskVerificationRig(t, func(f testserver.TaskSettlementFixture) {
				apitest.WantStatus(t, "record the owner-alone plan", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
					"source": "default", "generation": 1, "plan_group": "owner-alone", "tasks": []map[string]any{
						{"id": "implementer", "role": "implementer", "type": "implementation", "agent": "owner"}, acceptance,
					},
				}), http.StatusOK)
			})
			owner := r.architect(t, "session-owner")
			for _, task := range []string{"implementer", "acceptance"} {
				attempt := r.Take(t, task, r.Team)
				binding := uuid.NewString()
				apitest.WantStatus(t, "bind "+task+" to #70", r.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, r.Daemon, map[string]any{
					"team_run": r.Team, "session": owner.Token, "agent_key": "owner", "binding_id": binding,
					"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "revision": taskVerificationHead,
					"readiness_revision": r.LaunchRevision(t, attempt),
				}), http.StatusOK)
				facts := report.Facts{Summary: "Finished " + task, Commit: taskVerificationHead, Body: "{}"}
				if task == "acceptance" {
					facts = report.Facts{Summary: "Accepted the work", Verdict: "pass", Commit: taskVerificationHead}
					r.PublishAt(t, taskVerificationHead, nil)
				}
				r.ReportFor(t, attempt, binding, owner, facts)
			}
			gated, decided := r.gated(t), r.decided(t)
			want := []verificationMissing{{Kind: "attestation", Detail: "the plan records no attesters for task implementer"}}
			if !gatePasses(gated) || decided.Pass || !decided.LegionPR || !slices.Equal(decided.Missing, want) || len(countedKinds(decided, "acceptance")) != 1 {
				t.Fatalf("under the owner-alone plan: the gate answers %+v and the decision %+v; want the gate passing, and the decision counting the acceptance and missing %+v",
					gated, decided, want)
			}
		})
	}
}

// TestTheVerificationRouteTakesAPullRequestThatAReturnedTaskReportNamesAsLegion decides #70 where
// the only task record that names it is a report returned to its worker, whose launch names no
// pull request: #70 is a Legion pull request, as any run that names it counts, whether or not it
// has ended (spec R25). Where that report names #71, #70 is not. The merge bot's test
// (workflowstore.IsLegionPR, which its store calls) gives the decision's answer in both cases.
func TestTheVerificationRouteTakesAPullRequestThatAReturnedTaskReportNamesAsLegion(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, func(f testserver.TaskSettlementFixture) {
		f.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "merges": false})
	})
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "work"))
	worker := r.Worker(t, "session-work")
	reported := r.ReportFor(t, attempt, r.ConfirmAt(t, attempt, worker, taskVerificationHead), worker, report.Facts{
		Summary: "Opened the pull request", Commit: taskVerificationHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	for _, statement := range []string{
		`update workflow_run_launches set placement = placement - 'pull_request' - 'pull_id' where issue_key = $1 and run_id::text = $2`,
		`update workflow_run_reports set state = 'returned', reason = 'returned to its worker' where issue_key = $1 and id::text = $2`,
	} {
		id := attempt
		if strings.Contains(statement, "workflow_run_reports") {
			id = reported.ID
		}
		if _, err := r.Database.Pool.Exec(t.Context(), statement, r.Issue.Key, id); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	botTakesLegion := func() bool {
		t.Helper()
		var branch string
		if err := r.Database.Pool.QueryRow(t.Context(), `select head_ref from pull_request_heads where repo = $1 and number = $2 and issue_key = $3`,
			apitest.SettlementRepo, apitest.SettlementPull, r.Issue.Key).Scan(&branch); err != nil {
			t.Fatal(err)
		}
		legion, err := workflowstore.IsLegionPR(t.Context(), r.Database.Pool, r.Issue.Key, apitest.SettlementRepo, apitest.SettlementPull, branch)
		if err != nil {
			t.Fatal(err)
		}
		return legion
	}
	if decided, bot := r.decided(t), botTakesLegion(); !decided.LegionPR || !bot {
		t.Fatalf("with a returned report that names #70: the decision %+v, the merge bot's IsLegionPR %t; want both to take a Legion pull request", decided, bot)
	}
	if _, err := r.Database.Pool.Exec(t.Context(), `update workflow_run_reports set result_pull_request = jsonb_set(result_pull_request, '{number}', '71')
		where issue_key = $1 and id::text = $2`, r.Issue.Key, reported.ID); err != nil {
		t.Fatal(err)
	}
	if decided, bot := r.decided(t), botTakesLegion(); decided.LegionPR || bot {
		t.Fatalf("with the returned report naming #71: the decision %+v, the merge bot's IsLegionPR %t; want neither to take a Legion pull request", decided, bot)
	}
}

// acceptAsTheDaemonLaunchesIt takes accept and reports its pass at the head from a launch confirmed
// as taskLaunchBinding sends it for a task that names no pull request: the repository alone.
func (r taskVerificationRig) acceptAsTheDaemonLaunchesIt(t *testing.T) (string, report.Receipt) {
	t.Helper()
	return r.acceptTaskAsTheDaemonLaunchesIt(t, "accept", r.architect(t, "session-task-architect"))
}

// acceptTaskAsTheDaemonLaunchesIt is acceptAsTheDaemonLaunchesIt for the acceptance task named task,
// taken by owner.
func (r taskVerificationRig) acceptTaskAsTheDaemonLaunchesIt(t *testing.T, task string, owner testserver.TourCaller) (string, report.Receipt) {
	t.Helper()
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), task))
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the acceptance as the daemon does", r.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, r.Daemon, map[string]any{
		"team_run": r.Team, "session": owner.Token, "binding_id": binding, "agent_key": owner.Token,
		"repository": apitest.SettlementRepo, "readiness_revision": r.LaunchRevision(t, attempt),
	}), http.StatusOK)
	return attempt, r.ReportFor(t, attempt, binding, owner, report.Facts{Summary: "Accepted the work", Verdict: "pass", Commit: taskVerificationHead})
}

// TestTheVerificationDecisionCountsAnAcceptanceLaunchedAsTheDaemonLaunchesIt decides #70 under a plan
// whose accept task names no pull request, with its launch confirmed as taskLaunchBinding sends it for
// such a task: the repository alone.
func TestTheVerificationDecisionCountsAnAcceptanceLaunchedAsTheDaemonLaunchesIt(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), acceptTask()))
	r.join(t)
	r.review(t, "review")
	attempt, _ := r.acceptAsTheDaemonLaunchesIt(t)
	var placement string
	if err := r.Database.Pool.QueryRow(t.Context(), `select placement::text from workflow_run_launches where issue_key = $1 and run_id::text = $2`,
		r.Issue.Key, attempt).Scan(&placement); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(placement, "pull_request") {
		t.Fatalf("accept's launch is placed %s; want the repository alone, as the daemon sends it", placement)
	}
	gated, decided := r.gated(t), r.decided(t)
	if !gatePasses(gated) || !decided.Pass || len(countedKinds(decided, "acceptance")) != 1 {
		t.Fatalf("with accept launched on no pull request: the gate answers %+v and the decision %+v; want both passing, with accept's report counted",
			gated, decided)
	}
}

// TestTheVerificationDecisionCountsNoAcceptanceOfWorkItDidNotTake decides #70 under a plan whose
// accept task needs nothing when it reports its pass at the head, launched as the daemon launches
// it, so neither its report nor its launch names a pull request. The next version of the plan makes
// accept need review. The merge gate then takes accept's report among the reports it decides from,
// by the plan it reads now; the decision counts no acceptance, as accept's attempt took no attempt
// of join's work when it was made: its saved inputs decide what it accepted, not the plan read now.
func TestTheVerificationDecisionCountsNoAcceptanceOfWorkItDidNotTake(t *testing.T) {
	t.Parallel()
	const first = ":::plan_task{#join}\nJoin the work.\n:::\n\n:::plan_task{#review}\nReview the work.\n:::\n\n" +
		":::plan_task{#accept}\nAccept the release notes.\n:::\n"
	plan, document := uuid.NewString(), ""
	selectPlan := func(t *testing.T, f testserver.TaskSettlementFixture, version int, accept map[string]any) {
		t.Helper()
		apitest.WantStatus(t, "select the owner plan", f.Call(t, http.MethodPut, "/plans/"+plan, f.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document, "version": version,
			"tasks": []map[string]any{apitest.JoinedTask(), reviewTask("review"), accept},
		}), http.StatusOK)
	}
	r := newTaskVerificationRig(t, func(f testserver.TaskSettlementFixture) {
		document = apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md", first, strings.Replace(first, "Accept the release notes.", "Accept the work.", 1))
		selectPlan(t, f, 1, map[string]any{"id": "accept", "role": "acceptance"})
	})
	r.join(t)
	r.review(t, "review")
	_, receipt := r.acceptAsTheDaemonLaunchesIt(t)
	if before := r.decided(t); before.Pass || len(countedKinds(before, "acceptance")) != 0 {
		t.Fatalf("while accept needs nothing: the decision %+v; want no acceptance counted", before)
	}
	selectPlan(t, r.TaskSettlementFixture, 2, acceptTask())
	r.gateDecidesFrom(t, "with accept made to need review", receipt.ID)
	gated, decided := r.gated(t), r.decided(t)
	want := []verificationMissing{refusedAcceptance("accept", receipt.ID, tookNoWork), noTaskAcceptance}
	if !gatePasses(gated) || decided.Pass || !slices.Equal(decided.Missing, want) ||
		len(countedKinds(decided, "acceptance")) != 0 {
		t.Fatalf("with accept made to need review: the gate answers %+v and the decision %+v; want the gate passing, and the decision counting no acceptance and missing %+v",
			gated, decided, want)
	}
}

// atTheHeadAlone answers each revision question of the task evidence no, as the decision does: a
// report counts only at the head.
type atTheHeadAlone struct{}

func (atTheHeadAlone) Carries(context.Context, string, string) (bool, error) { return false, nil }

func (atTheHeadAlone) JoinedContains(context.Context, string, string, string) (bool, error) {
	return false, nil
}

func (atTheHeadAlone) JoinedTree(context.Context, string, string, []workflowstore.JoinedContentScope) (string, error) {
	return "", nil
}

func (r taskVerificationRig) workflow(t *testing.T) *workflowstore.TaskWorkflow {
	t.Helper()
	w, err := delivery.NewVerificationReader(*api.ServerDepsForTest(r.Served)).TaskWorkflow(t.Context(), r.Issue.Key)
	if err != nil {
		t.Fatalf("read the task workflow: %v", err)
	}
	return w
}

// evidence is the merge gate's task evidence of #70 at the head, read as the decision reads it.
func (r taskVerificationRig) evidence(t *testing.T) workflowstore.MergeEvidence {
	t.Helper()
	evidence, err := r.workflow(t).MergeEvidence(t.Context(), atTheHeadAlone{}, taskVerificationHead, apitest.SettlementRepo, "", apitest.SettlementPull)
	if err != nil {
		t.Fatalf("decide the task evidence at the head: %v", err)
	}
	return evidence
}

func (r taskVerificationRig) gateDecidesFrom(t *testing.T, when string, receipts ...string) {
	t.Helper()
	evidence := r.evidence(t)
	for _, receipt := range receipts {
		if !slices.ContainsFunc(evidence.Basis.Reports, func(deciding workflowstore.DecidingReport) bool { return deciding.Receipt == receipt }) {
			t.Fatalf("%s: the merge gate decides from %+v; want the report %s among them", when, evidence.Basis.Reports, receipt)
		}
	}
}

func qualityTask() map[string]any {
	return map[string]any{"id": "quality", "role": "quality", "attests": []string{"join"}}
}

// TestTheVerificationDecisionCountsOnlyATestingOrReviewReportAsAnAttestation decides #70 under a plan
// whose quality task, neither a testing nor a review task, attests join beside review. The merge
// gate needs quality's pass too: with review and accept passing, it misses quality until quality
// reports. The decision then counts review's report alone as join's attestation, as only a testing
// or review task attests (spec R25 (2)): the same rule by which it finds the plan's attesters of
// the work.
func TestTheVerificationDecisionCountsOnlyATestingOrReviewReportAsAnAttestation(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, func(f testserver.TaskSettlementFixture) {
		f.SetPlan(t, apitest.JoinedTask(), reviewTask("review"), qualityTask(), acceptTask())
	})
	r.join(t)
	_, reviewed, _ := r.review(t, "review")
	r.accept(t)
	slot := apitest.TaskSlotIn(t, r.Workflow(t), "quality")
	if gated := r.gated(t); gatePasses(gated) || !slices.ContainsFunc(gated.MissingEvidence, func(item workflowstore.MissingEvidence) bool {
		return item.Task == slot.Key
	}) {
		t.Fatalf("before quality reports: the gate answers %+v; want it missing quality's report", gated)
	}
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, slot)
	checker := r.Worker(t, "session-quality")
	checked := r.ReportFor(t, attempt, r.ConfirmAt(t, attempt, checker, taskVerificationHead), checker,
		report.Facts{Summary: "Checked the work", Verdict: "pass", Commit: taskVerificationHead})
	gated, decided := r.gated(t), r.decided(t)
	attestations := countedKinds(decided, "attestation")
	if !gatePasses(gated) || !decided.Pass || len(attestations) != 1 || attestations[0].ID != reviewed.ID {
		t.Fatalf("with review and quality passing: the gate answers %+v and the decision %+v; want both passing, with review's report %s alone counted as an attestation, not quality's %s",
			gated, decided, reviewed.ID, checked.ID)
	}
	if !slices.ContainsFunc(countedKinds(decided, "check"), func(record verificationCounted) bool {
		return record.ID == checked.ID && record.Commit == taskVerificationHead && record.Detail == "task quality (quality): pass" && strings.HasPrefix(record.Source, "session "+checker.Token+" ")
	}) {
		t.Fatalf("the decision counts %+v; want quality's report %s counted as a check, with its session (spec R31)", decided.Counted, checked.ID)
	}
}

// TestTheVerificationDecisionRefusesACheckingReportThatNamesAnotherPullRequest decides #70 under the
// same plan, where quality reports its pass at the head for #71, open at the same head. The merge
// gate counts quality's report; the decision refuses it for #70 and names the pull request it
// names, as a run that names another pull request decides nothing for #70 (spec R25), though
// quality attests nothing.
func TestTheVerificationDecisionRefusesACheckingReportThatNamesAnotherPullRequest(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, func(f testserver.TaskSettlementFixture) {
		f.SetPlan(t, apitest.JoinedTask(), reviewTask("review"), qualityTask(), acceptTask())
	})
	r.join(t)
	r.review(t, "review")
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "quality"))
	checker := r.Worker(t, "session-quality")
	reported := r.reports71(t, attempt, r.ConfirmAt(t, attempt, checker, taskVerificationHead), checker, "")
	r.accept(t)
	gated, decided := r.gated(t), r.decided(t)
	want := []verificationMissing{{Kind: "attestation", Detail: "task quality (quality): report " + reported.ID + " names " +
		apitest.SettlementRepo + "#71, not #70"}}
	if !gatePasses(gated) || decided.Pass || !slices.Equal(decided.Missing, want) {
		t.Fatalf("with quality reporting #71: the gate answers %+v and the decision %+v; want the gate passing and the decision missing %+v",
			gated, decided, want)
	}
}

// TestTheVerificationDecisionCountsAnAcceptanceLaunchedOnThisPullRequest decides #70 under a plan
// whose accept task needs nothing, so its attempt takes no attempt of join's work. accept reports
// its pass at the head, naming no pull request, from a launch placed on #70: the run names #70
// (spec R25 (3)), so the decision counts the acceptance, as the merge gate does.
func TestTheVerificationDecisionCountsAnAcceptanceLaunchedOnThisPullRequest(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), map[string]any{"id": "accept", "role": "acceptance"}))
	r.join(t)
	r.review(t, "review")
	attempt, accepted, _ := r.accept(t)
	a := r.workflow(t).Attempt(attempt)
	if a == nil || a.Report == nil || a.Report.PullRequest != nil || len(a.Inputs) != 0 || !slices.ContainsFunc(a.Launches, func(launch workflowstore.AttemptLaunch) bool {
		return uint64(launch.Number) == a.Report.Launch && launch.Placement != nil && launch.Placement.PullRequest == apitest.SettlementPull
	}) {
		t.Fatalf("accept's attempt is %+v; want its report naming no pull request, from a launch placed on #70, and no saved inputs", a)
	}
	r.gateDecidesFrom(t, "with accept launched on #70", accepted.ID)
	gated, decided := r.gated(t), r.decided(t)
	if accepts := countedKinds(decided, "acceptance"); !gatePasses(gated) || !decided.Pass || len(accepts) != 1 || accepts[0].ID != accepted.ID {
		t.Fatalf("with accept launched on #70: the gate answers %+v and the decision %+v; want both passing, with accept's report %s counted",
			gated, decided, accepted.ID)
	}
}

// TestTheVerificationDecisionRefusesAnyAcceptanceItCannotCount decides #70 under a plan with two
// acceptance tasks, accept and notes, each launched on #70. accept reports its pass for #70; notes
// reports its pass for #71, open at the same head. The merge gate counts both reports. The decision
// counts accept's, and refuses notes' and names the pull request it names: one acceptance the
// decision counts does not hide another that it refuses.
func TestTheVerificationDecisionRefusesAnyAcceptanceItCannotCount(t *testing.T) {
	t.Parallel()
	notes := map[string]any{"id": "notes", "role": "acceptance", "needs": []string{"review"}}
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), acceptTask(), notes))
	r.join(t)
	r.review(t, "review")
	_, accepted, owner := r.accept(t)
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "notes"))
	reported := r.reports71(t, attempt, r.ConfirmAt(t, attempt, owner, taskVerificationHead), owner, "")
	r.gateDecidesFrom(t, "with notes reporting #71", reported.ID)
	gated, decided := r.gated(t), r.decided(t)
	want := []verificationMissing{{Kind: "acceptance", Detail: "task notes (acceptance): report " + reported.ID + " names " +
		apitest.SettlementRepo + "#71, not #70"}}
	if accepts := countedKinds(decided, "acceptance"); !gatePasses(gated) || decided.Pass || !slices.Equal(decided.Missing, want) ||
		len(accepts) != 1 || accepts[0].ID != accepted.ID {
		t.Fatalf("with notes reporting #71: the gate answers %+v and the decision %+v; want the gate passing, and the decision counting accept's report %s alone and missing %+v",
			gated, decided, accepted.ID, want)
	}
}

// TestTheVerificationDecisionCountsAnAcceptanceWhereTheGateNeedsAnother decides #70 under a plan
// with two acceptance tasks, accept and notes, each launched on #70. accept reports its pass for
// #70; notes has not reported. The merge gate's acceptance fails, as it needs notes too. The decision
// counts accept's report, and names the acceptance the gate still needs as missing, not as if no
// acceptance named #70. When notes reports its pass, the gate and the decision both pass.
func TestTheVerificationDecisionCountsAnAcceptanceWhereTheGateNeedsAnother(t *testing.T) {
	t.Parallel()
	notes := map[string]any{"id": "notes", "role": "acceptance", "needs": []string{"review"}}
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), acceptTask(), notes))
	r.join(t)
	r.review(t, "review")
	_, accepted, owner := r.accept(t)
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "notes"))
	binding := r.ConfirmAt(t, attempt, owner, taskVerificationHead)
	gated, decided := r.gated(t), r.decided(t)
	want := []verificationMissing{gateNeedsAcceptance}
	if accepts := countedKinds(decided, "acceptance"); !gated.Read || gated.AcceptancePassed || decided.Pass || !slices.Equal(decided.Missing, want) ||
		len(accepts) != 1 || accepts[0].ID != accepted.ID {
		t.Fatalf("with notes not reported: the gate answers %+v and the decision %+v; want the gate read with its acceptance failing, and the decision counting accept's report %s and missing %+v",
			gated, decided, accepted.ID, want)
	}

	noted := r.ReportFor(t, attempt, binding, owner, report.Facts{Summary: "Accepted the notes", Verdict: "pass", Commit: taskVerificationHead})
	gated, decided = r.gated(t), r.decided(t)
	if accepts := countedKinds(decided, "acceptance"); !gatePasses(gated) || !decided.Pass || len(decided.Missing) != 0 ||
		len(accepts) != 2 || !slices.ContainsFunc(accepts, func(c verificationCounted) bool { return c.ID == noted.ID }) {
		t.Fatalf("with notes reported: the gate answers %+v and the decision %+v; want both passing, with accept's report %s and notes' report %s counted",
			gated, decided, accepted.ID, noted.ID)
	}
}

// TestTheVerificationDecisionNamesTheGatesMissingAcceptanceWhereNoneCounts decides #70 under the
// same plan, where accept reports its pass for #71 and notes has not reported. The merge gate counts
// accept's report, and its acceptance fails, as it needs notes too. The decision refuses accept's
// report, says that no acceptance names #70, and also names the acceptance the gate still needs.
func TestTheVerificationDecisionNamesTheGatesMissingAcceptanceWhereNoneCounts(t *testing.T) {
	t.Parallel()
	notes := map[string]any{"id": "notes", "role": "acceptance", "needs": []string{"review"}}
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), acceptTask(), notes))
	r.join(t)
	r.review(t, "review")
	owner := r.architect(t, "session-task-architect")
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "accept"))
	reported := r.reports71(t, attempt, r.ConfirmAt(t, attempt, owner, taskVerificationHead), owner, "")
	r.ConfirmAt(t, testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "notes")), owner, taskVerificationHead)
	r.gateDecidesFrom(t, "with accept reporting #71", reported.ID)
	gated, decided := r.gated(t), r.decided(t)
	want := []verificationMissing{refusedAcceptance("accept", reported.ID, namesPull71), noTaskAcceptance, gateNeedsAcceptance}
	if !gated.Read || gated.AcceptancePassed || decided.Pass || !slices.Equal(decided.Missing, want) || len(countedKinds(decided, "acceptance")) != 0 {
		t.Fatalf("with accept reporting #71 and notes not reported: the gate answers %+v and the decision %+v; want the gate read with its acceptance failing, and the decision counting no acceptance and missing %+v",
			gated, decided, want)
	}
}

// TestTheVerificationDecisionRefusesAStaleAcceptanceBesideAValidOne decides #70 under a plan whose
// notes task, an acceptance task, needs nothing when it reports its pass at the head, launched as
// the daemon launches it, beside accept, which needs review and reports from a launch on #70. The
// next version of the plan makes notes need review. The merge gate then counts both reports; the
// decision counts accept's, and refuses notes', whose attempt took no attempt of join's work.
func TestTheVerificationDecisionRefusesAStaleAcceptanceBesideAValidOne(t *testing.T) {
	t.Parallel()
	const first = ":::plan_task{#join}\nJoin the work.\n:::\n\n:::plan_task{#review}\nReview the work.\n:::\n\n" +
		":::plan_task{#accept}\nAccept the work.\n:::\n\n:::plan_task{#notes}\nAccept the release notes.\n:::\n"
	plan, document := uuid.NewString(), ""
	selectPlan := func(t *testing.T, f testserver.TaskSettlementFixture, version int, notes map[string]any) {
		t.Helper()
		apitest.WantStatus(t, "select the owner plan", f.Call(t, http.MethodPut, "/plans/"+plan, f.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document, "version": version,
			"tasks": []map[string]any{apitest.JoinedTask(), reviewTask("review"), acceptTask(), notes},
		}), http.StatusOK)
	}
	r := newTaskVerificationRig(t, func(f testserver.TaskSettlementFixture) {
		document = apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md", first, strings.Replace(first, "Accept the release notes.", "Accept the notes of the work.", 1))
		selectPlan(t, f, 1, map[string]any{"id": "notes", "role": "acceptance"})
	})
	r.join(t)
	r.review(t, "review")
	_, accepted, owner := r.accept(t)
	_, stale := r.acceptTaskAsTheDaemonLaunchesIt(t, "notes", owner)
	selectPlan(t, r.TaskSettlementFixture, 2, map[string]any{"id": "notes", "role": "acceptance", "needs": []string{"review"}})
	r.gateDecidesFrom(t, "with notes made to need review", accepted.ID, stale.ID)
	gated, decided := r.gated(t), r.decided(t)
	want := []verificationMissing{refusedAcceptance("notes", stale.ID, tookNoWork)}
	if accepts := countedKinds(decided, "acceptance"); !gatePasses(gated) || decided.Pass || !slices.Equal(decided.Missing, want) ||
		len(accepts) != 1 || accepts[0].ID != accepted.ID {
		t.Fatalf("with notes made to need review: the gate answers %+v and the decision %+v; want the gate passing, and the decision counting accept's report %s alone and missing %+v",
			gated, decided, accepted.ID, want)
	}
}

func (r taskVerificationRig) reports71(t *testing.T, attempt, binding string, worker testserver.TourCaller, body string) report.Receipt {
	t.Helper()
	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, 71, taskVerificationHead, "open", r.Issue.Key)
	return r.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Decided #71", Verdict: "pass", Commit: taskVerificationHead, Body: body,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: 71}})
}

// TestTheVerificationDecisionCountsNoReviewThatNamesAnotherPullRequest decides #70, whose review is
// launched on #70 and reports #71, open at the same head.
func TestTheVerificationDecisionCountsNoReviewThatNamesAnotherPullRequest(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), acceptTask()))
	r.join(t)
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "review"))
	reviewer := r.Worker(t, "session-review")
	reported := r.reports71(t, attempt, r.ConfirmAt(t, attempt, reviewer, taskVerificationHead), reviewer, "{}")
	r.accept(t)
	gated, decided := r.gated(t), r.decided(t)
	want := []verificationMissing{{Kind: "attestation", Detail: "task review (reviewer): report " + reported.ID + " names " +
		apitest.SettlementRepo + "#71, not #70"}}
	if !gatePasses(gated) || decided.Pass || !slices.Equal(decided.Missing, want) || len(countedKinds(decided, "attestation")) != 0 {
		t.Fatalf("with review reporting #71: the gate answers %+v and the decision %+v; want the gate passing, and the decision counting no attestation and missing %+v",
			gated, decided, want)
	}
}

// TestTheVerificationDecisionCountsANeededTasksReviewOfItsOwnPullRequest decides #70 under a plan
// whose join, #70's own task, needs base, a task whose own pull request is #71: base reports #71, and
// base-review, which attests base, reports #71 too. An attestation of a task that the pull request's
// own task needs counts where it names that task's own pull request (spec R25 (2)); review, which
// attests join, still has no such exception.
func TestTheVerificationDecisionCountsANeededTasksReviewOfItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	join := apitest.JoinedTask()
	join["needs"] = []string{"base"}
	base := map[string]any{"id": "base", "role": "implementer", "merges": false}
	baseReview := map[string]any{"id": "base-review", "role": "reviewer", "attests": []string{"base"}, "merges": false}
	r := newTaskVerificationRig(t, ownerTaskPlan(t, base, baseReview, join, reviewTask("review"), acceptTask()))
	made := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "base"))
	implementer := r.Worker(t, "session-base")
	r.reports71(t, made, r.ConfirmAt(t, made, implementer, taskVerificationHead), implementer, `{"summary":"Made base on #71."}`)
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "base-review"))
	reviewer := r.Worker(t, "session-base-review")
	reviewed := r.reports71(t, attempt, r.ConfirmAt(t, attempt, reviewer, taskVerificationHead), reviewer, "{}")
	r.join(t)
	r.review(t, "review")
	r.accept(t)
	r.gateDecidesFrom(t, "with base-review reporting base's #71", reviewed.ID)
	gated, decided := r.gated(t), r.decided(t)
	if !gatePasses(gated) || !decided.Pass || !slices.ContainsFunc(countedKinds(decided, "attestation"), func(record verificationCounted) bool {
		return record.ID == reviewed.ID
	}) {
		t.Fatalf("with base-review reporting #71, base's own pull request: the gate answers %+v and the decision %+v; want both passing, with base-review's report %s counted as an attestation",
			gated, decided, reviewed.ID)
	}
}

// TestTheVerificationDecisionCountsNoReviewLaunchedOnAnotherPullRequestThatNamesThisOne decides #70,
// whose review reports #70 from a launch that is then placed on #71, open at the same head: the run
// names #71, so it decides nothing for #70 (spec R25), though its report names #70.
func TestTheVerificationDecisionCountsNoReviewLaunchedOnAnotherPullRequestThatNamesThisOne(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), acceptTask()))
	r.join(t)
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "review"))
	reviewer := r.Worker(t, "session-review")
	reported := r.ReportFor(t, attempt, r.ConfirmAt(t, attempt, reviewer, taskVerificationHead), reviewer, report.Facts{
		Summary: "Reviewed #70", Verdict: "pass", Commit: taskVerificationHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}})
	r.accept(t)
	r.launchOnPull71(t, attempt)
	decided := r.decided(t)
	want := []verificationMissing{{Kind: "attestation", Detail: "task review (reviewer): report " + reported.ID + " names " +
		apitest.SettlementRepo + "#71, not #70"}}
	if decided.Pass || !slices.Equal(decided.Missing, want) || len(countedKinds(decided, "attestation")) != 0 {
		t.Fatalf("with review reporting #70 from a launch on #71: the decision %+v; want it counting no attestation and missing %+v", decided, want)
	}
}

// TestTheVerificationDecisionCountsNoAcceptanceThatNamesAnotherPullRequest is the same for the acceptance.
func TestTheVerificationDecisionCountsNoAcceptanceThatNamesAnotherPullRequest(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), acceptTask()))
	r.join(t)
	r.review(t, "review")
	owner := r.architect(t, "session-task-architect")
	attempt := testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, apitest.TaskSlotIn(t, r.Workflow(t), "accept"))
	reported := r.reports71(t, attempt, r.ConfirmAt(t, attempt, owner, taskVerificationHead), owner, "")
	gated, decided := r.gated(t), r.decided(t)
	want := []verificationMissing{refusedAcceptance("accept", reported.ID, namesPull71), noTaskAcceptance}
	if !gatePasses(gated) || decided.Pass || !slices.Equal(decided.Missing, want) ||
		len(countedKinds(decided, "acceptance")) != 0 {
		t.Fatalf("with accept reporting #71: the gate answers %+v and the decision %+v; want the gate passing, and the decision counting no acceptance and missing %+v",
			gated, decided, want)
	}
}

// TestTheVerificationDecisionCountsNoReviewForWorkItDidNotAttest decides #70 under a plan whose second
// review needs join and attests nothing when it reports; the next version makes it attest join.
func TestTheVerificationDecisionCountsNoReviewForWorkItDidNotAttest(t *testing.T) {
	t.Parallel()
	const first = ":::plan_task{#join}\nJoin the work.\n:::\n\n:::plan_task{#review}\nReview the work.\n:::\n\n" +
		":::plan_task{#second}\nRead the guide.\n:::\n\n:::plan_task{#accept}\nAccept the work.\n:::\n"
	plan, document := uuid.NewString(), ""
	selectPlan := func(t *testing.T, f testserver.TaskSettlementFixture, version int, second map[string]any) {
		t.Helper()
		apitest.WantStatus(t, "select the owner plan", f.Call(t, http.MethodPut, "/plans/"+plan, f.Daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": document, "version": version,
			"tasks": []map[string]any{apitest.JoinedTask(), reviewTask("review"), second, acceptTask()},
		}), http.StatusOK)
	}
	r := newTaskVerificationRig(t, func(f testserver.TaskSettlementFixture) {
		document = apitest.UploadVersionsTo(t, f.Handler, f.Issue.Key, "plan.md", first, strings.Replace(first, "Read the guide.", "Review the work again.", 1))
		selectPlan(t, f, 1, map[string]any{"id": "second", "role": "reviewer", "needs": []string{"join"}, "attests": []string{}})
	})
	r.join(t)
	r.review(t, "review")
	_, second, _ := r.review(t, "second")
	r.accept(t)
	if before := r.decided(t); !before.Pass {
		t.Fatalf("before the plan change: the decision %+v; want a pass", before)
	}
	selectPlan(t, r.TaskSettlementFixture, 2, map[string]any{"id": "second", "role": "reviewer", "attests": []string{"join"}})
	gated, decided := r.gated(t), r.decided(t)
	want := []verificationMissing{{Kind: "attestation", Detail: "task second (reviewer): report " + second.ID + " was made by a task that did not attest join"}}
	if !gatePasses(gated) || decided.Pass || !slices.Equal(decided.Missing, want) {
		t.Fatalf("with second made to attest join: the gate answers %+v and the decision %+v; want the gate passing and the decision missing %+v",
			gated, decided, want)
	}
}

// TestTheVerificationDecisionCountsAReviewThatAlsoAttestsADelegatedTask decides #70 under a plan whose
// review attests join and, in two of the cases, a task that a child issue does. The child closed as
// verified before the review began, so the review is ready, and its attempt has join alone as input.
func TestTheVerificationDecisionCountsAReviewThatAlsoAttestsADelegatedTask(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	for _, c := range []struct {
		name    string
		attests []string
		owner   bool
	}{
		{"join alone", []string{"join"}, false},
		{"join and the delegated task", []string{"join", "delegated"}, false},
		{"join and the delegated task, in an owner's plan", []string{"join", "delegated"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newTaskVerificationRig(t, func(f testserver.TaskSettlementFixture) {
				apitest.ActivateQualifiedNeedFixture(t, f.Database)
				child := apitest.CreateAtCutIssue(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), "The delegated work", nil)
				apitest.AsOfWrite(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": f.Issue.Key}, "alice")
				apitest.AsOfWrite(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "done"}, "alice")
				tag, err := f.Database.Pool.Exec(t.Context(), `update events set payload = payload || jsonb_build_object(
					'close', jsonb_build_object('disposition', 'verified', 'request_id', $2::text, 'actor', actor))
					where id = (select id from events where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1)`, child, uuid.NewString())
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("mark the child's close as verified: %v, %d rows", err, tag.RowsAffected())
				}
				review := reviewTask("review")
				review["attests"] = c.attests
				delegated := map[string]any{"id": "delegated", "role": "implementer", "merges": false, "child_issue": child}
				tasks := []map[string]any{apitest.JoinedTask(), delegated, review, acceptTask()}
				if !c.owner {
					f.SetPlan(t, tasks...)
					return
				}
				doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", ":::plan_task{#join}\nJoin the work.\n:::\n\n"+
					":::plan_task{#delegated issue=\"dispatch://"+child+"\"}\nDo the delegated work.\n:::\n\n"+
					":::plan_task{#review}\nReview the work.\n:::\n\n:::plan_task{#accept}\nAccept the work.\n:::\n")
				apitest.WantStatus(t, "select the owner plan", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
					"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1, "tasks": tasks,
				}), http.StatusOK)
			})
			r.join(t)
			slot := apitest.TaskSlotIn(t, r.Workflow(t), "review")
			take := apitest.TakeTaskBody(r.Team, uuid.NewString(), slot.ReadinessRevision)
			if len(slot.DependencyInputs) != 0 {
				take["dependency_inputs"] = slot.DependencyInputs
			}
			attempt := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the review", r.Call(t, http.MethodPost,
				"/tasks/"+url.PathEscape(slot.Key)+"/take", r.Daemon, take), http.StatusOK)).Attempt
			reviewer := r.Worker(t, "session-review")
			r.ReportReview(t, attempt, r.ConfirmAt(t, attempt, reviewer, taskVerificationHead), reviewer, "pass")
			r.accept(t)
			for _, a := range r.Workflow(t).Attempts {
				if a.ID == attempt {
					t.Logf("review's inputs: %+v", a.Inputs)
				}
			}
			gated, decided := r.gated(t), r.decided(t)
			t.Logf("gate passes %t: %+v; missing %+v", gatePasses(gated), gated, decided.Missing)
			if !gatePasses(gated) {
				t.Fatalf("the merge gate does not pass: %+v", gated)
			}
			if !decided.Pass {
				t.Fatalf("the gate passes and the decision fails: missing %+v", decided.Missing)
			}
		})
	}
}

// fixJoinAtTheHead fails the build check at the head, so a CI fix attempt of join opens, reports the
// fix's pass at the same head, and passes the build check again: the fix becomes the attempt that
// binds #70, at the head where the earlier join attempt reported.
func (r taskVerificationRig) fixJoinAtTheHead(t *testing.T) string {
	t.Helper()
	r.PublishAt(t, taskVerificationHead, nil, *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{
		Check: "build", State: "no", Reason: "fail", CiCase: "failure", Version: 1}))
	view := r.Workflow(t)
	if len(view.CIFailures) != 1 {
		t.Fatalf("the failed build opened %d fixes; want one: %+v", len(view.CIFailures), view.CIFailures)
	}
	fix := view.CIFailures[0].Fix
	fixer := r.Worker(t, "session-join-fix")
	r.ReportFor(t, fix, r.ConfirmAt(t, fix, fixer, taskVerificationHead), fixer,
		report.Facts{Summary: "Fixed the build", Verdict: "pass", Commit: taskVerificationHead})
	r.PublishAt(t, taskVerificationHead, nil, *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{
		Check: "build", State: "yes", CiCase: "success", Version: 1}))
	return fix
}

// wantAcceptanceAfterAFix decides #70 once join's CI fix attempt fix binds it: the merge gate's
// producer is the fix, and both the gate and the decision pass, with accept's report counted, as
// accept took an attempt of join, the task the fix is an attempt of.
func (r taskVerificationRig) wantAcceptanceAfterAFix(t *testing.T, fix string, accepted report.Receipt) {
	t.Helper()
	if evidence := r.evidence(t); evidence.Producer == nil || evidence.Producer.ID != fix {
		t.Fatalf("the merge gate's producer is %+v; want join's fix attempt %s", evidence.Producer, fix)
	}
	gated, decided := r.gated(t), r.decided(t)
	if accepts := countedKinds(decided, "acceptance"); !gatePasses(gated) || !decided.Pass || len(accepts) != 1 || accepts[0].ID != accepted.ID {
		t.Fatalf("with join's fix binding #70: the gate answers %+v and the decision %+v; want both passing, with accept's report %s counted",
			gated, decided, accepted.ID)
	}
}

// TestTheVerificationDecisionCountsAnAcceptanceMadeAfterACIFixOfTheWork decides #70 where a CI fix
// attempt of join reports at the head that the first join attempt reported, before accept is made:
// accept took review, which took the first join attempt, and the fix now binds #70.
func TestTheVerificationDecisionCountsAnAcceptanceMadeAfterACIFixOfTheWork(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), acceptTask()))
	r.join(t)
	r.review(t, "review")
	fix := r.fixJoinAtTheHead(t)
	_, accepted := r.acceptAsTheDaemonLaunchesIt(t)
	r.wantAcceptanceAfterAFix(t, fix, accepted)
}

// TestTheVerificationDecisionCountsAnAcceptanceMadeBeforeACIFixOfTheWork is the same with the fix
// made after accept reports: review and accept still stand, and the fix now binds #70.
func TestTheVerificationDecisionCountsAnAcceptanceMadeBeforeACIFixOfTheWork(t *testing.T) {
	t.Parallel()
	r := newTaskVerificationRig(t, ownerTaskPlan(t, apitest.JoinedTask(), reviewTask("review"), acceptTask()))
	r.join(t)
	r.review(t, "review")
	_, accepted := r.acceptAsTheDaemonLaunchesIt(t)
	fix := r.fixJoinAtTheHead(t)
	r.wantAcceptanceAfterAFix(t, fix, accepted)
}
