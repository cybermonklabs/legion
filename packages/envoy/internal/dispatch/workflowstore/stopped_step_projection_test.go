package workflowstore

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

type stoppedStepCase struct {
	name string
	// closed is the close of the task's slot; release is its release, "" for a close with none.
	closed  *time.Time
	release string
	held    string
	// other is the close of another task's slot, under its own release.
	other   *time.Time
	ended   *time.Time
	scope   *time.Time
	team    string
	earlier *time.Time
	retired bool
	// relaunched gives the current attempt a second, live launch after its first ended.
	relaunched bool
	decision   report.TaskDecision
	want       string
	wantPrev   string
}

func stoppedStepWorkflow(c stoppedStepCase) *TaskWorkflow {
	task := PlanTask{ID: "work", Role: "implementer"}
	other := PlanTask{ID: "other", Role: "tester"}
	key, otherKey := task.TaskKey(), other.TaskKey()
	start := time.Date(2026, 12, 30, 20, 40, 0, 0, time.UTC)
	attempt := func(id, session string, ended *time.Time, retired bool) TaskAttempt {
		return TaskAttempt{ID: id, Task: "work", TaskKey: key, PlanID: "plan", PlanVersion: 1, StartedAt: &start,
			Definition: report.AttemptPlanTask(task),
			Launches:   []AttemptLaunch{{Number: 1, Session: session, EndedAt: ended, Retired: retired}}}
	}
	current := attempt("current", "current-session", c.ended, c.retired)
	current.TeamIssue = c.team
	current.Launches[0].ScopeEndedAt = c.scope
	if c.relaunched {
		current.Launches = append(current.Launches, AttemptLaunch{Number: 2, Session: "relaunch-session"})
	}
	if c.decision != "" {
		current.Report = &report.Receipt{ID: "receipt", Launch: 1, Session: "current-session"}
	}
	var otherRelease string
	if c.other != nil {
		otherRelease = "other-release"
	}
	return &TaskWorkflow{
		TaskWorkflow: report.TaskWorkflow{
			Issue: "EXAMPLE-1", Open: true,
			Tasks: []TaskSlot{{ID: "work", Key: key, Attempt: c.held, ReleaseID: c.release, ClosedAt: c.closed},
				{ID: "other", Key: otherKey, Attempt: "other-run", ReleaseID: otherRelease, ClosedAt: c.other}},
			Attempts: []TaskAttempt{attempt("previous", "previous-session", c.earlier, false), current},
		},
		Plan:      &Plan{ID: "plan", Generation: 1, Tasks: []PlanTask{task, other}},
		byTaskKey: map[string]taskSlotState{key: {index: 0}, otherKey: {index: 1}},
		bySlug:    map[string]int{"work": 0, "other": 1},
		byAttempt: map[string]taskAttemptState{"previous": {index: 0}, "current": {index: 1, decision: c.decision}},
	}
}

// A record reads stopped only when a committed stop is bound to its launch, the launch's end is
// confirmed, and it has no report. The stop is the release that closed the task's slot while the
// slot held the attempt; a closed slot alone is not one.
func TestStoppedStepNeedsACommittedStopBoundToItsLaunch(t *testing.T) {
	t.Parallel()
	at := func(seconds int) *time.Time {
		instant := time.Date(2026, 12, 30, 20, 41, seconds, 0, time.UTC)
		return &instant
	}
	const release = "release"
	for _, c := range []stoppedStepCase{
		{name: "an end after the release of its attempt", closed: at(15), release: release, held: "current", ended: at(16), want: "stopped"},
		{name: "an end at the release of its attempt", closed: at(15), release: release, held: "current", ended: at(15), want: "stopped"},
		{name: "a live launch under the release", closed: at(15), release: release, held: "current"},
		{name: "a lost connection records no end", closed: at(15), release: release, held: "current", ended: nil},
		{name: "an end with the task still held", held: "current", ended: at(16)},
		{name: "a closed slot with no release", closed: at(15), held: "current", ended: at(16)},
		{name: "an ordinary exit with no report before the release", closed: at(15), release: release, held: "current", ended: at(14)},
		{name: "an ordinary exit with no report and no release", held: "current", ended: at(14)},
		{name: "an unrelated stop of another task", held: "current", other: at(15), ended: at(16)},
		{name: "a release that holds another attempt", closed: at(15), release: release, held: "previous", ended: at(16), earlier: at(10)},
		{name: "another attempt that ended after the release of this one", closed: at(15), release: release, held: "current", earlier: at(16)},
		{name: "a relaunch that is live under the release", closed: at(15), release: release, held: "current", ended: at(16), relaunched: true},
		{name: "outside work ended under the release with its scope end", closed: at(15), release: release, held: "current", team: "TEAM-7",
			ended: at(16), scope: at(16), want: "stopped"},
		{name: "outside work ended under the release with no scope end", closed: at(15), release: release, held: "current", team: "TEAM-7",
			ended: at(16)},
		{name: "work for its own issue needs no scope end", closed: at(15), release: release, held: "current", team: "EXAMPLE-1",
			ended: at(16), want: "stopped"},
		{name: "a passed report under the release", closed: at(15), release: release, held: "current", ended: at(16), decision: report.TaskPass, want: "passed"},
		{name: "a failed report under the release", closed: at(15), release: release, held: "current", ended: at(16), decision: report.TaskFail, want: "failed"},
		{name: "a waiting report under the release", closed: at(15), release: release, held: "current", ended: at(16), decision: report.TaskWaiting},
		{name: "a retired launch with no release", held: "current", ended: at(16), retired: true, want: "stopped"},
		{name: "a retired launch with no end", retired: true, want: "stopped"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := stoppedStepWorkflow(c)
			w.projectNativeSteps([]MadePlan{{Plan: *w.Plan}}, nil, func(*TaskAttempt) bool { return true })
			current, previous := w.Attempt("current"), w.Attempt("previous")
			if current.Step == nil || previous.Step == nil {
				t.Fatalf("records current %v and previous %v, want both projected", current.Step, previous.Step)
			}
			if current.Step.Result != c.want {
				t.Fatalf("current attempt's result = %q, want %q", current.Step.Result, c.want)
			}
			if previous.Step.Result != c.wantPrev {
				t.Fatalf("previous attempt's result = %q, want %q", previous.Step.Result, c.wantPrev)
			}
		})
	}
}
