package cievents

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// completedOf is a completed delivery body of run with conclusion.
func completedOf(t *testing.T, run testRun, conclusion string) []byte {
	t.Helper()
	return recorded(t, "completed", run, withStatus("completed", conclusion, completedAt))
}

// wantRun fails the test unless run id holds conclusion and the unresolved mark.
func wantRun(t *testing.T, pool *store.Pool, what string, id int64, conclusion string, unresolved bool) storedRun {
	t.Helper()
	got := mustStored(t, pool, id)
	if got.Conclusion != conclusion || got.Unresolved != unresolved {
		t.Errorf("%s: the run is %s, unresolved %t; want %s, unresolved %t", what, got.Conclusion, got.Unresolved, conclusion, unresolved)
	}
	return got
}

// A read settles a run only against a state no delivery published after the read began holds (plan
// D3, D19): a completed delivery equal to the stored state takes the delivery's stream position (not
// its state), so an older read that differs leaves the run unresolved:
//
//	(1) failure at 5, failure again at 12, then a success read of boundary 10: the run is
//	    unresolved, and the head's reader names it as a gap of reason unresolved, which is where
//	    need 4's repair starts; that repair's read, of boundary 14, past 12, settles it: the run
//	    takes the read's state, is no longer unresolved, and the gap is gone;
//	(2) the same after an unresolved pair: failure at 5, success at 9, failure at 12;
//	(3) a success read of boundary 10, success delivered at 14, then a failure read of boundary 12
//	    read later than the first: the later read is newer than the first read, but not than the
//	    delivery at 14.
//
// Mutants: an older read settles the run (an equal delivery takes no position: (1) and (2) settle
// as success; fails); an Unresolved run from this rule starts no repair (the run left resolved, or
// its gap left out of Head.Missing; fails); a newer read ordered against the held read alone ((3)
// stores failure; fails).
func TestAnOlderReadNeverSettlesARunAgainstAnEqualDeliveryPublishedAfterIt(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	success := func(run testRun, boundary uint64, readAt time.Time, seq uint64) Message {
		return repairOf(t, readAnswer(run, restAnswer(t, completedOf(t, run, "success")), boundary, readAt), seq)
	}

	one := newTestRun(9201)
	apply(t, pool, delivery(t, completedOf(t, one, "failure"), 5))
	apply(t, pool, delivery(t, completedOf(t, one, "failure"), 12))
	if got := mustStored(t, pool, one.id); got.StreamSeq != 12 || got.Delivery != "delivery-12" {
		t.Errorf("(1): an equal delivery at 12 leaves the row at (%d, %q), want (12, delivery-12)", got.StreamSeq, got.Delivery)
	}
	apply(t, pool, success(one, 10, at(13), 13))
	got := wantRun(t, pool, "(1)", one.id, "failure", true)
	if !sameTime(got.UnresolvedAt, at(13)) {
		t.Errorf("(1): unresolved at %s, want %s", timeText(got.UnresolvedAt), at(13).Format(time.RFC3339))
	}
	holdSuite(t, pool, one)
	head := readHead(t, pool, testRepo, one.sha)
	if want := (Gap{SuiteID: one.suite, Name: got.Name, Reason: GapUnresolved}); len(head.Missing) != 1 || head.Missing[0] != want {
		t.Errorf("(1): the head's gaps are %+v, want [%+v]: need 4's repair starts from it", head.Missing, want)
	}
	apply(t, pool, success(one, 14, at(15), 15))
	wantRun(t, pool, "(1), after need 4's read past 12", one.id, "success", false)
	if head := readHead(t, pool, testRepo, one.sha); !head.Whole() {
		t.Errorf("(1): after need 4's read the head's gaps are %+v, want none", head.Missing)
	}

	two := newTestRun(9202)
	apply(t, pool, delivery(t, completedOf(t, two, "failure"), 5))
	apply(t, pool, delivery(t, completedOf(t, two, "success"), 9))
	apply(t, pool, delivery(t, completedOf(t, two, "failure"), 12))
	apply(t, pool, success(two, 10, at(13), 13))
	if got := wantRun(t, pool, "(2)", two.id, "failure", true); !sameTime(got.UnresolvedAt, at(13)) {
		t.Errorf("(2): unresolved at %s, want %s", timeText(got.UnresolvedAt), at(13).Format(time.RFC3339))
	}

	three := newTestRun(9203)
	apply(t, pool, success(three, 10, at(10).Add(time.Second), 11))
	apply(t, pool, delivery(t, completedOf(t, three, "success"), 14))
	failed := readAnswer(three, restAnswer(t, completedOf(t, three, "failure")), 12, at(12).Add(time.Second))
	apply(t, pool, repairOf(t, failed, 15))
	wantRun(t, pool, "(3)", three.id, "success", true)
}

// An equal read answer records its read point (its boundary pair and its read time) beside its read
// facts, where it is newer than the one the record holds, and changes nothing else of the run:
//
//	(A) success delivered at 5, an equal read of boundary 10, then a failure delivered at 9 and
//	    applied after the read (a replay keeps its parked position): the read saw that delivery,
//	    so it is older than the read, not a second completion;
//	(B) success delivered at 5, an equal read of boundary 20 read at 20, then a failure read of
//	    boundary 10 read at 10 and published after it (the backfill's read and the repair's read of
//	    one run can land in either order): the older read changes nothing.
//
// Mutant: an equal read records no read point ((A) unresolved, (B) failure; fails).
func TestAnEqualReadAnswerRecordsItsReadPoint(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)

	a := newTestRun(9211)
	apply(t, pool, delivery(t, completedOf(t, a, "success"), 5))
	readTime := at(10).Add(500 * time.Millisecond)
	apply(t, pool, repairOf(t, readAnswer(a, restAnswer(t, completedOf(t, a, "success")), 10, readTime), 11))
	got := mustStored(t, pool, a.id)
	if deref(got.ReadBoundary) != int64(10) || deref(got.ReadBoundaryEpoch) != testEpoch || !sameTime(got.ReadBoundaryAt, readTime) ||
		got.StreamSeq != 5 || got.Delivery != "delivery-5" {
		t.Errorf("(A): the equal read leaves the read point (%v, %v, %s) and the row at (%d, %q); want (10, %d, %s) and (5, delivery-5)",
			deref(got.ReadBoundary), deref(got.ReadBoundaryEpoch), timeText(got.ReadBoundaryAt), got.StreamSeq, got.Delivery, testEpoch, readTime)
	}
	replayed := delivery(t, completedOf(t, a, "failure"), 9)
	replayed.Replayed = true
	apply(t, pool, replayed)
	wantRun(t, pool, "(A)", a.id, "success", false)

	b := newTestRun(9212)
	apply(t, pool, delivery(t, completedOf(t, b, "success"), 5))
	apply(t, pool, repairOf(t, readAnswer(b, restAnswer(t, completedOf(t, b, "success")), 20, at(20)), 21))
	apply(t, pool, repairOf(t, readAnswer(b, restAnswer(t, completedOf(t, b, "failure")), 10, at(10)), 22))
	if got := wantRun(t, pool, "(B)", b.id, "success", false); !sameTime(got.ReadAt, at(20)) || deref(got.ReadBoundary) != int64(20) {
		t.Errorf("(B): the older read moved the newest read to %s and the read point to %v; want %s and 20",
			timeText(got.ReadAt), deref(got.ReadBoundary), at(20).Format(time.RFC3339))
	}
}

// The read point is one read's: its boundary with its own read time. A read GitHub answered with no
// body (503) moves read_at, the newest read's time, and leaves the read point, so a 200 read that
// differs, read after the read point's and before the 503, is still newer than the read point.
// Mutant: the read point's time taken from read_at (the 200 read reads as older; fails).
func TestABodylessReadLeavesTheReadPointsTime(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	run := newTestRun(9221)
	first := at(10).Add(time.Second)
	apply(t, pool, repairOf(t, readAnswer(run, restAnswer(t, completedOf(t, run, "success")), 10, first), 11))
	unavailable := readAnswer(run, nil, 12, at(30))
	unavailable.Reason, unavailable.Status = contracts.RepairReadFailed, 503
	apply(t, pool, repairOf(t, unavailable, 13))
	if got := mustStored(t, pool, run.id); !sameTime(got.ReadAt, at(30)) || !sameTime(got.ReadBoundaryAt, first) {
		t.Errorf("after the 503 the run's newest read is at %s and its read point's at %s; want %s and %s",
			timeText(got.ReadAt), timeText(got.ReadBoundaryAt), at(30).Format(time.RFC3339), first.Format(time.RFC3339))
	}
	apply(t, pool, repairOf(t, readAnswer(run, restAnswer(t, completedOf(t, run, "failure")), 11, at(20)), 14))
	if got := wantRun(t, pool, "the 200 read after the 503", run.id, "failure", false); !sameTime(got.ReadBoundaryAt, at(20)) {
		t.Errorf("the read point's time is %s, want %s", timeText(got.ReadBoundaryAt), at(20).Format(time.RFC3339))
	}
}

// A run stored from a marker keeps the marker's stream position while it is body_omitted: a delivery
// published before the marker and applied after it (a replay) gives the run its state but not its
// older position, so a read begun before the marker still leaves the run body_omitted, and one begun
// after it clears it. Mutant: the marker-only row takes the replay's position (the read of boundary
// 5 clears body_omitted; fails).
func TestAMarkerRowKeepsTheMarkersPositionUntilARunIsRead(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	run := newTestRun(9231)
	apply(t, pool, markerOf(t, completedOf(t, run, "success"), 11))
	replayed := delivery(t, completedOf(t, run, "success"), 3)
	replayed.Replayed = true
	apply(t, pool, replayed)
	if got := mustStored(t, pool, run.id); got.Status != "completed" || !got.BodyOmitted || got.StreamSeq != 11 {
		t.Errorf("after the replay the run is %s, body_omitted %t, at %d; want completed, body_omitted, at 11", got.Status, got.BodyOmitted, got.StreamSeq)
	}
	body := restAnswer(t, completedOf(t, run, "success"))
	apply(t, pool, repairOf(t, readAnswer(run, body, 5, at(12)), 12))
	if got := mustStored(t, pool, run.id); !got.BodyOmitted {
		t.Error("a read begun before the marker cleared body_omitted")
	}
	apply(t, pool, repairOf(t, readAnswer(run, body, 11, at(13)), 13))
	if got := mustStored(t, pool, run.id); got.BodyOmitted {
		t.Error("a read begun after the marker left the run body_omitted")
	}
}

// A byte that is not UTF-8 in a delivery's string reaches the handler already replaced by U+FFFD,
// since Go's JSON decoding writes it so, and is stored as that character; clean's cut to a valid
// prefix applies only to a string that did not come through JSON.
func TestAByteThatIsNoUTF8IsStoredAsTheReplacementCharacter(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	run := newTestRun(9241)
	body := recorded(t, "completed", run, func(_, checkRun map[string]any) {
		checkRun["output"] = map[string]any{"title": "lint", "summary": "abcXYZdef"}
	})
	body = []byte(strings.Replace(string(body), "XYZ", "\xff", 1))
	apply(t, pool, delivery(t, body, 10))
	if got := mustStored(t, pool, run.id); got.OutputSummary != "abc\uFFFDdef" {
		t.Errorf("the summary is stored as %q, want %q", got.OutputSummary, "abc\uFFFDdef")
	}
}
