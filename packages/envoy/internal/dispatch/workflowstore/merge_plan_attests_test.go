package workflowstore

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func mergePlanTask(id, role string, merges *bool, needs []string, attests ...string) PlanTask {
	task := PlanTask{ID: id, Role: role, Merges: merges, Attests: attests}
	if needs != nil {
		task.Needs = &needs
	}
	return task
}

func planTaskIDs(tasks []PlanTask) []string {
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.ID)
	}
	return ids
}

// The join merges api and reaches runner by attests alone, next merges after the join, and accept
// needs runner's review and next. The join's merge holds runner's work, so it waits for accept,
// which waits for next, which waits for the join's delivery. Dispatch refuses the plan and names
// the cycle. Controls: the join that needs runner, and accept without its need of next, which has
// no cycle.
func TestAPlanRefusesAnAcceptanceThatWaitsForTheDeliveryOfAJoinThatAttestsItsInput(t *testing.T) {
	t.Parallel()
	const cycle = "cycle of task dependencies through merge delivery: " +
		"next (ready) needs join (delivered) needs accept (ready) needs next (ready)"
	attestsRunner := mergePlanTask("join", "joiner", new(true), []string{"api"}, "runner")
	needsRunner := mergePlanTask("join", "joiner", new(true), []string{"api", "runner"})
	for _, tc := range []struct {
		name        string
		join        PlanTask
		acceptNeeds []string
		want        string
	}{
		{name: "the join reaches runner by attests alone", join: attestsRunner, acceptNeeds: []string{"runner-review", "next"}, want: cycle},
		{name: "control: the join needs runner", join: needsRunner, acceptNeeds: []string{"runner-review", "next"}, want: cycle},
		{name: "control: accept needs only runner's review", join: attestsRunner, acceptNeeds: []string{"runner-review"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tasks := []PlanTask{
				mergePlanTask("api", "implementer", new(false), nil),
				mergePlanTask("runner", "implementer", new(false), nil),
				mergePlanTask("runner-review", "reviewer", nil, nil, "runner"),
				tc.join,
				mergePlanTask("next", "implementer", new(true), []string{"join"}),
				mergePlanTask("accept", RoleAcceptance, nil, tc.acceptNeeds),
			}
			err := validateTaskPlan("LEG-1", tasks)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("validateTaskPlan = %v, want no refusal", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("validateTaskPlan = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}

// Work that leaves its merge open goes with the join that needs it, also when that join attests other
// work. Control: a check with a producer role and no merge of its own leaves the work to merge itself.
func TestAJoinThatAttestsOtherWorkMergesTheWorkItNeeds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		merges *bool
		want   bool
	}{
		{name: "the join merges", merges: new(true)},
		{name: "control: the check has no merge", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			work := mergePlanTask("work", "implementer", nil, nil)
			plan := &Plan{Issue: "LEG-1", Tasks: []PlanTask{
				work,
				mergePlanTask("other", "implementer", new(false), nil),
				mergePlanTask("outer", "joiner", tc.merges, []string{"work"}, "other"),
			}}
			if got := plan.SeparatelyMerges(work); got != tc.want {
				t.Fatalf("work merges on its own = %t, want %t", got, tc.want)
			}
		})
	}
}

// A join that attests another join holds the work of both, so an acceptance of the first input's
// review that also waits for the last join's delivery is a cycle.
func TestTheMergeOfAJoinHoldsTheWorkOfAJoinItAttests(t *testing.T) {
	t.Parallel()
	inner := mergePlanTask("inner", "joiner", new(false), nil, "runner")
	outer := mergePlanTask("outer", "joiner", new(true), nil, "inner")
	plan := &Plan{Issue: "LEG-1", Tasks: []PlanTask{
		mergePlanTask("runner", "implementer", new(false), nil),
		mergePlanTask("runner-review", "reviewer", nil, nil, "runner"),
		inner,
		outer,
	}}
	work, checks := mergePlanTasks(plan, outer)
	if got := planTaskIDs(work); !slices.Equal(got, []string{"runner", "inner", "outer"}) {
		t.Errorf("the merge of outer holds work %v, want the work of both joins", got)
	}
	if got := planTaskIDs(checks); !slices.Equal(got, []string{"runner-review", "inner"}) {
		t.Errorf("the merge of outer has checks %v, want the runner's review and the inner join's check", got)
	}
}

// The merge of a join holds the work the join reaches by attests alone, as MergeContributors holds
// the attempts, and so the checks of that work: its review and an acceptance that needs the review.
// Controls: work that merges separately stays out of the join's merge, and a merging review holds
// no work, though it attests work.
func TestTheMergeOfAJoinHoldsTheWorkItAttestsAndTheChecksOfThatWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		runner     *bool
		source     PlanTask
		wantWork   []string
		wantChecks []string
	}{
		{name: "the join attests runner", runner: new(false), source: mergePlanTask("join", "joiner", new(true), []string{"api"}, "runner"), wantWork: []string{"api", "runner", "join"}, wantChecks: []string{"runner-review", "accept"}},
		{name: "control: runner merges separately", runner: new(true), source: mergePlanTask("join", "joiner", new(true), []string{"api"}, "runner"), wantWork: []string{"api", "join"}},
		{name: "control: a merging review of runner", runner: new(false), source: mergePlanTask("runner-review", "reviewer", new(true), nil, "runner"), wantWork: []string{"runner-review"}, wantChecks: []string{"accept"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			review := mergePlanTask("runner-review", "reviewer", nil, nil, "runner")
			join := mergePlanTask("join", "joiner", new(true), []string{"api"}, "runner")
			if tc.source.ID == review.ID {
				review = tc.source
			} else {
				join = tc.source
			}
			plan := &Plan{Issue: "LEG-1", Tasks: []PlanTask{
				mergePlanTask("api", "implementer", new(false), nil),
				mergePlanTask("runner", "implementer", tc.runner, nil),
				review,
				join,
				mergePlanTask("accept", RoleAcceptance, nil, []string{"runner-review"}),
			}}
			work, checks := mergePlanTasks(plan, tc.source)
			if got := planTaskIDs(work); !slices.Equal(got, tc.wantWork) {
				t.Errorf("the merge of %s holds work %v, want %v", tc.source.ID, got, tc.wantWork)
			}
			if got := planTaskIDs(checks); !slices.Equal(got, tc.wantChecks) {
				t.Errorf("the merge of %s has checks %v, want %v", tc.source.ID, got, tc.wantChecks)
			}
		})
	}
}

// A task that a child issue does merges in the child issue, and the join's attempt holds no input of
// it, so the merge of a join that needs the task or attests it holds none of its work and none of
// its checks. Control: the same task done in this issue.
func TestTheMergeOfAJoinHoldsNoWorkThatAChildIssueDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		child      string
		join       PlanTask
		wantWork   []string
		wantChecks []string
	}{
		{name: "the join needs runner", child: "LEG-2", join: mergePlanTask("join", "joiner", new(true), []string{"api", "runner"}), wantWork: []string{"api", "join"}},
		{name: "the join attests runner", child: "LEG-2", join: mergePlanTask("join", "joiner", new(true), []string{"api"}, "runner"), wantWork: []string{"api", "join"}},
		{name: "control: this issue does runner", join: mergePlanTask("join", "joiner", new(true), []string{"api", "runner"}), wantWork: []string{"api", "runner", "join"}, wantChecks: []string{"runner-review", "accept"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner := mergePlanTask("runner", "implementer", nil, nil)
			runner.ChildIssue = tc.child
			plan := &Plan{Issue: "LEG-1", Tasks: []PlanTask{
				mergePlanTask("api", "implementer", new(false), nil),
				runner,
				mergePlanTask("runner-review", "reviewer", nil, nil, "runner"),
				tc.join,
				mergePlanTask("accept", RoleAcceptance, nil, []string{"runner-review"}),
			}}
			work, checks := mergePlanTasks(plan, tc.join)
			if got := planTaskIDs(work); !slices.Equal(got, tc.wantWork) {
				t.Errorf("the merge of the join holds work %v, want %v", got, tc.wantWork)
			}
			if got := planTaskIDs(checks); !slices.Equal(got, tc.wantChecks) {
				t.Errorf("the merge of the join has checks %v, want %v", got, tc.wantChecks)
			}
		})
	}
}

// An acceptance that needs the review of the merged work by the review's full reference, as a plan
// written straight to Dispatch can name it, checks the merge as one that names the review's id
// does. Control: a full reference to a task of another issue is no check of this merge.
func TestAnAcceptanceThatNeedsAReviewByItsFullReferenceChecksTheMerge(t *testing.T) {
	t.Parallel()
	const issue = "LEG-1"
	work := mergePlanTask("work", "implementer", new(true), nil)
	review := mergePlanTask("review", "reviewer", nil, nil, "work")
	for _, tc := range []struct {
		name       string
		needIssue  string
		wantChecks []string
	}{
		{name: "the acceptance needs the review of this issue", needIssue: issue, wantChecks: []string{"review", "accept"}},
		{name: "control: the acceptance needs a task of another issue", needIssue: "LEG-2", wantChecks: []string{"review"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			accept := mergePlanTask("accept", RoleAcceptance, nil, []string{})
			accept.QualifiedNeeds = []report.TaskNeed{{Reference: "dispatch://" + tc.needIssue + "/plan#review", Issue: tc.needIssue, TaskKey: review.TaskKey()}}
			plan := &Plan{Issue: issue, Tasks: []PlanTask{work, review, accept}}
			_, checks := mergePlanTasks(plan, work)
			if got := planTaskIDs(checks); !slices.Equal(got, tc.wantChecks) {
				t.Fatalf("the merge of work has checks %v, want %v", got, tc.wantChecks)
			}
		})
	}
}

// The plan check follows a full reference to a task of the same issue as it follows the task's id.
// accept checks the merge of work, as it needs work's review, and needs next, which waits for the
// delivery of work, so Dispatch refuses the plan by either name. Controls: accept that needs only
// the review, and full references to another issue, which are no wait inside the plan.
func TestAPlanRefusesAnAcceptanceThatWaitsForTheMergeItChecksByFullReferences(t *testing.T) {
	t.Parallel()
	const cycle = "cycle of task dependencies through merge delivery: " +
		"next (ready) needs work (delivered) needs accept (ready) needs next (ready)"
	for _, tc := range []struct {
		name      string
		needIssue string
		needs     []string
		want      string
	}{
		{name: "accept names its needs by full reference", needIssue: "LEG-1", needs: []string{"review", "next"}, want: cycle},
		{name: "control: accept names its needs by id", needs: []string{"review", "next"}, want: cycle},
		{name: "control: accept needs only the review", needIssue: "LEG-1", needs: []string{"review"}},
		{name: "control: the full references name another issue", needIssue: "LEG-2", needs: []string{"review", "next"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			accept := mergePlanTask("accept", RoleAcceptance, nil, tc.needs)
			if tc.needIssue != "" {
				references := make([]string, 0, len(tc.needs))
				for _, id := range tc.needs {
					need := report.TaskNeed{Reference: "dispatch://" + tc.needIssue + "/spec#b-" + id, Issue: tc.needIssue, TaskKey: "default/" + id}
					references = append(references, need.Reference)
					accept.QualifiedNeeds = append(accept.QualifiedNeeds, need)
				}
				accept.Needs = &references
			}
			err := validateTaskPlan("LEG-1", []PlanTask{
				mergePlanTask("work", "implementer", new(true), nil),
				mergePlanTask("review", "reviewer", nil, nil, "work"),
				mergePlanTask("next", "implementer", new(true), []string{"work"}),
				accept,
			})
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("validateTaskPlan = %v, want no refusal", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("validateTaskPlan = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}

// The join's recorded inputs make its merge wait for accept, which needs up, and up needs the merge
// of second. The review of second, which the plan makes a check of second's merge, needs down, and
// down needs the join's merge. The cycle needs the recorded wait and the planned one, so the plan
// alone passes, and the plan with the join's recorded check is refused.
func TestARecordedMergeWaitAndAPlannedOneMakeOneCycle(t *testing.T) {
	t.Parallel()
	accept := mergePlanTask("accept", RoleAcceptance, nil, []string{"up"})
	tasks := []PlanTask{
		mergePlanTask("api", "implementer", new(false), nil),
		mergePlanTask("join", "joiner", new(true), []string{"api"}),
		mergePlanTask("second", "implementer", new(true), nil),
		mergePlanTask("second-review", "reviewer", nil, []string{"down"}, "second"),
		mergePlanTask("down", "implementer", new(false), []string{"join"}),
		mergePlanTask("up", "implementer", new(false), []string{"second"}),
		accept,
	}
	plan := &Plan{Issue: "LEG-1", Tasks: tasks}
	if err := validateTaskMergeWaits(plan, plan.SeparatelyMerges, nil); err != nil {
		t.Fatalf("the plan alone = %v, want no refusal", err)
	}
	const cycle = "cycle of task dependencies through merge delivery: second-review (ready) needs down (ready) needs " +
		"join (delivered) needs accept (ready) needs up (ready) needs second (delivered) needs second-review (ready)"
	if err := validateTaskMergeWaits(plan, plan.SeparatelyMerges, map[string][]PlanTask{"join": {accept}}); err == nil || !strings.Contains(err.Error(), cycle) {
		t.Fatalf("the plan with the join's recorded check = %v, want a refusal naming %q", err, cycle)
	}
}

func TestWhichJoinAttemptsMakeARecordedMergeWait(t *testing.T) {
	t.Parallel()
	const issue = "LEG-1"
	pull := report.ResultPullRequest{Repository: "acme/widgets", Number: 70}
	atPull := report.Placement{Repository: pull.Repository, PullRequest: pull.Number}
	noPull := report.Placement{Repository: pull.Repository}
	runner := mergePlanTask("runner", "implementer", new(false), nil)
	join := mergePlanTask("join", "joiner", new(true), nil)
	next := mergePlanTask("next", "implementer", new(false), []string{"join"})
	other := mergePlanTask("other", "implementer", new(true), nil)
	for _, tc := range []struct {
		name                     string
		joinPull, otherPull      *report.ResultPullRequest
		running, failed, empty   bool
		retired, unconfirmed     bool
		round, waiting, stale    bool
		joinAt, acceptAt         *report.Placement
		onlyNext, fixing, deep   bool
		cancelled, deliveryReady bool
		wantCycle                bool
	}{
		{name: "one producer", joinPull: &pull, wantCycle: true},
		{name: "no bound pull"},
		{name: "two producers for the same pull", joinPull: &pull, otherPull: &pull},
		{name: "the gate skips a cancelled acceptance", joinPull: &pull, cancelled: true},
		{name: "the join's delivery is already ready", joinPull: &pull, deliveryReady: true},
		{name: "the join's pass does not stand", joinPull: &pull, failed: true},
		{name: "the join's reported pass waits for its checks", joinPull: &pull, waiting: true, wantCycle: true},
		{name: "the join's waiting pass has an input that no longer stands", joinPull: &pull, waiting: true, stale: true},
		{name: "the join runs and has not reported", running: true, joinAt: &atPull, wantCycle: true},
		{name: "the running join has an input that no longer stands", running: true, joinAt: &atPull, stale: true},
		{name: "the running join's input stands on an input that no longer stands", running: true, joinAt: &atPull, deep: true},
		{name: "a running join in an open failure round is taken again when an input no longer stands", running: true, joinAt: &atPull, stale: true, round: true},
		{name: "a running join in an open failure round keeps its answer while its input's CI fix has not reported", running: true, joinAt: &atPull, fixing: true, round: true, wantCycle: true},
		{name: "the join is taken and not launched", running: true},
		{name: "the join's launch is not confirmed", running: true, joinAt: &atPull, unconfirmed: true},
		{name: "the join's last launch is retired", running: true, joinAt: &atPull, retired: true},
		{name: "a join in an open failure round may launch on its recorded inputs", running: true, round: true, wantCycle: true},
		{name: "the running join holds no recorded work", running: true, joinAt: &atPull, empty: true},
		{name: "the running join's delivery is already ready", running: true, joinAt: &atPull, deliveryReady: true},
		{name: "an acceptance placed at the running join's pull", running: true, joinAt: &atPull, acceptAt: &atPull, onlyNext: true, wantCycle: true},
		{name: "an acceptance and a running join placed at no pull", running: true, joinAt: &noPull, acceptAt: &noPull, onlyNext: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accept := mergePlanTask("accept", RoleAcceptance, nil, []string{"runner", "next"})
			if tc.onlyNext {
				accept = mergePlanTask("accept", RoleAcceptance, nil, []string{"next"})
			}
			w := TaskWorkflow{
				Plan:      &Plan{Issue: issue, Tasks: []PlanTask{runner, join, next, accept, other}},
				byAttempt: make(map[string]taskAttemptState),
				byTaskKey: make(map[string]taskSlotState),
				bySlug:    make(map[string]int),
			}
			for i, task := range w.Plan.Tasks {
				w.Tasks = append(w.Tasks, TaskSlot{Key: task.TaskKey(), ID: task.ID})
				w.byTaskKey[task.TaskKey()] = taskSlotState{index: i}
				w.bySlug[task.ID] = i
			}
			joined := TaskAttempt{ID: "a-join", TaskKey: join.TaskKey(), Definition: report.AttemptPlanTask(join), Current: true}
			if !tc.running {
				joined.PassStands = !tc.failed && !tc.waiting
				joined.Report = &report.Receipt{Facts: report.Facts{PullRequest: tc.joinPull}}
			}
			if tc.waiting {
				joined.Definition.Attests = []string{"runner"}
				joined.Report = &report.Receipt{Launch: 1, Session: "s-join", Facts: report.Facts{Verdict: "pass", PullRequest: tc.joinPull}}
			}
			ran := report.TaskPass
			if tc.stale {
				ran = report.TaskFail
			}
			attempts := []TaskAttempt{
				{ID: "a-runner", TaskKey: runner.TaskKey(), Definition: report.AttemptPlanTask(runner), Report: &report.Receipt{}, Decision: ran},
				joined,
				{ID: "a-other", TaskKey: other.TaskKey(), Definition: report.AttemptPlanTask(other),
					Report: &report.Receipt{Facts: report.Facts{PullRequest: tc.otherPull}}},
			}
			if tc.acceptAt != nil {
				attempts = append(attempts, TaskAttempt{ID: "a-accept", TaskKey: accept.TaskKey(), Definition: report.AttemptPlanTask(accept)})
			}
			for _, a := range attempts {
				w.addAttempt(a)
				w.Slot(a.TaskKey).Attempt = a.ID
			}
			if !tc.empty {
				w.Attempt("a-join").Inputs = []AttemptInput{{Attempt: "a-runner"}}
			}
			if tc.deep {
				w.Attempt("a-runner").Inputs = []AttemptInput{{Attempt: "a-other"}}
			}
			if tc.fixing {
				w.Attempt("a-runner").Report.Commit = "c-runner"
				w.addAttempt(TaskAttempt{ID: "a-runner-fix", TaskKey: runner.TaskKey(), Definition: report.AttemptPlanTask(runner),
					Previous: "a-runner", FixCheck: "startup", Current: true})
				w.Slot(runner.TaskKey()).Attempt = "a-runner-fix"
			}
			if tc.joinAt != nil {
				session := "s-join"
				if tc.unconfirmed {
					session = ""
				}
				w.Attempt("a-join").Launches = []AttemptLaunch{{Number: 1, Session: session, Placement: tc.joinAt, Retired: tc.retired}}
			}
			if tc.waiting {
				w.Attempt("a-join").Launches = []AttemptLaunch{{Number: 1, Session: "s-join", Placement: &atPull}}
				state := w.byAttempt["a-join"]
				state.decision = report.TaskWaiting
				w.byAttempt["a-join"] = state
			}
			if tc.round {
				w.Open = true
				w.FailureRounds = []TaskFailureRound{{ID: "round", Members: []string{"a-join"}}}
			}
			if tc.acceptAt != nil {
				w.Attempt("a-accept").Launches = []AttemptLaunch{{Number: 1, Placement: tc.acceptAt}}
			}
			w.Slot(accept.TaskKey()).Cancelled = tc.cancelled
			w.Slot(join.TaskKey()).DeliveryReady = &tc.deliveryReady
			err := w.ValidateRecordedMergeWaits()
			const cycle = "next (ready) needs join (delivered) needs accept (ready) needs next (ready)"
			if tc.wantCycle && (err == nil || !strings.Contains(err.Error(), cycle)) || !tc.wantCycle && err != nil {
				t.Fatalf("ValidateRecordedMergeWaits = %v, want cycle %t", err, tc.wantCycle)
			}
		})
	}
}

func recordedWaitWorkflow(tasks []PlanTask, attempts ...TaskAttempt) *TaskWorkflow {
	w := &TaskWorkflow{Plan: &Plan{Issue: "LEG-1", Tasks: tasks}, byAttempt: make(map[string]taskAttemptState),
		byTaskKey: make(map[string]taskSlotState), bySlug: make(map[string]int)}
	for i, task := range tasks {
		w.Tasks = append(w.Tasks, TaskSlot{Key: task.TaskKey(), ID: task.ID})
		w.byTaskKey[task.TaskKey()] = taskSlotState{index: i}
		w.bySlug[task.ID] = i
	}
	for _, a := range attempts {
		if w.Slot(a.TaskKey) == nil {
			// A version that removes a task cancels its slot.
			w.byTaskKey[a.TaskKey] = taskSlotState{index: len(w.Tasks)}
			w.Tasks = append(w.Tasks, TaskSlot{Key: a.TaskKey, ID: a.Definition.ID, Cancelled: true})
		}
		w.addAttempt(a)
		saved := w.Attempt(a.ID)
		saved.Inputs, saved.Launches = a.Inputs, a.Launches
		w.Slot(a.TaskKey).Attempt = a.ID
	}
	return w
}

// For each task that merges on its own and has not merged, the write first asks whether the report of
// the task's current attempt can still stand, so that it gives the task's result, or whether the task
// is taken again. An attempt that gives the result gives the work that the merge holds, and for a task
// that attests work also the duty to merge. For a task taken again both come from the plan, and each
// input that does not merge on its own answers the same question. top, which merges, is not taken,
// and the plan no longer gives runner's work to mid, which top builds on and which does not merge on
// its own. mid's standing or running result holds that work, or mid is not taken and m0, which mid
// builds on, has a standing result that holds it, so the merge of top will hold it. The join's
// standing result, reported while the join needed its inputs, gives the join its merge, though the
// plan in which the join attests api alone does not, and so does the join's running attempt, taken
// with that definition. accept needs runner's review or the join, and next, and next needs that merge,
// so each makes a cycle. A join whose report failed is taken again with the plan's definition, which
// does not merge on its own, so it makes none. A report can stand while each recorded input stands or
// can stand again: while the input's task waits for a CI fix, or the fix has not reported, a fix that
// passes at the same commit restores the old pass. So the version that keeps api and drops runner
// makes a cycle with a running join or a join's pass whose api has such a fix. A report cannot stand
// when the version removes a task that it recorded, also for a running join in an open failure round,
// and a failure round returns a rejected pass, so the return takes the version's definition, which
// merges on its own. Neither makes a cycle. Controls: the result below top never held runner's work,
// next builds on the join's work, so that the join does not merge on its own, the running join's
// definition already attests api alone, api's fix failed, so api cannot stand again, and no failure
// round returns the pass.
func TestAMergeWaitThatOnlyTheRecordedResultsShowMakesACycle(t *testing.T) {
	t.Parallel()
	api := mergePlanTask("api", "implementer", new(false), nil)
	runner := mergePlanTask("runner", "implementer", new(false), nil)
	review := mergePlanTask("runner-review", "reviewer", nil, nil, "runner")
	accept := mergePlanTask("accept", RoleAcceptance, nil, []string{"runner-review", "next"})
	top := mergePlanTask("top", "joiner", new(true), []string{"mid"})
	next := mergePlanTask("next", "implementer", new(true), []string{"top"})
	apiReview, midReview := mergePlanTask("api-review", "reviewer", nil, nil, "api"), mergePlanTask("mid-review", "reviewer", nil, nil, "mid")
	mid, midHeld := mergePlanTask("mid", "joiner", new(false), []string{"api"}), mergePlanTask("mid", "joiner", new(false), []string{"api", "runner"})
	m0, m0Held := mergePlanTask("m0", "joiner", new(false), []string{"api"}), mergePlanTask("m0", "joiner", new(false), []string{"api", "runner"})
	midTasks := []PlanTask{api, runner, review, mid, top, next, accept}
	belowTasks := []PlanTask{api, runner, review, m0, mergePlanTask("mid", "joiner", new(false), []string{"m0"}), top, next, accept}
	join, joinHeld := mergePlanTask("join", "joiner", nil, nil, "api"), mergePlanTask("join", "joiner", nil, []string{"api", "runner"})
	joinTasks := func(nextRole, check string) []PlanTask {
		return []PlanTask{api, runner, review, join, mergePlanTask("next", nextRole, nil, []string{"join"}),
			mergePlanTask("accept", RoleAcceptance, nil, []string{check, "next"})}
	}
	roundTasks := []PlanTask{api, runner, apiReview, review, mergePlanTask("join", "joiner", new(true), nil, "api"),
		mergePlanTask("next", "implementer", new(true), []string{"join"}), accept}
	returnTasks := []PlanTask{api, mergePlanTask("mid", "joiner", new(true), []string{"api"}), midReview, top, next,
		mergePlanTask("accept", RoleAcceptance, nil, []string{"mid-review", "next"})}
	fixTasks := []PlanTask{api, runner, review, mergePlanTask("join", "joiner", nil, []string{"api"}),
		mergePlanTask("next", "planner", nil, []string{"join"}), accept}
	attempt := func(task PlanTask, inputs ...string) TaskAttempt {
		a := TaskAttempt{ID: "a-" + task.ID, TaskKey: task.TaskKey(), Definition: report.AttemptPlanTask(task), Current: true}
		for _, input := range inputs {
			a.Inputs = append(a.Inputs, AttemptInput{Attempt: "a-" + input})
		}
		return a
	}
	standing := func(task PlanTask, inputs ...string) TaskAttempt {
		a := attempt(task, inputs...)
		a.PassStands, a.Decision, a.Report = true, report.TaskPass, &report.Receipt{ID: "r-" + task.ID}
		return a
	}
	running := func(task PlanTask, inputs ...string) TaskAttempt {
		a := attempt(task, inputs...)
		a.Launches = []AttemptLaunch{{Number: 1, Session: "s-" + task.ID, Placement: &report.Placement{Repository: "acme/widgets", PullRequest: 70}}}
		return a
	}
	joined, failed := standing(joinHeld, "api", "runner"), standing(joinHeld, "api", "runner")
	joined.Report.PullRequest = &report.ResultPullRequest{Repository: "acme/widgets", Number: 70}
	failed.PassStands, failed.Decision, failed.Report.PullRequest = false, report.TaskFail, joined.Report.PullRequest
	withInputs := func(attempts ...TaskAttempt) []TaskAttempt {
		return append([]TaskAttempt{standing(api), standing(runner)}, attempts...)
	}
	rejected := func(review PlanTask, input string) TaskAttempt {
		a := attempt(review)
		a.Inputs = []AttemptInput{{Attempt: "a-" + input, Attests: true}}
		a.Decision, a.Report = report.TaskFail, &report.Receipt{ID: "r-" + review.ID, Facts: report.Facts{Verdict: "fail"}}
		return a
	}
	inRound := func(round TaskFailureRound) func(*TaskWorkflow) {
		return func(w *TaskWorkflow) { w.Open, w.FailureRounds = true, []TaskFailureRound{round} }
	}
	removed := standing(mergePlanTask("third", "implementer", new(false), nil))
	roundJoin := running(mergePlanTask("join", "joiner", new(true), []string{"third"}, "api", "runner"))
	roundJoin.Inputs = []AttemptInput{{Attempt: "a-api", Attests: true}, {Attempt: "a-runner", Attests: true}, {Attempt: removed.ID}}
	apiRejected := TaskFailureRound{ID: "round", Inputs: []string{"a-api"}, Members: []string{"a-api-review", "a-join"},
		Failed: []string{"a-api"}, Reports: []string{"r-api-review"}}
	midRejected := TaskFailureRound{ID: "round", Inputs: []string{"a-mid"}, Members: []string{"a-mid-review"},
		Failed: []string{"a-mid"}, Reports: []string{"r-mid-review"}}
	fixingAPI := func(join TaskAttempt, fixReport *report.Receipt) []TaskAttempt {
		passed, fix := standing(api), attempt(api)
		passed.Current, passed.PassStands, passed.Report.Commit = false, false, "c-api"
		fix.ID, fix.Previous, fix.FixCheck = "a-api-fix", passed.ID, "startup"
		if fixReport != nil {
			fix.Report, fix.Decision = fixReport, report.TaskFail
		}
		return []TaskAttempt{passed, fix, standing(runner), join}
	}
	releasedFix := func(w *TaskWorkflow) {
		w.Slot(api.TaskKey()).Attempt, w.Attempt("a-api-fix").Current = "", false
		state := w.byAttempt["a-api-fix"]
		state.round = "ci"
		w.byAttempt["a-api-fix"] = state
		w.FailureRounds = []TaskFailureRound{{ID: "ci", Inputs: []string{"a-api"}, Members: []string{"a-api-fix"},
			Released: []string{"a-api-fix"}, Failed: []string{"a-api"}}}
	}
	restorable := joined
	restorable.PassStands = false
	for _, tc := range []struct {
		name     string
		tasks    []PlanTask
		attempts []TaskAttempt
		setup    func(*TaskWorkflow)
		merger   string
	}{
		{name: "a task not taken yet builds on a standing result that holds work the plan drops", tasks: midTasks, attempts: withInputs(standing(midHeld, "api", "runner")), merger: "top"},
		{name: "control: the standing result never held that work", tasks: midTasks, attempts: withInputs(standing(mid, "api"))},
		{name: "a task not taken yet builds on a running result that holds work the plan drops", tasks: midTasks, attempts: withInputs(running(midHeld, "api", "runner")), merger: "top"},
		{name: "control: the running result never held that work", tasks: midTasks, attempts: withInputs(running(mid, "api"))},
		{name: "a task not taken yet builds on another not taken yet over a standing result that holds work the plan drops", tasks: belowTasks, attempts: withInputs(standing(m0Held, "api", "runner")), merger: "top"},
		{name: "control: the standing result two steps down never held that work", tasks: belowTasks, attempts: withInputs(standing(m0, "api"))},
		{name: "a join's result gives it the merge that the plan does not", tasks: joinTasks("planner", "runner-review"), attempts: withInputs(joined), merger: "join"},
		{name: "control: next builds on the join's work", tasks: joinTasks("implementer", "runner-review"), attempts: withInputs(joined)},
		{name: "a join's result gives it the merge that accept checks", tasks: joinTasks("planner", "join"), attempts: withInputs(joined), merger: "join"},
		{name: "a join whose report failed is taken again with the plan's definition, which does not merge on its own", tasks: joinTasks("planner", "join"), attempts: withInputs(failed)},
		{name: "a running join's own definition gives it the merge that the plan does not", tasks: joinTasks("planner", "join"), attempts: withInputs(running(joinHeld, "api", "runner")), merger: "join"},
		{name: "control: the running join's own definition does not merge on its own", tasks: joinTasks("planner", "join"), attempts: withInputs(running(join, "api"))},
		{name: "a running join keeps its answer while its input's CI fix has not reported", tasks: fixTasks, attempts: fixingAPI(running(joinHeld, "api", "runner"), nil), merger: "join"},
		{name: "a running join keeps its answer while its input's task waits for its released CI fix", tasks: fixTasks, attempts: fixingAPI(running(joinHeld, "api", "runner"), nil), setup: releasedFix, merger: "join"},
		{name: "a join's pass keeps its answer while its input's CI fix can restore it", tasks: fixTasks, attempts: fixingAPI(restorable, nil), merger: "join"},
		{name: "control: the input's CI fix failed, so the input cannot stand again", tasks: fixTasks, attempts: fixingAPI(running(joinHeld, "api", "runner"), &report.Receipt{ID: "r-api-fix"})},
		{name: "a running join in an open failure round is taken again when the version removes a task that it recorded", tasks: roundTasks, attempts: withInputs(removed, rejected(apiReview, "api"), roundJoin), setup: inRound(apiRejected)},
		{name: "a pass that a failure round returns is taken again with the version's definition, which merges on its own", tasks: returnTasks, attempts: []TaskAttempt{standing(api), standing(mid, "api"), rejected(midReview, "mid")}, setup: inRound(midRejected)},
		{name: "control: no failure round returns the pass, so the recorded definition holds its work in the merge", tasks: returnTasks, attempts: []TaskAttempt{standing(api), standing(mid, "api")}, merger: "top"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := recordedWaitWorkflow(tc.tasks, tc.attempts...)
			if tc.setup != nil {
				tc.setup(w)
			}
			err := w.ValidateRecordedMergeWaits()
			cycle := "cycle of task dependencies through merge delivery: next (ready) needs " + tc.merger +
				" (delivered) needs accept (ready) needs next (ready)"
			if tc.merger == "" && err != nil || tc.merger != "" && (err == nil || !strings.Contains(err.Error(), cycle)) {
				t.Fatalf("ValidateRecordedMergeWaits = %v, want a cycle through %q", err, tc.merger)
			}
		})
	}
}

// A fix that a check of an undelivered current merge needs starts early only while the merge waits
// for that check. The gate counts a pass at the pull request's head, and a pass that it carried to
// that head, which for a review of the joined components is its check of their joined content. So
// a review of the joined components at the head still waits for the gate, as does a pass at an older
// head that the gate did not carry.
func TestAMergeWaitsForNoCheckWhosePassTheGateCarriedToThePullRequestsHead(t *testing.T) {
	t.Parallel()
	const repo, number = "acme/widgets", 70
	const head, older = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	runner := mergePlanTask("runner", "implementer", new(false), nil)
	join := mergePlanTask("join", "joiner", new(true), []string{"runner"})
	tasks := []PlanTask{runner, join, mergePlanTask("runner-review", "reviewer", nil, nil, "runner"),
		mergePlanTask("join-review", "reviewer", nil, nil, "join"), mergePlanTask("accept", RoleAcceptance, nil, []string{"join-review"})}
	launched := func(task PlanTask, commit string, placement report.Placement, inputs ...AttemptInput) TaskAttempt {
		a := TaskAttempt{ID: "a-" + task.ID, TaskKey: task.TaskKey(), Definition: report.AttemptPlanTask(task), Inputs: inputs}
		a.Current, a.PassStands, a.Decision = true, true, report.TaskPass
		a.Report = &report.Receipt{ID: "r-" + task.ID, Launch: 1, Session: "s-" + task.ID, Facts: report.Facts{Verdict: "pass", Commit: commit}}
		a.Launches = []AttemptLaunch{{Number: 1, Session: "s-" + task.ID, Placement: &placement}}
		return a
	}
	for _, tc := range []struct {
		name, check, commit string
		carried, pending    bool
	}{
		{name: "a review at the pull request's head", check: "join-review", commit: head},
		{name: "a review that the gate carried to the pull request's head", check: "join-review", commit: older, carried: true},
		{name: "a review at an older head that the gate did not carry", check: "join-review", commit: older, pending: true},
		{name: "an acceptance that the gate carried to the pull request's head", check: "accept", commit: older, carried: true},
		{name: "a review of the joined components that the gate carried", check: "runner-review", commit: older, carried: true},
		{name: "a review of the joined components at the pull request's head", check: "runner-review", commit: head, pending: true},
		{name: "a review of the joined components that the gate did not carry", check: "runner-review", commit: older, pending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran := launched(runner, tc.commit, report.Placement{Repository: repo})
			joined := launched(join, head, report.Placement{Repository: repo, PullRequest: number}, AttemptInput{Attempt: ran.ID})
			joined.Report.PullRequest = &report.ResultPullRequest{Repository: repo, Number: number}
			var attests []AttemptInput
			switch tc.check {
			case "runner-review":
				attests = []AttemptInput{{Attempt: ran.ID, Attests: true}}
			case "join-review":
				attests = []AttemptInput{{Attempt: joined.ID, Attests: true}}
			}
			check := tasks[slices.IndexFunc(tasks, func(task PlanTask) bool { return task.ID == tc.check })]
			checked := launched(check, tc.commit, report.Placement{Repository: repo}, attests...)
			w := recordedWaitWorkflow(tasks, ran, joined, checked)
			var carried []string
			if tc.carried {
				carried = []string{checked.Report.ID}
			}
			w.addPull(TaskPull{Repository: repo, Number: number, Head: head, State: "open"}, taskPullState{carriedReceipts: carried})
			pending := slices.ContainsFunc(w.pendingMergeChecks(join, w.Attempt(joined.ID)), func(task PlanTask) bool { return task.ID == tc.check })
			if pending != tc.pending {
				t.Fatalf("the merge waits for %s: %t, want %t", tc.check, pending, tc.pending)
			}
		})
	}
}
