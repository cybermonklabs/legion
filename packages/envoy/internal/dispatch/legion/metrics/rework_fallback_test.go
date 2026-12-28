package metrics

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
)

func TestReviewRoundsStillCountStatusEntriesWhenTheOnlyObservationFollowsTheClose(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(8)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(2), "needs_review").
		statusAt(hour(3), "in_progress").
		statusAt(hour(5), "needs_review").
		statusAt(hour(6), "in_progress").
		statusAt(hour(7), "needs_review").
		statusAt(hour(8), "done").
		observeString("phase", hour(12), "done")

	w := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll)

	row := w.fact(t, "INFRA-1")
	if row.ReviewRounds != 3 {
		t.Errorf("review rounds = %d, want 3: the issue has three entries into needs_review and no observation of any hour of its life",
			row.ReviewRounds)
	}
	if median := medianOf(w.rework(t).ReviewRounds); median != 3 {
		t.Errorf("median review rounds = %g, want 3", median)
	}
}

func TestASendBackIsCountedFromTheStatusHistoryBeforeObservations(t *testing.T) {
	sentBack := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(9)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(2), "testing").
		statusAt(hour(3), "needs_review").
		statusAt(hour(4), "in_progress").
		statusAt(hour(6), "testing").
		statusAt(hour(7), "needs_review").
		statusAt(hour(9), "done")
	straight := newIssue("INFRA-2").worked("implementer", hour(0)).closedAt(hour(9)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(2), "testing").
		statusAt(hour(3), "needs_review").
		statusAt(hour(9), "done")

	w := windowOf(fixture(hour(-24), hour(24), sentBack, straight), ScopeAll)

	for _, key := range w.finished {
		want := key == "INFRA-1"
		if sent := w.fact(t, key).SentBack; sent != want {
			t.Errorf("%s sent_back = %t, want %t", key, sent, want)
		}
	}
	if share := valueOf(w.rework(t).SentBack.Share); share != 0.5 {
		t.Errorf("sent-back share = %g, want 0.5: one of the two issues went back to implementing after a review", share)
	}
}

func TestARetroSendBackCountsAsOneAndMarksImplementing(t *testing.T) {
	fromRetro := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(9)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(2), "testing").
		statusAt(hour(3), "needs_review").
		statusAt(hour(4), "retro").
		statusAt(hour(5), "in_progress").
		statusAt(hour(7), "testing").
		statusAt(hour(9), "done")
	straight := newIssue("INFRA-2").worked("implementer", hour(0)).closedAt(hour(9)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(2), "testing").
		statusAt(hour(3), "needs_review").
		statusAt(hour(4), "retro").
		statusAt(hour(9), "done")

	population := fixture(hour(-24), hour(24), fromRetro, straight)
	w := windowOf(population, ScopeAll)

	for _, key := range w.finished {
		want := key == "INFRA-1"
		if sent := w.fact(t, key).SentBack; sent != want {
			t.Errorf("%s sent_back = %t, want %t: only the issue whose retro was written over counts", key, sent, want)
		}
	}
	if share := valueOf(w.rework(t).SentBack.Share); share != 0.5 {
		t.Errorf("sent-back share = %g, want 0.5", share)
	}
	want := []string{
		"implementing 0-2", "testing 2-3", "reviewing 3-4", "retro 4-5", "implementing 5-7", "testing 7-9",
	}
	if got := timelineOf(population, fromRetro); !reflect.DeepEqual(got, want) {
		t.Errorf("the timeline of the issue sent back out of retro is %v, want %v", got, want)
	}
}

func TestTheHoursAfterTheFirstReviewReadTheStatusHistoryBeforeObservations(t *testing.T) {
	issue := newIssue("INFRA-1").worked("implementer", hour(0)).closedAt(hour(9)).
		statusAt(hour(0), "in_progress").
		statusAt(hour(2), "testing").
		statusAt(hour(3), "needs_review").
		statusAt(hour(4), "in_progress").
		statusAt(hour(6), "testing").
		statusAt(hour(7), "needs_review").
		statusAt(hour(9), "done").
		observeString("phase", hour(12), "done")

	row := windowOf(fixture(hour(-24), hour(24), issue), ScopeAll).fact(t, "INFRA-1")
	if row.ImplementingHoursAfterFirstReview != 2 {
		t.Errorf("implementing hours after the first review = %g, want 2: the issue was in in_progress from hour 4 to hour 6, after the review at hour 3",
			row.ImplementingHoursAfterFirstReview)
	}
	if row.TestingHoursAfterFirstReview != 1 {
		t.Errorf("testing hours after the first review = %g, want 1: the issue was in testing from hour 6 to hour 7",
			row.TestingHoursAfterFirstReview)
	}
}

func TestAFilingUnderAGrandchildOfTheFilersRootIsInTheTree(t *testing.T) {
	root := newIssue("INFRA-1").
		worked("architect", hour(0)).
		worked("implementer", hour(5)).
		closedAt(hour(20))
	child := newIssue("INFRA-2").under("INFRA-1")
	grandchild := newIssue("INFRA-3").under("INFRA-2")
	population := fixture(hour(-24), hour(48), root, child, grandchild)
	population.Filed = []Filed{
		{Key: "INFRA-3", At: hour(10), Filer: legion.SessionTitle{Role: "architect", Issue: "INFRA-1"}, Parent: "INFRA-2", Ancestors: nil},
	}

	filed := windowOf(population, ScopeAll).filed

	if len(filed) != 1 {
		t.Fatalf("filed rows = %d, want 1", len(filed))
	}
	if class := filed[0].Class; class != ClassInTreeLater {
		t.Errorf("INFRA-3 is classed %q, want %q: it is under INFRA-2, which is under the filer's own issue",
			class, ClassInTreeLater)
	}
}
