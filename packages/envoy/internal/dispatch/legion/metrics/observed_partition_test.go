package metrics

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

func TestTheSevenBarsPartitionTheWorkTimeOnAnObservedTimeline(t *testing.T) {
	cases := []struct {
		name  string
		issue *Issue
	}{
		{
			name: "the first observation follows the first worker event",
			issue: newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(8)).
				observeString(legion.FieldPhase, hour(2), "implementing").
				observeString(legion.FieldPhase, hour(5), "testing"),
		},
		{
			name: "a park between two observed phases",
			issue: newIssue("INFRA-2").worked("implementer", hour(0)).closedAt(hour(9)).
				observeString(legion.FieldPhase, hour(1), "implementing").
				statusAt(hour(3), "backlog").
				statusAt(hour(6), "in_progress").
				observeString(legion.FieldPhase, hour(7), "reviewing"),
		},
		{
			name: "an admitted stretch, part of it holding a slot",
			issue: newIssue("INFRA-3").worked("architect", hour(0)).closedAt(hour(8)).
				observeString(legion.FieldPhase, hour(0), "admitted").
				observe(legion.FieldSlot, hour(2), "1").
				observeString(legion.FieldPhase, hour(4), "planning").
				observeString(legion.FieldPhase, hour(6), "implementing"),
		},
		{
			name: "back in the queue after it first left",
			issue: newIssue("INFRA-4").worked("architect", hour(0)).closedAt(hour(10)).
				observeString(legion.FieldPhase, hour(0), "admitted").
				observe(legion.FieldSlot, hour(0), "0").
				observeString(legion.FieldPhase, hour(2), "implementing").
				observe(legion.FieldSlot, hour(4), "null").
				observeString(legion.FieldPhase, hour(4), "admitted").
				observeString(legion.FieldPhase, hour(7), "implementing"),
		},
		{
			name: "a stretch waiting on a person",
			issue: newIssue("INFRA-5").worked("implementer", hour(0)).closedAt(hour(8)).
				observeString(legion.FieldPhase, hour(1), "implementing").
				observeString(legion.FieldPhase, hour(3), "awaiting_person").
				observeString(legion.FieldPhase, hour(6), "implementing"),
		},
		{
			name:  "merged, closed, then reopened and queued",
			issue: mergedThenReopened("INFRA-6"),
		},
		{
			name:  "a child moved to triage and reported again",
			issue: triagedAndObserved("INFRA-7").under("INFRA-1"),
		},
	}

	for _, each := range cases {
		t.Run(each.name, func(t *testing.T) { partitionsItsWorkTime(t, each.issue) })
	}
}

func TestTheSevenBarsPartitionTheWorkTimeOnTheFallbackTimeline(t *testing.T) {
	cases := []struct {
		name  string
		issue *Issue
	}{
		{
			name: "every role in turn, with its handoffs",
			issue: newIssue("INFRA-1").
				worked("architect", hour(0)).worked("planner", hour(1)).
				worked("implementer", hour(3)).worked("tester", hour(6)).
				worked("reviewer", hour(8)).worked("merger", hour(10)).
				handedOff("plan", hour(2)).handedOff("implement", hour(5)).
				handedOff("test", hour(7)).handedOff("review", hour(9)).
				closedAt(hour(12)),
		},
		{
			name: "a handoff the next role does not answer for an hour",
			issue: newIssue("INFRA-2").
				worked("implementer", hour(0)).worked("reviewer", hour(5)).
				handedOff("implement", hour(2)).handedOff("test", hour(4)).
				closedAt(hour(7)),
		},
		{
			name: "sent back twice by its statuses",
			issue: newIssue("INFRA-3").worked("implementer", hour(0)).closedAt(hour(12)).
				statusAt(hour(0), "in_progress").statusAt(hour(2), "testing").
				statusAt(hour(3), "needs_review").statusAt(hour(4), "in_progress").
				statusAt(hour(6), "testing").statusAt(hour(7), "needs_review").
				statusAt(hour(8), "in_progress").statusAt(hour(10), "testing").
				statusAt(hour(12), "done"),
		},
		{
			name: "parked twice",
			issue: newIssue("INFRA-4").worked("implementer", hour(0)).closedAt(hour(12)).
				statusAt(hour(0), "in_progress").statusAt(hour(2), "backlog").
				statusAt(hour(4), "in_progress").statusAt(hour(7), "icebox").
				statusAt(hour(9), "in_progress").statusAt(hour(12), "done"),
		},
		{
			name:  "one role and nothing else",
			issue: newIssue("INFRA-5").worked("implementer", hour(0)).closedAt(hour(4)),
		},
		{
			name:  "closed, then reopened",
			issue: reopened("INFRA-6", "todo"),
		},
		{
			name:  "moved to triage and back",
			issue: triaged("INFRA-7"),
		},
	}

	for _, each := range cases {
		t.Run(each.name, func(t *testing.T) { partitionsItsWorkTime(t, each.issue) })
	}
}

func TestAnAdmittedRootHoldingASlotIsDesignAndTheRestIsQueue(t *testing.T) {
	root := newIssue("INFRA-1").worked("architect", hour(1)).closedAt(hour(8)).
		observeString(legion.FieldPhase, hour(0), "admitted").
		observe(legion.FieldSlot, hour(2), "0").
		observeString(legion.FieldPhase, hour(4), "planning")

	w := windowOf(fixture(hour(-24), hour(24), root), ScopeAll)

	row := w.fact(t, "INFRA-1")
	if row.WorkHours != 6 {
		t.Errorf("work time = %g h, want 6: hours 1 to 8 less the queued hour 1 to 2", row.WorkHours)
	}
	if row.QueuedHours != 1 {
		t.Errorf("queued hours = %g, want 1: the admitted hour the root held no slot through", row.QueuedHours)
	}
	if got := barOf(t, w, "architect").Hours; got != 2 {
		t.Errorf("the architect bar = %g h, want 2: the admitted stretch the root holds a slot through is its design, hours 2 to 4",
			got)
	}
	if got := barOf(t, w, "planner").Hours; got != 4 {
		t.Errorf("the planner bar = %g h, want 4: hours 4 to 8", got)
	}
	partitionsItsWorkTime(t, root)
}

func TestANullPhaseMarkEndsNoPhase(t *testing.T) {
	cases := []struct {
		name     string
		issue    *Issue
		timeline []string
	}{
		{
			name: "a null between two phases",
			issue: newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(6)).
				observeString(legion.FieldPhase, hour(0), "implementing").
				observe(legion.FieldPhase, hour(2), "null").
				observeString(legion.FieldPhase, hour(4), "implementing"),
			timeline: []string{"implementing 0-4", "implementing 4-6"},
		},
		{
			name: "a null after the last phase",
			issue: newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(6)).
				observeString(legion.FieldPhase, hour(0), "implementing").
				observe(legion.FieldPhase, hour(2), "null"),
			timeline: []string{"implementing 0-6"},
		},
	}

	for _, each := range cases {
		t.Run(each.name, func(t *testing.T) {
			partitionsItsWorkTime(t, each.issue)
			population := fixture(hour(-24), hour(24), each.issue)
			if work := windowOf(population, ScopeAll).fact(t, "INFRA-1").WorkHours; work != 6 {
				t.Errorf("work time = %g h, want 6: hours 0 to 6", work)
			}
			if got := timelineOf(population, each.issue); !reflect.DeepEqual(got, each.timeline) {
				t.Errorf("the timeline is %v, want %v: a null mark ends no phase", got, each.timeline)
			}
		})
	}
}

func TestANullPhaseMarkEndsNoWaitOnAPerson(t *testing.T) {
	root := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(4)).
		observeString(legion.FieldPhase, hour(0), "awaiting_person").
		observe(legion.FieldPhase, hour(2), "null")
	partitionsItsWorkTime(t, root)
	bar := barOf(t, windowOf(fixture(hour(-24), hour(24), root), ScopeAll), barNoRole)
	if bar.Hours != 4 || bar.Segments.WaitingOnPerson != 4 {
		t.Errorf("the no-role bar = %g hours, %+v, want all four waiting on a person: a null phase mark ends no wait",
			bar.Hours, bar.Segments)
	}
}

func TestANullSlotMarkIsAReleaseOnlyInAReadThatStillCarriesTheIssue(t *testing.T) {
	admitted := func() *Issue {
		return newIssue("INFRA-1").worked("architect", hour(0)).closedAt(hour(6)).
			observeString(legion.FieldPhase, hour(0), "admitted").
			observe(legion.FieldSlot, hour(0), "0")
	}
	cases := []struct {
		name      string
		issue     *Issue
		timeline  []string
		work      float64
		queued    float64
		architect float64
	}{
		{
			name: "a drop while the root holds its slot",
			issue: admitted().
				observe(legion.FieldPhase, hour(2), "null").
				observe(legion.FieldSlot, hour(2), "null"),
			timeline: []string{"design 0-6"},
			work:     6, queued: 0, architect: 6,
		},
		{
			name: "a release in a read that still carries the root",
			issue: admitted().
				observe(legion.FieldSlot, hour(2), "null"),
			timeline: []string{"design 0-2", "queued 2-6"},
			work:     2, queued: 4, architect: 2,
		},
		{
			name: "a drop, then a read that carries the root holding no slot",
			issue: admitted().
				observe(legion.FieldPhase, hour(2), "null").
				observe(legion.FieldSlot, hour(2), "null").
				observeString(legion.FieldPhase, hour(4), "admitted"),
			timeline: []string{"design 0-4", "queued 4-6"},
			work:     4, queued: 2, architect: 4,
		},
		{
			name: "a drop, then a read that carries the root holding its slot",
			issue: admitted().
				observe(legion.FieldPhase, hour(2), "null").
				observe(legion.FieldSlot, hour(2), "null").
				observeString(legion.FieldPhase, hour(4), "admitted").
				observe(legion.FieldSlot, hour(4), "0"),
			timeline: []string{"design 0-4", "design 4-6"},
			work:     6, queued: 0, architect: 6,
		},
		{
			name: "a drop, a return holding the slot, then a phase with no slot mark",
			issue: admitted().
				observe(legion.FieldPhase, hour(2), "null").
				observe(legion.FieldSlot, hour(2), "null").
				observeString(legion.FieldPhase, hour(3), "planning").
				observe(legion.FieldSlot, hour(3), "0").
				observeString(legion.FieldPhase, hour(4), "admitted"),
			timeline: []string{"design 0-3", "planning 3-4", "design 4-6"},
			work:     6, queued: 0, architect: 5,
		},
	}

	for _, each := range cases {
		t.Run(each.name, func(t *testing.T) {
			partitionsItsWorkTime(t, each.issue)
			population := fixture(hour(-24), hour(24), each.issue)
			if got := timelineOf(population, each.issue); !reflect.DeepEqual(got, each.timeline) {
				t.Errorf("the timeline is %v, want %v", got, each.timeline)
			}
			w := windowOf(population, ScopeAll)
			if row := w.fact(t, each.issue.Key); row.WorkHours != each.work || row.QueuedHours != each.queued {
				t.Errorf("work time = %g h with %g h queued, want %g h with %g h queued",
					row.WorkHours, row.QueuedHours, each.work, each.queued)
			}
			if got := barOf(t, w, "architect").Hours; got != each.architect {
				t.Errorf("the architect bar = %g h, want %g", got, each.architect)
			}
		})
	}
}

func partitionsItsWorkTime(t *testing.T, issue *Issue) {
	t.Helper()
	w := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll)
	if timed := w.timed(); len(timed) != 1 {
		t.Fatalf("issues with a work time = %v, want the one issue", timed)
	}
	work := w.fact(t, issue.Key).WorkHours

	var bars, segments float64
	for _, bar := range w.phaseTime(t).Bars {
		bars += bar.Hours
		segments += bar.Segments.WaitingOnPerson + bar.Segments.InATurn +
			bar.Segments.CIWait + bar.Segments.WaitingOnChildren + bar.Segments.Idle
	}
	if bars != work {
		t.Errorf("the seven bars hold %g h against a work time of %g h: %g h of this issue's life is on no bar, or on two",
			bars, work, bars-work)
	}
	if segments != bars {
		t.Errorf("the five segments hold %g h against the seven bars' %g h: each hour of a bar goes to exactly one segment",
			segments, bars)
	}
}
