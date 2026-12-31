//go:build testhooks

package checks_test

import (
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

// childResultJoin is a parent issue whose join delivers its pull request and depends on the ready
// result of a child issue's task (spec Design: a parent's join can depend on a specific child
// task's ready result), with an independent review of the join that passes the pull request's
// head. The pull request, its base and the review's placement are those of
// TestTaskCarryRefusesADecidingReportThatChangedAfterTheDecision. The pull request head stays
// fixed in every test.
type childResultJoin struct {
	tour             *testserver.RouteTour
	parent, child    testserver.DependencyPlanIssue
	repo, base, head string
	team             string
	childAttempt     string
	childReceipt     string
	joinReceipt      string
}

func newChildResultJoin(t *testing.T) childResultJoin {
	t.Helper()
	tour := testserver.NewRouteTour(t)
	apitest.UseQualifiedPlanWriter(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	r := childResultJoin{tour: tour, team: uuid.NewString(), repo: mergewindowtest.Repo, head: apitest.TaskWorkflowHead}
	r.child = testserver.NewDependencyPlanIssue(t, tour, "work")
	r.parent = testserver.NewDependencyPlanIssue(t, tour, "join", "review")
	work := apitest.GraphTask("work")
	work["repository"] = "example/producer"
	apitest.WantStatus(t, "select the child's task", tour.Serve(r.child.Selection(t, uuid.NewString(), 2, work)), http.StatusOK)
	apitest.WantStatus(t, "select the parent's join of the child's ready result", tour.Serve(r.parent.Selection(t, uuid.NewString(), 2,
		joinNeeding(r.child), apitest.ReviewOfJoin("review"))), http.StatusOK)
	h := mergewindowtest.NewHarness(t, tour.Database)
	r.base = h.Origin.SHA("main")
	f := r.settlement()
	f.ServeTaskPullIdentity(r.repo, apitest.SettlementPull)
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), r.repo)
	h.Open(apitest.SettlementPull, f.Issue.Key, apitest.LifecycleNextHead, "joined", "main")
	apitest.VerifyFixturePullRepository(t, f.Database, r.repo, apitest.SettlementPull)
	r.childAttempt = r.Take(t, r.child, "work")
	childWorker := r.child.Worker(t, "session-child-work")
	r.childReceipt = apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the child's task reports its ready result",
		r.child.Submit(t, r.childAttempt, r.child.Confirm(t, r.childAttempt, r.team, childWorker), childWorker,
			report.Facts{Summary: "Finished the child's work", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)).ID
	joined := r.Take(t, r.parent, "join")
	joiner := r.parent.Worker(t, "session-joiner")
	r.joinReceipt = f.ReportFor(t, joined, f.ConfirmAuthor(t, joined, r.team, joiner), joiner, report.Facts{
		Summary: "Joined the child's result", Commit: apitest.LifecycleNextHead,
		PullRequest: &report.ResultPullRequest{Repository: r.repo, Number: apitest.SettlementPull},
	}).ID
	h.Push(apitest.SettlementPull, r.head)
	apitest.VerifyFixturePullRepository(t, f.Database, r.repo, apitest.SettlementPull)
	review := r.Take(t, r.parent, "review")
	reviewer := r.parent.Worker(t, "session-reviewer")
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the review at the carried head", f.Call(t, http.MethodPut,
		"/runs/"+review+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
			TeamRun: r.team, Session: reviewer.Token, AgentKey: reviewer.Token, BindingID: binding,
			Repository: r.repo, Revision: r.head, ReadinessRevision: f.LaunchRevision(t, review),
		}), http.StatusOK)
	passed := f.ReportReview(t, review, binding, reviewer, "pass")
	apitest.WantStatus(t, "apply the review's pass", f.Call(t, http.MethodPut,
		"/runs/"+review+"/report-applications/"+passed.ID, f.Daemon, nil), http.StatusOK)
	return r
}

// settlement is the parent as a task settlement fixture, for its placement and pull helpers.
func (r childResultJoin) settlement() testserver.TaskSettlementFixture {
	return testserver.TaskSettlementFixture{TaskWorkflowRig: r.parent.TaskWorkflowRig, Team: r.team}
}

// joinNeeding is the parent's join, which delivers the pull request and needs the child's task.
func joinNeeding(child testserver.DependencyPlanIssue) map[string]any {
	return map[string]any{"id": "join", "role": "joiner", "merges": true, "needs": []string{child.Need("work")}}
}

// take takes task in rig with the exact dependency results it waits on.
func (r childResultJoin) Take(t *testing.T, rig testserver.DependencyPlanIssue, task string) string {
	t.Helper()
	body := apitest.TakeTaskBody(r.team, uuid.NewString(), rig.Revision(t, task))
	for _, slot := range testserver.ReadDependencyWorkflow(t, rig.TaskWorkflowRig).Tasks {
		if slot.ID == task && !slot.Cancelled && len(slot.DependencyInputs) != 0 {
			body["dependency_inputs"] = slot.DependencyInputs
		}
	}
	return apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take "+task, r.tour.Serve(rig.RequestFor(t, http.MethodPost,
		"/tasks/"+testserver.SelectedDependencyTaskPath(t, rig, task)+"/take", rig.Daemon, body)), http.StatusOK)).Attempt
}

// decide makes the parent's decision at the fixed head from a new snapshot, with GitHub's
// answers held still (carriedEverywhere).
func (r childResultJoin) decide(t *testing.T, gate *delivery.GateReader) (delivery.TaskGateResultForTest, workflowstore.MergeEvidence) {
	t.Helper()
	snapshot, err := api.ServerReadIssueWorkflowForTest(api.GateReaderSForTest(gate), t.Context(), r.parent.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	w := snapshot.TaskWorkflow
	decided, err := w.MergeEvidence(t.Context(), carriedEverywhere{}, r.head, r.repo, r.base, apitest.SettlementPull)
	if err != nil {
		t.Fatal(err)
	}
	return delivery.TaskGateResultOfForTest(w, decided), decided
}

// decideAdmitted is decide, and fails unless the decision is accepted, carries the join's receipt
// alone, and locks the parent and the child.
func (r childResultJoin) decideAdmitted(t *testing.T, gate *delivery.GateReader) delivery.TaskGateResultForTest {
	t.Helper()
	evidence, decided := r.decide(t, gate)
	owners := []string{r.parent.Issue.Key, r.child.Issue.Key}
	slices.Sort(owners)
	if !decided.Accepted || len(decided.Missing) != 0 || !slices.Equal(decided.Carried, []string{r.joinReceipt}) {
		t.Fatalf("the parent's decision at %s = %+v; want it accepted, carrying %s alone", r.head, decided, r.joinReceipt)
	}
	if !slices.Equal(decided.Basis.Owners, owners) || !slices.ContainsFunc(decided.Basis.Dependencies, func(d workflowstore.TaskDependencyResult) bool {
		return d.Issue == r.child.Issue.Key && d.Attempt == r.childAttempt && d.Revision == apitest.TaskWorkflowHead
	}) {
		t.Fatalf("the decision's basis names owners %v and child results %+v; want owners %v and the child's result %s at %s",
			decided.Basis.Owners, decided.Basis.Dependencies, owners, r.childAttempt, apitest.TaskWorkflowHead)
	}
	return evidence
}

// correctChild replaces the child's ready result with a new result at another revision, as the
// task path does. A task receipt is never returned (workflowstore.SetRunReportDisposition), and a
// launch holds one current receipt, so the child's task gets a new attempt: its plan now makes
// work need a prerequisite task's ready result, which the first attempt was not granted on. That
// attempt's dependency basis is no longer current (DependencyBasisCurrent), work is ready again,
// and the new attempt reports at lifecycleNextHead.
func (r childResultJoin) correctChild(t *testing.T) {
	t.Helper()
	prerequisite := testserver.NewDependencyPlanIssue(t, r.tour, "seed")
	seed := apitest.GraphTask("seed")
	seed["repository"] = "example/producer"
	apitest.WantStatus(t, "select the prerequisite's task", r.tour.Serve(prerequisite.Selection(t, uuid.NewString(), 2, seed)), http.StatusOK)
	seeded := r.Take(t, prerequisite, "seed")
	seeder := prerequisite.Worker(t, "session-child-seed")
	apitest.WantStatus(t, "the prerequisite's task reports its ready result", prerequisite.Submit(t, seeded,
		prerequisite.Confirm(t, seeded, r.team, seeder), seeder,
		report.Facts{Summary: "Produced the child's prerequisite", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK)
	work := apitest.GraphTask("work", prerequisite.Need("seed"))
	work["repository"] = "example/producer"
	apitest.WantStatus(t, "the child's task now needs the prerequisite's result", r.tour.Serve(r.child.Selection(t, uuid.NewString(), 3, work)),
		http.StatusOK)
	attempt := r.Take(t, r.child, "work")
	if attempt == r.childAttempt {
		t.Fatalf("the child's task was taken again as its first attempt %s; want a new attempt", attempt)
	}
	worker := r.child.Worker(t, "session-child-work-corrected")
	corrected := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the child's task corrects its result", r.child.Submit(t, attempt,
		r.child.Confirm(t, attempt, r.team, worker), worker,
		report.Facts{Summary: "Finished the child's work, corrected", Commit: apitest.LifecycleNextHead, Body: "{}"}), http.StatusOK))
	if corrected.ID == "" || corrected.ID == r.childReceipt || corrected.Run != attempt || corrected.Commit != apitest.LifecycleNextHead {
		t.Fatalf("the child's correction answered %+v; want a new receipt of %s at %s", corrected, attempt, apitest.LifecycleNextHead)
	}
}

func (r childResultJoin) carriedHeads(t *testing.T) int64 {
	t.Helper()
	return apitest.CountRows(t, r.tour.Database, `select count(*) from workflow_task_carried_heads where issue_key = $1`, r.parent.Issue.Key)
}

func (r childResultJoin) carriedJoin(t *testing.T) int64 {
	t.Helper()
	return apitest.CountRows(t, r.tour.Database, `select count(*) from workflow_task_carried_heads
		where issue_key = $1 and receipt_id = $2::uuid and head_sha = $3 and not joined_withdrawn`, r.parent.Issue.Key, r.joinReceipt, r.head)
}

func requireCarryConflict(t *testing.T, err error, what string) {
	t.Helper()
	var refusal *apicode.Refused
	if !errors.Is(err, core.ErrReportStaleForTest) || !errors.As(err, &refusal) || refusal.Code.Name() != "RUN_REPORT_CONFLICT" {
		t.Fatalf("%s: err=%v, want 409 RUN_REPORT_CONFLICT", what, err)
	}
}

// TestTaskCarryLocksTheChildWhoseReadyResultItsJoinUses orders the parent's carry and the child's
// correction of the ready result that the parent's join depends on, with the pull request head
// fixed. A child correction moves no revision of the parent, so the parent's write must hold the
// child owner's lock while it rechecks and writes.
//   - child_correction_first: the child's correction commits, then the parent writes its earlier
//     decision. The write must wait for the lock of the child's owner (here held by a writer of
//     the child), then refuse with 409 and write nothing.
//   - parent_decision_first: the parent's decision writes once; the child's correction then
//     changes nothing that was carried, and the same decision cannot write again.
//
// Red control: lockMergeEvidence locks only the parent (rc13-lock-only-the-parent.patch). The
// parent's write then does not wait for the child's writer, and child_correction_first fails.
func TestTaskCarryLocksTheChildWhoseReadyResultItsJoinUses(t *testing.T) {
	t.Run("child_correction_first", func(t *testing.T) {
		r := newChildResultJoin(t)
		evidence := r.decideAdmitted(t, delivery.NewGateReader((*api.ServerDepsForTest(r.tour.Served)), nil))
		r.correctChild(t)
		childWriter, err := r.tour.Database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer childWriter.Rollback(t.Context())
		if err := store.LockOwners(t.Context(), childWriter, store.IssueOwner(r.child.Issue.Key)); err != nil {
			t.Fatal(err)
		}
		callStore, pid := apitest.OneConnectionStoreOn(t, r.tour.Database.Pool.Config())
		deps := (*api.ServerDepsForTest(r.tour.Served))
		deps.Store = callStore
		gate := delivery.NewGateReader(deps, nil)
		answered := make(chan error, 1)
		go func() {
			answered <- delivery.GateReaderRecordTaskCarryForTest(gate, t.Context(), r.parent.Issue.Key, r.repo, apitest.SettlementPull, r.base, r.head, evidence, true)
		}()
		if err, ended := storetest.WaitForQueuedBehind(t, childWriter, pid, answered); ended {
			t.Fatalf("the parent's carry answered %v without waiting for the lock of %s, whose ready result its join uses", err, r.child.Issue.Key)
		}
		if err := childWriter.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireCarryConflict(t, <-answered, "the parent's carry after the child's correction")
		if got := r.carriedHeads(t); got != 0 {
			t.Fatalf("the refused carry left %d carried heads, want none at the fixed head %s", got, r.head)
		}
	})
	t.Run("parent_decision_first", func(t *testing.T) {
		r := newChildResultJoin(t)
		gate := delivery.NewGateReader((*api.ServerDepsForTest(r.tour.Served)), nil)
		evidence := r.decideAdmitted(t, gate)
		if err := delivery.GateReaderRecordTaskCarryForTest(gate, t.Context(), r.parent.Issue.Key, r.repo, apitest.SettlementPull, r.base, r.head, evidence, true); err != nil {
			t.Fatalf("the parent's carry before the child's correction: %v", err)
		}
		if got, all := r.carriedJoin(t), r.carriedHeads(t); got != 1 || all != 1 {
			t.Fatalf("the parent's carry recorded %d heads for %s (%d in all), want that one", got, r.joinReceipt, all)
		}
		r.correctChild(t)
		requireCarryConflict(t, delivery.GateReaderRecordTaskCarryForTest(gate, t.Context(), r.parent.Issue.Key, r.repo, apitest.SettlementPull, r.base, r.head, evidence, true),
			"the same decision after the child's correction")
		if got, all := r.carriedJoin(t), r.carriedHeads(t); got != 1 || all != 1 {
			t.Fatalf("after the child's correction there are %d heads for %s (%d in all), want the one carried before it", got, r.joinReceipt, all)
		}
	})
}

// TestTaskCarryRestartsWhenItsLockSetChanges changes the owner set between the parent's decision
// and its locks: the parent's plan now has the join need another child's task. Under the locks of
// the parent and the first child, the held workflow names the second child too, so the round
// takes no row and the carry discovers again. The second round reads the new plan and decides on
// the set it names, not the first round's set, and writes no carried head, since the join was
// granted on the first child's result.
//
// Red control: restartOnNewOwners makes one round (rc14-no-restart.patch). The first round's
// owner change then ends in 409 after one round, and the test fails.
func TestTaskCarryRestartsWhenItsLockSetChanges(t *testing.T) {
	r := newChildResultJoin(t)
	other := testserver.NewDependencyPlanIssue(t, r.tour, "work")
	apitest.WantStatus(t, "select another child's task", r.tour.Serve(other.Selection(t, uuid.NewString(), 2, apitest.GraphTask("work"))), http.StatusOK)
	gate := delivery.NewGateReader((*api.ServerDepsForTest(r.tour.Served)), nil)
	var owners [][]string
	_, err := delivery.RestartOnNewOwnersForTest(func() (struct{}, error) {
		evidence, decided := r.decide(t, gate)
		owners = append(owners, decided.Basis.Owners)
		if len(owners) == 1 {
			apitest.WantStatus(t, "the parent's join now needs another child's task", r.tour.Serve(r.parent.Selection(t, uuid.NewString(), 3,
				joinNeeding(other), apitest.ReviewOfJoin("review"))), http.StatusOK)
		}
		if !decided.Accepted || len(decided.Missing) != 0 || len(decided.Carried) == 0 {
			return struct{}{}, nil
		}
		return struct{}{}, delivery.GateReaderRecordTaskCarryForTest(gate, t.Context(), r.parent.Issue.Key, r.repo, apitest.SettlementPull, r.base, r.head, evidence, true)
	})
	if len(owners) != 2 {
		t.Fatalf("the carry made %d rounds with owners %v; want a second round after the owner set changed", len(owners), owners)
	}
	first := []string{r.parent.Issue.Key, r.child.Issue.Key}
	slices.Sort(first)
	if !slices.Equal(owners[0], first) {
		t.Fatalf("the first round's owners are %v; want %v", owners[0], first)
	}
	if slices.Equal(owners[1], owners[0]) {
		t.Fatalf("the second round decided on the first round's owners %v; want the set the new plan names", owners[1])
	}
	if err != nil && !errors.Is(err, core.ErrReportStaleForTest) {
		t.Fatalf("the second round answered %v; want a decision or a stale refusal", err)
	}
	if got := r.carriedHeads(t); got != 0 {
		t.Fatalf("the carry after the owner set changed recorded %d heads, want none", got)
	}
}

// TestRestartOnNewOwnersEndsAfterItsBound makes every round see new owners: the carry ends in
// 409 after maxEvidenceLockRounds rounds.
func TestRestartOnNewOwnersEndsAfterItsBound(t *testing.T) {
	rounds := 0
	_, err := delivery.RestartOnNewOwnersForTest(func() (int, error) {
		rounds++
		return rounds, delivery.ErrEvidenceOwnersChangedForTest
	})
	if rounds != delivery.MaxEvidenceLockRoundsForTest {
		t.Fatalf("made %d rounds, want %d", rounds, delivery.MaxEvidenceLockRoundsForTest)
	}
	requireCarryConflict(t, err, "the carry whose owners change in every round")
}
