package metrics

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

func TestReviewRoundsAndSendBacksComeFromThePhaseTimeline(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(6)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(1), "testing").
		observeString(legion.FieldPhase, hour(2), "reviewing").
		observeString(legion.FieldPhase, hour(3), "implementing").
		observeString(legion.FieldPhase, hour(4), "testing").
		observeString(legion.FieldPhase, hour(5), "reviewing").
		observeString(legion.FieldPhase, hour(6), "done")
	w := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll)
	row := w.fact(t, "INFRA-1")
	if row.ReviewRounds != 2 || !row.SentBack {
		t.Fatalf("the issue has %d review rounds and sent_back=%t, want two rounds and a send-back", row.ReviewRounds, row.SentBack)
	}
	if row.ImplementingHoursAfterFirstReview != 1 || row.TestingHoursAfterFirstReview != 1 {
		t.Fatalf("after the first review: %g implementing and %g testing hours, want one of each",
			row.ImplementingHoursAfterFirstReview, row.TestingHoursAfterFirstReview)
	}
	rework := w.rework(t)
	if rounds, share := medianOf(rework.ReviewRounds), valueOf(rework.SentBack.Share); rounds != 2 || share != 1 {
		t.Fatalf("median rounds %g and sent-back share %g, want 2 and 1", rounds, share)
	}
}

func TestASendBackThatWaitedOnChildrenIsCounted(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(8)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(1), "testing").
		observeString(legion.FieldPhase, hour(2), "reviewing").
		observeString(legion.FieldPhase, hour(3), "awaiting_children").
		observeString(legion.FieldPhase, hour(5), "implementing").
		observeString(legion.FieldPhase, hour(6), "testing").
		observeString(legion.FieldPhase, hour(7), "reviewing").
		observeString(legion.FieldPhase, hour(8), "done")
	w := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll)
	if row := w.fact(t, "INFRA-1"); !row.SentBack {
		t.Fatalf("sent_back = %t, want the move from reviewing at hour 2 to implementing at hour 5, across the wait on children, counted", row.SentBack)
	}
	if share := valueOf(w.rework(t).SentBack.Share); share != 1 {
		t.Fatalf("sent-back share = %g, want 1", share)
	}
}

func TestAReviewStillRunningAtTheFirstObservationIsOneRound(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(5)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(1), "testing").
		statusAt(hour(2), "needs_review").
		observeString(legion.FieldPhase, hour(3), "reviewing").
		observeString(legion.FieldPhase, hour(4), "accepting")
	row := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll).fact(t, "INFRA-1")
	if rounds := row.ReviewRounds; rounds != 1 {
		t.Fatalf("the issue has %d review rounds, want the one its needs_review opened at hour 2, which Dispatch observed go on from hour 3", rounds)
	}
}

func TestASendBackOutOfRetroIsCountedOnTheObservedTimeline(t *testing.T) {
	fromRetro := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(6)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(1), "testing").
		observeString(legion.FieldPhase, hour(2), "reviewing").
		observeString(legion.FieldPhase, hour(3), "retro").
		observeString(legion.FieldPhase, hour(4), "implementing").
		observeString(legion.FieldPhase, hour(6), "done")
	straight := newIssue("INFRA-2").worked("implementer", hour(0)).closedAt(hour(6)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(1), "testing").
		observeString(legion.FieldPhase, hour(2), "reviewing").
		observeString(legion.FieldPhase, hour(3), "retro").
		observeString(legion.FieldPhase, hour(6), "done")

	w := windowOf(fixture(hour(-24), hour(24), fromRetro, straight), ScopeAll)

	for _, key := range w.finished {
		want := key == "INFRA-1"
		if sent := w.fact(t, key).SentBack; sent != want {
			t.Errorf("%s sent_back = %t, want %t: only the issue sent back out of retro was sent back",
				key, sent, want)
		}
	}
	if share := valueOf(w.rework(t).SentBack.Share); share != 0.5 {
		t.Errorf("sent-back share = %g, want 0.5", share)
	}
}

func TestAMoveFromTestingBackToImplementingIsASendBackOnTheObservedTimeline(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(5)).
		observeString(legion.FieldPhase, hour(0), "implementing").
		observeString(legion.FieldPhase, hour(1), "testing").
		observeString(legion.FieldPhase, hour(2), "implementing").
		observeString(legion.FieldPhase, hour(3), "testing")
	if row := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll).fact(t, "INFRA-1"); !row.SentBack {
		t.Fatalf("sent_back = %t, want the move from testing back to implementing at hour 2 counted", row.SentBack)
	}
}

func TestAMoveOutOfEachSendBackPhaseToImplementingIsASendBack(t *testing.T) {
	for _, phase := range []string{"testing", "reviewing", "accepting", "retro", "merging", "awaiting_merge"} {
		t.Run(phase, func(t *testing.T) {
			issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(3)).
				observeString(legion.FieldPhase, hour(0), "implementing").
				observeString(legion.FieldPhase, hour(1), phase).
				observeString(legion.FieldPhase, hour(2), "implementing")
			if row := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll).fact(t, "INFRA-1"); !row.SentBack {
				t.Fatalf("sent_back = %t, want the move from %s back to implementing at hour 2 counted", row.SentBack, phase)
			}
		})
	}
}

func TestASendBackWhereTheEventLogMeetsTheObservationsIsCounted(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(4)).
		statusAt(hour(1), "testing").
		observeString(legion.FieldPhase, hour(2), "implementing")
	population := fixture(hour(-24), hour(24), issue)
	want := []string{"implementing 0-1", "testing 1-2", "implementing 2-4"}
	if got := timelineOf(population, issue); !reflect.DeepEqual(got, want) {
		t.Fatalf("the timeline is %v, want %v: the event log's phases up to the first observation at hour 2 and the daemon's from it on",
			got, want)
	}
	if row := windowOf(population, ScopeAll).fact(t, "INFRA-1"); !row.SentBack {
		t.Fatalf("sent_back = %t, want the move from the event log's testing into the implementing first observed at hour 2 counted",
			row.SentBack)
	}
}

func TestBeforeObservationsReviewRoundsAreEntriesIntoNeedsReview(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(8)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(2), "needs_review").
		statusAt(hour(3), "in_progress").
		statusAt(hour(5), "needs_review").
		statusAt(hour(8), "done")
	row := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll).fact(t, "INFRA-1")
	if row.ReviewRounds != 2 || !row.SentBack {
		t.Fatalf("the issue has %d review rounds and sent_back=%t, want two rounds and the one send-back its statuses record", row.ReviewRounds, row.SentBack)
	}
}
