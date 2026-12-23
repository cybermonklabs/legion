package metrics

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

func TestNoQueueOrParkedHourEntersTheWorkTime(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(10)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(2), "backlog").
		statusAt(hour(4), "in_progress").
		observeString(legion.FieldPhase, hour(-2), "admitted").
		observeString(legion.FieldPhase, hour(0), "planning").
		observeString(legion.FieldPhase, hour(5), "admitted").
		observeString(legion.FieldPhase, hour(6), "implementing").
		observeString(legion.FieldPhase, hour(10), "done")
	w := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll)
	if len(w.finished) != 1 || len(w.timed()) != 1 {
		t.Fatalf("the window finished %d issues and timed %d, want one of each", len(w.finished), len(w.timed()))
	}
	row := w.fact(t, "INFRA-1")
	if row.WorkHours != 7 || row.ParkedHours != 2 || row.QueuedHours != 1 {
		t.Fatalf("work time = %g hours (parked %g, queued %g), want 7 of 10 hours with 2 parked and 1 back in the queue",
			row.WorkHours, row.ParkedHours, row.QueuedHours)
	}
	if median := valueOf(w.workTime().Median); median != 7 {
		t.Errorf("the median work time = %g, want 7", median)
	}
	phases, _ := fixture(hour(-24), hour(24), issue).Phases(issue)
	if queued := totalOf(queuedSpans(phases)); queued.Hours() != 3 {
		t.Errorf("the queued spans total %v, want the three hours the issue was admitted holding no slot", queued)
	}
}

func TestTimeInIceboxIsParkedAndOutOfTheWorkTime(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(8)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(2), "icebox").
		statusAt(hour(5), "in_progress")
	w := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll)
	if timed := w.timed(); len(timed) != 1 {
		t.Fatalf("work-time rows = %d, want the one issue", len(timed))
	}
	if row := w.fact(t, "INFRA-1"); row.WorkHours != 5 || row.ParkedHours != 3 {
		t.Fatalf("work time = %g hours with %g parked, want 5 with the 3 in icebox parked", row.WorkHours, row.ParkedHours)
	}
}

func TestTheSevenBarsOfAnIssueAddUpToItsWorkTime(t *testing.T) {
	fallback := newIssue("INFRA-1").
		statusAt(hour(-3), "in_progress").
		worked("tester", hour(2)).
		handedOff("test", hour(3)).
		worked("reviewer", hour(4)).
		statusAt(hour(5), "backlog").
		statusAt(hour(7), "needs_review").
		closedAt(hour(9))
	observed := newIssue("INFRA-2").worked("implementer", hour(0)).closedAt(hour(10)).
		observeString(legion.FieldPhase, hour(-1), "admitted").
		observe(legion.FieldSlot, hour(-1), "1").
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(4), "admitted").
		observe(legion.FieldSlot, hour(4), "null").
		observeString(legion.FieldPhase, hour(6), "implementing").
		statusAt(hour(7), "backlog").
		statusAt(hour(8), "in_progress").
		observeString(legion.FieldPhase, hour(10), "done")
	for _, one := range []struct {
		issue     *Issue
		workHours float64
		parked    float64
		queued    float64
		bars      map[string]float64
	}{
		{fallback, 5, 2, 0, map[string]float64{
			"architect": 0, "planner": 0, "implementer": 0, "tester": 1, "reviewer": 4, "merger": 0, barNoRole: 0,
		}},
		{observed, 7, 1, 2, map[string]float64{
			"architect": 0, "planner": 0, "implementer": 7, "tester": 0, "reviewer": 0, "merger": 0, barNoRole: 0,
		}},
	} {
		t.Run(one.issue.Key, func(t *testing.T) {
			w := windowOf(fixture(hour(-24), hour(24), one.issue), ScopeAll)
			row := w.fact(t, one.issue.Key)
			if row.WorkHours != one.workHours || row.ParkedHours != one.parked || row.QueuedHours != one.queued {
				t.Fatalf("the work time = %g hours (parked %g, queued %g), want %g (%g, %g)",
					row.WorkHours, row.ParkedHours, row.QueuedHours, one.workHours, one.parked, one.queued)
			}
			hoursPerBar, whole := w.hoursPerBar(t)
			if !reflect.DeepEqual(hoursPerBar, one.bars) {
				t.Fatalf("the bars are %v, want %v", hoursPerBar, one.bars)
			}
			if whole != row.WorkHours {
				t.Fatalf("the seven bars hold %g hours against a work time of %g: metric 2's bars and metric 1's work time disagree",
					whole, row.WorkHours)
			}
		})
	}
}

func TestAnIssueThatClosedWithNoLegionWorkIsNotCounted(t *testing.T) {
	worked := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(2))
	handedOff := newIssue("INFRA-2").handedOff("plan", hour(1)).closedAt(hour(3))
	bare := newIssue("INFRA-3").closedAt(hour(4))
	early := newIssue("INFRA-4").worked("implementer", hour(-100)).closedAt(hour(-50))
	reported := newIssue("INFRA-5").observeString(legion.FieldPhase, hour(1), "implementing").closedAt(hour(5))
	w := windowOf(fixture(hour(-24), hour(24), worked, handedOff, bare, early, reported), ScopeAll)
	if !reflect.DeepEqual(w.finished, []string{"INFRA-1", "INFRA-2"}) {
		t.Fatalf("%v finished, want the worked issue and the one with a handoff", w.finished)
	}
	if counted := w.timed(); !reflect.DeepEqual(counted, []string{"INFRA-1", "INFRA-2"}) {
		t.Fatalf("counted %v, want the worked issue and the one with a handoff", counted)
	}
	if n := w.workTime().N; n != 2 {
		t.Fatalf("legion-work-time counts %d issues, want the worked issue and the one with a handoff", n)
	}
}

func TestAHandoffBeforeTheFirstWorkerEventDoesNotStartTheWorkTime(t *testing.T) {
	issue := newIssue("INFRA-1").
		handedOff("plan", hour(0)).
		worked("implementer", hour(5)).
		closedAt(hour(10))
	w := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll)
	if timed := w.timed(); len(timed) != 1 {
		t.Fatalf("work-time rows = %d, want the one issue", len(timed))
	}
	if row := w.fact(t, "INFRA-1"); row.WorkHours != 5 || row.StartedAt == nil || !row.StartedAt.Equal(hour(5)) {
		t.Fatalf("the work time = %g hours from %v, want 5 from the implementer's first event at %v: the handoff before it starts none",
			row.WorkHours, row.StartedAt, hour(5))
	}
	if bar := barOf(t, w, "implementer"); bar.Hours != 5 {
		t.Fatalf("the implementer's bar = %g hours, want the five of the work time and none before it", bar.Hours)
	}
}

func TestEachCutCountsRootsOrChildren(t *testing.T) {
	root := newIssue("INFRA-1").worked("architect", hour(0)).closedAt(hour(9))
	child := newIssue("INFRA-2").under("INFRA-1").worked("implementer", hour(1)).closedAt(hour(8))
	tracking := newIssue("INFRA-9")
	free := newIssue("INFRA-3").under("INFRA-9").worked("implementer", hour(2)).closedAt(hour(7))
	population := fixture(hour(-24), hour(24), root, child, tracking, free)
	for _, one := range []struct {
		scope Scope
		want  []string
	}{
		{ScopeAll, []string{"INFRA-1", "INFRA-2", "INFRA-3"}},
		{ScopeRoots, []string{"INFRA-1", "INFRA-3"}},
		{ScopeChildren, []string{"INFRA-2"}},
	} {
		t.Run(string(one.scope), func(t *testing.T) {
			w := windowOf(population, one.scope)
			if counted := w.timed(); !reflect.DeepEqual(counted, one.want) {
				t.Fatalf("cut %s counted %v, want %v", one.scope, counted, one.want)
			}
			if n := w.workTime().N; n != len(one.want) {
				t.Fatalf("cut %s: legion-work-time counts %d issues, want %d", one.scope, n, len(one.want))
			}
		})
	}
}

func TestEachPhaseStartsAtItsRolesFirstEventAndEndsWhereTheNextStarts(t *testing.T) {
	root := newIssue("INFRA-1").
		worked("architect", hour(0)).
		worked("planner", hour(1)).
		handedOff("plan", hour(2)).
		worked("implementer", hour(3)).
		worked("tester", hour(5)).
		worked("reviewer", hour(7)).
		handedOff("review", hour(8)).
		worked("merger", hour(9)).
		closedAt(hour(10))
	population := fixture(hour(-24), hour(24), root)
	want := []string{
		"design 0-1", "planning 1-2", "implementing 2-5", "testing 5-7", "reviewing 7-8",
		"accepting 8-9", "merging 9-10",
	}
	if got := timelineOf(population, root); !reflect.DeepEqual(got, want) {
		t.Fatalf("the fallback timeline is %v, want %v", got, want)
	}
	w := windowOf(population, ScopeAll)
	hoursPerBar, _ := w.hoursPerBar(t)
	want2 := map[string]float64{
		"architect": 2, "planner": 1, "implementer": 3, "tester": 2, "reviewer": 1, "merger": 1, barNoRole: 0,
	}
	if !reflect.DeepEqual(hoursPerBar, want2) {
		t.Fatalf("the bars are %v, want %v: the architect's design and accepting, and the implementer's phase from the plan handoff rather than from its own first event, which leaves the bar of no role empty", hoursPerBar, want2)
	}
	if share := valueOf(w.phaseTime(t).IdleShare); share != 1 {
		t.Errorf("the idle share = %g, want 1 before any observation exists", share)
	}
}

func TestRetroIsOnTheImplementersBar(t *testing.T) {
	for _, one := range []struct {
		name        string
		issue       *Issue
		timeline    []string
		implementer float64
		merger      float64
	}{
		{
			name: "before observations",
			issue: newIssue("INFRA-1").
				worked("implementer", hour(0)).
				statusAt(hour(2), "retro").
				worked("merger", hour(3)).
				closedAt(hour(4)),
			timeline:    []string{"implementing 0-2", "retro 2-3", "merging 3-4"},
			implementer: 3, merger: 1,
		},
		{
			name: "observed",
			issue: newIssue("INFRA-2").worked("implementer", hour(0)).closedAt(hour(6)).
				observeString(legion.FieldPhase, hour(0), "implementing").
				observeString(legion.FieldPhase, hour(1), "retro").
				observeString(legion.FieldPhase, hour(3), "merging").
				observeString(legion.FieldPhase, hour(4), "awaiting_merge"),
			timeline:    []string{"implementing 0-1", "retro 1-3", "merging 3-4", "awaiting_merge 4-6"},
			implementer: 3, merger: 3,
		},
	} {
		t.Run(one.name, func(t *testing.T) {
			population := fixture(hour(-24), hour(24), one.issue)
			if got := timelineOf(population, one.issue); !reflect.DeepEqual(got, one.timeline) {
				t.Fatalf("the timeline is %v, want %v", got, one.timeline)
			}
			w := windowOf(population, ScopeAll)
			implementer, merger := barOf(t, w, "implementer").Hours, barOf(t, w, "merger").Hours
			if implementer != one.implementer || merger != one.merger {
				t.Fatalf("the implementer's bar = %g hours and the merger's %g, want %g and %g: retro's hours are the implementer's",
					implementer, merger, one.implementer, one.merger)
			}
		})
	}
}

func TestAPhaseStartsAtTheHandoffOrStatusThatMarksItWhenItsRoleWroteNoEvent(t *testing.T) {
	root := newIssue("INFRA-1").
		worked("planner", hour(0)).
		handedOff("plan", hour(1)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(4), "testing").
		closedAt(hour(6))
	want := []string{"planning 0-1", "implementing 1-4", "testing 4-6"}
	if got := timelineOf(fixture(hour(-24), hour(24), root), root); !reflect.DeepEqual(got, want) {
		t.Fatalf("the fallback timeline is %v, want %v", got, want)
	}
}

func TestAnIssuesOwnArchitectEventsGiveItADesignPhase(t *testing.T) {
	root := newIssue("INFRA-1").
		worked("architect", hour(0)).
		worked("planner", hour(2)).
		handedOff("review", hour(7)).
		closedAt(hour(9))
	child := newIssue("INFRA-2").under("INFRA-1").
		worked("architect", hour(3)).
		worked("planner", hour(4)).
		handedOff("review", hour(6)).
		closedAt(hour(8))
	plain := newIssue("INFRA-3").under("INFRA-1").
		worked("implementer", hour(1)).
		handedOff("review", hour(3)).
		closedAt(hour(5))
	admitted := newIssue("INFRA-4").
		observe(legion.FieldSlot, hour(1), "2").
		worked("architect", hour(2)).
		worked("planner", hour(4)).
		closedAt(hour(6))
	population := fixture(hour(-24), hour(24), root, child, plain, admitted)
	for _, one := range []struct {
		issue *Issue
		want  []string
	}{
		{root, []string{"design 0-2", "planning 2-7", "accepting 7-9"}},
		{child, []string{"design 3-4", "planning 4-6", "accepting 6-8"}},
		{plain, []string{"implementing 1-3", "accepting 3-5"}},
		{admitted, []string{"design 1-4", "planning 4-6"}},
	} {
		t.Run(one.issue.Key, func(t *testing.T) {
			if got := timelineOf(population, one.issue); !reflect.DeepEqual(got, one.want) {
				t.Fatalf("the timeline of %s is %v, want %v", one.issue.Key, got, one.want)
			}
		})
	}
	if bar := barOf(t, windowOf(population, ScopeChildren), "architect"); bar.Hours != 5 {
		t.Fatalf("the two children's architect bar = %g hours, want 5: one design hour and two accepting of INFRA-2, and the two accepting of INFRA-3", bar.Hours)
	}
	if bar := barOf(t, windowOf(fixture(hour(-24), hour(24), root, plain), ScopeChildren), "architect"); bar.Hours != 2 {
		t.Fatalf("the architect bar of a child with no architect events = %g hours, want its two accepting hours", bar.Hours)
	}
}

func TestAHandoffStartsTheNextPhaseAndLeavesNoHourBetweenThem(t *testing.T) {
	root := newIssue("INFRA-1").
		worked("implementer", hour(0)).
		handedOff("implement", hour(2)).
		worked("tester", hour(4)).
		handedOff("test", hour(5)).
		worked("reviewer", hour(8)).
		closedAt(hour(10))
	population := fixture(hour(-24), hour(24), root)
	want := []string{"implementing 0-2", "testing 2-5", "reviewing 5-10"}
	if got := timelineOf(population, root); !reflect.DeepEqual(got, want) {
		t.Fatalf("the fallback timeline is %v, want %v: each handoff starts the next phase", got, want)
	}
	w := windowOf(population, ScopeAll)
	hoursPerBar, whole := w.hoursPerBar(t)
	want2 := map[string]float64{
		"architect": 0, "planner": 0, "implementer": 2, "tester": 3, "reviewer": 5, "merger": 0, barNoRole: 0,
	}
	if !reflect.DeepEqual(hoursPerBar, want2) {
		t.Fatalf("the bars are %v, want %v: the two hours after the implement handoff are the tester's and the three after the test handoff are the reviewer's", hoursPerBar, want2)
	}
	if row := w.fact(t, "INFRA-1"); whole != row.WorkHours {
		t.Fatalf("the seven bars hold %g hours against a work time of %g: a handoff left an hour between two phases", whole, row.WorkHours)
	}
}

func TestTheFallbackTimelineFollowsTheStepsOfTheIssuesPlan(t *testing.T) {
	events := func() *Issue {
		return newIssue("INFRA-1").
			worked("implementer", hour(0)).
			handedOff("implement", hour(2)).
			worked("reviewer", hour(3)).
			handedOff("review", hour(5)).
			worked("tester", hour(6)).
			handedOff("test", hour(8)).
			closedAt(hour(10))
	}
	needsReview := func() *Issue {
		return newIssue("INFRA-1").
			worked("implementer", hour(0)).
			statusAt(hour(2), "needs_review").
			closedAt(hour(4))
	}
	for _, tc := range []struct {
		name  string
		issue *Issue
		want  []string
	}{
		{"implementer reviewer tester", events().ran(hour(0), "implementer", "reviewer", "tester"),
			[]string{"implementing 0-2", "reviewing 2-5", "testing 5-8", "retro 8-10"}},
		{"the first version of the plan, written after the implement handoff", events().ran(hour(2.5), "implementer", "reviewer", "tester"),
			[]string{"implementing 0-2", "reviewing 2-5", "testing 5-8", "retro 8-10"}},
		{"a later version of the plan, read from its moment on",
			events().ran(hour(0), "implementer", "tester", "reviewer").ran(hour(4), "implementer", "reviewer", "tester"),
			[]string{"implementing 0-2", "testing 2-3", "reviewing 3-5", "testing 5-8", "retro 8-10"}},
		{"control: no plan, the default steps", events(),
			[]string{"implementing 0-2", "testing 2-3", "reviewing 3-5", "accepting 5-8", "reviewing 8-10"}},
		{"needs_review under an acceptance before the review", needsReview().ran(hour(0), "implementer", "acceptance", "reviewer"),
			[]string{"implementing 0-2", "accepting 2-4"}},
		{"control: needs_review with no plan, the default steps", needsReview(),
			[]string{"implementing 0-2", "reviewing 2-4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := timelineOf(fixture(hour(-24), hour(24), tc.issue), tc.issue); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the fallback timeline is %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTheNoRoleBarHoldsAwaitingPersonAndHeld(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(6)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(1), "awaiting_person").
		observeString(legion.FieldPhase, hour(2), "held").
		observeString(legion.FieldPhase, hour(3), "implementing").
		observeString(legion.FieldPhase, hour(6), "done")
	w := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll)
	bar := barOf(t, w, barNoRole)
	if bar.Hours != 2 {
		t.Fatalf("the no-role bar = %g hours, want the awaiting_person hour and the held one", bar.Hours)
	}
	if bar.Segments != (Segments{WaitingOnPerson: 1, Idle: 1}) {
		t.Fatalf("the no-role bar is %+v, want the awaiting_person hour waiting on a person and the held one idle", bar.Segments)
	}
	if hours := barOf(t, w, "implementer").Hours; hours != 4 {
		t.Fatalf("the implementer bar = %g hours, want the four hours of implementing", hours)
	}
}

func TestTheNoRoleBarHoldsAParentsWaitOnItsChildren(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(6)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(1), "awaiting_children").
		observeString(legion.FieldPhase, hour(3), "testing").
		observeString(legion.FieldPhase, hour(6), "done")
	partitionsItsWorkTime(t, issue)
	w := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll)
	if hours := barOf(t, w, barNoRole).Hours; hours != 2 {
		t.Fatalf("the no-role bar = %g hours, want the two hours the parent waited on its children", hours)
	}
	if hours := barOf(t, w, "implementer").Hours; hours != 1 {
		t.Fatalf("the implementer bar = %g hours, want the one hour of implementing", hours)
	}
	if hours := barOf(t, w, "tester").Hours; hours != 3 {
		t.Fatalf("the tester bar = %g hours, want the three hours of testing after the wait", hours)
	}
}

func TestTheNoRoleBarHoldsAMergedIssuesWaitForItsChecks(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(6)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(2), "merging").
		observeString(legion.FieldPhase, hour(3), "verifying").
		observeString(legion.FieldPhase, hour(6), "done")
	partitionsItsWorkTime(t, issue)
	w := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll)
	if hours := barOf(t, w, barNoRole).Hours; hours != 3 {
		t.Fatalf("the no-role bar = %g hours, want the three the merged issue waited for its checks", hours)
	}
	if hours := barOf(t, w, "merger").Hours; hours != 1 {
		t.Fatalf("the merger bar = %g hours, want the one hour of merging: the wait after the merge is no role's", hours)
	}
	if hours := barOf(t, w, "implementer").Hours; hours != 2 {
		t.Fatalf("the implementer bar = %g hours, want the two hours of implementing", hours)
	}
}

func TestARolesMedianCountsAnIssueItNeverWorkedAsZero(t *testing.T) {
	tested := newIssue("INFRA-1").worked("implementer", hour(0)).worked("tester", hour(1)).closedAt(hour(4))
	untested := newIssue("INFRA-2").worked("implementer", hour(0)).closedAt(hour(4))
	alsoUntested := newIssue("INFRA-3").worked("implementer", hour(0)).closedAt(hour(4))
	bar := barOf(t, windowOf(fixture(hour(-24), hour(24), tested, untested, alsoUntested), ScopeAll), "tester")
	if bar.Hours != 3 || valueOf(bar.MedianPerIssue) != 0 {
		t.Fatalf("the tester's bar = %g hours with a median of %g per issue, want 3 hours and a median of 0: two of the three finished issues held no testing hour",
			bar.Hours, valueOf(bar.MedianPerIssue))
	}
}

func TestAfterASendBackTheDispatchStatusSetsThePhase(t *testing.T) {
	issue := newIssue("INFRA-1").
		statusAt(hour(-1), "in_progress").
		worked("implementer", hour(0)).
		worked("tester", hour(1)).
		statusAt(hour(1), "testing").
		worked("reviewer", hour(2)).
		statusAt(hour(2), "needs_review").
		statusAt(hour(3), "in_progress").
		statusAt(hour(4), "testing").
		statusAt(hour(5), "needs_review").
		handedOff("review", hour(6)).
		statusAt(hour(8), "done").
		closedAt(hour(8))
	population := fixture(hour(-24), hour(24), issue)
	want := []string{
		"implementing 0-1", "testing 1-2", "reviewing 2-3", "implementing 3-4",
		"testing 4-5", "reviewing 5-6", "accepting 6-8",
	}
	if got := timelineOf(population, issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("the fallback timeline is %v, want %v", got, want)
	}
	w := windowOf(population, ScopeAll)
	hoursPerBar, whole := w.hoursPerBar(t)
	want2 := map[string]float64{
		"architect": 2, "planner": 0, "implementer": 2, "tester": 2, "reviewer": 2, "merger": 0, barNoRole: 0,
	}
	if !reflect.DeepEqual(hoursPerBar, want2) {
		t.Fatalf("the bars are %v, want %v", hoursPerBar, want2)
	}
	if row := w.fact(t, "INFRA-1"); whole != row.WorkHours {
		t.Fatalf("the seven bars hold %g hours against a work time of %g", whole, row.WorkHours)
	}
	row := w.fact(t, "INFRA-1")
	if row.ReviewRounds != 2 || !row.SentBack {
		t.Fatalf("the issue has %d review rounds and sent_back=%t, want two rounds and the send-back its statuses record", row.ReviewRounds, row.SentBack)
	}
	if row.ImplementingHoursAfterFirstReview != 1 || row.TestingHoursAfterFirstReview != 1 {
		t.Fatalf("after the first review: %g implementing and %g testing hours, want the hour of each the second round holds",
			row.ImplementingHoursAfterFirstReview, row.TestingHoursAfterFirstReview)
	}
}

func TestARolesFirstEventAfterItsPhaseHasPassedLeavesThePhaseUnchanged(t *testing.T) {
	issue := newIssue("INFRA-1").
		worked("implementer", hour(0)).
		statusAt(hour(2), "testing").
		statusAt(hour(3), "needs_review").
		worked("tester", hour(4)).
		handedOff("review", hour(5)).
		closedAt(hour(6))
	want := []string{"implementing 0-2", "testing 2-3", "reviewing 3-5", "accepting 5-6"}
	if got := timelineOf(fixture(hour(-24), hour(24), issue), issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("the fallback timeline is %v, want %v: the tester's first event during the review is passed over", got, want)
	}
}

func TestAfterASendBackARolesFirstEventStartsNoPhase(t *testing.T) {
	for _, one := range []struct {
		name     string
		issue    *Issue
		timeline []string
		bars     map[string]float64
	}{
		{
			name: "never sent back, the merger's first event starts merging",
			issue: newIssue("INFRA-1").
				worked("planner", hour(0)).
				worked("implementer", hour(1)).
				worked("tester", hour(2)).
				statusAt(hour(3), "needs_review").
				statusAt(hour(4), "retro").
				worked("merger", hour(5)).
				statusAt(hour(7), "done").
				closedAt(hour(7)),
			timeline: []string{
				"planning 0-1", "implementing 1-2", "testing 2-3", "reviewing 3-4", "retro 4-5", "merging 5-7",
			},
			bars: map[string]float64{
				"architect": 0, "planner": 1, "implementer": 2, "tester": 1, "reviewer": 1, "merger": 2, barNoRole: 0,
			},
		},
		{
			name: "sent back by its reviewer, the merger's first event after retro starts nothing",
			issue: newIssue("INFRA-1").
				worked("planner", hour(0)).
				worked("implementer", hour(1)).
				worked("tester", hour(2)).
				statusAt(hour(3), "needs_review").
				statusAt(hour(4), "in_progress").
				statusAt(hour(5), "testing").
				statusAt(hour(6), "needs_review").
				statusAt(hour(7), "retro").
				worked("merger", hour(8)).
				statusAt(hour(10), "done").
				closedAt(hour(10)),
			timeline: []string{
				"planning 0-1", "implementing 1-2", "testing 2-3", "reviewing 3-4", "implementing 4-5",
				"testing 5-6", "reviewing 6-7", "retro 7-10",
			},
			bars: map[string]float64{
				"architect": 0, "planner": 1, "implementer": 5, "tester": 2, "reviewer": 2, "merger": 0, barNoRole: 0,
			},
		},
		{
			name: "sent back by its tester, the reviewer's first event while implementing starts nothing",
			issue: newIssue("INFRA-1").
				worked("implementer", hour(0)).
				statusAt(hour(1), "testing").
				statusAt(hour(2), "in_progress").
				worked("reviewer", hour(3)).
				statusAt(hour(4), "testing").
				statusAt(hour(5), "needs_review").
				statusAt(hour(6), "done").
				closedAt(hour(6)),
			timeline: []string{"implementing 0-1", "testing 1-2", "implementing 2-4", "testing 4-5", "reviewing 5-6"},
			bars: map[string]float64{
				"architect": 0, "planner": 0, "implementer": 3, "tester": 2, "reviewer": 1, "merger": 0, barNoRole: 0,
			},
		},
	} {
		t.Run(one.name, func(t *testing.T) {
			population := fixture(hour(-24), hour(24), one.issue)
			if got := timelineOf(population, one.issue); !reflect.DeepEqual(got, one.timeline) {
				t.Fatalf("the fallback timeline is %v, want %v", got, one.timeline)
			}
			w := windowOf(population, ScopeAll)
			hoursPerBar, whole := w.hoursPerBar(t)
			if !reflect.DeepEqual(hoursPerBar, one.bars) {
				t.Fatalf("the bars are %v, want %v", hoursPerBar, one.bars)
			}
			if row := w.fact(t, one.issue.Key); whole != row.WorkHours {
				t.Fatalf("the seven bars hold %g hours against a work time of %g", whole, row.WorkHours)
			}
		})
	}
}

func TestPlanningStartsAtTheFirstPlannerEventAndNotTheAdmissionWrite(t *testing.T) {
	issue := newIssue("INFRA-1").
		statusAt(hour(-2), "in_progress").
		worked("planner", hour(0)).
		worked("implementer", hour(2)).
		statusAt(hour(4), "done").
		closedAt(hour(4))
	population := fixture(hour(-24), hour(24), issue)
	want := []string{"planning 0-2", "implementing 2-4"}
	if got := timelineOf(population, issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("the fallback timeline is %v, want %v", got, want)
	}
	w := windowOf(population, ScopeAll)
	hoursPerBar, whole := w.hoursPerBar(t)
	want2 := map[string]float64{
		"architect": 0, "planner": 2, "implementer": 2, "tester": 0, "reviewer": 0, "merger": 0, barNoRole: 0,
	}
	if !reflect.DeepEqual(hoursPerBar, want2) {
		t.Fatalf("the bars are %v, want %v", hoursPerBar, want2)
	}
	if row := w.fact(t, "INFRA-1"); whole != row.WorkHours {
		t.Fatalf("the seven bars hold %g hours against a work time of %g", whole, row.WorkHours)
	}
}

func TestWorkHoursBeforeTheFirstPhaseMarkAreOnThatPhasesBar(t *testing.T) {
	issue := newIssue("INFRA-1").
		statusAt(hour(-2), "in_progress").
		handedOff("retro", hour(0)).
		handedOff("plan", hour(2)).
		handedOff("implement", hour(3)).
		closedAt(hour(5))
	population := fixture(hour(-24), hour(24), issue)
	want := []string{"implementing 0-3", "testing 3-5"}
	if got := timelineOf(population, issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("the fallback timeline is %v, want %v", got, want)
	}
	w := windowOf(population, ScopeAll)
	hoursPerBar, whole := w.hoursPerBar(t)
	want2 := map[string]float64{
		"architect": 0, "planner": 0, "implementer": 3, "tester": 2, "reviewer": 0, "merger": 0, barNoRole: 0,
	}
	if !reflect.DeepEqual(hoursPerBar, want2) {
		t.Fatalf("the bars are %v, want %v", hoursPerBar, want2)
	}
	row := w.fact(t, "INFRA-1")
	if row.WorkHours != 5 {
		t.Fatalf("the work time = %g hours, want the five from the handoff that opened it to the close", row.WorkHours)
	}
	if whole != row.WorkHours {
		t.Fatalf("the seven bars hold %g hours against a work time of %g: an hour of the work time is on no bar",
			whole, row.WorkHours)
	}
}

func TestWorkHoursBeforeTheFirstObservedMarkAreOnThatPhasesBar(t *testing.T) {
	issue := newIssue("INFRA-1").
		handedOff("retro", hour(0)).
		observeString(legion.FieldPhase, hour(2), "implementing").
		observeString(legion.FieldPhase, hour(4), "testing").
		closedAt(hour(6))
	population := fixture(hour(-24), hour(24), issue)
	want := []string{"implementing 0-4", "testing 4-6"}
	if got := timelineOf(population, issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("the observed timeline is %v, want %v", got, want)
	}
	w := windowOf(population, ScopeAll)
	hoursPerBar, whole := w.hoursPerBar(t)
	want2 := map[string]float64{
		"architect": 0, "planner": 0, "implementer": 4, "tester": 2, "reviewer": 0, "merger": 0, barNoRole: 0,
	}
	if !reflect.DeepEqual(hoursPerBar, want2) {
		t.Fatalf("the bars are %v, want %v", hoursPerBar, want2)
	}
	row := w.fact(t, "INFRA-1")
	if row.WorkHours != 6 {
		t.Fatalf("the work time = %g hours, want the six from the handoff that opened it to the close", row.WorkHours)
	}
	if whole != row.WorkHours {
		t.Fatalf("the seven bars hold %g hours against a work time of %g: an hour of the work time is on no bar",
			whole, row.WorkHours)
	}
}

func TestAnIssueFirstObservedInFlightTakesItsEarlierPhasesFromItsEvents(t *testing.T) {
	issue := newIssue("INFRA-1").
		worked("implementer", hour(0)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(1), "testing").
		statusAt(hour(2), "needs_review").
		statusAt(hour(3), "in_progress").
		observeString(legion.FieldPhase, hour(4), "implementing").
		statusAt(hour(5), "testing").
		observeString(legion.FieldPhase, hour(5), "testing").
		statusAt(hour(6), "needs_review").
		observeString(legion.FieldPhase, hour(6), "reviewing").
		observeString(legion.FieldPhase, hour(7), "accepting").
		statusAt(hour(8), "done").
		closedAt(hour(8))
	population := fixture(hour(-24), hour(24), issue)
	want := []string{
		"implementing 0-1", "testing 1-2", "reviewing 2-3", "implementing 3-4",
		"implementing 4-5", "testing 5-6", "reviewing 6-7", "accepting 7-8",
	}
	if got := timelineOf(population, issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("the timeline is %v, want %v: the event log's phases up to the first observation at hour 4 and the daemon's from it on",
			got, want)
	}
	w := windowOf(population, ScopeAll)
	hoursPerBar, _ := w.hoursPerBar(t)
	want2 := map[string]float64{
		"architect": 1, "planner": 0, "implementer": 3, "tester": 2, "reviewer": 2, "merger": 0, barNoRole: 0,
	}
	if !reflect.DeepEqual(hoursPerBar, want2) {
		t.Fatalf("the bars are %v, want %v: the first round's testing and reviewing hours are not the implementing Dispatch first observed",
			hoursPerBar, want2)
	}
	row := w.fact(t, "INFRA-1")
	if row.ReviewRounds != 2 || !row.SentBack {
		t.Fatalf("the issue has %d review rounds and sent_back=%t, want the round and the send-back its statuses record before hour 4 and the round observed after it",
			row.ReviewRounds, row.SentBack)
	}
	if row.ImplementingHoursAfterFirstReview != 2 || row.TestingHoursAfterFirstReview != 1 {
		t.Fatalf("after the first review: %g implementing and %g testing hours, want 2 and 1 from the review at hour 2",
			row.ImplementingHoursAfterFirstReview, row.TestingHoursAfterFirstReview)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAdmittedIssueHoldingASlotIsDesignAndOneHoldingNoneIsQueue(t *testing.T) {
	root := newIssue("INFRA-1").worked("architect", hour(0)).closedAt(hour(4)).
		observeString(legion.FieldPhase, hour(0), "admitted").
		observe(legion.FieldSlot, hour(1), "2").
		observeString(legion.FieldPhase, hour(3), "planning").
		observeString(legion.FieldPhase, hour(4), "done")
	population := fixture(hour(-24), hour(24), root)
	want := []string{"queued 0-1", "design 1-3", "planning 3-4"}
	if got := timelineOf(population, root); !reflect.DeepEqual(got, want) {
		t.Fatalf("the observed timeline is %v, want %v", got, want)
	}
	w := windowOf(population, ScopeAll)
	if bar := barOf(t, w, "architect"); bar.Hours != 2 {
		t.Fatalf("the architect bar = %g hours, want the two design hours and no queue hour", bar.Hours)
	}
	_, whole := w.hoursPerBar(t)
	if whole != 3 {
		t.Fatalf("the bars hold %g hours of a four-hour life, want 3: the queued hour is on no bar", whole)
	}
}

func TestAnObservedStepIsOnItsRolesBar(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(5)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(2), "step").
		observeString(legion.FieldStepRole, hour(2), "checker").
		observeString(legion.FieldPhase, hour(4), "retro").
		observe(legion.FieldStepRole, hour(4), "null")
	population := fixture(hour(-24), hour(24), issue)
	if got, want := timelineOf(population, issue), []string{"implementing 0-2", "step:checker 2-4", "retro 4-5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the observed timeline is %v, want %v", got, want)
	}
	w := windowOf(population, ScopeAll)
	if bar := barOf(t, w, "checker"); bar.Hours != 2 {
		t.Errorf("the checker's bar = %g hours, want its step's two", bar.Hours)
	}
	if bar := barOf(t, w, "implementer"); bar.Hours != 3 {
		t.Errorf("the implementer's bar = %g hours, want its implementing and its retro, three", bar.Hours)
	}
	partitionsItsWorkTime(t, issue)
}

func TestAnObservedStepIsASendBackOnlyWhenItsRunReturned(t *testing.T) {
	for _, one := range []struct {
		name     string
		issue    *Issue
		timeline []string
		sentBack bool
	}{
		{
			name: "the designer's step before the implementer passes",
			issue: newIssue("INFRA-1").worked("implementer", hour(2)).closedAt(hour(5)).
				observeString(legion.FieldPhase, hour(0), "step").
				observeString(legion.FieldStepRole, hour(0), "designer").
				observeString(legion.FieldPhase, hour(2), "implementing").
				observe(legion.FieldStepRole, hour(2), "null").
				observeString(legion.FieldPhase, hour(4), "retro").
				stepRan("designer", hour(0), hour(2), false),
			timeline: []string{"step:designer 0-2", "implementing 2-4", "retro 4-5"},
		},
		{
			name: "the checker's step fails and returns the task to the implementer",
			issue: newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(6)).
				observeString(legion.FieldPhase, hour(0), "implementing").
				observeString(legion.FieldPhase, hour(2), "step").
				observeString(legion.FieldStepRole, hour(2), "checker").
				observeString(legion.FieldPhase, hour(4), "implementing").
				observe(legion.FieldStepRole, hour(4), "null").
				observeString(legion.FieldPhase, hour(5), "retro").
				stepRan("checker", hour(2), hour(4), true),
			timeline: []string{"implementing 0-2", "step:checker 2-4", "implementing 4-5", "retro 5-6"},
			sentBack: true,
		},
	} {
		t.Run(one.name, func(t *testing.T) {
			population := fixture(hour(-24), hour(24), one.issue)
			if got := timelineOf(population, one.issue); !reflect.DeepEqual(got, one.timeline) {
				t.Fatalf("the observed timeline is %v, want %v", got, one.timeline)
			}
			if row := windowOf(population, ScopeAll).fact(t, "INFRA-1"); row.SentBack != one.sentBack {
				t.Errorf("sent back = %t, want %t", row.SentBack, one.sentBack)
			}
		})
	}
}

func TestAStepBeforeObservationsIsOnItsRolesBar(t *testing.T) {
	tested := func() *Issue {
		return newIssue("INFRA-1").worked("implementer", hour(0)).statusAt(hour(0), "in_progress").
			handedOff("implement", hour(2)).statusAt(hour(2), "testing").worked("tester", hour(2)).
			handedOff("test", hour(4)).statusAt(hour(4.25), "in_progress")
	}
	for _, one := range []struct {
		name     string
		issue    *Issue
		timeline []string
		bars     map[string]float64
		sentBack bool
	}{
		{
			name:     "the checker passes, and the retro follows",
			issue:    tested().stepRan("checker", hour(4), hour(6), false).statusAt(hour(6), "retro").closedAt(hour(7)),
			timeline: []string{"implementing 0-2", "testing 2-4", "step:checker 4-6", "retro 6-7"},
			bars:     map[string]float64{"implementer": 3, "tester": 2, "checker": 2},
		},
		{
			name: "the checker fails and returns the task to the implementer",
			issue: tested().stepRan("checker", hour(4), hour(6), true).
				handedOff("implement", hour(7)).statusAt(hour(7), "testing").closedAt(hour(8)),
			timeline: []string{"implementing 0-2", "testing 2-4", "step:checker 4-6", "implementing 6-7", "testing 7-8"},
			bars:     map[string]float64{"implementer": 3, "tester": 3, "checker": 2},
			sentBack: true,
		},
	} {
		t.Run(one.name, func(t *testing.T) {
			population := fixture(hour(-24), hour(24), one.issue)
			if got := timelineOf(population, one.issue); !reflect.DeepEqual(got, one.timeline) {
				t.Fatalf("the fallback timeline is %v, want %v", got, one.timeline)
			}
			w := windowOf(population, ScopeAll)
			for role, hours := range one.bars {
				if bar := barOf(t, w, role); bar.Hours != hours {
					t.Errorf("the %s bar = %g hours, want %g", role, bar.Hours, hours)
				}
			}
			if row := w.fact(t, "INFRA-1"); row.SentBack != one.sentBack {
				t.Errorf("sent back = %t, want %t", row.SentBack, one.sentBack)
			}
			partitionsItsWorkTime(t, one.issue)
		})
	}
}

func TestAStepRolesBarCountsEveryFinishedIssueOfTheWindow(t *testing.T) {
	checked := func(key string, from, to, closed float64) *Issue {
		return newIssue(key).worked("implementer", hour(0)).closedAt(hour(closed)).
			observeString(legion.FieldPhase, hour(0), "implementing").
			observeString(legion.FieldPhase, hour(from), "step").
			observeString(legion.FieldStepRole, hour(from), "checker").
			observeString(legion.FieldPhase, hour(to), "retro").
			observe(legion.FieldStepRole, hour(to), "null")
	}
	population := fixture(hour(-24), hour(48),
		checked("INFRA-1", 2, 4, 5),
		checked("INFRA-2", 1, 5, 6),
		newIssue("INFRA-3").worked("implementer", hour(0)).closedAt(hour(3)).
			observeString(legion.FieldPhase, hour(0), "implementing"),
		newIssue("INFRA-4").worked("implementer", hour(24)).closedAt(hour(27)).
			observeString(legion.FieldPhase, hour(24), "implementing"),
	)
	for _, cut := range []Scope{ScopeAll, ScopeRoots} {
		t.Run(string(cut), func(t *testing.T) {
			w := windowOf(population, cut)
			if len(w.finished) != 4 {
				t.Fatalf("the window finished %v in cut %s, want the four issues", w.finished, cut)
			}
			noRole := barOf(t, w, barNoRole)
			checker := barOf(t, w, "checker")
			if checker.N != noRole.N || checker.N != 4 {
				t.Errorf("the checker's bar runs over %d issues and the no-role bar over %d, want both over the four that finished",
					checker.N, noRole.N)
			}
			if median := valueOf(checker.MedianPerIssue); median != 1 {
				t.Errorf("the checker's median = %g hours, want 1, the median of 0, 0, 2 and 4: the two issues that worked no checker step are zeros on its bar",
					median)
			}
			if checker.Hours != 6 || checker.Issues != 2 {
				t.Errorf("the checker's bar = %g hours on %d issues, want 6 on the 2 that worked its step", checker.Hours, checker.Issues)
			}
			if implementer := barOf(t, w, "implementer"); implementer.N != 4 {
				t.Errorf("the implementer's bar runs over %d issues, want the four", implementer.N)
			}
			_, whole := w.hoursPerBar(t)
			work := 0.0
			for _, key := range w.finished {
				work += w.fact(t, key).WorkHours
			}
			if whole != work {
				t.Errorf("the bars hold %g hours against a work time of %g: the fold left a bar's hours out", whole, work)
			}
		})
	}
}

func TestAMedianInterpolatesBetweenTheClosestRanks(t *testing.T) {
	for _, one := range []struct {
		name   string
		values []float64
		median float64
		p90    float64
	}{
		{"none", nil, 0, 0},
		{"one", []float64{4}, 4, 4},
		{"two", []float64{1, 4}, 2.5, 3.7},
		{"four", []float64{1, 2, 3, 4}, 2.5, 3.7},
	} {
		t.Run(one.name, func(t *testing.T) {
			sorted := measures.MergedSamples([]measures.DayPart{{Series: "hours", Samples: one.values}}, "hours")
			if got := quantile(sorted, 0.5); got != one.median {
				t.Errorf("median of %v = %g, want %g", one.values, got, one.median)
			}
			if got := quantile(sorted, 0.9); got != one.p90 {
				t.Errorf("p90 of %v = %g, want %g", one.values, got, one.p90)
			}
		})
	}
}
