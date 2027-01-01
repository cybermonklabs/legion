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
	if err := validateTaskMergeWaits("LEG-1", tasks, nil); err != nil {
		t.Fatalf("the plan alone = %v, want no refusal", err)
	}
	const cycle = "cycle of task dependencies through merge delivery: second-review (ready) needs down (ready) needs " +
		"join (delivered) needs accept (ready) needs up (ready) needs second (delivered) needs second-review (ready)"
	if err := validateTaskMergeWaits("LEG-1", tasks, map[string][]PlanTask{"join": {accept}}); err == nil || !strings.Contains(err.Error(), cycle) {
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
		joinAt, acceptAt         *report.Placement
		onlyNext                 bool
		cancelled, deliveryReady bool
		wantCycle                bool
	}{
		{name: "one producer", joinPull: &pull, wantCycle: true},
		{name: "no bound pull"},
		{name: "two producers for the same pull", joinPull: &pull, otherPull: &pull},
		{name: "the gate skips a cancelled acceptance", joinPull: &pull, cancelled: true},
		{name: "the join's delivery is already ready", joinPull: &pull, deliveryReady: true},
		{name: "the join's pass does not stand", joinPull: &pull, failed: true},
		{name: "the join runs and has not reported", running: true, joinAt: &atPull, wantCycle: true},
		{name: "the join is taken and not launched", running: true, wantCycle: true},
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
				joined.PassStands = !tc.failed
				joined.Report = &report.Receipt{Facts: report.Facts{PullRequest: tc.joinPull}}
			}
			attempts := []TaskAttempt{
				{ID: "a-runner", TaskKey: runner.TaskKey(), Definition: report.AttemptPlanTask(runner)},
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
			if tc.joinAt != nil {
				w.Attempt("a-join").Launches = []AttemptLaunch{{Number: 1, Placement: tc.joinAt}}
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
