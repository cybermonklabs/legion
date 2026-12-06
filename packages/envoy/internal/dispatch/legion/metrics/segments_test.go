package metrics

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/seriescut"
)

// segmentHours is one segment's hours of a bar, so a test names a segment rather than a field.
func segmentHours(segments Segments, segment Segment) float64 {
	switch segment {
	case SegmentWaitingOnPerson:
		return segments.WaitingOnPerson
	case SegmentInATurn:
		return segments.InATurn
	case SegmentWaitingOnChildren:
		return segments.WaitingOnChildren
	case SegmentIdle:
		return segments.Idle
	}
	return 0
}

// segmentOrder is the precedence as the spec writes it, less CI wait, which is not measured and
// holds through no hour (TestCIWaitIsEmptyOnEveryRead): the four segments the split walks, in
// order. The list is written out here rather than read from `precedence`, so a reordering of the
// code's one list fails these cases instead of moving with them.
var segmentOrder = []Segment{
	SegmentWaitingOnPerson, SegmentInATurn, SegmentWaitingOnChildren, SegmentIdle,
}

// holdSegment makes a segment hold over [hour(1), hour(2)) of a root whose implementing phase runs
// from hour(0) to hour(3). Idle holds wherever nothing else does, so it arranges nothing.
var holdSegment = map[Segment]func(root, child *Issue){
	SegmentWaitingOnPerson: func(root, _ *Issue) {
		root.asked(hour(1), hour(2))
	},
	SegmentInATurn: func(root, _ *Issue) {
		root.observeString(legion.ClaimFieldPrefix+"implementer", hour(1), "working").
			observeString(legion.ClaimFieldPrefix+"implementer", hour(2), "idle")
	},
	SegmentWaitingOnChildren: func(_, child *Issue) {
		// The child's own work time starts at its first worker event: a phase it is in before
		// that one makes no root wait (the spec's "When a child makes its root wait on
		// children"), so the child here starts working where its implementing phase opens.
		child.worked("implementer", hour(1)).
			observeString(legion.FieldPhase, hour(1), "implementing").
			observeString(legion.FieldPhase, hour(2), "done")
	},
	SegmentIdle: func(_, _ *Issue) {},
}

// claimedHour is legion-phase-time's implementer bar over a root whose implementing phase runs
// hour(0) to hour(3), with each named segment made to hold over hour(1) to hour(2).
func claimedHour(t *testing.T, segments ...Segment) BarFold {
	t.Helper()
	root := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(3)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(3), "done")
	// The child does nothing of its own until the waiting-on-children rule gives it a phase.
	child := newIssue("INFRA-2").under("INFRA-1")
	for _, segment := range segments {
		holdSegment[segment](root, child)
	}
	population := fixture(hour(-24), hour(24), root, child)
	return barOf(t, windowOf(population, seriescut.ScopeAll), "implementer")
}

// TestEachOrderedPairOfSegmentsGivesTheHourToTheEarlierOne is the precedence itself, over the six
// ordered pairs of the four segments the split walks: with both of a pair holding through the
// same hour of one phase, that hour belongs to whichever the spec names first ("Each hour goes to
// the first that holds"), and the two hours no segment holds through are idle.
func TestEachOrderedPairOfSegmentsGivesTheHourToTheEarlierOne(t *testing.T) {
	pairs := 0
	for first := range segmentOrder {
		for second := first + 1; second < len(segmentOrder); second++ {
			earlier, later := segmentOrder[first], segmentOrder[second]
			pairs++
			t.Run(string(earlier)+" before "+string(later), func(t *testing.T) {
				bar := claimedHour(t, earlier, later)
				want := Segments{Idle: 2}
				switch earlier {
				case SegmentWaitingOnPerson:
					want.WaitingOnPerson = 1
				case SegmentInATurn:
					want.InATurn = 1
				case SegmentWaitingOnChildren:
					want.WaitingOnChildren = 1
				}
				if bar.Segments != want {
					t.Fatalf("with %s and %s both holding, the bar is %+v, want the hour on %s: %+v",
						earlier, later, bar.Segments, earlier, want)
				}
				// Idle is the two hours no rule holds through, so only a rule is held to zero.
				if later != SegmentIdle && segmentHours(bar.Segments, later) != 0 {
					t.Errorf("%s claimed %g hours of a phase %s already holds through",
						later, segmentHours(bar.Segments, later), earlier)
				}
			})
		}
	}
	if pairs != 6 {
		t.Fatalf("the four segments make %d ordered pairs, want 6", pairs)
	}
}

// TestASegmentAloneClaimsItsHour: each of the three rules claims its hour when it is the only one
// holding, so the pair cases above are not all passing for want of any claim at all.
func TestASegmentAloneClaimsItsHour(t *testing.T) {
	for _, segment := range segmentOrder {
		t.Run(string(segment), func(t *testing.T) {
			bar := claimedHour(t, segment)
			want := 1.0
			if segment == SegmentIdle {
				want = 3
			}
			if got := segmentHours(bar.Segments, segment); got != want {
				t.Fatalf("%s alone claimed %g hours, want %g: %+v", segment, got, want, bar.Segments)
			}
		})
	}
}

// TestCIWaitIsEmptyOnEveryRead is segment 3 as the spec's phase time has it: CI wait is not
// measured, because cybermonklabs/legion#2539 took the required-check mark and the CI verdict out
// of the daemon's state, so an issue whose pull request stands open the whole phase still books no
// CI-wait hour, and the bar's three hours are idle.
func TestCIWaitIsEmptyOnEveryRead(t *testing.T) {
	root := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(3)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(3), "done")
	// The one fact of a pull request the population holds is its merge (delivery_pull_requests):
	// merged as the phase closes, it stood unmerged through the whole phase.
	merged := hour(3)
	root.MergedAt = &merged
	bar := barOf(t, windowOf(fixture(hour(-24), hour(24), root), seriescut.ScopeAll), "implementer")
	if bar.Segments.CIWait != 0 {
		t.Fatalf("CI wait = %g hours, want 0: the spec's phase time does not measure segment 3, so no read books a CI-wait hour: %+v", bar.Segments.CIWait, bar.Segments)
	}
}

// TestTheRootRecordedInAwaitingPersonClaimsItsChildsHours is segment 1's other half: the wait the
// daemon recorded on the root, which claims the hours of a child in a phase of its own.
func TestTheRootRecordedInAwaitingPersonClaimsItsChildsHours(t *testing.T) {
	root := newIssue("INFRA-1").worked("architect", hour(0)).
		observeString(legion.FieldPhase, hour(0), "planning").
		observeString(legion.FieldPhase, hour(1), "awaiting_person").
		observeString(legion.FieldPhase, hour(2), "planning")
	child := newIssue("INFRA-2").under("INFRA-1").worked("implementer", hour(0)).closedAt(hour(3)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(3), "done")
	bar := barOf(t, windowOf(fixture(hour(-24), hour(24), root, child), seriescut.ScopeAll), "implementer")
	if bar.Segments.WaitingOnPerson != 1 || bar.Segments.Idle != 2 {
		t.Fatalf("the child's bar is %+v, want the root's awaiting_person hour and two idle", bar.Segments)
	}
}

// TestAnAskTurnEndsAtTheWaitTheDaemonRecordedAsAnswered: an ask nothing answered in the event log
// still ends where the daemon's own `waitingOn.answeredAt` says the person answered.
func TestAnAskTurnEndsAtTheWaitTheDaemonRecordedAsAnswered(t *testing.T) {
	answered := hour(2).Format(time.RFC3339)
	root := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(3)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(3), "done").
		observe(legion.FieldWaitingOn, hour(1), `{"since":"`+hour(1).Format(time.RFC3339)+`","answeredAt":"`+answered+`"}`).
		asked(hour(1), hour(3))
	bar := barOf(t, windowOf(fixture(hour(-24), hour(24), root), seriescut.ScopeAll), "implementer")
	if bar.Segments.WaitingOnPerson != 1 || bar.Segments.Idle != 2 {
		t.Fatalf("the bar is %+v, want the one hour to the answer and the rest idle", bar.Segments)
	}
}

// TestAChildMakesItsRootWaitOnlyThroughItsOwnWorkTime: "A child counts as in a phase only during
// its own work time, as work time to merge defines it: not while it is parked, back in the
// queue, or before its first worker event" (the spec's "Rule details — When a child makes its
// root wait on children"). The child below reads as `implementing` for eleven of its root's
// twelve hours, and seven of them are its own work time: two run before its first worker event,
// two in `backlog`, and one back in the queue. The root's five other hours are idle.
func TestAChildMakesItsRootWaitOnlyThroughItsOwnWorkTime(t *testing.T) {
	root := newIssue("INFRA-1").worked("planner", hour(0)).closedAt(hour(12)).
		observeString(legion.FieldPhase, hour(0), "planning").
		observeString(legion.FieldPhase, hour(12), "done")
	child := newIssue("INFRA-2").under("INFRA-1").
		worked("implementer", hour(2)).
		statusAt(hour(4), "backlog").
		statusAt(hour(6), "in_progress").
		closedAt(hour(12)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(8), "admitted").
		observeString(legion.FieldPhase, hour(9), "implementing").
		observeString(legion.FieldPhase, hour(12), "done")
	bar := barOf(t, windowOf(fixture(hour(-24), hour(24), root, child), seriescut.ScopeRoots), "planner")
	if bar.Hours != 12 || bar.Segments.WaitingOnChildren != 7 || bar.Segments.Idle != 5 {
		t.Fatalf("the root's planner bar = %g hours, %+v, want seven waiting on the child's own work time and five idle",
			bar.Hours, bar.Segments)
	}
}

// TestAChildInDesignDoesNotMakeItsRootWaitOnChildren: segment 4 holds while "the issue is a root
// with a child in a phase from planning to awaiting merge" (the spec's metric 2), so a child's
// design is not among them. The child below, which a sub-architect titled by its own key gives a
// design phase, is in design for an hour of its root's planning and in planning for the next: only
// the second is the root waiting on its children.
func TestAChildInDesignDoesNotMakeItsRootWaitOnChildren(t *testing.T) {
	root := newIssue("INFRA-1").worked("planner", hour(0)).closedAt(hour(4)).
		observeString(legion.FieldPhase, hour(0), "planning").
		observeString(legion.FieldPhase, hour(4), "done")
	child := newIssue("INFRA-2").under("INFRA-1").
		worked("architect", hour(1)).
		worked("planner", hour(2)).
		closedAt(hour(3))
	bar := barOf(t, windowOf(fixture(hour(-24), hour(24), root, child), seriescut.ScopeRoots), "planner")
	if bar.Hours != 4 || bar.Segments.WaitingOnChildren != 1 || bar.Segments.Idle != 3 {
		t.Fatalf("the root's planner bar = %g hours, %+v, want one hour waiting on the child's planning and three idle, its design hour among them",
			bar.Hours, bar.Segments)
	}
}

// TestAChildInAPhaseFromPlanningToAwaitingMergeMakesItsRootWait: segment 4 holds while "the issue
// is a root with a child in a phase from planning to awaiting merge" (the spec's metric 2), which
// is eight phases: planning, implementing, testing, reviewing, accepting, retro, merging and
// awaiting_merge, and `awaiting_children`, which dispatch://INFRA-3320 added: a child stops one
// of planning through accepting to wait in it on children of its own, which are still at work.
// The child below is in one phase for the second of its root's three hours of planning, all of
// that hour its own work time. A child in any of the nine makes that hour the root's waiting on
// children, and a child in design or done leaves it idle.
func TestAChildInAPhaseFromPlanningToAwaitingMergeMakesItsRootWait(t *testing.T) {
	for _, each := range []struct {
		phase   string
		waiting float64
	}{
		{"planning", 1}, {"implementing", 1}, {"testing", 1}, {"reviewing", 1},
		{"accepting", 1}, {"retro", 1}, {"merging", 1}, {"awaiting_merge", 1},
		{"awaiting_children", 1},
		{"design", 0}, {"done", 0},
	} {
		t.Run(each.phase, func(t *testing.T) {
			root := newIssue("INFRA-1").worked("planner", hour(0)).closedAt(hour(3)).
				observeString(legion.FieldPhase, hour(0), "planning").
				observeString(legion.FieldPhase, hour(3), "done")
			child := newIssue("INFRA-2").under("INFRA-1").worked("implementer", hour(1)).closedAt(hour(2))
			if each.phase == "design" {
				// The daemon names no design phase: an admitted issue holding a slot is in design.
				child.observeString(legion.FieldPhase, hour(1), "admitted").observe(legion.FieldSlot, hour(1), "1")
			} else {
				child.observeString(legion.FieldPhase, hour(1), each.phase)
			}
			bar := barOf(t, windowOf(fixture(hour(-24), hour(24), root, child), seriescut.ScopeRoots), "planner")
			if bar.Hours != 3 || bar.Segments.WaitingOnChildren != each.waiting || bar.Segments.Idle != 3-each.waiting {
				t.Fatalf("with its child in %s for hour 1 to 2, the root's planner bar = %g hours, %+v, want %g hours waiting on children and the rest idle",
					each.phase, bar.Hours, bar.Segments, each.waiting)
			}
		})
	}
}
