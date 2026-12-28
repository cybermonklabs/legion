package metrics

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

func mergedThenReopened(key string) *Issue {
	return newIssue(key).worked("implementer", hour(0)).closedAt(hour(9)).
		statusAt(hour(0), "in_progress").
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(2), "merging").
		statusAt(hour(3), "done").
		observeString(legion.FieldPhase, hour(3), "done").
		statusAt(hour(5), "todo").
		observeString(legion.FieldPhase, hour(6), "admitted").
		observeString(legion.FieldPhase, hour(7), "implementing").
		statusAt(hour(9), "done").
		observeString(legion.FieldPhase, hour(9), "done")
}

func reopened(key, reopenedTo string) *Issue {
	return newIssue(key).worked("implementer", hour(0)).closedAt(hour(7)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(2), "testing").
		statusAt(hour(3), "done").
		statusAt(hour(5), reopenedTo).
		statusAt(hour(7), "done")
}

func triaged(key string) *Issue {
	return newIssue(key).worked("implementer", hour(0)).closedAt(hour(6)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(2), "triage").
		statusAt(hour(4), "todo").
		statusAt(hour(6), "done")
}

func triagedAndObserved(key string) *Issue {
	return triaged(key).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(2), "done").
		observeString(legion.FieldPhase, hour(4), "implementing").
		observeString(legion.FieldPhase, hour(6), "done")
}

func TestAnHourOutOfTheWorkflowIsOutsideTheWorkTimeAndOnNoBar(t *testing.T) {
	cases := []struct {
		name     string
		issue    *Issue
		timeline []string
		work     float64
		parked   float64
		queued   float64
		out      float64
		bars     map[string]float64
	}{
		{
			name:     "with observations: merged, closed, then reopened and queued",
			issue:    mergedThenReopened("INFRA-1"),
			timeline: []string{"implementing 0-2", "merging 2-3", "done 3-6", "queued 6-7", "implementing 7-9"},
			work:     5, queued: 1, out: 3,
			bars: map[string]float64{"implementer": 4, "merger": 1},
		},
		{
			name:     "with observations: a child moved to triage and reported again",
			issue:    triagedAndObserved("INFRA-2").under("INFRA-1"),
			timeline: []string{"implementing 0-2", "done 2-4", "implementing 4-6"},
			work:     4, out: 2,
			bars: map[string]float64{"implementer": 4},
		},
		{
			name:     "before observations: closed, then reopened to todo",
			issue:    reopened("INFRA-1", "todo"),
			timeline: []string{"implementing 0-2", "testing 2-3", "done 3-5", "testing 5-7"},
			work:     5, out: 2,
			bars: map[string]float64{"implementer": 2, "tester": 3},
		},
		{
			name:     "before observations: closed, then reopened to in_progress",
			issue:    reopened("INFRA-1", "in_progress"),
			timeline: []string{"implementing 0-2", "testing 2-3", "done 3-5", "testing 5-7"},
			work:     5, out: 2,
			bars: map[string]float64{"implementer": 2, "tester": 3},
		},
		{
			name:     "before observations: closed, then reopened into review",
			issue:    reopened("INFRA-1", "needs_review"),
			timeline: []string{"implementing 0-2", "testing 2-3", "done 3-5", "reviewing 5-7"},
			work:     5, out: 2,
			bars: map[string]float64{"implementer": 2, "tester": 1, "reviewer": 2},
		},
		{
			name:     "before observations: moved to triage and back",
			issue:    triaged("INFRA-1"),
			timeline: []string{"implementing 0-2", "done 2-4", "implementing 4-6"},
			work:     4, out: 2,
			bars: map[string]float64{"implementer": 4},
		},
		{
			name: "before observations: moved to triage, then parked",
			issue: newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(7)).
				statusAt(hour(0), "in_progress").
				statusAt(hour(2), "triage").
				statusAt(hour(4), "backlog").
				statusAt(hour(5), "in_progress").
				statusAt(hour(7), "done"),
			timeline: []string{"implementing 0-2", "done 2-4", "implementing 4-7"},
			work:     4, parked: 1, out: 2,
			bars: map[string]float64{"implementer": 4},
		},
	}

	for _, each := range cases {
		t.Run(each.name, func(t *testing.T) {
			population := fixture(hour(-24), hour(24), each.issue)
			if got := timelineOf(population, each.issue); !reflect.DeepEqual(got, each.timeline) {
				t.Errorf("the timeline is %v, want %v", got, each.timeline)
			}
			w := windowOf(population, ScopeAll)
			row := w.fact(t, each.issue.Key)
			spans, _ := population.Phases(each.issue)
			out := totalOf(outOfWorkflowSpans(spans)).Hours()
			if row.WorkHours != each.work || row.ParkedHours != each.parked || row.QueuedHours != each.queued || out != each.out {
				t.Errorf("work time = %g h with %g h parked, %g h queued and %g h out of the workflow, want %g h with %g h, %g h and %g h",
					row.WorkHours, row.ParkedHours, row.QueuedHours, out,
					each.work, each.parked, each.queued, each.out)
			}
			hoursPerBar, _ := w.hoursPerBar(t)
			for _, bar := range bars {
				if got := hoursPerBar[bar.Role]; got != each.bars[bar.Role] {
					t.Errorf("the %s bar = %g h, want %g", bar.Role, got, each.bars[bar.Role])
				}
			}
			partitionsItsWorkTime(t, each.issue)
		})
	}
}

func TestBothTimelinesAnswerAnIssueOutOfTheWorkflowTheSameWay(t *testing.T) {
	cases := []struct {
		name               string
		eventLog, observed *Issue
	}{
		{
			name:     "closed, then reopened to todo",
			eventLog: reopened("INFRA-1", "todo"),
			observed: reopened("INFRA-1", "todo").
				observeString(legion.FieldPhase, hour(0), "implementing").
				observeString(legion.FieldPhase, hour(2), "testing").
				observeString(legion.FieldPhase, hour(3), "done").
				observeString(legion.FieldPhase, hour(5), "testing").
				observeString(legion.FieldPhase, hour(7), "done"),
		},
		{
			name:     "closed, then reopened into review",
			eventLog: reopened("INFRA-1", "needs_review"),
			observed: reopened("INFRA-1", "needs_review").
				observeString(legion.FieldPhase, hour(0), "implementing").
				observeString(legion.FieldPhase, hour(2), "testing").
				observeString(legion.FieldPhase, hour(3), "done").
				observeString(legion.FieldPhase, hour(5), "reviewing").
				observeString(legion.FieldPhase, hour(7), "done"),
		},
		{
			name:     "moved to triage and back",
			eventLog: triaged("INFRA-1"),
			observed: triagedAndObserved("INFRA-1"),
		},
	}

	for _, each := range cases {
		t.Run(each.name, func(t *testing.T) {
			fromEvents, fromObservations := fixture(hour(-24), hour(24), each.eventLog), fixture(hour(-24), hour(24), each.observed)
			if _, firstObserved := fromObservations.Phases(each.observed); firstObserved != 0 {
				t.Fatalf("the observed issue's first %d spans come from its event log, want none", firstObserved)
			}
			events, observations := timelineOf(fromEvents, each.eventLog), timelineOf(fromObservations, each.observed)
			if !reflect.DeepEqual(events, observations) {
				t.Errorf("the event log draws %v and the observations %v, want one timeline", events, observations)
			}
			eventsFacts, observationsFacts := factsAt(fromEvents, nil), factsAt(fromObservations, nil)
			if !reflect.DeepEqual(eventsFacts, observationsFacts) {
				t.Errorf("the event log answers %+v and the observations %+v, want one answer", eventsFacts, observationsFacts)
			}
		})
	}
}

func TestARootWaitsOnNoChildOutOfTheWorkflow(t *testing.T) {
	cases := []struct {
		name          string
		child         *Issue
		waiting, idle float64
	}{
		{"with observations: a child moved to triage and reported again", triagedAndObserved("INFRA-2"), 4, 3},
		{"before observations: a child moved to triage and back", triaged("INFRA-2"), 4, 3},
		{"before observations: a child closed, then reopened", reopened("INFRA-2", "todo"), 5, 2},
	}
	for _, each := range cases {
		t.Run(each.name, func(t *testing.T) {
			root := newIssue("INFRA-1").worked("planner", hour(0)).closedAt(hour(7)).
				observeString(legion.FieldPhase, hour(0), "planning").
				observeString(legion.FieldPhase, hour(7), "done")
			child := each.child.under("INFRA-1")
			population := fixture(hour(-24), hour(24), root, child)
			bar := barOf(t, windowOf(population, ScopeRoots), "planner")
			if bar.Hours != 7 || bar.Segments.WaitingOnChildren != each.waiting || bar.Segments.Idle != each.idle {
				t.Errorf("the root's planner bar = %g h, %+v, want %g h waiting on the child and %g h idle",
					bar.Hours, bar.Segments, each.waiting, each.idle)
			}
			if work := windowOf(population, ScopeChildren).fact(t, child.Key).WorkHours; work != each.waiting {
				t.Errorf("the child's work time = %g h, want the %g h its root waits on it", work, each.waiting)
			}
		})
	}

	root, child := newIssue("INFRA-1"), newIssue("INFRA-2").under("INFRA-1")
	for phase, waits := range map[string]float64{legion.PhaseImplementing: 1, legion.PhaseDone: 0} {
		hour1 := Span{From: hour(1), To: hour(2)}
		view := &issueView{
			issue: root, root: root, children: []*Issue{child},
			childPhase:  map[string][]PhaseSpan{child.Key: {{Phase: phase, Span: hour1}}},
			childWorked: map[string][]Span{child.Key: {hour1}},
		}
		if got := totalOf(waitingOnChildrenSpans(view)).Hours(); got != waits {
			t.Errorf("a child in %s through an hour of its work time makes its root wait %g h, want %g", phase, got, waits)
		}
	}
}
