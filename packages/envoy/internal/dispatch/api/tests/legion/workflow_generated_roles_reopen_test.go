//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

const reopenTester = "tester"

type reopenMerge struct {
	task, head, landed string
	number             int
}

var (
	firstReopenMerge  = reopenMerge{"first", apitest.TaskWorkflowHead, strings.Repeat("a", 40), apitest.SettlementPull}
	secondReopenMerge = reopenMerge{"second", apitest.LifecycleNextHead, strings.Repeat("c", 40), apitest.SettlementPull + 1}
)

// reopenRig drives one issue through Dispatch's own routes: the daemon's plans, its workers' takes,
// confirmations and reports, and the issue's close and reopen. Only GitHub's view of a pull request
// is written into the store, as the other tests of protected delivery write it. The Verification
// lists a default_branch check, so each delivered merge has a production check to run.
type reopenRig struct {
	testserver.TaskSettlementFixture
	close testserver.CloseRig
}

func newReopenRig(t *testing.T) reopenRig {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.HoldSettlementRepository(t)
	rig.ServeTaskPullIdentity(apitest.SettlementRepo, secondReopenMerge.number)
	apitest.SeedExec(t, rig.Database, "the protected base of "+apitest.SettlementRepo, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
	r := reopenRig{
		TaskSettlementFixture: testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()},
		close: testserver.CloseRig{RouteTour: rig.RouteTour, Project: core.LegionProjectOfForTest(rig.Issue.Key),
			Issue: rig.Issue.Key, Daemon: rig.Daemon},
	}
	listAfterMergeCheck(t, r.TaskSettlementFixture)
	return r
}

// passCheck records the pass of the Verification's check at the merge m, which the close needs.
func (r reopenRig) passCheck(t *testing.T, m reopenMerge) {
	t.Helper()
	passAfterMerge(t, r.TaskSettlementFixture, "d1", m.landed)
}

// selectPlan selects the daemon's plan of generation, in which each task merges separately and
// each merge has a production check.
func (r reopenRig) selectPlan(t *testing.T, generation int, tasks ...string) {
	t.Helper()
	planned := make([]map[string]any, len(tasks))
	for i, task := range tasks {
		planned[i] = map[string]any{"id": task, "role": "implementer", "agent": "implement-" + task, "merges": true}
	}
	apitest.WantStatus(t, fmt.Sprintf("select the plan of generation %d", generation),
		r.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), r.Daemon, map[string]any{
			"source": "default", "generation": generation, "production_check_role": reopenTester, "tasks": planned,
		}), http.StatusOK)
}

// deliver has the task's worker report its pull request, then records GitHub's merge of that pull
// request into the protected base.
func (r reopenRig) deliver(t *testing.T, m reopenMerge) string {
	t.Helper()
	apitest.WriteHead(t, r.Database, apitest.SettlementRepo, m.number, m.head, "open", r.Issue.Key)
	apitest.VerifyFixturePullRepository(t, r.Database, apitest.SettlementRepo, m.number)
	apitest.SeedExec(t, r.Database, "the complete attribution of the pull request", `update pull_request_heads
		set attribution_complete = true where repo = $1 and number = $2 and issue_key = $3`,
		apitest.SettlementRepo, m.number, r.Issue.Key)
	attempt := r.Take(t, m.task, r.Team)
	worker := r.Worker(t, "session-reopen-"+m.task)
	r.ReportFor(t, attempt, r.Confirm(t, attempt, r.Team, worker), worker, report.Facts{
		Summary: "Work published", Body: "{}", Commit: m.head,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: m.number},
	})
	apitest.WriteKnownMergeOnBase(t, r.Database, apitest.SettlementRepo, m.number, m.head, r.Issue.Key, "main", m.landed)
	apitest.VerifyFixturePullRepository(t, r.Database, apitest.SettlementRepo, m.number)
	if !apitest.TaskAttemptIn(t, r.Workflow(t), attempt).Delivered {
		t.Fatalf("the protected merge of %s did not deliver its attempt %s", m.task, attempt)
	}
	return attempt
}

// offered returns the retro and production check slots that the workflow offers for the merge of
// the task whose key is serves: ready to take, or held and ready to launch.
func (r reopenRig) offered(t *testing.T, serves string) []workflowstore.TaskSlot {
	t.Helper()
	var offered []workflowstore.TaskSlot
	for _, slot := range r.Workflow(t).Tasks {
		if slot.Serves != nil && *slot.Serves == serves && (slot.Role == "retro" || slot.Role == reopenTester) &&
			(slot.Ready || slot.LaunchReady) {
			offered = append(offered, slot)
		}
	}
	return offered
}

type reopenRun struct {
	slot              workflowstore.TaskSlot
	attempt, binding  string
	worker            testserver.TourCaller
	production        bool
	landed            string
	pullRequestNumber int
}

// take takes the offered retro or production check slot for the merge m.
func (r reopenRig) take(t *testing.T, slot workflowstore.TaskSlot, m reopenMerge) reopenRun {
	t.Helper()
	return reopenRun{slot: slot, attempt: testserver.TakeGeneratedRolesTask(t, r.TaskSettlementFixture, slot),
		worker: r.Worker(t, "session-reopen-"+uuid.NewString()), production: slot.Role == reopenTester,
		landed: m.landed, pullRequestNumber: m.number}
}

// launch confirms the run's first launch: a production check at the protected merge it checks.
func (r reopenRig) launch(t *testing.T, run reopenRun) reopenRun {
	t.Helper()
	if !run.production {
		run.binding = r.Confirm(t, run.attempt, r.Team, run.worker)
		return run
	}
	run.binding = uuid.NewString()
	apitest.WantStatus(t, "confirm the production check at its protected merge", r.Call(t, http.MethodPut,
		"/runs/"+run.attempt+"/launches/1"+apitest.DurableReportBind, r.Daemon, map[string]any{
			"team_run": r.Team, "session": run.worker.Token, "binding_id": run.binding,
			"repository": apitest.SettlementRepo, "pull_request": run.pullRequestNumber, "revision": run.landed,
			"readiness_revision": r.LaunchRevision(t, run.attempt),
		}), http.StatusOK)
	return run
}

// report records the run's passing report through the report route.
func (r reopenRig) report(t *testing.T, run reopenRun) {
	t.Helper()
	facts := report.Facts{Summary: "Retrospective of the delivered merge"}
	if run.production {
		facts = report.Facts{Summary: "Checked the protected merge", Body: "{}", Commit: run.landed, Verdict: "pass"}
	}
	r.ReportFor(t, run.attempt, run.binding, run.worker, facts)
}

// finishAll runs each offered slot of the merge m to its passing report.
func (r reopenRig) finishAll(t *testing.T, slots []workflowstore.TaskSlot, m reopenMerge) {
	t.Helper()
	for _, slot := range slots {
		r.report(t, r.launch(t, r.take(t, slot, m)))
	}
}

// requireTakeRefused checks that Dispatch refuses a take of the generated slot key at the slot's
// own readiness revision. The slot is read from the store, because the workflow snapshot leaves out
// an untaken generated slot that is not ready.
func (r reopenRig) requireTakeRefused(t *testing.T, key string) {
	t.Helper()
	stored, err := workflowstore.ReadTaskWorkflow(t.Context(), r.Database.Pool, r.Issue.Key)
	if err != nil {
		t.Fatalf("read the task workflow of %s: %v", r.Issue.Key, err)
	}
	slot := stored.Slot(key)
	if slot == nil {
		t.Fatalf("the plan holds no slot %s, so a refused take of it proves nothing", key)
	}
	apitest.WantStatus(t, "refuse a second run of the merge's "+key, r.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(key)+"/take",
		r.Daemon, apitest.TakeTaskBody(r.Team, uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict)
}

func (r reopenRig) requireClosed(t *testing.T) {
	t.Helper()
	testserver.WantClosed(t, r.close.Close(t, r.close.Daemon, uuid.NewString(), r.close.Revision(t)), core.CloseOutcomeClosedForTest)
}

func (r reopenRig) reopen(t *testing.T, generation int, tasks ...string) {
	t.Helper()
	apitest.SetIssueStatus(t, r.Handler, r.Issue.Key, "todo")
	r.selectPlan(t, generation, tasks...)
	apitest.SetIssueStatus(t, r.Handler, r.Issue.Key, "in_progress")
}

func generatedRetroKey(generation int, serves string) string {
	return fmt.Sprintf("generated/retro/%d/%s", generation, serves)
}

// R13 and R22: a reopen selects the plan of a new generation, and the key of each generated slot
// names its generation, so the new plan holds a second retro slot and a second production check
// slot for the merge the first generation delivered. That merge's retro and production check
// reported in the first generation, so Dispatch offers neither again and refuses a take of either.
// The requested work runs, and its own merge gets its own retro and production check. The close
// after the reopen stands on the first generation's production check of the earlier merge.
func TestAReopenOffersNoSecondRetroOrProductionCheckForAMergeThatHasThem(t *testing.T) {
	r := newReopenRig(t)
	r.selectPlan(t, 1, "first")
	r.deliver(t, firstReopenMerge)
	firstKey := apitest.TaskSlotIn(t, r.Workflow(t), "first").Key
	duties := r.offered(t, firstKey)
	if len(duties) != 2 || duties[0].Role == duties[1].Role {
		t.Fatalf("the protected merge of first is offered %+v, want its retro and its production check", duties)
	}
	r.finishAll(t, duties, firstReopenMerge)
	if offered := r.offered(t, firstKey); len(offered) != 0 {
		t.Fatalf("the finished retro and production check of first are still offered: %+v", offered)
	}
	r.passCheck(t, firstReopenMerge)
	r.requireClosed(t)

	r.reopen(t, 2, "first", "second")
	if offered := r.offered(t, firstKey); len(offered) != 0 {
		t.Fatalf("after the reopen Dispatch offers %+v for the merge of first, whose retro and production check reported", offered)
	}
	r.requireTakeRefused(t, generatedRetroKey(2, firstKey))
	r.requireTakeRefused(t, workflowstore.GeneratedProductionTaskKey(2, firstKey))
	if second := apitest.TaskSlotIn(t, r.Workflow(t), "second"); !second.Ready {
		t.Fatalf("the reopen did not start the requested task: %+v", second)
	}

	r.deliver(t, secondReopenMerge)
	secondKey := apitest.TaskSlotIn(t, r.Workflow(t), "second").Key
	duties = r.offered(t, secondKey)
	want := []string{generatedRetroKey(2, secondKey), workflowstore.GeneratedProductionTaskKey(2, secondKey)}
	var ready []string
	for _, slot := range duties {
		if slot.Ready {
			ready = append(ready, slot.Key)
		}
	}
	slices.Sort(ready)
	slices.Sort(want)
	if len(duties) != len(want) || !slices.Equal(ready, want) {
		t.Fatalf("the merge after the reopen is offered %+v, want exactly %v ready", duties, want)
	}
	if offered := r.offered(t, firstKey); len(offered) != 0 {
		t.Fatalf("the merge of second brought back the duties of first's merge: %+v", offered)
	}
	r.finishAll(t, duties, secondReopenMerge)
	r.passCheck(t, secondReopenMerge)
	r.requireClosed(t)
}

// A merge's retro or production check that an earlier generation started, and that is still going
// when the reopen comes, stays that merge's one run. Dispatch offers no second one in the new
// generation and refuses a take of it, the run launches and reports under its own slot, and its
// report finishes the merge's retro and production check for the new generation and its close.
func TestARunStartedBeforeAReopenStaysTheMergesOneRun(t *testing.T) {
	r := newReopenRig(t)
	r.selectPlan(t, 1, "first")
	r.deliver(t, firstReopenMerge)
	firstKey := apitest.TaskSlotIn(t, r.Workflow(t), "first").Key
	duties := r.offered(t, firstKey)
	if len(duties) != 2 || duties[0].Role == duties[1].Role {
		t.Fatalf("the protected merge of first is offered %+v, want its retro and its production check", duties)
	}
	var retro, production reopenRun
	for _, slot := range duties {
		run := r.take(t, slot, firstReopenMerge)
		if run.production {
			production = run
		} else {
			retro = r.launch(t, run)
		}
	}
	r.passCheck(t, firstReopenMerge)
	r.close.PatchDone(t, r.Issue.Key)

	r.reopen(t, 2, "first")
	r.requireTakeRefused(t, generatedRetroKey(2, firstKey))
	r.requireTakeRefused(t, workflowstore.GeneratedProductionTaskKey(2, firstKey))
	for _, slot := range r.offered(t, firstKey) {
		if slot.Ready || slot.Key != retro.slot.Key && slot.Key != production.slot.Key {
			t.Fatalf("after the reopen Dispatch offers %+v, want only the runs taken before it", slot)
		}
	}
	r.report(t, r.launch(t, production))
	r.report(t, retro)
	if offered := r.offered(t, firstKey); len(offered) != 0 {
		t.Fatalf("the runs taken before the reopen reported, and Dispatch still offers %+v", offered)
	}
	r.requireTakeRefused(t, generatedRetroKey(2, firstKey))
	r.requireTakeRefused(t, workflowstore.GeneratedProductionTaskKey(2, firstKey))
	r.requireClosed(t)
}
