package metrics

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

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

var segmentOrder = []Segment{
	SegmentWaitingOnPerson, SegmentInATurn, SegmentWaitingOnChildren, SegmentIdle,
}

var holdSegment = map[Segment]func(root, child *Issue){
	SegmentWaitingOnPerson: func(root, _ *Issue) {
		root.asked(hour(1), hour(2))
	},
	SegmentInATurn: func(root, _ *Issue) {
		root.observeString(legion.ClaimFieldPrefix+"implementer", hour(1), "working").
			observeString(legion.ClaimFieldPrefix+"implementer", hour(2), "idle")
	},
	SegmentWaitingOnChildren: func(_, child *Issue) {
		child.worked("implementer", hour(1)).
			observeString(legion.FieldPhase, hour(1), "implementing").
			observeString(legion.FieldPhase, hour(2), "done")
	},
	SegmentIdle: func(_, _ *Issue) {},
}

func claimedHour(t *testing.T, segments ...Segment) BarFold {
	t.Helper()
	root := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(3)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(3), "done")
	child := newIssue("INFRA-2").under("INFRA-1")
	for _, segment := range segments {
		holdSegment[segment](root, child)
	}
	population := fixture(hour(-24), hour(24), root, child)
	return barOf(t, windowOf(population, ScopeAll), "implementer")
}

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

func TestCIWaitIsEmptyOnEveryRead(t *testing.T) {
	root := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(3)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(3), "done")
	merged := hour(3)
	root.MergedAt = &merged
	bar := barOf(t, windowOf(fixture(hour(-24), hour(24), root), ScopeAll), "implementer")
	if bar.Segments.CIWait != 0 {
		t.Fatalf("CI wait = %g hours, want 0: the spec's phase time does not measure segment 3, so no read books a CI-wait hour: %+v", bar.Segments.CIWait, bar.Segments)
	}
}

func TestTheRootRecordedInAwaitingPersonClaimsItsChildsHours(t *testing.T) {
	root := newIssue("INFRA-1").worked("architect", hour(0)).
		observeString(legion.FieldPhase, hour(0), "planning").
		observeString(legion.FieldPhase, hour(1), "awaiting_person").
		observeString(legion.FieldPhase, hour(2), "planning")
	child := newIssue("INFRA-2").under("INFRA-1").worked("implementer", hour(0)).closedAt(hour(3)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(3), "done")
	bar := barOf(t, windowOf(fixture(hour(-24), hour(24), root, child), ScopeAll), "implementer")
	if bar.Segments.WaitingOnPerson != 1 || bar.Segments.Idle != 2 {
		t.Fatalf("the child's bar is %+v, want the root's awaiting_person hour and two idle", bar.Segments)
	}
}

func TestAnAskTurnEndsAtTheWaitTheDaemonRecordedAsAnswered(t *testing.T) {
	answered := hour(2).Format(time.RFC3339)
	for _, wait := range []string{
		`{"since":"` + hour(1).Format(time.RFC3339) + `","answeredAt":"` + answered + `"}`,
		`{"kind":{"name":"ask"},"since":{"at":1},"answeredAt":"` + answered + `"}`,
	} {
		root := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(3)).
			observeString(legion.FieldPhase, hour(0), "implementing").
			observeString(legion.FieldPhase, hour(3), "done").
			observe(legion.FieldWaitingOn, hour(1), wait).
			asked(hour(1), hour(3))
		bar := barOf(t, windowOf(fixture(hour(-24), hour(24), root), ScopeAll), "implementer")
		if bar.Segments.WaitingOnPerson != 1 || bar.Segments.Idle != 2 {
			t.Fatalf("with the wait %s, the bar is %+v, want the one hour to the answer and the rest idle", wait, bar.Segments)
		}
	}
}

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
	bar := barOf(t, windowOf(fixture(hour(-24), hour(24), root, child), ScopeRoots), "planner")
	if bar.Hours != 12 || bar.Segments.WaitingOnChildren != 7 || bar.Segments.Idle != 5 {
		t.Fatalf("the root's planner bar = %g hours, %+v, want seven waiting on the child's own work time and five idle",
			bar.Hours, bar.Segments)
	}
}

func TestAChildInDesignDoesNotMakeItsRootWaitOnChildren(t *testing.T) {
	root := newIssue("INFRA-1").worked("planner", hour(0)).closedAt(hour(4)).
		observeString(legion.FieldPhase, hour(0), "planning").
		observeString(legion.FieldPhase, hour(4), "done")
	child := newIssue("INFRA-2").under("INFRA-1").
		worked("architect", hour(1)).
		worked("planner", hour(2)).
		closedAt(hour(3))
	bar := barOf(t, windowOf(fixture(hour(-24), hour(24), root, child), ScopeRoots), "planner")
	if bar.Hours != 4 || bar.Segments.WaitingOnChildren != 1 || bar.Segments.Idle != 3 {
		t.Fatalf("the root's planner bar = %g hours, %+v, want one hour waiting on the child's planning and three idle, its design hour among them",
			bar.Hours, bar.Segments)
	}
}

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
				child.observeString(legion.FieldPhase, hour(1), "admitted").observe(legion.FieldSlot, hour(1), "1")
			} else {
				child.observeString(legion.FieldPhase, hour(1), each.phase)
			}
			bar := barOf(t, windowOf(fixture(hour(-24), hour(24), root, child), ScopeRoots), "planner")
			if bar.Hours != 3 || bar.Segments.WaitingOnChildren != each.waiting || bar.Segments.Idle != 3-each.waiting {
				t.Fatalf("with its child in %s for hour 1 to 2, the root's planner bar = %g hours, %+v, want %g hours waiting on children and the rest idle",
					each.phase, bar.Hours, bar.Segments, each.waiting)
			}
		})
	}
}
